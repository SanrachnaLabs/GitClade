package integration

// Roadmap spec 31: clade serve, driven the way an agent in a remote sandbox
// would: real git, the built binary as server and as helper, tokens from the
// CLI, over plain loopback HTTP and over TLS with a certificate generated here.

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type testServer struct {
	t      *testing.T
	cmd    *exec.Cmd
	addr   string
	scheme string
	stderr *lockedBuffer
	exited chan struct{}
	caFile string
}

// startServer runs clade serve on a loopback port of its own and waits until it
// says it is listening.
func startServer(t *testing.T, root string, args ...string) *testServer {
	t.Helper()
	s := &testServer{t: t, scheme: "http", stderr: &lockedBuffer{}, exited: make(chan struct{})}
	for i, a := range args {
		if a == "--tls-cert" {
			s.scheme = "https"
			s.caFile = args[i+1]
		}
	}
	s.cmd = command(root, append([]string{"serve", "--listen", "127.0.0.1:0"}, args...)...)
	s.cmd.Stderr = s.stderr
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.cmd.Wait(); close(s.exited) }()
	t.Cleanup(func() {
		select {
		case <-s.exited:
		default:
			_ = s.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-s.exited:
			case <-time.After(15 * time.Second):
				_ = s.cmd.Process.Kill()
			}
		}
	})
	listening := regexp.MustCompile(`"addr":"([^"]+)","event":"listening"`)
	waitFor(t, "the server to listen", func() bool {
		if m := listening.FindStringSubmatch(s.stderr.String()); m != nil {
			s.addr = m[1]
			return true
		}
		select {
		case <-s.exited:
			t.Fatalf("the server exited:\n%s", s.stderr.String())
		default:
		}
		return false
	})
	return s
}

func (s *testServer) url(project string) string {
	return "clade+" + s.scheme + "://" + s.addr + "/" + project
}

// stop sends SIGTERM and returns the exit code.
func (s *testServer) stop() int {
	s.t.Helper()
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		s.t.Fatal("the server did not stop on SIGTERM")
	}
	return s.cmd.ProcessState.ExitCode()
}

// token issues a token with the CLI and returns its secret.
func token(t *testing.T, root, id, actor string, extra ...string) string {
	t.Helper()
	args := append([]string{"serve", "token", "add", id, "--actor", actor}, extra...)
	r := mustRun(t, root, args...)
	secret := strings.TrimSpace(r.stdout)
	if !strings.HasPrefix(secret, "clade_") || strings.Contains(secret, "\n") {
		t.Fatalf("token output = %q", r.stdout)
	}
	return secret
}

// serverClone clones a project of a server as a client in a sandbox would:
// no store, no root, only the URL, the token, and for TLS the CA file.
func (s *testServer) clone(t *testing.T, tok, project string, args ...string) (*clone, result) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work")
	env := s.clientEnv(t, tok)
	cmd := exec.Command(binary, append([]string{"clone", s.url(project), dir}, args...)...)
	cmd.Env = env
	r := collect(cmd)
	return &clone{t: t, dir: dir, env: env}, r
}

func (s *testServer) clientEnv(t *testing.T, tok string) []string {
	env := gitEnv(t, "CLADE_TOKEN="+tok)
	if s.caFile != "" {
		env = append(env, "CLADE_CA_FILE="+s.caFile)
	}
	return env
}

func (s *testServer) mustClone(t *testing.T, tok, project string, args ...string) *clone {
	t.Helper()
	c, r := s.clone(t, tok, project, args...)
	if r.code != 0 {
		t.Fatalf("clone %s: exit %d\n%s\n%s", project, r.code, r.stdout, r.stderr)
	}
	return c
}

