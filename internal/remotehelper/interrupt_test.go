package remotehelper

// Ctrl-C during a push to a server: the helper says what became of the refs.
// Cancelling the context is what a signal does.

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// pushRun is a helper in the middle of a push to a fake server.
type pushRun struct {
	t              *testing.T
	stdout, stderr safeBuffer
	cancel         context.CancelFunc
	done           chan struct{}
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// pushClone is a repository that is a clone of apps/x as the helper sees one.
func pushClone(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testGit(t, dir, "init", "-q", "--initial-branch=main")
	testGit(t, dir, "config", "clade.project", "apps/x")
	testGit(t, dir, "commit", "-q", "--allow-empty", "-m", "start")
	return dir
}

// startPush runs the helper on a push of specs against a server whose answer
// to POST push is push.
func startPush(t *testing.T, dir string, push http.HandlerFunc, specs ...string) *pushRun {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/refs") {
			sha := strings.Repeat("1", 40)
			_, _ = io.WriteString(w, `{"schema":1,"project":"apps/x","head":"main","write":true,"actor":"agent:x","branches":[{"name":"b1","sha":"`+sha+`"},{"name":"b2","sha":"`+sha+`"}]}`)
			return
		}
		push(w, r)
	}))
	t.Cleanup(server.Close)
	input := "list for-push\n"
	for _, spec := range specs {
		input += "push " + spec + "\n"
	}
	input += "\n"
	ctx, cancel := context.WithCancel(context.Background())
	p := &pushRun{t: t, cancel: cancel, done: make(chan struct{})}
	values := map[string]string{"GIT_DIR": filepath.Join(dir, ".git"), "CLADE_TOKEN": "t"}
	go func() {
		defer close(p.done)
		Run(ctx, []string{"origin", "clade::" + server.URL + "/apps/x"}, Env{In: strings.NewReader(input), Out: &p.stdout, Err: &p.stderr, Getenv: env(values)})
	}()
	t.Cleanup(func() { cancel(); <-p.done })
	return p
}

func (p *pushRun) await(c <-chan struct{}, what string) {
	p.t.Helper()
	select {
	case <-c:
	case <-time.After(20 * time.Second):
		p.t.Fatalf("waiting for %s\nstdout:\n%s\nstderr:\n%s", what, p.stdout.String(), p.stderr.String())
	}
}

func (p *pushRun) awaitStderr(part string) {
	p.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(p.stderr.String(), part); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			p.t.Fatalf("missing %q in stderr:\n%s", part, p.stderr.String())
		}
	}
}

func wantText(t *testing.T, where, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in %s:\n%s", part, where, text)
		}
	}
}

// held answers POST push after release is closed, having read the whole request.
func held(t *testing.T, answer string) (push http.HandlerFunc, got, release chan struct{}) {
	got, release = make(chan struct{}), make(chan struct{})
	push = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(got)
		select {
		case <-release:
			_, _ = io.WriteString(w, answer)
		case <-r.Context().Done(): // the client hung up
		}
	}
	return push, got, release
}

func TestInterruptedPushReportsTheAnswerThatComesLater(t *testing.T) {
	push, got, release := held(t, `{"schema":1,"results":[{"ref":"refs/heads/b1","ok":true,"outcome":"deleted"},
		{"ref":"refs/heads/b2","ok":false,"error":{"code":"HEAD_MOVED","message":"branch b2 moved"}}]}`)
	p := startPush(t, pushClone(t), push, ":refs/heads/b1", ":refs/heads/b2")
	p.await(got, "the request")
	p.cancel()
	p.awaitStderr("waiting up to 10s")
	wantText(t, "stderr", p.stderr.String(), "Ctrl-C")
	close(release)
	p.await(p.done, "the helper")
	wantText(t, "stdout", p.stdout.String(), "ok refs/heads/b1\n", "error refs/heads/b2 HEAD_MOVED: branch b2 moved\n")
	wantText(t, "stderr", p.stderr.String(), "note: the server pushed refs/heads/b1\n", "HEAD_MOVED")
	if strings.Contains(p.stderr.String(), "pushed refs/heads/b2") {
		t.Errorf("a refused ref is called pushed:\n%s", p.stderr.String())
	}
}

func TestInterruptedPushWithoutAnAnswerSaysSo(t *testing.T) {
	old := answerWait
	answerWait = 300 * time.Millisecond
	t.Cleanup(func() { answerWait = old })
	push, got, _ := held(t, "")
	p := startPush(t, pushClone(t), push, ":refs/heads/b1")
	p.await(got, "the request")
	p.cancel()
	p.await(p.done, "the helper to give up")
	wantText(t, "stdout", p.stdout.String(), "error refs/heads/b1 INTERRUPTED:")
	wantText(t, "stderr", p.stderr.String(), "refs/heads/b1 may or may not have been pushed", "git fetch")
	if strings.Contains(p.stderr.String(), "not changed") {
		t.Errorf("it can't know that:\n%s", p.stderr.String())
	}
}

// Until the whole request is sent the server can't apply any of it.
func TestInterruptedUploadStopsAtOnce(t *testing.T) {
	dir := pushClone(t)
	// More than the sockets can hold, and it doesn't compress.
	data := make([]byte, 32<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big"), data, 0644); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", "big")
	testGit(t, dir, "commit", "-q", "-m", "big")

	started, release := make(chan struct{}), make(chan struct{})
	var all atomic.Bool
	received := make(chan struct{})
	push := func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.CopyN(io.Discard, r.Body, 1<<10)
		close(started)
		<-release
		m, err := io.Copy(io.Discard, r.Body)
		all.Store(err == nil && n+m == r.ContentLength)
		close(received)
	}
	p := startPush(t, dir, push, "HEAD:refs/heads/new")
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	p.await(started, "the upload")
	interrupted := time.Now()
	p.cancel()
	p.await(p.done, "the helper")
	if took := time.Since(interrupted); took > 2*time.Second {
		t.Errorf("stopping took %s", took)
	}
	once.Do(func() { close(release) })
	p.await(received, "the server to read what arrived")
	if all.Load() {
		t.Error("the server got the whole request")
	}
	wantText(t, "stdout", p.stdout.String(), "error refs/heads/new INTERRUPTED:")
	wantText(t, "stderr", p.stderr.String(), "before the server had all of it; refs/heads/new was not changed")
	if strings.Contains(p.stderr.String(), "waiting") {
		t.Errorf("it waited:\n%s", p.stderr.String())
	}
}

// A busy server took nothing: an interrupt in the pause before the next try
// ends the push there.
func TestInterruptedPushOfABusyServerStopsAtOnce(t *testing.T) {
	var calls atomic.Int32
	refused := make(chan struct{}, busyTries)
	push := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"schema":1,"error":{"code":"SERVER_BUSY","message":"busy","retryable":true}}`)
		refused <- struct{}{}
	}
	p := startPush(t, pushClone(t), push, ":refs/heads/b1")
	p.await(refused, "the busy answer")
	time.Sleep(200 * time.Millisecond) // into the pause
	interrupted := time.Now()
	p.cancel()
	p.await(p.done, "the helper")
	if took := time.Since(interrupted); took > 500*time.Millisecond || calls.Load() != 1 {
		t.Errorf("stopping took %s, %d requests", took, calls.Load())
	}
	wantText(t, "stderr", p.stderr.String(), "refs/heads/b1 was not changed")
}
