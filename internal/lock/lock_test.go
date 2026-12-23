package lock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func takeLock(t *testing.T, path string, mode Mode) *Lock {
	t.Helper()
	lock, err := Acquire(context.Background(), path, mode, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Release(); err != nil {
			t.Error(err)
		}
	})
	return lock
}

func TestLockModes(t *testing.T) {
	for _, test := range []struct {
		name          string
		first, second Mode
		conflict      bool
	}{
		{"exclusive vs exclusive", Exclusive, Exclusive, true},
		{"shared vs exclusive", Shared, Exclusive, true},
		{"exclusive vs shared", Exclusive, Shared, true},
		{"shared vs shared", Shared, Shared, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := BranchPath(t.TempDir(), "apps/demo", "main")
			first := takeLock(t, path, test.first)
			second, err := Acquire(context.Background(), path, test.second, 0)
			if test.conflict {
				if err == nil || clierr.From(err).Code != clierr.Locked {
					if second != nil {
						second.Release()
					}
					t.Fatalf("conflicting locks = %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("shared locks did not coexist: %v", err)
				}
				if first.file.Fd() == second.file.Fd() {
					t.Fatal("test openers share an fd")
				}
				if err := second.Release(); err != nil {
					t.Fatal(err)
				}
			}
			if err := first.Release(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("release deleted lock file: %v", err)
			}
			takeLock(t, path, Exclusive)
		})
	}
}

func TestLockTimeout(t *testing.T) {
	path := CreationPath(t.TempDir())
	takeLock(t, path, Exclusive)
	timeout := 75 * time.Millisecond
	started := time.Now()
	_, err := Acquire(context.Background(), path, Exclusive, timeout)
	waited := time.Since(started)
	if err == nil {
		t.Fatal("conflicting lock acquired")
	}
	failure := clierr.From(err)
	if failure.Code != clierr.Locked || !failure.Retryable || clierr.ExitCode(err) != 3 {
		t.Fatalf("timeout = %+v, exit %d", failure, clierr.ExitCode(err))
	}
	if !strings.Contains(failure.Message, path) || !strings.Contains(strings.Join(failure.Details, " "), "waited:") || !strings.Contains(strings.Join(failure.Details, " "), "timeout 75ms") {
		t.Fatalf("missing lock/wait details: %+v", failure)
	}
	if waited < timeout || waited > 5*time.Second {
		t.Fatalf("timeout waited %s, want about %s", waited, timeout)
	}
}