// selfSigned writes a certificate and key for 127.0.0.1, localhost and names.
func selfSigned(t *testing.T, names ...string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "clade test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
		DNSNames: append(names, "localhost"), IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// pushTo pushes and requires success.
func (c *clone) mustPush(args ...string) {
	c.t.Helper()
	if r := c.git(append([]string{"push"}, args...)...); r.code != 0 {
		c.t.Fatalf("push %v: %d\n%s", args, r.code, r.stderr)
	}
}

func TestServeEndToEndOverLoopbackHTTP(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	tok := token(t, root, "builder-7", "agent:builder-7", "--project", "apps/*")
	s := startServer(t, root)

	c := s.mustClone(t, tok, "apps/site")
	if got := c.mustGit("show", "HEAD:index.html"); got != "<h1>hi</h1>" {
		t.Errorf("content = %q", got)
	}
	// The clone has its own objects, the token is nowhere in it, and the
	// actor of the token is the author of its commits.
	if _, err := os.Stat(filepath.Join(c.dir, ".git", "objects", "info", "alternates")); err == nil {
		t.Error("a remote clone has alternates")
	}
	config := c.mustGit("config", "--local", "--list")
	mustContain(t, config, "remote.origin.url=clade::http://"+s.addr+"/apps/site\n", "clade.project=apps/site\n", "user.name=agent:builder-7\n")
	if strings.Contains(config, "clade.root") {
		t.Errorf("a remote clone has no store root:\n%s", config)
	}
	walkFiles(t, c.dir, func(path string, data []byte) {
		if bytes.Contains(data, []byte(tok)) {
			t.Errorf("the token is in %s", path)
		}
	})

	cursor := jsonLines(t, mustRun(t, root, "--json", "changes").stdout)[0]["cursor"].(string)
	c.mustGit("config", "user.name", "agent:author")
	c.commit("about.html", "<p>about</p>\n", "Add about page")
	c.mustPush("origin", "main")
	head := c.mustGit("rev-parse", "HEAD")
	if got := gitRun(t, root, "rev-parse", mainRef("apps/site")); got != head {
		t.Fatalf("main = %s, want %s", got, head)
	}
	if data, err := os.ReadFile(filepath.Join(root, "apps", "site", "about.html")); err != nil || string(data) != "<p>about</p>\n" {
		t.Errorf("workspace: %q, %v", data, err)
	}
	// The reflog and the change feed name the token's actor as the pusher; the
	// commit keeps the author it was made by.
	if reflog := gitRun(t, root, "reflog", "show", "--format=%gs", mainRef("apps/site")); !strings.HasPrefix(reflog, "clade push agent:builder-7") {
		t.Errorf("reflog:\n%s", reflog)
	}
	entry := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--limit", "1").stdout)[0]
	if entry["actor"] != "agent:author" || entry["pushed_by"] != "agent:builder-7" || entry["pushed"] != true {
		t.Errorf("log = %v", entry)
	}
	pushes := 0
	for _, line := range jsonLines(t, mustRun(t, root, "--json", "changes", "--since", cursor, "--project", "apps/site").stdout) {
		if line["op"] == "push" {
			pushes++
			if line["actor"] != "agent:builder-7" {
				t.Errorf("push entry = %v", line)
			}
		}
	}
	if pushes != 1 {
		t.Errorf("changes has %d push entries", pushes)
	}

	// Another clone sees it after a fetch; a branch can be pushed and deleted.
	other := s.mustClone(t, tok, "apps/site")
	if got := other.mustGit("rev-parse", "HEAD"); got != head {
		t.Errorf("second clone at %s", got)
	}
	c.mustGit("switch", "-q", "-c", "agent/fix")
	c.commit("fix.txt", "fix\n", "Fix it")
	c.mustPush("-u", "origin", "agent/fix")
	other.mustGit("fetch", "-q", "origin")
	if got := other.mustGit("rev-parse", "origin/agent/fix"); got != c.mustGit("rev-parse", "HEAD") {
		t.Errorf("fetched branch at %s", got)
	}
	c.mustPush("origin", ":agent/fix")
	if r := run(root, "branch", "list", "apps/site"); strings.Contains(r.stdout, "agent/fix") {
		t.Errorf("branch still listed:\n%s", r.stdout)
	}
	// Pull what another client pushed, then push on top of it.
	c.mustGit("switch", "-q", "main")
	other.commit("o.txt", "o\n", "From the other clone")
	other.mustPush("origin", "main")
	c.mustGit("pull", "-q", "--no-rebase", "origin", "main")
	c.commit("c.txt", "c\n", "On top")
	c.mustPush("origin", "main")

	// A fork: upstream is a read-only remote, merging it and pushing works.
	template := s.mustClone(t, tok, "apps/site")
	template.commit("template.txt", "t\n", "Template change")
	template.mustPush("origin", "main")
	f := s.mustClone(t, tok, "apps/fork")
	mustContain(t, f.mustGit("config", "--local", "--list"), "remote.upstream.url=clade::http://"+s.addr+"/apps/site\n")
	f.mustGit("fetch", "-q", "upstream")
	f.mustGit("merge", "-q", "--no-edit", "upstream/main")
	f.mustPush("origin", "main")
	if r := f.git("push", "upstream", "HEAD:refs/heads/main"); r.code == 0 || !strings.Contains(r.stderr, "UPSTREAM_READ_ONLY") {
		t.Errorf("push to upstream: %d\n%s", r.code, r.stderr)
	}
	if out := mustRun(t, root, "forks", "apps/site", "--behind").stdout; !strings.Contains(out, "0 forks") {
		t.Errorf("forks:\n%s", out)
	}
	fsck(t, root)

	// The server's log has the token's id and never the token.
	logs := s.stderr.String()
	if strings.Contains(logs, tok) || !strings.Contains(logs, `"token":"builder-7"`) || !strings.Contains(logs, `"op":"push"`) {
		t.Errorf("server log:\n%s", logs)
	}
	if code := s.stop(); code != 0 {
		t.Errorf("serve exit code %d after SIGTERM", code)
	}
}

func walkFiles(t *testing.T, dir string, visit func(path string, data []byte)) {
	t.Helper()
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() && info.Size() < 1<<20 && !strings.Contains(path, "/objects/") {
			data, _ := os.ReadFile(path)
			visit(path, data)
		}
		return nil
	})
}

