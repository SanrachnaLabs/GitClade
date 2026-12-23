// Package lock coordinates clade processes using advisory flock locks.
package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

type Mode int

const (
	Shared Mode = iota
	Exclusive
)

type Lock struct {
	file *os.File
	once sync.Once
	err  error
}

// Acquire opens its own file description, even for locks in the same process.
// Files and their parent directories are created on demand and never removed.
func Acquire(ctx context.Context, path string, mode Mode, timeout time.Duration) (*Lock, error) {
	return acquire(ctx, path, mode, time.Now(), timeout)
}

// started is shared by every acquisition in a group, including filesystem work.
func acquire(ctx context.Context, path string, mode Mode, started time.Time, timeout time.Duration) (*Lock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if timeout < 0 || (mode != Shared && mode != Exclusive) {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "lock mode must be shared or exclusive and timeout must be non-negative"}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	locked := false
	defer func() {
		if !locked {
			_ = file.Close()
		}
	}()
	operation := syscall.LOCK_SH
	if mode == Exclusive {
		operation = syscall.LOCK_EX
	}
	backoff := 10 * time.Millisecond
	for first := true; ; first = false {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if (!first || timeout > 0) && time.Since(started) >= timeout {
			return nil, timeoutError(path, started, timeout)
		}
		err := syscall.Flock(int(file.Fd()), operation|syscall.LOCK_NB)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err == nil {
			locked = true
			return &Lock{file: file}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return nil, fmt.Errorf("flock %s: %w", path, err)
		}
		remaining := timeout - time.Since(started)
		if remaining <= 0 {
			return nil, timeoutError(path, started, timeout)
		}
		wait := backoff
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 250*time.Millisecond {
			backoff = 250 * time.Millisecond
		}
	}
}

func timeoutError(path string, started time.Time, timeout time.Duration) error {
	return &clierr.Error{
		Code: clierr.Locked, Message: "could not acquire lock " + path, Retryable: true,
		Details: []string{"lock: " + path, fmt.Sprintf("waited: %s (timeout %s)", time.Since(started), timeout)},
		Hints:   []clierr.Hint{clierr.Say("Another clade command holds this lock. Retry in a few seconds or increase --lock-timeout.")},
		Data:    map[string]any{"lock": path, "waited_ms": time.Since(started).Milliseconds(), "timeout_ms": timeout.Milliseconds()},
	}
}

// Release gives the lock up and closes the descriptor. It is idempotent.
//
// Closing alone isn't enough: a flock lasts until every copy of the descriptor
// is closed, and a process that another goroutine is starting has one until
// its exec, so the lock could look held for a moment after its release. The
// copies that git children inherit on purpose matter only when clade is killed
// and never gets here.
func (l *Lock) Release() error {
	l.once.Do(func() {
		_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
		l.err = l.file.Close()
	})
	return l.err
}

type Request struct {
	Path string
	Mode Mode
}

type Group struct {
	locks []*Lock
	marks []func(context.Context) context.Context
}

// Mark adds to what Context returns: whatever the work done under these locks
// is bound by travels with them.
func (g *Group) Mark(mark func(context.Context) context.Context) { g.marks = append(g.marks, mark) }

type contextKey struct{}

// Context keeps the acquired descriptors available to subprocesses doing work
// under these locks. A killed parent must not unlock a still-running git child.
func (g *Group) Context(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, contextKey{}, g)
	for _, mark := range g.marks {
		ctx = mark(ctx)
	}
	return ctx
}

// InheritedFiles returns the descriptors a child must inherit to retain flock
// ownership until it exits. Call only while the group's locks are held.
func InheritedFiles(ctx context.Context) []*os.File {
	group, _ := ctx.Value(contextKey{}).(*Group)
	if group == nil {
		return nil
	}
	files := make([]*os.File, len(group.locks))
	for i, held := range group.locks {
		files[i] = held.file
	}
	return files
}

// AcquireAll takes locks in the supplied order (creation, project, branch).
// One deadline covers the whole group. Zero attempts each lock without waiting.
// Failure releases everything already taken.
func AcquireAll(ctx context.Context, timeout time.Duration, requests ...Request) (*Group, error) {
	started := time.Now()
	group := &Group{}
	for _, request := range requests {
		lock, err := acquire(ctx, request.Path, request.Mode, started, timeout)
		if err != nil {
			return nil, errors.Join(err, group.Release())
		}
		group.locks = append(group.locks, lock)
	}
	return group, nil
}

func (g *Group) Release() error {
	var errs []error
	for i := len(g.locks) - 1; i >= 0; i-- {
		if err := g.locks[i].Release(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func CreationPath(root string) string {
	return filepath.Join(root, ".store", "locks", "_create.lock")
}

func MaintenancePath(root string) string {
	return filepath.Join(root, ".store", "locks", "_maintenance.lock")
}

func SnapshotsPath(root string) string {
	return filepath.Join(root, ".store", "locks", "_snapshots.lock")
}

// ProjectPath and BranchPath require an already validated project ID.
func ProjectPath(root, project string) string {
	return filepath.Join(root, ".store", "locks", filepath.FromSlash(project), "_p.lock")
}

// BranchPath also requires a validated branch name. A name with slashes maps
// to nested folders; "a.lock" and the folder "a/" never collide.
func BranchPath(root, project, branch string) string {
	return filepath.Join(root, ".store", "locks", filepath.FromSlash(project), "_b", filepath.FromSlash(branch)+".lock")
}
