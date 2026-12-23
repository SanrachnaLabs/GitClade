package integration

// Ctrl-C during a push to a server, through real git. The server has the whole
// request and is held at a branch lock while the signals arrive.

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// interruptedServerPush pushes b1, b2 and b3 to a server that moves b1 and then
// waits for b2, and presses Ctrl-C.
func interruptedServerPush(t *testing.T) (root, tip string, push *exec.Cmd, stderr *lockedBuffer, release func(), c *clone) {
	t.Helper()
	root = store(t)
	mustRun(t, root, "create", "apps/x")
	for _, name := range []string{"b1", "b2", "b3"} {
		mustRun(t, root, "branch", "create", "apps/x", name)
	}
	tok := token(t, root, "t", "agent:t", "--project", "apps/x")
	c = startServer(t, root).mustClone(t, tok, "apps/x")
	c.commit("new", "new\n", "Add new")
	tip = c.mustGit("rev-parse", "HEAD")

	held, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: lock.BranchPath(root, "apps/x", "b2"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	free := func() { _ = held.Release() }
	t.Cleanup(free)
	push = exec.Command("git", "push", "origin", "HEAD:b1", "HEAD:b2", "HEAD:b3")
	push.Dir, push.Env = c.dir, c.env
	// Ctrl-C in a terminal reaches git and its helper alike.
	push.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr = &lockedBuffer{}
	push.Stderr = stderr
	if err := push.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-push.Process.Pid, syscall.SIGKILL) })
	waitFor(t, "b1 to move", func() bool { return branchSHA(t, root, "b1") == tip })
	if err := syscall.Kill(-push.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	return root, tip, push, stderr, free, c
}

func branchSHA(t *testing.T, root, name string) string {
	t.Helper()
	return gitRun(t, root, "rev-parse", "refs/heads/projects/apps/x/_b/"+name)
}

func TestCtrlCDuringAServerPushNamesTheBranches(t *testing.T) {
	t.Parallel()
	root, tip, push, stderr, release, _ := interruptedServerPush(t)
	waitFor(t, "the helper to say that it waits", func() bool { return strings.Contains(stderr.String(), "waiting up to 10s") })
	release()
	// Wait returns once the helper, which shares git's stderr, has ended too.
	_ = push.Wait()
	mustContain(t, stderr.String(), "note: the server pushed refs/heads/b1\n",
		"note: the server pushed refs/heads/b2\n", "note: the server pushed refs/heads/b3\n")
	for _, name := range []string{"b2", "b3"} {
		if branchSHA(t, root, name) != tip {
			t.Errorf("%s didn't move", name)
		}
	}
}

func TestASecondCtrlCEndsAServerPushAtOnce(t *testing.T) {
	t.Parallel()
	_, _, push, stderr, _, c := interruptedServerPush(t)
	waitFor(t, "the helper to say that it waits", func() bool { return strings.Contains(stderr.String(), "waiting up to 10s") })
	// Git passes the first one on; a second within a second is taken as that.
	time.Sleep(1500 * time.Millisecond)
	second := time.Now()
	if err := syscall.Kill(-push.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = push.Wait()
	if took := time.Since(second); took > 3*time.Second {
		t.Errorf("the helper took %s to end", took)
	}
	if strings.Contains(stderr.String(), "may or may not") {
		t.Errorf("it waited out the answer:\n%s", stderr.String())
	}
	// Ending at once leaves no half-sent pack in the clone.
	if left, _ := filepath.Glob(filepath.Join(c.dir, ".git", "clade-push-*")); len(left) != 0 {
		t.Errorf("left in the clone: %v", left)
	}
}