func TestServeOverTLSWithAPrivateCA(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	cert, key := selfSigned(t)
	tok := token(t, root, "tls", "agent:tls", "--project", "apps/site")
	s := startServer(t, root, "--tls-cert", cert, "--tls-key", key)

	c := s.mustClone(t, tok, "apps/site")
	c.commit("t.txt", "t\n", "Over TLS")
	c.mustPush("origin", "main")
	if got := gitRun(t, root, "rev-parse", mainRef("apps/site")); got != c.mustGit("rev-parse", "HEAD") {
		t.Errorf("main = %s", got)
	}
	// Certificates are always checked: without the CA file, the system roots
	// don't know this certificate, and there is no way around that.
	noCA := exec.Command(binary, "clone", s.url("apps/site"), filepath.Join(t.TempDir(), "x"))
	noCA.Env = gitEnv(t, "CLADE_TOKEN="+tok)
	r := collect(noCA)
	if r.code == 0 {
		t.Fatal("a self-signed certificate was trusted without a CA file")
	}
	mustContain(t, r.stderr, "REMOTE_UNREACHABLE", "certificate", "CLADE_CA_FILE")
	// A wrong CA file is no better.
	wrong, _ := selfSigned(t)
	bad := exec.Command(binary, "clone", s.url("apps/site"), filepath.Join(t.TempDir(), "y"))
	bad.Env = gitEnv(t, "CLADE_TOKEN="+tok, "CLADE_CA_FILE="+wrong)
	if r := collect(bad); r.code == 0 {
		t.Error("another CA's certificate was trusted")
	}
	// Plain http to a TLS server doesn't leak the token either way: the server
	// answers a TLS client alert, never a clade answer.
	plain := exec.Command(binary, "clone", strings.Replace(s.url("apps/site"), "clade+https", "clade+http", 1), filepath.Join(t.TempDir(), "z"))
	plain.Env = gitEnv(t, "CLADE_TOKEN="+tok)
	if r := collect(plain); r.code == 0 {
		t.Error("plain http to a TLS port worked")
	}
	if strings.Contains(s.stderr.String(), tok) {
		t.Error("token in the log")
	}
}

func TestServePlainHTTPIsOnlyForLoopback(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(binary, "clone", "clade+http://192.0.2.7:8417/apps/site", filepath.Join(t.TempDir(), "x"))
	cmd.Env = gitEnv(t, "CLADE_TOKEN=clade_secret")
	r := collect(cmd)
	if r.code == 0 {
		t.Fatal("plain http to another host")
	}
	mustContain(t, r.stderr, "INVALID_ARGUMENT", "plain http")
	if strings.Contains(r.stderr, "clade_secret") {
		t.Error("the token is in the error")
	}
}

