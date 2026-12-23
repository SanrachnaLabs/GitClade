package integration

// Ctrl-C during a push of several branches through git.

import (
	"bufio"
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestCtrlCDuringAPushNamesTheBranches(t *testing.T) {
	t.Parallel()
	root := store(t)
	mustRun(t, root, "create", "apps/x")
	for _, name := range []string{"b1", "b2", "b3"} {
		mustRun(t, root, "branch", "create", "apps/x", name)
	}
	c := cloneOf(t, root, "apps/x")
	c.commit("new", "new\n", "Add new")
	tip := c.mustGit("rev-parse", "HEAD")

	// The push waits at the second branch.
	held, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: lock.BranchPath(root, "apps/x", "b2"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	push := exec.Command("git", "push", "origin", "HEAD:b1", "HEAD:b2", "HEAD:b3")
	push.Dir, push.Env = c.dir, c.env
	// Ctrl-C in a terminal reaches git and its helper alike.
	push.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr bytes.Buffer
	push.Stderr = &stderr
	if err := push.Start(); err != nil {
		t.Fatal(err)
	}
	head := func(name string) string {
		return gitRun(t, root, "rev-parse", "refs/heads/projects/apps/x/_b/"+name)
	}
	waitFor(t, "b1 to move", func() bool { return head("b1") == tip })
	time.Sleep(200 * time.Millisecond) // on to b2
	if err := syscall.Kill(-push.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	// Wait returns once the helper, which shares git's stderr, has ended too.
	_ = push.Wait()
	mustContain(t, stderr.String(), "note: pushed refs/heads/b1 before the interrupt",
		"refs/heads/b2 was not changed", "refs/heads/b3 was not changed")
	if head("b2") == tip || head("b3") == tip {
		t.Error("a branch moved after the interrupt")
	}
}

// git passes the signal that ends it on to its helper, which so gets one Ctrl-C
// twice. The helper must not take the second as the order to die at once: it may
// be in the middle of moving a branch, and it has yet to say what moved.
func TestHelperTakesAForwardedSignalOnce(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(filepath.Join(filepath.Dir(binary), "git-remote-clade"), "origin", "clade::apps/x")
	cmd.Env = gitEnv(t)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Its answer shows that it is up, signal handling included.
	if _, err := stdin.Write([]byte("capabilities\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	for range [2]int{} {
		if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("the helper did not end by itself: %v", err)
	}
}
