package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// variedFleet builds the cases the lineage rule distinguishes: a plain
// project, forks, a fork of a fork, emancipated and rejoined projects (and
// both in turn), updates and skips, a project with plenty of its own commits,
// a deleted fork, and a fast-forwarded merge that hides an emancipation.
func variedFleet(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s := projectStore(t)
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	createProject(t, s, "templates/b", map[string]string{"b": "1"})
	advance(t, s, "templates/a", 3)

	forkOf(t, s, "templates/a", "apps/plain")
	forkOf(t, s, "templates/a", "apps/c")
	forkOf(t, s, "apps/c", "apps/c-child")
	forkOf(t, s, "apps/c-child", "apps/c-grandchild")
	advance(t, s, "apps/c", 2)

	forkOf(t, s, "templates/a", "apps/emancipated")
	advance(t, s, "apps/emancipated", 1)
	emancipateCommit(t, s, "apps/emancipated", "redesign")
	advance(t, s, "apps/emancipated", 2)

	forkOf(t, s, "templates/a", "apps/rejoined")
	emancipateCommit(t, s, "apps/rejoined", "first")
	advance(t, s, "apps/rejoined", 1)
	rejoinCommit(t, s, "apps/rejoined")

	forkOf(t, s, "templates/a", "apps/again")
	emancipateCommit(t, s, "apps/again", "first")
	rejoinCommit(t, s, "apps/again")
	advance(t, s, "apps/again", 1)
	emancipateCommit(t, s, "apps/again", "second")

	forkOf(t, s, "templates/b", "apps/updated")
	upstream := advance(t, s, "templates/b", 1)
	updateCommit(t, s, "apps/updated", "templates/b", upstream)
	forkOf(t, s, "templates/b", "apps/skipped")
	skipCommit(t, s, "apps/skipped", "templates/b", upstream, "not now")
	advance(t, s, "apps/skipped", 1)

	forkOf(t, s, "templates/b", "apps/busy")
	advance(t, s, "apps/busy", 25)

	forkOf(t, s, "templates/a", "apps/gone")
	forkOf(t, s, "apps/c", "apps/c-gone")
	for _, p := range []string{"apps/gone", "apps/c-gone"} {
		if _, err := s.Delete(ctx, projectOptions(), p, DeleteOptions{Confirm: p}); err != nil {
			t.Fatal(err)
		}
	}

	// A fast-forward of a branch that had merged main in: the emancipation is
	// left only as a second parent, so the walk no longer sees it.
	forkOf(t, s, "templates/a", "apps/merged")
	before := mainHead(t, s, "apps/merged")
	e := emancipateCommit(t, s, "apps/merged", "redesign")
	tree := runGit(t, s.Executor(), "rev-parse", e+"^{tree}")
	merged := plumbObject(t, s, tree, []string{before, e}, plumbed{op: "merge", subject: "Merge main into branch", trailers: []string{"Clade-Merged-From: main@" + e}})
	if err := s.Executor().UpdateRef(ctx, s.MainRef("apps/merged"), merged, e, "merge", "user:sahil"); err != nil {
		t.Fatal(err)
	}
	return s
}

// The batched lineage read must agree with the per-project one on everything:
// every head, every commit of every first-parent chain as a head, tombstones,
// the cache validity rule, and the cache files it writes.
func TestLineageBatchMatchesPerProject(t *testing.T) {
	s := variedFleet(t)
	ctx := context.Background()
	branches, err := s.Executor().AllBranches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	batch := s.newLineageBatch()
	defer batch.Close()
	reader, err := s.Executor().OpenCommitReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	heads := map[string]bool{}
	chains := map[string][]git.Commit{}
	for _, b := range branches {
		heads[b.Head] = true
		chain, ok, err := s.Executor().FirstParentLog(ctx, b.Head, "", 10000)
		if err != nil || !ok {
			t.Fatalf("log %s: %v", b.Project, err)
		}
		if b.Branch == MainBranch {
			chains[b.Project] = chain
		}
		for _, c := range chain {
			heads[c.SHA] = true
			// A commit read through cat-file is the commit git log prints.
			got, ok, err := reader.Read(ctx, c.SHA)
			if err != nil || !ok || !reflect.DeepEqual(got, c) {
				t.Fatalf("commit %s read as %+v (%v, %v), want %+v", c.SHA, got, ok, err, c)
			}
		}
	}
	tombstones, err := s.Executor().Tombstones(ctx)
	if err != nil || len(tombstones) < 2 {
		t.Fatalf("tombstones = %v, %v", tombstones, err)
	}
	for _, tomb := range tombstones {
		heads[tomb.SHA] = true
	}
	var emancipated, forked, plain int
	for head := range heads {
		want, err := s.walkLineage(ctx, head)
		if err != nil {
			t.Fatal(err)
		}
		got, err := batch.walk(ctx, head)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("head %s: batch says %s (%v), per-project says %s", head, describeLineage(got), err, describeLineage(want))
		}
		switch {
		case want.Emancipated != nil:
			emancipated++
		case want.Parent != nil:
			forked++
		default:
			plain++
		}
	}
	if emancipated == 0 || forked == 0 || plain == 0 {
		t.Fatalf("the fleet is not varied: %d emancipated, %d forked, %d plain heads", emancipated, forked, plain)
	}

	// Cache validity: every earlier commit of the chain as the checked head, a
	// head of another project, a commit that doesn't exist, and each head itself.
	foreign := mainHead(t, s, "templates/b")
	checks := 0
	for project, chain := range chains {
		head := chain[0].SHA
		candidates := []string{head, foreign, strings.Repeat("a", 40)}
		for _, c := range chain {
			candidates = append(candidates, c.SHA)
		}
		for _, checked := range candidates {
			rec := lineageRecord{CheckedHead: checked}
			want, err1 := s.lineageCacheValid(ctx, rec, head)
			got, err2 := batch.cacheValid(ctx, rec, head)
			if err1 != nil || err2 != nil || got != want {
				t.Fatalf("%s: cache checked at %s: batch %v (%v), per-project %v (%v)", project, checked, got, err2, want, err1)
			}
			checks++
		}
	}
	if checks < 50 {
		t.Fatalf("only %d validity checks", checks)
	}
}

