package integration

// clade push behind a proxy and a private certificate authority. The remote is
// git-http-backend under a name that doesn't resolve, so only the proxy that
// the test starts can reach it.

import (
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	remoteHost    = "git.clade.invalid"
	proxyPassword = "s3cr3t-proxy-pass"
)

// gitHost serves the bare repository x.git of a fresh folder over TLS.
func gitHost(t *testing.T) (repo, addr, caFile string) {
	t.Helper()
	dir := t.TempDir()
	repo = filepath.Join(dir, "x.git")
	for _, args := range [][]string{{"init", "-q", "--bare", repo}, {"-C", repo, "config", "http.receivepack", "true"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := selfSigned(t, remoteHost)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(&cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}})
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return repo, server.Listener.Addr().String(), certFile
}

type proxy struct {
	url   string // with the credentials
	mu    sync.Mutex
	hosts []string // the CONNECTs that were let through
}

// startProxy is an HTTP proxy that asks for a password and connects every
// CONNECT it accepts to target.
func startProxy(t *testing.T, target string) *proxy {
	t.Helper()
	p := &proxy{}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("bob:"+proxyPassword))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != want {
			w.Header().Set("Proxy-Authenticate", `Basic realm="proxy"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		p.mu.Lock()
		p.hosts = append(p.hosts, r.Host)
		p.mu.Unlock()
		up, err := net.Dial("tcp", target)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() {
			_, _ = io.Copy(up, buffered)
			_ = up.Close()
		}()
		_, _ = io.Copy(conn, up)
		_ = conn.Close()
	}))
	t.Cleanup(server.Close)
	p.url = "http://bob:" + proxyPassword + "@" + server.Listener.Addr().String()
	return p
}

func (p *proxy) connects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.hosts...)
}

func TestPushThroughAProxyWithAPrivateCA(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	repo, addr, ca := gitHost(t)
	p := startProxy(t, addr)
	push := func(env ...string) result {
		cmd := command(root, "push", "apps/site", "--remote", "https://"+remoteHost+"/x.git", "--timeout", "30s")
		// The developer's own settings are not the test's.
		kept := cmd.Env[:0]
		for _, entry := range cmd.Env {
			name, _, _ := strings.Cut(strings.ToUpper(entry), "=")
			if !strings.HasSuffix(name, "_PROXY") && !strings.HasPrefix(name, "GIT_SSL") && !strings.HasPrefix(name, "SSL_CERT") {
				kept = append(kept, entry)
			}
		}
		cmd.Env = append(kept, env...)
		r := collect(cmd)
		for _, secret := range []string{proxyPassword, base64.StdEncoding.EncodeToString([]byte("bob:" + proxyPassword))} {
			if strings.Contains(r.stdout+r.stderr, secret) {
				t.Errorf("%v: the proxy password is shown:\n%s%s", env, r.stdout, r.stderr)
			}
		}
		return r
	}
	remoteHead := func() string {
		out, _ := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/main").Output()
		return strings.TrimSpace(string(out))
	}

	// A certificate nobody vouches for stays refused, whatever the caller asks.
	r := push("HTTPS_PROXY="+p.url, "GIT_SSL_NO_VERIFY=1")
	if r.code == 0 || remoteHead() != "" {
		t.Fatalf("pushed past an unknown certificate: %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	mustContain(t, r.stderr, "certificate")

	// A refused proxy password is not repeated.
	r = push("https_proxy="+strings.Replace(p.url, proxyPassword, proxyPassword+"-old", 1), "GIT_SSL_CAINFO="+ca)
	if r.code == 0 || remoteHead() != "" {
		t.Fatalf("pushed with a wrong proxy password: %d", r.code)
	}

	// NO_PROXY leaves the proxy out, and nothing else reaches the host.
	before := len(p.connects())
	r = push("https_proxy="+p.url, "NO_PROXY="+remoteHost, "GIT_SSL_CAINFO="+ca)
	if r.code == 0 || len(p.connects()) != before {
		t.Fatalf("NO_PROXY: %d, %v", r.code, p.connects())
	}

	r = push("https_proxy="+p.url, "GIT_SSL_CAINFO="+ca)
	if r.code != 0 {
		t.Fatalf("push through the proxy: %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if got := p.connects(); len(got) <= before || got[len(got)-1] != remoteHost+":443" {
		t.Errorf("connects = %v", got)
	}
	if want := gitRun(t, root, "rev-parse", "refs/heads/projects/apps/site/_b/main"); remoteHead() != want {
		t.Errorf("the remote is at %q, want %q", remoteHead(), want)
	}
}