func TestServeRefusesToListenOnTheNetworkWithoutTLS(t *testing.T) {
	t.Parallel()
	root := store(t)
	for _, addr := range []string{"0.0.0.0:0", ":0", "[::]:0"} {
		r := run(root, "serve", "--listen", addr)
		if r.code != 1 || !strings.Contains(r.stderr, "INVALID_ARGUMENT") || !strings.Contains(r.stderr, "TLS is required") || !strings.Contains(r.stderr, "--tls-cert") {
			t.Errorf("listen %s: exit %d\n%s", addr, r.code, r.stderr)
		}
	}
	r := run(root, "--json", "serve", "--listen", "0.0.0.0:0")
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(r.stderr)), &line); err != nil || line["error"].(map[string]any)["code"] != "INVALID_ARGUMENT" {
		t.Errorf("json error: %q", r.stderr)
	}
	// One certificate without the other, and a missing flag.
	if r := run(root, "serve", "--listen", "127.0.0.1:0", "--tls-cert", "x.pem"); r.code == 0 {
		t.Error("a certificate without a key")
	}
	if r := run(root, "serve"); r.code != 2 {
		t.Errorf("serve without --listen: %d", r.code)
	}
}

func TestServeStopsOnSIGTERM(t *testing.T) {
	root := seeded(t)
	s := startServer(t, root)
	started := time.Now()
	if code := s.stop(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	if time.Since(started) > 10*time.Second {
		t.Error("slow shutdown")
	}
	mustContain(t, s.stderr.String(), `"event":"shutting_down"`, `"event":"stopped"`)
	if c, err := net.DialTimeout("tcp", s.addr, time.Second); err == nil {
		c.Close()
		t.Error("the port is still open")
	}
}

func TestServeTokenCommands(t *testing.T) {
	t.Parallel()
	root := store(t)
	secret := token(t, root, "builder-7", "agent:builder-7", "--project", "apps/sales-*", "--project", "apps/hr-portal", "--expires", "2999-01-01")
	file := filepath.Join(root, ".store", "serve", "tokens.json")
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("token file: %v %v", info, err)
	}
	data, _ := os.ReadFile(file)
	if bytes.Contains(data, []byte(secret)) {
		t.Fatal("the secret is stored")
	}
	mustContain(t, string(data), `"id": "builder-7"`, `"actor": "agent:builder-7"`, `"sha256"`, "apps/sales-*", "apps/hr-portal", `"write": true`, "2999-01-01T00:00:00Z")
	token(t, root, "reader", "system:ci", "--project", "*", "--read-only")

	list := mustRun(t, root, "serve", "token", "list").stdout
	mustContain(t, list, "builder-7", "agent:builder-7", "read-write", "apps/sales-* apps/hr-portal", "reader", "read-only", "never")
	if strings.Contains(list, secret) || strings.Contains(list, "sha256") {
		t.Errorf("list shows secrets:\n%s", list)
	}
	rows := jsonLines(t, mustRun(t, root, "--json", "serve", "token", "list").stdout)
	if len(rows) != 2 || rows[0]["id"] != "builder-7" || rows[1]["write"] != false || rows[0]["token"] != nil {
		t.Errorf("json list = %v", rows)
	}
	// Errors: duplicates, a missing pattern or actor, an unknown id.
	if r := run(root, "serve", "token", "add", "builder-7", "--actor", "agent:x", "--project", "a"); r.code != 1 || !strings.Contains(r.stderr, "exists already") {
		t.Errorf("duplicate: %d %s", r.code, r.stderr)
	}
	if r := run(root, "serve", "token", "add", "x", "--actor", "agent:x"); r.code != 2 {
		t.Errorf("no --project: %d %s", r.code, r.stderr)
	}
	if r := run(root, "serve", "token", "add", "x", "--project", "a", "--actor", ""); r.code == 0 {
		t.Errorf("no actor")
	}
	if r := run(root, "serve", "token", "add", "x", "--actor", "agent:x", "--project", "a", "--expires", "someday"); r.code != 1 || !strings.Contains(r.stderr, "INVALID_ARGUMENT") {
		t.Errorf("bad expiry: %d %s", r.code, r.stderr)
	}
	if r := run(root, "serve", "token", "remove", "nobody"); r.code != 1 {
		t.Errorf("remove unknown: %d", r.code)
	}
	if r := run(root, "serve", "token"); r.code != 2 {
		t.Errorf("serve token alone: %d", r.code)
	}
	mustRun(t, root, "serve", "token", "remove", "reader")
	if list := mustRun(t, root, "serve", "token", "list").stdout; strings.Contains(list, "reader") {
		t.Errorf("not removed:\n%s", list)
	}
	help := mustRun(t, root, "help", "serve", "token", "add").stdout
	mustContain(t, help, "usage: clade serve token add", "--project <pattern>", "--read-only", "--expires <time>")
}

