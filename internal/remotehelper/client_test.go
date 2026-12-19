package remotehelper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func target(t *testing.T, rawURL string) serveproto.Target {
	t.Helper()
	rest := strings.TrimPrefix(strings.TrimPrefix(rawURL, "clade+"), "clade::")
	got, err := serveproto.Parse(rest)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestClientNeedsATokenAndRefusesPlainHTTPAcrossANetwork(t *testing.T) {
	_, err := NewClient(target(t, "https://example.invalid:8417/apps/x"), env(nil))
	if e := clierr.From(err); e.Code != clierr.Unauthenticated || !strings.Contains(e.Message, "CLADE_TOKEN") {
		t.Errorf("no token: %v", err)
	}
	_, err = NewClient(target(t, "http://192.0.2.7:8417/apps/x"), env(map[string]string{"CLADE_TOKEN": "clade_secret"}))
	e := clierr.From(err)
	if e.Code != clierr.InvalidArgument || strings.Contains(e.Message, "clade_secret") {
		t.Errorf("plain http: %v", err)
	}
	for _, host := range []string{"127.0.0.1:1", "[::1]:1", "localhost:1"} {
		if _, err := NewClient(target(t, "http://"+host+"/apps/x"), env(map[string]string{"CLADE_TOKEN": "t"})); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
	// A CA file that isn't one is an error, not a silent fallback to the system roots.
	bad := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClient(target(t, "https://example.invalid/apps/x"), env(map[string]string{"CLADE_TOKEN": "t", "CLADE_CA_FILE": bad})); clierr.From(err).Code != clierr.InvalidArgument {
		t.Errorf("bad CA file: %v", err)
	}
}

func TestServerURLsRefuseCredentials(t *testing.T) {
	for _, raw := range []string{"https://user:pw@host/apps/x", "https://host/apps/x?token=1", "ftp://host/apps/x"} {
		if _, err := serveproto.Parse(raw); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}

func TestClientSendsTheTokenOnlyAsAHeaderAndNeverFollowsRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	var sawURL, sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawURL, sawAuth = r.URL.String(), r.Header.Get("Authorization")
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer srv.Close()
	c, err := NewClient(target(t, srv.URL+"/apps/x"), env(map[string]string{"CLADE_TOKEN": "clade_secret"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Refs(context.Background(), "apps/x", false); err == nil {
		t.Fatal("a redirect was taken as an answer")
	}
	if elsewhere.Load() != 0 {
		t.Error("the redirect was followed")
	}
	if sawAuth != "Bearer clade_secret" || strings.Contains(sawURL, "clade_secret") {
		t.Errorf("url %q, authorization %q", sawURL, sawAuth)
	}
}

func TestClientRetriesABusyServer(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"schema":1,"error":{"code":"SERVER_BUSY","message":"busy","retryable":true,"exit_code":3}}`))
			return
		}
		_, _ = w.Write([]byte(`{"schema":1,"project":"apps/x","head":"main","branches":[],"write":true,"actor":"agent:x"}`))
	}))
	defer srv.Close()
	c, err := NewClient(target(t, srv.URL+"/apps/x"), env(map[string]string{"CLADE_TOKEN": "t"}))
	if err != nil {
		t.Fatal(err)
	}
	var slept []time.Duration
	c.sleep = func(d time.Duration) { slept = append(slept, d) }
	refs, err := c.Refs(context.Background(), "apps/x", false)
	if err != nil || refs.Actor != "agent:x" || calls.Load() != 3 || len(slept) != 2 {
		t.Fatalf("refs %+v, err %v, %d calls, slept %v", refs, err, calls.Load(), slept)
	}

	// Always busy: gives up after 4 tries, with the server's error.
	calls.Store(-100)
	c.sleep = func(time.Duration) {}
	_, err = c.Refs(context.Background(), "apps/x", false)
	if e := clierr.From(err); e.Code != clierr.ServerBusy || !e.Retryable {
		t.Errorf("busy server: %v", err)
	}
}

func TestClientRebuildsServerErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"schema":1,"error":{"code":"PROJECT_NOT_FOUND","message":"project apps/x does not exist","retryable":false,"exit_code":1,"hints":[{"text":"list them"}]}}`))
	}))
	defer srv.Close()
	c, err := NewClient(target(t, srv.URL+"/apps/x"), env(map[string]string{"CLADE_TOKEN": "t"}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Refs(context.Background(), "apps/x", false)
	if e := clierr.From(err); e.Code != clierr.ProjectNotFound || e.Message != "project apps/x does not exist" {
		t.Errorf("error = %v", err)
	}
	// A server that answers something that is no error object is an error too.
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	}))
	defer html.Close()
	c, _ = NewClient(target(t, html.URL+"/apps/x"), env(map[string]string{"CLADE_TOKEN": "t"}))
	if _, err := c.Refs(context.Background(), "apps/x", false); err == nil {
		t.Error("a bad gateway page was accepted")
	}
}