// Reading a fleet whose caches are missing costs a handful of git processes,
// however many projects there are, and leaves the caches a per-project walk
// would have written.
func TestLoadFamilyColdUsesFewGitProcessesAndWritesTheSameCaches(t *testing.T) {
	s := variedFleet(t)
	ctx := context.Background()
	if err := os.RemoveAll(s.Root + "/.store/lineage"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	observed := git.WithInvocationObserver(ctx, func([]string) { calls.Add(1) })
	f, err := s.loadFamily(observed)
	if err != nil {
		t.Fatal(err)
	}
	if got := int(calls.Load()); got > 1+lineageWorkers {
		t.Fatalf("cold loadFamily started %d git processes for %d projects", got, len(f.members))
	}
	if len(f.members) < 12 {
		t.Fatalf("%d members", len(f.members))
	}
	for _, m := range f.members {
		want, err := s.walkLineage(ctx, m.Head)
		if err != nil || !reflect.DeepEqual(m.Lineage, want) {
			t.Fatalf("%s: family says %s, history says %s (%v)", m.Project, describeLineage(m.Lineage), describeLineage(want), err)
		}
		data, err := os.ReadFile(s.lineagePath(m.Project))
		if err != nil {
			t.Fatal(err)
		}
		wantFile, _ := json.Marshal(lineageRecord{Lineage: want, CheckedHead: m.Head}.file())
		if strings.TrimSpace(string(data)) != string(wantFile) {
			t.Fatalf("%s: cache = %s, want %s", m.Project, data, wantFile)
		}
	}
	// Current caches: the ref listing, and nothing else.
	calls.Store(0)
	if _, err := s.loadFamily(observed); err != nil || calls.Load() != 1 {
		t.Fatalf("warm loadFamily: %d git processes, %v", calls.Load(), err)
	}
	// Caches that are behind (plain commits since): still a few processes.
	advance(t, s, "apps/plain", 2)
	advance(t, s, "apps/c", 2)
	calls.Store(0)
	f, err = s.loadFamily(observed)
	if err != nil || int(calls.Load()) > 1+lineageWorkers {
		t.Fatalf("behind caches: %d git processes, %v", calls.Load(), err)
	}
	for _, p := range []string{"apps/plain", "apps/c"} {
		if f.byProject[p].Lineage.Parent == nil || readCache(t, s, p).CheckedHead != f.byProject[p].Head {
			t.Fatalf("%s: cache not brought up to date", p)
		}
	}
}

func TestLineageBatchRespectsShallowBoundary(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	fork := forkOf(t, s, "templates/a", "apps/a").Head
	head := advance(t, s, "apps/a", 1)
	if err := os.WriteFile(filepath.Join(s.GitDir, "shallow"), []byte(head+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	batch := s.newLineageBatch()
	defer batch.Close()
	want, err := s.walkLineage(ctx, head)
	if err != nil || want.Parent != nil {
		t.Fatalf("git log crossed the shallow boundary: %+v (%v)", want, err)
	}
	got, err := batch.walk(ctx, head)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("batch = %+v (%v), git log = %+v", got, err, want)
	}
	if valid, err := batch.cacheValid(ctx, lineageRecord{CheckedHead: fork}, head); err != nil || valid {
		t.Fatalf("cache below the shallow boundary: valid = %v (%v)", valid, err)
	}
}

func TestLineageBatchRejectsMissingCheckedHead(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	fork := forkOf(t, s, "templates/a", "apps/a").Head
	head := advance(t, s, "apps/a", 1)
	if err := os.Remove(filepath.Join(s.GitDir, "objects", fork[:2], fork[2:])); err != nil {
		t.Fatal(err)
	}
	batch := s.newLineageBatch()
	defer batch.Close()
	rec := lineageRecord{CheckedHead: fork}
	if valid, err := s.lineageCacheValid(ctx, rec, head); err != nil || valid {
		t.Fatalf("missing checked head in git log: valid = %v (%v)", valid, err)
	}
	if valid, err := batch.cacheValid(ctx, rec, head); err != nil || valid {
		t.Fatalf("missing checked head in batch: valid = %v (%v)", valid, err)
	}
}