func TestServeScopeThroughGit(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "create", "apps/hr-portal")
	tok := token(t, root, "scoped", "agent:scoped", "--project", "apps/site")
	s := startServer(t, root)

	for _, project := range []string{"apps/hr-portal", "apps/nonexistent"} {
		_, r := s.clone(t, tok, project)
		if r.code != 1 || !strings.Contains(r.stderr, "PROJECT_NOT_FOUND") || !strings.Contains(r.stderr, "project "+project+" does not exist") {
			t.Errorf("clone %s: %d\n%s", project, r.code, r.stderr)
		}
	}
	c := s.mustClone(t, tok, "apps/site")
	// Pointing the clone's remote at a project it can't see fails alike.
	c.mustGit("remote", "set-url", "origin", "clade::http://"+s.addr+"/apps/hr-portal")
	c.mustGit("config", "clade.project", "apps/hr-portal")
	if r := c.git("fetch", "origin"); r.code == 0 || !strings.Contains(r.stderr, "PROJECT_NOT_FOUND") {
		t.Errorf("fetch of a hidden project: %d\n%s", r.code, r.stderr)
	}
	if r := c.git("ls-remote", "clade::http://"+s.addr+"/apps/hr-portal"); r.code == 0 || !strings.Contains(r.stderr, "PROJECT_NOT_FOUND") {
		t.Errorf("ls-remote of a hidden project: %d\n%s", r.code, r.stderr)
	}
	// A wrong or missing token.
	noToken := exec.Command(binary, "clone", s.url("apps/site"), filepath.Join(t.TempDir(), "n"))
	noToken.Env = gitEnv(t)
	if r := collect(noToken); r.code == 0 || !strings.Contains(r.stderr, "UNAUTHENTICATED") || !strings.Contains(r.stderr, "CLADE_TOKEN") {
		t.Errorf("no token: %d\n%s", r.code, r.stderr)
	}
	_, r := s.clone(t, "clade_wrong", "apps/site")
	if r.code == 0 || !strings.Contains(r.stderr, "UNAUTHENTICATED") {
		t.Errorf("wrong token: %d\n%s", r.code, r.stderr)
	}
}

func TestServeReadOnlyAndRemovedAndExpiredTokens(t *testing.T) {
	root := seeded(t)
	rw := token(t, root, "rw", "agent:rw", "--project", "apps/site")
	ro := token(t, root, "ro", "agent:ro", "--project", "apps/site", "--read-only")
	s := startServer(t, root)

	before := refSnapshot(t, root)
	c := s.mustClone(t, ro, "apps/site")
	c.commit("a.txt", "a\n", "Try")
	r := c.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatal("a read-only token pushed")
	}
	mustContain(t, r.stderr, "READ_ONLY_TOKEN")
	if refSnapshot(t, root) != before {
		t.Error("store changed")
	}

	// Removed while a client works: the next request fails.
	w := s.mustClone(t, rw, "apps/site")
	w.commit("w.txt", "w\n", "Work")
	mustRun(t, root, "serve", "token", "remove", "rw")
	r = w.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatal("a removed token pushed")
	}
	mustContain(t, r.stderr, "UNAUTHENTICATED")
	if r := w.git("fetch", "origin"); r.code == 0 || !strings.Contains(r.stderr, "UNAUTHENTICATED") {
		t.Errorf("fetch with a removed token: %d\n%s", r.code, r.stderr)
	}
	if refSnapshot(t, root) != before {
		t.Error("store changed")
	}

	// A token that expires while it is in use. It is issued only now (the server
	// reads the token file as it changes), and lives long enough for a clone on a
	// loaded machine: a 2s token made at the top of the test had run out by here.
	short := token(t, root, "short", "agent:short", "--project", "apps/site", "--expires", "6s")
	issued := time.Now()
	if _, r := s.clone(t, short, "apps/site"); r.code != 0 {
		t.Fatalf("clone before expiry: %d\n%s", r.code, r.stderr)
	}
	if wait := 6500*time.Millisecond - time.Since(issued); wait > 0 {
		time.Sleep(wait)
	}
	if _, r := s.clone(t, short, "apps/site"); r.code == 0 || !strings.Contains(r.stderr, "UNAUTHENTICATED") {
		t.Errorf("clone after expiry: %d\n%s", r.code, r.stderr)
	}
}