func TestLockWaitsUntilReleased(t *testing.T) {
	path := ProjectPath(t.TempDir(), "apps/demo")
	first := takeLock(t, path, Exclusive)
	timer := time.AfterFunc(30*time.Millisecond, func() { first.Release() })
	defer timer.Stop()
	second, err := Acquire(context.Background(), path, Exclusive, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestLockContext(t *testing.T) {
	path := CreationPath(t.TempDir())
	first := takeLock(t, path, Exclusive)
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(20*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	if _, err := Acquire(ctx, path, Exclusive, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait = %v", err)
	}
	ctx, cancelDeadline := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelDeadline()
	if _, err := Acquire(ctx, path, Exclusive, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline = %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	takeLock(t, path, Exclusive)
	cancelled, cancelBefore := context.WithCancel(context.Background())
	cancelBefore()
	absent := CreationPath(filepath.Join(t.TempDir(), "absent"))
	if _, err := Acquire(cancelled, absent, Exclusive, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("already cancelled = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(absent)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled acquisition created directories: %v", err)
	}
}

func TestAcquireAll(t *testing.T) {
	root := t.TempDir()
	requests := []Request{
		{CreationPath(root), Exclusive},
		{ProjectPath(root, "apps/demo"), Shared},
		{BranchPath(root, "apps/demo", "main"), Exclusive},
	}
	group, err := AcquireAll(context.Background(), 0, requests...)
	if err != nil {
		t.Fatal(err)
	}
	defer group.Release()
	for _, request := range requests {
		other, err := Acquire(context.Background(), request.Path, Exclusive, 0)
		if err == nil || clierr.From(err).Code != clierr.Locked {
			if other != nil {
				other.Release()
			}
			t.Fatalf("group did not hold %s: %v", request.Path, err)
		}
	}
	if err := group.Release(); err != nil {
		t.Fatal(err)
	}
	// Failure at the last lock must release both earlier ones.
	last := takeLock(t, requests[2].Path, Exclusive)
	if _, err := AcquireAll(context.Background(), 0, requests...); err == nil || clierr.From(err).Code != clierr.Locked {
		t.Fatalf("group conflict = %v", err)
	}
	for _, request := range requests[:2] {
		takeLock(t, request.Path, Exclusive)
	}
	last.Release()
}

func TestAcquireAllSharesDeadline(t *testing.T) {
	root := t.TempDir()
	requests := []Request{
		{CreationPath(root), Exclusive},
		{ProjectPath(root, "apps/demo"), Shared},
		{BranchPath(root, "apps/demo", "main"), Exclusive},
	}
	first := takeLock(t, requests[0].Path, Exclusive)
	second := takeLock(t, requests[1].Path, Exclusive)
	takeLock(t, requests[2].Path, Exclusive)
	firstTimer := time.AfterFunc(150*time.Millisecond, func() { first.Release() })
	secondTimer := time.AfterFunc(350*time.Millisecond, func() { second.Release() })
	defer firstTimer.Stop()
	defer secondTimer.Stop()
	started := time.Now()
	_, err := AcquireAll(context.Background(), 600*time.Millisecond, requests...)
	waited := time.Since(started)
	if err == nil || clierr.From(err).Code != clierr.Locked || !strings.Contains(clierr.From(err).Message, requests[2].Path) {
		t.Fatalf("group timeout = %v", err)
	}
	if waited < 600*time.Millisecond || waited > 850*time.Millisecond {
		t.Fatalf("group waited %s, want a single 600ms deadline", waited)
	}
	if !strings.Contains(strings.Join(clierr.From(err).Details, " "), "timeout 600ms") {
		t.Fatalf("group timeout diagnostics lost: %v", err)
	}
	for _, request := range requests[:2] {
		takeLock(t, request.Path, Exclusive)
	}
}

func TestKilledProcessReleasesLock(t *testing.T) {
	path := BranchPath(t.TempDir(), "apps/demo", "main")
	child := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	child.Env = append(os.Environ(), "CLADE_LOCK_HELPER=1", "CLADE_LOCK_HELPER_PATH="+path)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			ready <- scanner.Text()
		} else {
			ready <- "no readiness signal"
		}
	}()
	select {
	case line := <-ready:
		if line != "locked" {
			t.Fatalf("helper: %s", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not acquire lock")
	}
	other, err := Acquire(context.Background(), path, Exclusive, 0)
	if err == nil || clierr.From(err).Code != clierr.Locked {
		if other != nil {
			other.Release()
		}
		t.Fatalf("child lock not held: %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("killed child exited successfully")
	}
	takeLock(t, path, Exclusive)
}

func TestLockHelperProcess(t *testing.T) {
	if os.Getenv("CLADE_LOCK_HELPER") != "1" {
		return
	}
	lock, err := Acquire(context.Background(), os.Getenv("CLADE_LOCK_HELPER_PATH"), Exclusive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	fmt.Fprintln(os.Stdout, "locked")
	for {
		time.Sleep(time.Hour)
	}
}

func TestInvalidLockArguments(t *testing.T) {
	for _, test := range []struct {
		mode    Mode
		timeout time.Duration
	}{{Exclusive, -time.Second}, {Mode(100), 0}} {
		if _, err := Acquire(context.Background(), CreationPath(t.TempDir()), test.mode, test.timeout); err == nil || clierr.From(err).Code != clierr.InvalidArgument {
			t.Fatalf("invalid arguments accepted: %v", err)
		}
	}
}

// A process that another goroutine is just starting holds a copy of every
// descriptor until its exec. Release must free the lock all the same.
func TestReleaseFreesTheLockDespiteACopy(t *testing.T) {
	path := MaintenancePath(t.TempDir())
	held := takeLock(t, path, Exclusive)
	duplicate, err := syscall.Dup(int(held.file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(duplicate)
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	takeLock(t, path, Exclusive)
}
