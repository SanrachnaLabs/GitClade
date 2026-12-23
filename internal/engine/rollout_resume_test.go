package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// An interrupt just after a conflict branch is made must not leave it without
// the update, or the next run finds a branch in its way.
func TestRolloutInterruptedAfterMakingTheConflictBranch(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 2, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex // the rollout reads the forks in parallel
	made := false
	observed := git.WithInvocationObserver(ctx, func(args []string) {
		mu.Lock()
		defer mu.Unlock()
		if made {
			cancel() // on the first git call after the branch's ref
		}
		made = made || strings.Contains(strings.Join(args, " "), "update-ref -m clade branch-create ")
	})
	_, err := s.Rollout(observed, projectOptions(), "templates/react", RolloutOptions{ConflictsToBranch: "react-fix", Jobs: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted rollout = %v", err)
	}

	report := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"})
	if got := rolloutSummary(report); got != "2: 0 updated, 0 up to date, 2 conflicts, 0 skipped" {
		t.Fatalf("again = %s: %+v", got, report.Results)
	}
	for _, name := range names {
		if state, err := s.readMergeState(name, "react-fix"); err != nil || state == nil || !state.IsUpdate() {
			t.Fatalf("%s: branch state = %+v, %v", name, state, err)
		}
	}
}

// A run that was killed, or whose update of the branch failed, leaves the
// branch as it was made. Only such a branch is taken up by the next run.
func TestRolloutFinishesAnEmptyConflictBranch(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 4, 4)
	ctx := context.Background()
	why := []validate.MetadataEntry{{Key: "rollout", Value: "templates/react@main@" + mainHead(t, s, "templates/react")}}
	leftover, edited, committed, others := names[0], names[1], names[2], names[3]
	for _, name := range names {
		meta := why
		if name == others {
			meta = nil // someone's own branch of that name
		}
		if _, err := s.CreateBranch(ctx, projectOptions(), name, "react-fix", BranchCreateOptions{Metadata: meta}); err != nil {
			t.Fatal(err)
		}
	}
	putFile(t, filepath.Join(s.BranchWorkspace(edited, "react-fix"), "b.txt"), "unsaved\n")
	putFile(t, filepath.Join(s.BranchWorkspace(committed, "react-fix"), "b.txt"), "saved\n")
	if _, err := s.Commit(ctx, projectOptions(), committed, CommitOptions{Branch: "react-fix", Message: "work"}); err != nil {
		t.Fatal(err)
	}

	dry := rolloutResults(doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix", DryRun: true}))
	if r := dry[leftover]; r.Result != RolloutWouldConflict || r.Already {
		t.Fatalf("dry run: %+v", r)
	}
	results := rolloutResults(doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"}))
	if r := results[leftover]; r.Result != RolloutConflict || r.Branch != "react-fix" || r.Already || len(r.Conflicts) != 1 {
		t.Fatalf("leftover: %+v", r)
	}
	if markers := readFile(t, filepath.Join(s.BranchWorkspace(leftover, "react-fix"), "a.txt")); !strings.Contains(markers, "<<<<<<< react-fix\n") {
		t.Fatalf("leftover markers = %q", markers)
	}
	var codes []string
	for _, name := range []string{edited, committed, others} {
		codes = append(codes, results[name].Code)
	}
	if !slices.Equal(codes, []string{"DIRTY_WORKSPACE", "BRANCH_EXISTS", "BRANCH_EXISTS"}) {
		t.Fatalf("codes = %v: %+v", codes, results)
	}
	if got := readFile(t, filepath.Join(s.BranchWorkspace(edited, "react-fix"), "b.txt")); got != "unsaved\n" {
		t.Fatalf("edit = %q", got)
	}
}