func TestServeLimits(t *testing.T) {
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	s := startServer(t, root, "--max-body", "4KiB")
	c := s.mustClone(t, tok, "apps/site")
	before := refSnapshot(t, root)
	// Random bytes don't compress: the push is far over 4 KiB.
	junk := make([]byte, 64*1024)
	_, _ = rand.Read(junk)
	c.write("junk.bin", string(junk))
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", "Too big for this server")
	r := c.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatal("a push over --max-body was accepted")
	}
	mustContain(t, r.stderr, "PAYLOAD_TOO_LARGE", "--max-body")
	if refSnapshot(t, root) != before {
		t.Error("store changed")
	}
	// A small push still goes through.
	c.mustGit("reset", "-q", "--hard", "origin/main")
	c.commit("small.txt", "s\n", "Small")
	c.mustPush("origin", "main")

	if r := run(root, "serve", "--listen", "127.0.0.1:0", "--max-body", "lots"); r.code != 1 || !strings.Contains(r.stderr, "invalid size") {
		t.Errorf("bad --max-body: %d\n%s", r.code, r.stderr)
	}
	if r := run(root, "serve", "--listen", "127.0.0.1:0", "--max-concurrent", "0"); r.code != 2 {
		t.Errorf("bad --max-concurrent: %d", r.code)
	}
}

var rejection = regexp.MustCompile(`\[remote rejected\][^\n]*\(([A-Z_]+):`)

