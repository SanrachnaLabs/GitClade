package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestConcurrentCreate(t *testing.T) {
	root := store(t)
	t.Run("different projects", func(t *testing.T) {
		for i, r := range parallel(20, func(i int) result {
			return run(root, "create", fmt.Sprintf("apps/p-%d", i))
		}) {
			if r.code != 0 {
				t.Fatalf("create %d: exit %d: %s", i, r.code, r.stderr)
			}
		}
		refs := strings.Fields(gitRun(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/projects/"))
		if len(refs) != 20 {
			t.Fatalf("got %d refs, want 20", len(refs))
		}
	})
	t.Run("same project", func(t *testing.T) {
		wins := 0
		for _, r := range parallel(10, func(int) result { return run(root, "create", "apps/same") }) {
			switch {
			case r.code == 0:
				wins++
			case r.code == 1 && strings.HasPrefix(r.stderr, "error: PROJECT_EXISTS:"):
			case r.code == 3 && strings.HasPrefix(r.stderr, "error: LOCKED:"):
			default:
				t.Fatalf("create: exit %d: %s", r.code, r.stderr)
			}
		}
		if wins != 1 {
			t.Fatalf("got %d successful creates, want 1", wins)
		}
		if _, err := os.Stat(filepath.Join(root, "apps/same/.clade-pending")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pending marker survived: %v", err)
		}
		if r := mustRun(t, root, "status", "apps/same"); !strings.Contains(r.stdout, "state: clean") {
			t.Fatalf("workspace differs from ref: %s", r.stdout)
		}
		if entries, err := os.ReadDir(filepath.Join(root, "apps/same")); err != nil || len(entries) != 0 {
			t.Fatalf("workspace: %v, %v", entries, err)
		}
	})
	t.Run("different project writers and lock-free reader", func(t *testing.T) {
		testDifferentProjectWritersAndReaders(t, root)
	})
	fsck(t, root)
}

func TestSameProjectWriters(t *testing.T) {
	if testing.Short() {
		t.Skip("80 commits per contention scenario")
	}
	for _, timeout := range []string{"30s", "1ms"} {
		t.Run(timeout, func(t *testing.T) {
			root := store(t)
			mustRun(t, root, "create", "apps/shared")
			initial := gitRun(t, root, "rev-parse", mainRef("apps/shared"))
			locked := 0
			for i, r := range parallel(8, func(i int) result {
				return collect(workerCommand(root, "writer", "apps/shared", strconv.Itoa(i), timeout))
			}) {
				if r.code != 0 {
					t.Fatalf("writer %d: exit %d: %s", i, r.code, r.stderr)
				}
				locked += strings.Count(r.stdout, "LOCKED\n")
			}
			if timeout == "1ms" && locked == 0 {
				t.Fatal("short timeout produced no contention")
			}
			if timeout == "30s" && locked != 0 {
				t.Fatalf("large timeout: %d LOCKED errors", locked)
			}
			if timeout == "1ms" {
				// A timed-out command leaves the edit in the workspace. A final
				// retry must capture all agents' last edits without losing data.
				mustRun(t, root, "commit", "apps/shared", "-m", "Final retry")
			}
			for i := 0; i < 8; i++ {
				if got := gitRun(t, root, "show", mainRef("apps/shared")+":writer-"+strconv.Itoa(i)); got != "10" {
					t.Fatalf("writer %d final content = %q", i, got)
				}
			}
			assertLinear(t, root, "apps/shared", initial, 82)
			fsck(t, root)
		})
	}
}

func assertLinear(t *testing.T, root, project, initial string, max int) {
	t.Helper()
	lines := strings.Split(gitRun(t, root, "rev-list", "--parents", mainRef(project)), "\n")
	if len(lines) < 2 || len(lines) > max {
		t.Fatalf("history length = %d, want 2..%d", len(lines), max)
	}
	for i, line := range lines {
		fields := strings.Fields(line)
		if i == len(lines)-1 {
			if len(fields) != 1 || fields[0] != initial {
				t.Fatalf("unexpected root: %s", line)
			}
		} else if len(fields) != 2 || fields[1] != strings.Fields(lines[i+1])[0] {
			t.Fatalf("nonlinear history: %s", line)
		}
	}
}

func testDifferentProjectWritersAndReaders(t *testing.T, root string) {
	// Reuse the 20-project creation fixture; all projects still have only their
	// initial commit. Avoid paying for another 20 serialized initializations.
	for i := 0; i < 20; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("apps/p-%d/file", i)), []byte("changed\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// The reader must complete a whole iteration while all lock classes are
	// held. This detects accidental locking even if writers finish too quickly.
	held, err := lock.AcquireAll(context.Background(), time.Second,
		lock.Request{Path: lock.CreationPath(root), Mode: lock.Exclusive},
		lock.Request{Path: lock.ProjectPath(root, "apps/p-0"), Mode: lock.Exclusive},
		lock.Request{Path: lock.BranchPath(root, "apps/p-0", "main"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	stop, ready := filepath.Join(root, ".store/tmp/reader-stop"), filepath.Join(root, ".store/tmp/reader-ready")
	reader := start(t, workerCommand(root, "reader", stop, ready))
	waitFor(t, "lock-free reader", func() bool { _, err := os.Stat(ready); return err == nil })
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	for i, r := range parallel(20, func(i int) result {
		return run(root, "commit", fmt.Sprintf("apps/p-%d", i), "-m", "Parallel")
	}) {
		if r.code != 0 {
			t.Errorf("commit %d: exit %d: %s", i, r.code, r.stderr)
		}
		if got := gitRun(t, root, "rev-list", "--count", mainRef(fmt.Sprintf("apps/p-%d", i))); got != "2" {
			t.Errorf("project %d commit count = %s", i, got)
		}
	}
	if err := os.WriteFile(stop, nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := reader.wait(t)
	iterations, err := strconv.Atoi(strings.TrimSpace(r.stdout))
	if r.code != 0 || err != nil || iterations < 2 {
		t.Fatalf("reader: %+v", r)
	}
	fsck(t, root)
}

type running struct {
	cmd  *exec.Cmd
	done chan result
}

func start(t *testing.T, cmd *exec.Cmd) *running {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := &running{cmd: cmd, done: make(chan result, 1)}
	go func() {
		err := cmd.Wait()
		r.done <- result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String(), err: err}
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return r
}

func (r *running) wait(t *testing.T) result {
	t.Helper()
	select {
	case result := <-r.done:
		return result
	case <-time.After(40 * time.Second):
		t.Fatal("process did not exit")
		return result{}
	}
}

func TestKilledCommitRecovers(t *testing.T) {
	if testing.Short() {
		t.Skip("3000-file crash fixture")
	}
	root := store(t)
	project := "apps/kill"
	mustRun(t, root, "create", project)
	old := gitRun(t, root, "rev-parse", mainRef(project))
	content := []byte(strings.Repeat("snapshot content\n", 128))
	for i := 0; i < 3000; i++ {
		if err := os.WriteFile(filepath.Join(root, project, fmt.Sprintf("file-%04d", i)), content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	indexLock := filepath.Join(root, ".store/indexes", project, "_b/main@.index.lock")
	child := start(t, command(root, "commit", project, "-m", "Killed snapshot"))
	waitFor(t, "git staging with index.lock", func() bool { _, err := os.Stat(indexLock); return err == nil })
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if r := child.wait(t); r.code != -1 {
		t.Fatalf("SIGKILL result = %+v", r)
	}
	if afterKill := gitRun(t, root, "rev-parse", mainRef(project)); afterKill != old {
		// If the process reached its CAS before SIGKILL, it may only have
		// installed one complete commit directly on the old head.
		if parent := gitRun(t, root, "rev-parse", afterKill+"^"); parent != old ||
			len(strings.Split(gitRun(t, root, "ls-tree", "-r", "--name-only", afterKill), "\n")) != 3000 {
			t.Fatal("killed commit left a partial or unexpected ref")
		}
	}
	// An inherited flock protects any git child that outlives the killed
	// parent. Recovery must wait for it, then stage safely.
	mustRun(t, root, "commit", project, "-m", "Recovered snapshot")
	head := gitRun(t, root, "rev-parse", mainRef(project))
	assertLinear(t, root, project, old, 3)
	if head == old || len(strings.Split(gitRun(t, root, "ls-tree", "-r", "--name-only", head), "\n")) != 3000 {
		t.Fatal("recovery did not capture all files")
	}
	// A leftover lock from a killed git is safely removed under the flock,
	// including when its bytes are incomplete.
	if err := os.WriteFile(indexLock, []byte("abandoned"), 0600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", project, "-m", "Retry stale index lock")
	if _, err := os.Stat(indexLock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("index lock survived recovery: %v", err)
	}
	fsck(t, root)
}

func TestDeleteRacingCommit(t *testing.T) {
	root := store(t)
	for attempt := 0; attempt < 6; attempt++ {
		project := fmt.Sprintf("apps/race-%d", attempt)
		mustRun(t, root, "create", project)
		if err := os.WriteFile(filepath.Join(root, project, "file"), []byte("preserved\n"), 0644); err != nil {
			t.Fatal(err)
		}
		for _, r := range parallel(2, func(i int) result {
			if i == 0 {
				return run(root, "delete", project, "--confirm", project)
			}
			return run(root, "commit", project, "-m", "Race delete")
		}) {
			if r.code == 0 || r.code == 1 && strings.HasPrefix(r.stderr, "error: PROJECT_NOT_FOUND:") ||
				r.code == 3 && (strings.HasPrefix(r.stderr, "error: HEAD_MOVED:") || strings.HasPrefix(r.stderr, "error: LOCKED:")) {
				continue
			}
			t.Fatalf("race: exit %d: %s", r.code, r.stderr)
		}
		if refs := gitRun(t, root, "for-each-ref", "--format=%(refname)", mainRef(project)); refs != "" {
			t.Fatalf("deleted ref recreated: %s", refs)
		}
		refs := strings.Fields(gitRun(t, root, "for-each-ref", "--format=%(refname)", "refs/clade/deleted/"+project+"/"))
		if len(refs) != 1 || gitRun(t, root, "show", refs[0]+":file") != "preserved" {
			t.Fatal("delete lost workspace content")
		}
	}
	fsck(t, root)
}

func TestInterruptReleasesLocks(t *testing.T) {
	for _, signal := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			root := store(t)
			project := "apps/interrupt"
			mustRun(t, root, "create", project)
			old := gitRun(t, root, "rev-parse", mainRef(project))
			// Keep the command waiting in a cancellable flock poll. Observing
			// its shared project flock proves it passed signal-handler setup.
			held, err := lock.Acquire(context.Background(), lock.BranchPath(root, project, "main"), lock.Exclusive, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Release()
			child := start(t, command(root, "commit", project, "-m", "Interrupted"))
			waitFor(t, "project lock acquired", func() bool {
				probe, err := lock.Acquire(context.Background(), lock.ProjectPath(root, project), lock.Exclusive, 0)
				if probe != nil {
					_ = probe.Release()
				}
				return err != nil && clierr.From(err).Code == clierr.Locked
			})
			if err := child.cmd.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			r := child.wait(t)
			if r.code != 130 || !strings.HasPrefix(r.stderr, "error: INTERRUPTED:") || r.stdout != "" {
				t.Fatalf("interrupt: %+v", r)
			}
			if got := gitRun(t, root, "rev-parse", mainRef(project)); got != old {
				t.Fatalf("interrupted write advanced ref: %s", got)
			}
			_ = held.Release()
			mustRun(t, root, "commit", project, "-m", "Retry", "--lock-timeout", "1s")
			// The project's shared lock must also have been released.
			group, err := lock.AcquireAll(context.Background(), 0,
				lock.Request{Path: lock.ProjectPath(root, project), Mode: lock.Exclusive},
				lock.Request{Path: lock.BranchPath(root, project, "main"), Mode: lock.Exclusive})
			if err != nil {
				t.Fatalf("interrupted command retained locks: %v", clierr.From(err))
			}
			_ = group.Release()
		})
	}
}
