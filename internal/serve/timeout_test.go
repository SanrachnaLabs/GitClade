package serve

// --request-timeout: the client is told the time ran out, and so is the
// operator, in the request's log line. Served by Serve itself, which is where
// the connection's read and write timeouts are set.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

const shortTimeout = time.Second

// serving runs the fixture's server with its timeouts and returns its address.
func serving(t *testing.T, f *fixture) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- f.srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		stop()
		<-served
	})
	return "http://" + ln.Addr().String()
}

// logLine waits for the log line of the request for op.
func (f *fixture) logLine(op string) map[string]any {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, text := range strings.Split(f.log.String(), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(text), &line) == nil && line["op"] == op {
				return line
			}
		}
	}
	f.t.Fatalf("no log line for %s:\n%s", op, f.log.String())
	return nil
}

func call(t *testing.T, method, url, token string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// timedOut checks the answer and the log line of a request that ran out of time.
func (f *fixture) timedOut(resp *http.Response) {
	f.t.Helper()
	data, _ := io.ReadAll(resp.Body)
	r := reply{resp.StatusCode, resp.Header, data}
	if r.status != 503 || r.code(f.t) != "INTERRUPTED" {
		f.t.Fatalf("answer: %d %s", r.status, r.body)
	}
	if message, _ := r.errorObject(f.t)["message"].(string); !strings.Contains(message, "time limit of 1s") {
		f.t.Errorf("message: %q", message)
	}
	line := f.logLine(serveproto.OpPush)
	if cause, _ := line["cause"].(string); line["code"] != "INTERRUPTED" || !strings.Contains(cause, "--request-timeout (1s)") {
		f.t.Errorf("log line: %v", line)
	}
}

func TestRequestTimeoutWhileTheBodyIsStillArriving(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.Timeout = shortTimeout })
	f.create("apps/x", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/x")
	url := serving(t, f)

	body, send := io.Pipe()
	defer send.Close()
	go send.Write([]byte{0, 0}) // half of the header's length, and no more
	f.timedOut(call(t, "POST", url+"/v1/projects/apps/x/push", tok, body))
}

func TestRequestTimeoutWhileTheWorkIsStillRunning(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.Timeout = shortTimeout })
	head := f.create("apps/x", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/x")
	url := serving(t, f)

	// The push waits for a lock for longer than the request may take.
	held, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: f.store.ProjectLockPath("apps/x"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	f.timedOut(call(t, "POST", url+"/v1/projects/apps/x/push", tok, bytes.NewReader(pushBody(t, update("refs/heads/new", "", head), nil))))
}

func TestRequestTimeoutWithHalfAPackSent(t *testing.T) {
	// Long enough for the pack to start on a busy machine.
	const timeout = 3 * time.Second
	f := newFixture(t, func(c *Config) { c.Timeout = timeout })
	// Random bytes don't compress: far more than the connection buffers.
	big := make([]byte, 8<<20)
	_, _ = rand.Read(big)
	head := f.create("apps/x", map[string]string{"big": string(big)})
	tok := f.token("t", "agent:t", true, "apps/x")
	url := serving(t, f)

	data, _ := json.Marshal(serveproto.FetchRequest{Schema: 1, Wants: []string{head}})
	resp := call(t, "POST", url+"/v1/projects/apps/x/fetch", tok, bytes.NewReader(data))
	if resp.StatusCode != 200 {
		t.Fatalf("the pack did not start: %d", resp.StatusCode)
	}
	time.Sleep(timeout + 500*time.Millisecond) // a reader too slow for the limit
	if _, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Error("the cut pack looks complete")
	}
	line := f.logLine(serveproto.OpFetch)
	if cause, _ := line["cause"].(string); line["code"] != "ABORTED" || !strings.Contains(cause, "--request-timeout (3s)") {
		t.Errorf("log line: %v", line)
	}
}

// The default is what a big clone on a slow line has to fit in.
func TestDefaultRequestTimeoutIsOneHour(t *testing.T) {
	f := newFixture(t, nil)
	if f.srv.cfg.Timeout != time.Hour {
		t.Errorf("default timeout %s", f.srv.cfg.Timeout)
	}
}
