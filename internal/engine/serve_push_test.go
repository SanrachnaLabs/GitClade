package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// behindBranches is a project with branches b1, b2 and b3 one commit behind
// main, so a push can move them without sending a pack.
func behindBranches(t *testing.T) (s *Store, project, old, tip string) {
	t.Helper()
	s = projectStore(t)
	p := createProject(t, s, "apps/x", map[string]string{"a": "one\n"})
	for _, name := range []string{"b1", "b2", "b3"} {
		if _, err := s.CreateBranch(context.Background(), projectOptions(), p.Project, name, BranchCreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	putFile(t, filepath.Join(p.Workspace, "a"), "two\n")
	return s, p.Project, p.Head, snapshot(t, s, p.Project, "Two", "commit")
}

func toTip(old, tip string, branches ...string) []PushUpdate {
	var updates []PushUpdate
	for _, name := range branches {
		updates = append(updates, PushUpdate{Ref: "refs/heads/" + name, Old: old, New: tip})
	}
	return updates
}

// expectPush checks what became of each ref: "" for a branch that moved to tip,
// else the code of its error. The branches are where that says.
func expectPush(t *testing.T, s *Store, project, old, tip string, outcomes []PushOutcome, want ...clierr.Code) {
	t.Helper()
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes: %+v", outcomes)
	}
	for i, o := range outcomes {
		branch, head := "b"+string(rune('1'+i)), tip
		if want[i] != "" {
			head = old
			if o.Err == nil || clierr.From(o.Err).Code != want[i] {
				t.Errorf("%s: %v, want %s", branch, o.Err, want[i])
			}
		} else if o.Err != nil || !o.Result.Changed() {
			t.Errorf("%s: %+v, %v", branch, o.Result, o.Err)
		}
		if o.Update.Ref != "refs/heads/"+branch || branchHead(t, s, project, branch) != head {
			t.Errorf("%s: ref %s, head %s", branch, o.Update.Ref, branchHead(t, s, project, branch))
		}
	}
}

// An interrupt between the refs of a push: the answer says which ones moved.
func TestServePushInterruptedSaysWhichBranchesMoved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// during is the ref whose update the request ends in. That update is
		// past the point of no return, so it finishes.
		during int
		want   []clierr.Code
	}{
		{"after the first", 1, []clierr.Code{"", clierr.Interrupted, clierr.Interrupted}},
		{"after the second", 2, []clierr.Code{"", "", clierr.Interrupted}},
		{"in the last", 3, []clierr.Code{"", "", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, project, old, tip := behindBranches(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			moved := 0
			s.beforeReceiveRef = func() error {
				if moved++; moved == tc.during {
					cancel()
				}
				return nil
			}
			outcomes, err := s.ServePush(ctx, projectOptions(), project, toTip(old, tip, "b1", "b2", "b3"), nil, false)
			if err != nil {
				t.Fatalf("ServePush: %v", err)
			}
			expectPush(t, s, project, old, tip, outcomes, tc.want...)
		})
	}
}

// A refusal before the interrupt is told as well, and with nothing moved or
// refused the whole request still fails.
func TestServePushInterruptedWithNothingMoved(t *testing.T) {
	t.Parallel()
	s, project, old, tip := behindBranches(t)
	// b2 is locked, so the push waits there until its time runs out.
	held, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: s.branchLockPath(project, "b2"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	push := func(updates []PushUpdate) ([]PushOutcome, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return s.ServePush(ctx, projectOptions(), project, updates, nil, false)
	}

	refused := toTip(old, tip, "b1", "b2", "b3")
	refused[0].Old = tip // not where b1 is
	outcomes, err := push(refused)
	if err != nil {
		t.Fatalf("after a refusal: %v", err)
	}
	expectPush(t, s, project, old, tip, outcomes, clierr.HeadMoved, clierr.Interrupted, clierr.Interrupted)

	// b1 is up to date: nothing has moved, and nothing was refused.
	first := toTip(old, tip, "b1", "b2", "b3")
	first[0].New = old
	for _, updates := range [][]PushUpdate{first, toTip(old, tip, "b2", "b3")} {
		if outcomes, err := push(updates); !errors.Is(err, context.DeadlineExceeded) || outcomes != nil {
			t.Errorf("%v: %+v, %v", updates[0], outcomes, err)
		}
	}
}
