package engine

import (
	"context"
	"sync"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// lineageBatch reads the lineage of many projects at once (roadmap spec 20).
// Commands that look at the whole fleet (forks, forks --templates, maintain,
// verify) used to start one `git log` per project whose cache was missing or
// behind; on a store just cloned, or after maintain rewrote the caches, that
// is the cost of the command. A batch walks every project's first-parent chain
// through a few long-running `git cat-file --batch` processes (one per
// worker, so at most lineageWorkers however many projects there are), reading
// one commit at a time and stopping at each project's fork commit, exactly as
// the per-project walk does. Memory is the commits in flight, not the
// history: nothing is kept but each distinct head's answer.
//
// The decisions are the per-project ones: the same lineageWalk state machine
// and the same cache validity rule, so a batch and Store.lineageOf can't
// disagree (TestLineageBatchMatchesPerProject).
type lineageBatch struct {
	s *Store

	mu    sync.Mutex
	idle  []*git.CommitReader
	all   []*git.CommitReader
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
	return &lineageBatch{s: s, walks: map[string]*headWalk{}}
}

// Close ends the cat-file processes.
func (b *lineageBatch) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.all {
		r.Close()
	}
	b.all, b.idle = nil, nil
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
	r, err := b.s.Executor().OpenCommitReader(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.all = append(b.all, r)
	b.mu.Unlock()
	return r, nil
}

func (b *lineageBatch) release(r *git.CommitReader) {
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

func (b *lineageBatch) read(ctx context.Context, head string) (Lineage, error) {
	r, err := b.reader(ctx)
	if err != nil {
		return Lineage{}, err
	}
	defer b.release(r)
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
func (b *lineageBatch) cacheValid(ctx context.Context, rec lineageRecord, head string) (bool, error) {
	if rec.CheckedHead == head {
		return true, nil
	}
	r, err := b.reader(ctx)
	if err != nil {
		return false, err
	}
	defer b.release(r)
	for sha, n := head, 0; sha != "" && n < lineageCheckLimit; n++ {
		c, ok, err := r.Read(ctx, sha)
		if err != nil || !ok {
			return false, err
		}
		if lineageOps[c.Op] || len(c.Parents) == 0 {
			return false, nil
		}
		if c.Parents[0] == rec.CheckedHead {
			return true, nil
		}
		sha = c.Parents[0]
	}
	return false, nil
}

// lineageOf is Store.lineageOf through the batch's readers. A cache that is
// current for head costs no git process at all. Caches it writes are not
// fsynced (see putLineageCache).
func (b *lineageBatch) lineageOf(ctx context.Context, project, head string, writeBack bool) (Lineage, lineageOutcome, error) {
	s := b.s
	var outcome lineageOutcome
	if rec := s.readLineageCache(project); rec != nil {
		valid, err := b.cacheValid(ctx, *rec, head)
		if err != nil {
			return Lineage{}, outcome, err
		}
		if valid {
			if writeBack && rec.CheckedHead != head {
				rec.CheckedHead = head
				outcome.Wrote = s.putLineageCache(project, *rec, false) == nil
			}
			return rec.Lineage, outcome, nil
		}
	}
	lineage, err := b.walk(ctx, head)
	if err != nil {
		return Lineage{}, outcome, err
	}
	if writeBack {
		outcome.Wrote = s.putLineageCache(project, lineageRecord{Lineage: lineage, CheckedHead: head}, false) == nil
	}
	return lineage, outcome, nil
}
