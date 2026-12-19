package engine

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// lineageBatch reads first-parent history for a fleet (roadmap spec 20).
// Workers share long-running cat-file processes and read one commit at a
// time. The batch keeps one lineage result per distinct head.
type lineageBatch struct {
	s         *Store
	useGitLog bool

	mu    sync.Mutex
	idle  []*git.CommitReader
	walks map[string]*headWalk
}

// headWalk is the lineage of one head, found once however many projects share
// that head.
type headWalk struct {
	once    sync.Once
	lineage Lineage
	err     error
}

func (s *Store) newLineageBatch() *lineageBatch {
	b := &lineageBatch{s: s, walks: map[string]*headWalk{}}
	// Shallow boundaries and grafts override the parents in raw commit objects.
	// Let Git walk these histories with its usual revision semantics.
	for _, file := range []string{"shallow", "info/grafts"} {
		if _, err := os.Stat(filepath.Join(s.GitDir, file)); !os.IsNotExist(err) {
			b.useGitLog = true
			break
		}
	}
	return b
}

// Close ends the cat-file processes after all walks have completed.
func (b *lineageBatch) Close() {
	for _, r := range b.idle {
		r.Close()
	}
	b.idle = nil
}

func (b *lineageBatch) reader(ctx context.Context) (*git.CommitReader, error) {
	b.mu.Lock()
	if n := len(b.idle); n > 0 {
		r := b.idle[n-1]
		b.idle = b.idle[:n-1]
		b.mu.Unlock()
		return r, nil
	}
	b.mu.Unlock()
	return b.s.Executor().OpenCommitReader(ctx)
}

func (b *lineageBatch) release(r *git.CommitReader, err error) {
	if err != nil {
		r.Close()
		return
	}
	b.mu.Lock()
	b.idle = append(b.idle, r)
	b.mu.Unlock()
}

// walk is Store.walkLineage through the batch's readers.
func (b *lineageBatch) walk(ctx context.Context, head string) (Lineage, error) {
	b.mu.Lock()
	w := b.walks[head]
	if w == nil {
		w = &headWalk{}
		b.walks[head] = w
	}
	b.mu.Unlock()
	w.once.Do(func() { w.lineage, w.err = b.read(ctx, head) })
	return w.lineage, w.err
}

func (b *lineageBatch) read(ctx context.Context, head string) (_ Lineage, err error) {
	if b.useGitLog {
		return b.s.walkLineage(ctx, head)
	}
	r, err := b.reader(ctx)
	if err != nil {
		return Lineage{}, err
	}
	defer func() { b.release(r, err) }()
	var w lineageWalk
	for sha := head; sha != ""; {
		c, ok, err := r.Read(ctx, sha)
		if err != nil {
			return Lineage{}, err
		}
		if !ok {
			return Lineage{}, &clierr.Error{Code: clierr.Internal, Message: "could not read history from commit " + sha}
		}
		if w.step(c) {
			return w.result, nil
		}
		sha = ""
		if len(c.Parents) > 0 {
			sha = c.Parents[0]
		}
	}
	return Lineage{}, nil
}

// cacheValid is Store.lineageCacheValid through the batch's readers: the
// checked head is reached along first parents from head within
// lineageCheckLimit commits, none of which is a lineage op.
func (b *lineageBatch) cacheValid(ctx context.Context, rec lineageRecord, head string) (_ bool, err error) {
	if rec.CheckedHead == head {
		return true, nil
	}
	if b.useGitLog {
		return b.s.lineageCacheValid(ctx, rec, head)
	}
	r, err := b.reader(ctx)
	if err != nil {
		return false, err
	}
	defer func() { b.release(r, err) }()
	for sha, n := head, 0; sha != "" && n < lineageCheckLimit; n++ {
		c, ok, err := r.Read(ctx, sha)
		if err != nil || !ok {
			return false, err
		}
		if lineageOps[c.Op] || len(c.Parents) == 0 {
			return false, nil
		}
		if c.Parents[0] == rec.CheckedHead {
			// A parent ID alone doesn't establish that the checked commit still exists.
			_, ok, err := r.Read(ctx, rec.CheckedHead)
			return ok, err
		}
		sha = c.Parents[0]
	}
	return false, nil
}
