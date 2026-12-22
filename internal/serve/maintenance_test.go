package serve

// Automatic maintenance after a push: it runs once the push is answered,
// outside the request, one run at a time, and Serve doesn't leave it behind.
// The hook stands in for the maintenance, so nothing here depends on how long
// real maintenance takes.

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// patience is how long a test waits for something that must happen.
const patience = 10 * time.Second

func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(patience):
		t.Fatal("timed out waiting for " + what)
	}
}

// blockedMaintenance is a maintenance that runs until it is released.
type blockedMaintenance struct {
	calls            atomic.Int32
	started, release chan struct{}
	free             func()
}

func newBlockedMaintenance() *blockedMaintenance {
	m := &blockedMaintenance{started: make(chan struct{}, 16), release: make(chan struct{})}
	m.free = sync.OnceFunc(func() { close(m.release) })
	return m
}

func (m *blockedMaintenance) run(ctx context.Context) string {
	m.calls.Add(1)
	m.started <- struct{}{}
	select {
	case <-m.release:
	case <-ctx.Done():
	}
	return ""
}

// maintained is a fixture whose pushes maintain the store with hook.
func maintained(t *testing.T, hook func(context.Context) string, tweak func(*Config)) (*fixture, string, string) {
	t.Helper()
	f := newFixture(t, func(c *Config) {
		c.AutoMaintain = true
		if tweak != nil {
			tweak(c)
		}
	})
	f.srv.maintain = hook
	head := f.create("apps/x", map[string]string{"a": "a\n"})
	return f, head, f.token("t", "agent:t", true, "apps/x")
}

// pushBranch makes a new branch at head, a push that moves a ref and needs no
// pack, and requires the whole answer within patience.
func pushBranch(t *testing.T, url, token, branch, head string) {
	t.Helper()
	body := pushBody(t, update("refs/heads/"+branch, "", head), nil)
	req, err := http.NewRequest("POST", url+"/v1/projects/apps/x/push", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: patience}).Do(req)
	if err != nil {
		t.Errorf("push of %s: no answer: %v", branch, err)
		return
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || !strings.Contains(string(data), `"ok":true`) {
		t.Errorf("push of %s: %d %s %v", branch, resp.StatusCode, data, err)
	}
}

func TestPushIsAnsweredWhileMaintenanceRuns(t *testing.T) {
	m := newBlockedMaintenance()
	f, head, tok := maintained(t, m.run, func(c *Config) { c.MaxConcurrent = 1 })
	t.Cleanup(m.free) // before the server's cleanup, which waits for requests

	pushBranch(t, f.ts.URL, tok, "one", head)
	await(t, m.started, "maintenance to start")
	// It holds none of the request slots.
	if r := f.refs(tok, "apps/x"); r.status != 200 {
		t.Errorf("a request during maintenance: %d %s", r.status, r.body)
	}
}

func TestPushesDuringMaintenanceLeaveOneMoreRun(t *testing.T) {
	m := newBlockedMaintenance()
	f, head, tok := maintained(t, m.run, nil)
	t.Cleanup(m.free)

	pushBranch(t, f.ts.URL, tok, "one", head)
	await(t, m.started, "maintenance to start")
	pushBranch(t, f.ts.URL, tok, "two", head)
	pushBranch(t, f.ts.URL, tok, "three", head)
	if n := m.calls.Load(); n != 1 {
		t.Fatalf("%d maintenance runs at once", n)
	}
	m.free()
	await(t, m.started, "the run after the first")
	f.srv.maintenance.Wait()
	if n := m.calls.Load(); n != 2 {
		t.Errorf("%d runs for two pushes during a run, want 1 more", n-1)
	}
	// And the next push starts one again.
	pushBranch(t, f.ts.URL, tok, "four", head)
	await(t, m.started, "a later run")
	f.srv.maintenance.Wait()
}

func TestNoMaintenanceWhenItIsOffOrNothingMoved(t *testing.T) {
	var calls atomic.Int32
	count := func(context.Context) string { calls.Add(1); return "" }
	f, head, tok := maintained(t, count, func(c *Config) { c.AutoMaintain = false })
	pushBranch(t, f.ts.URL, tok, "one", head)
	f.srv.cfg.AutoMaintain = true
	f.push(tok, "apps/x", update("refs/tags/v1", "", head), nil) // refused
	f.srv.maintenance.Wait()
	if n := calls.Load(); n != 0 {
		t.Errorf("%d maintenance runs", n)
	}
}

func TestPanicInMaintenanceLeavesTheServerUp(t *testing.T) {
	var calls atomic.Int32
	f, head, tok := maintained(t, func(context.Context) string {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return "a note"
	}, nil)

	pushBranch(t, f.ts.URL, tok, "one", head)
	f.srv.maintenance.Wait()
	pushBranch(t, f.ts.URL, tok, "two", head)
	f.srv.maintenance.Wait()
	log := f.log.String()
	for _, want := range []string{`"event":"maintenance"`, "boom", "a note"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
}

// running serves the fixture with Serve until stop, and closes served once
// Serve has returned.
func running(t *testing.T, f *fixture) (url string, stop context.CancelFunc, served chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served = make(chan struct{})
	go func() {
		defer close(served)
		if err := f.srv.Serve(ctx, ln); err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	t.Cleanup(stop)
	return "http://" + ln.Addr().String(), stop, served
}

func (f *fixture) awaitEvent(name string) {
	f.t.Helper()
	for deadline := time.Now().Add(patience); !strings.Contains(f.log.String(), `"event":"`+name+`"`); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("no %s event:\n%s", name, f.log.String())
		}
	}
}

func TestShutdownWaitsForMaintenance(t *testing.T) {
	var cancelled atomic.Bool
	var calls atomic.Int32
	started, release := make(chan struct{}, 16), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	f, head, tok := maintained(t, func(ctx context.Context) string {
		calls.Add(1)
		started <- struct{}{}
		<-release
		cancelled.Store(ctx.Err() != nil)
		return ""
	}, func(c *Config) { c.ShutdownGrace = 30 * time.Second })
	url, stop, served := running(t, f)
	t.Cleanup(free)

	pushBranch(t, url, tok, "one", head)
	await(t, started, "maintenance to start")
	pushBranch(t, url, tok, "two", head) // would leave one more run
	stop()
	f.awaitEvent("shutting_down")
	select {
	case <-served:
		t.Error("Serve returned while maintenance was running")
	case <-time.After(300 * time.Millisecond):
	}
	free()
	await(t, served, "Serve to return")
	if cancelled.Load() {
		t.Error("maintenance was cancelled inside the grace period")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("%d runs: a new one started during the shutdown", n)
	}
}

func TestShutdownCancelsMaintenanceAfterTheGracePeriod(t *testing.T) {
	started, ended := make(chan struct{}, 16), make(chan struct{})
	f, head, tok := maintained(t, func(ctx context.Context) string {
		started <- struct{}{}
		<-ctx.Done()
		time.Sleep(200 * time.Millisecond) // it takes a moment to end
		close(ended)
		return "automatic maintenance failed: cancelled"
	}, func(c *Config) { c.ShutdownGrace = 100 * time.Millisecond })
	url, stop, served := running(t, f)

	pushBranch(t, url, tok, "one", head)
	await(t, started, "maintenance to start")
	stop()
	await(t, served, "Serve to return")
	select {
	case <-ended:
	default:
		t.Error("Serve returned before maintenance ended")
	}
	if log := f.log.String(); !strings.Contains(log, "automatic maintenance failed") || !strings.Contains(log, `"event":"stopped"`) {
		t.Errorf("log:\n%s", log)
	}
}
