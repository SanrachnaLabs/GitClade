package integration

// clade serve --request-timeout.

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestServeRequestTimeoutFlag(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	for flags, want := range map[string]string{"": "1h0m0s", "--request-timeout=90m": "1h30m0s"} {
		s := startServer(t, root, strings.Fields(flags)...)
		mustContain(t, s.stderr.String(), `"request_timeout":"`+want+`"`)
		s.stop()
	}
	// Zero and negative are usage errors; what isn't a duration is refused like
	// any other flag value.
	for bad, code := range map[string]int{"0": 2, "0s": 2, "-1m": 2, "soon": 1, "60": 1} {
		r := run(root, "serve", "--listen", "127.0.0.1:0", "--request-timeout", bad)
		if r.code != code || !strings.Contains(r.stderr, "request-timeout") {
			t.Errorf("--request-timeout %s: exit %d\n%s", bad, r.code, r.stderr)
		}
	}

	// A push that stops arriving is ended when the time is up.
	s := startServer(t, root, "--request-timeout", "1s")
	body, send := io.Pipe()
	defer send.Close()
	req, err := http.NewRequest("POST", "http://"+s.addr+"/v1/projects/apps/site/push", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	mustContain(t, string(answer), `"INTERRUPTED"`, "time limit of 1s", "--request-timeout")
	waitFor(t, "the request's log line", func() bool { return strings.Contains(s.stderr.String(), `"op":"push"`) })
	mustContain(t, s.stderr.String(), "--request-timeout (1s)")
}

// git is told which branches of a push the server moved before the time ran out.
func TestGitPushCutShortByTheRequestTimeout(t *testing.T) {
	t.Parallel()
	root := store(t)
	mustRun(t, root, "create", "apps/x")
	for _, name := range []string{"b1", "b2", "b3"} {
		mustRun(t, root, "branch", "create", "apps/x", name)
	}
	tok := token(t, root, "rw", "agent:sandbox", "--project", "apps/x")
	s := startServer(t, root, "--request-timeout", "5s")
	c := s.mustClone(t, tok, "apps/x")
	c.commit("new", "new\n", "Add new")
	tip := c.mustGit("rev-parse", "HEAD")
	old := c.mustGit("rev-parse", "origin/b2")

	held, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: lock.BranchPath(root, "apps/x", "b2"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	r := c.git("push", "--porcelain", "origin", "HEAD:b1", "HEAD:b2", "HEAD:b3")
	if r.code == 0 {
		t.Fatalf("the push succeeded:\n%s", r.stdout)
	}
	if !strings.Contains(r.stdout, " \tHEAD:refs/heads/b1\t") {
		t.Errorf("b1 is not shown as pushed:\n%s\n%s", r.stdout, r.stderr)
	}
	for _, name := range []string{"b2", "b3"} {
		if !strings.Contains(r.stdout, "!\tHEAD:refs/heads/"+name+"\t[remote rejected] (INTERRUPTED: ") {
			t.Errorf("%s is not shown as interrupted:\n%s\n%s", name, r.stdout, r.stderr)
		}
	}
	mustContain(t, r.stderr, "refs/heads/b3 was not changed", "--request-timeout")
	// What git believes is what the store has.
	for name, want := range map[string]string{"b1": tip, "b2": old, "b3": old} {
		if got := c.mustGit("rev-parse", "origin/"+name); got != want {
			t.Errorf("origin/%s is %s, want %s", name, got, want)
		}
		if got := strings.TrimSpace(c.mustGit("ls-remote", "origin", "refs/heads/"+name)); !strings.HasPrefix(got, want) {
			t.Errorf("%s on the server: %q, want %s", name, got, want)
		}
	}
}