// TestServePushesHitTheSameChecksAsALocalClone runs the refusals of spec 30
// through a local clone and through the server, and wants the same code.
func TestServePushesHitTheSameChecksAsALocalClone(t *testing.T) {
	t.Parallel()
	type scenario struct {
		name, project, code string
		hints               []string
		// run sets up the commits and returns the push command's arguments.
		run func(c *clone) []string
	}
	scenarios := []scenario{
		{"author", "apps/site", "INVALID_AUTHOR", []string{"git config user.name agent:"}, func(c *clone) []string {
			c.write("a.txt", "a\n")
			c.mustGit("add", "-A")
			c.mustGit("commit", "-q", "-m", "Wrong author", "--author", "Some Body <body@example.invalid>")
			return []string{"origin", "main"}
		}},
		{"trailer", "apps/site", "TRAILER_NOT_ALLOWED", []string{"Clade-Op: merge"}, func(c *clone) []string {
			c.write("a.txt", "a\n")
			c.mustGit("add", "-A")
			c.mustGit("commit", "-q", "-m", "Sneaky\n\nClade-Op: merge\nClade-Actor: user:boss")
			return []string{"origin", "main"}
		}},
		{"ignored file", "apps/site", "IGNORED_FILE_PUSHED", []string{".env", "git rm --cached"}, func(c *clone) []string {
			c.commit(".env", "SECRET=1\n", "Add env")
			c.mustGit("rm", "-q", "--cached", ".env")
			c.mustGit("commit", "-q", "-m", "Remove env")
			return []string{"origin", "main"}
		}},
		{"force push", "apps/site", "NON_FAST_FORWARD", []string{"git pull --no-rebase"}, func(c *clone) []string {
			c.commit("one.txt", "1\n", "One")
			c.mustPush("origin", "main")
			c.mustGit("reset", "-q", "--hard", "HEAD~1")
			c.commit("two.txt", "2\n", "Two")
			return []string{"--force", "origin", "main"}
		}},
		{"owned path", "apps/fork", "OWNED_PATH_CHANGED", []string{"brand.txt", "git checkout HEAD^1 -- brand.txt"}, func(c *clone) []string {
			c.mustGit("fetch", "-q", "upstream")
			c.mustGit("merge", "-q", "--no-edit", "-X", "theirs", "upstream/main")
			if got := c.mustGit("show", "HEAD:brand.txt"); got != "theirs" {
				c.mustGit("checkout", "upstream/main", "--", "brand.txt")
				c.mustGit("commit", "-q", "--amend", "--no-edit")
			}
			return []string{"origin", "main"}
		}},
		{"symlink", "apps/site", "SYMLINK_NOT_ALLOWED", []string{"link"}, func(c *clone) []string {
			if err := os.Symlink("index.html", filepath.Join(c.dir, "link")); err != nil {
				t.Fatal(err)
			}
			c.mustGit("add", "-A")
			c.mustGit("commit", "-q", "-m", "A link")
			return []string{"origin", "main"}
		}},
	}
	prepare := func(root string) {
		mustRun(t, root, "fork", "apps/site", "apps/fork")
		write := func(project, name, content string) {
			if err := os.WriteFile(filepath.Join(root, project, name), []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
		}
		write("apps/fork", ".clade-own", "brand.txt\n")
		write("apps/fork", "brand.txt", "mine\n")
		mustRun(t, root, "commit", "apps/fork", "-m", "Own brand")
		write("apps/site", "brand.txt", "theirs\n")
		write("apps/site", "other.txt", "o\n")
		mustRun(t, root, "commit", "apps/site", "-m", "Template change")
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			outcome := map[string]string{}
			for _, mode := range []string{"local", "server"} {
				root := seeded(t)
				prepare(root)
				var c *clone
				if mode == "local" {
					c = cloneOf(t, root, sc.project)
				} else {
					tok := token(t, root, "t", "agent:integration", "--project", "apps/*")
					c = startServer(t, root).mustClone(t, tok, sc.project)
				}
				args := sc.run(c)
				before := refSnapshot(t, root)
				r := c.git(append([]string{"push"}, args...)...)
				if r.code == 0 {
					t.Fatalf("%s: the push was accepted", mode)
				}
				m := rejection.FindStringSubmatch(r.stderr)
				if m == nil {
					t.Fatalf("%s: no rejection in:\n%s", mode, r.stderr)
				}
				outcome[mode] = m[1]
				mustContain(t, r.stderr, sc.hints...)
				if refSnapshot(t, root) != before {
					t.Errorf("%s: a refused push changed the store", mode)
				}
				if mode == "server" {
					// Nothing of a refused push stays in the store's objects either.
					entries, _ := os.ReadDir(filepath.Join(root, ".store", "tmp"))
					for _, e := range entries {
						if strings.HasPrefix(e.Name(), "quarantine-") {
							t.Errorf("quarantine %s left behind", e.Name())
						}
					}
				}
			}
			if outcome["local"] != sc.code || outcome["server"] != sc.code {
				t.Errorf("codes: local %q, server %q, want %q", outcome["local"], outcome["server"], sc.code)
			}
		})
	}
}

// TestServeRefusedPushKeepsNoObjects pushes a secret through the server and
// proves the store has no trace of it afterwards.
func TestServeRefusedPushKeepsNoObjects(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	s := startServer(t, root)
	c := s.mustClone(t, tok, "apps/site")
	objects := func() string {
		return gitRun(t, root, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	}
	before := objects()
	c.commit(".env", "SECRET=hunter2-hunter2-hunter2\n", "Add env")
	blob := c.mustGit("rev-parse", "HEAD:.env")
	if r := c.git("push", "origin", "main"); r.code == 0 {
		t.Fatal("accepted")
	}
	after := objects()
	if after != before || strings.Contains(after, blob) {
		t.Errorf("the refused push left objects:\n%s", after)
	}
	fsck(t, root)
}

func TestServeMissingTokenAndConcurrentClients(t *testing.T) {
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/*")
	mustRun(t, root, "create", "apps/b")
	s := startServer(t, root)
	// Two clients push to different projects at once and both succeed.
	a := s.mustClone(t, tok, "apps/site")
	b := s.mustClone(t, tok, "apps/b")
	a.commit("a.txt", "a\n", "A")
	b.commit("b.txt", "b\n", "B")
	var wg sync.WaitGroup
	results := make([]result, 2)
	for i, c := range []*clone{a, b} {
		wg.Add(1)
		go func(i int, c *clone) {
			defer wg.Done()
			results[i] = c.git("push", "origin", "main")
		}(i, c)
	}
	wg.Wait()
	for i, r := range results {
		if r.code != 0 {
			t.Errorf("client %d: %d\n%s", i, r.code, r.stderr)
		}
	}
	fsck(t, root)
}
