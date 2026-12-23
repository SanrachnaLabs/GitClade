package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// pushedBy lists who log says pushed each commit of a branch, by subject; a
// commit nobody is named for is left out.
func pushedBy(t *testing.T, s *Store, project, branch string) map[string]string {
	t.Helper()
	page, err := s.Log(context.Background(), project, LogOptions{Branch: branch, Revision: "HEAD", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]string{}
	for _, entry := range page.Entries {
		if entry.PushedBy != "" {
			named[strings.TrimSpace(entry.Commit.Subject)] = entry.PushedBy
		}
	}
	return named
}

func (f *refusedPush) wantPushedBy(t *testing.T, project, branch string, want map[string]string) {
	t.Helper()
	got := pushedBy(t, f.s, project, branch)
	for subject, actor := range want {
		if got[subject] != actor {
			t.Errorf("%s@%s: %q pushed by %q, want %q", project, branch, subject, got[subject], actor)
		}
	}
	for subject, actor := range got {
		if want[subject] == "" {
			t.Errorf("%s@%s: %q claimed for %s", project, branch, subject, actor)
		}
	}
}

// pushAs pushes tip to a branch as actor agent:id.
func (f *refusedPush) pushAs(t *testing.T, server bool, id, branch, tip, old string) {
	t.Helper()
	f.opts = projectOptions()
	f.opts.Actor.ID = id
	updates := []PushUpdate{{Ref: "refs/heads/" + branch, Old: old, New: tip}}
	if o := f.pushAll(t, context.Background(), server, updates, nil)[0]; o.Err != nil {
		t.Fatalf("push %s: %v %v", branch, o.Err, clierr.From(o.Err).Details)
	}
}

// log names who pushed the commits that came with a new branch, and no commit
// that the store had before that push.
func TestLogNamesThePusherOfANewBranch(t *testing.T) {
	eachWay(t, func(t *testing.T, server bool) {
		f := refusedPushFixture(t)
		ctx := context.Background()
		project := f.p.Project
		const first, second, third = "agent:first", "agent:second", "agent:third"

		one := f.commitAfter(f.p.Head, "one.txt", "One")
		two := f.commitAfter(one, "two.txt", "Two")
		f.pushAs(t, server, "first", "work", two, "")
		of := map[string]string{"One": first, "Two": first}
		f.wantPushedBy(t, project, "work", of)

		// Nothing new: at main's head, and at a commit another branch has.
		f.pushAs(t, server, "second", "at-main", f.p.Head, "")
		f.wantPushedBy(t, project, "at-main", nil)
		f.pushAs(t, server, "second", "at-one", one, "")
		f.wantPushedBy(t, project, "at-one", nil)

		// On top of another branch's commits, only the new one.
		onTop := f.commitAfter(two, "three.txt", "Three")
		f.pushAs(t, server, "second", "on-work", onTop, "")
		f.wantPushedBy(t, project, "on-work", map[string]string{"Three": second})

		// A merge of the branch's own new commits, with main as it is by now.
		putFile(t, filepath.Join(f.p.Workspace, "main.txt"), "main\n")
		commitOn(t, f.s, project, "", "On main")
		main := branchHead(t, f.s, project, MainBranch)
		left := f.commitAfter(f.p.Head, "left.txt", "Left")
		right := f.commitAfter(f.p.Head, "right.txt", "Right")
		f.c.git("checkout", "-q", "--detach", left)
		f.c.git("merge", "-q", "-m", "Join", right)
		f.c.git("merge", "-q", "-m", "Join main", main)
		merged := f.c.git("rev-parse", "HEAD")
		f.pushAs(t, server, "third", "merged", merged, "")
		joined := map[string]string{"Left": third, "Join": third, "Join main": third}
		f.wantPushedBy(t, project, "merged", joined)
		// log follows first parents, so the merged side is asked for by name;
		// main's own commit, merged into the branch, is nobody's.
		for commit, actor := range map[string]string{right: third, main: ""} {
			page, err := f.s.Log(ctx, project, LogOptions{Branch: "merged", Revision: commit, Limit: 1})
			if err != nil || len(page.Entries) != 1 || page.Entries[0].PushedBy != actor {
				t.Errorf("log --rev %s: %+v, %v; want pushed by %q", commit, page.Entries, err, actor)
			}
		}

		// A later push to the branch is claimed by its own entry.
		later := f.commitAfter(two, "later.txt", "Later")
		f.pushAs(t, server, "third", "work", later, two)
		of = map[string]string{"One": first, "Two": first, "Later": third}
		f.wantPushedBy(t, project, "work", of)

		// Other branches moving on or going away changes nothing.
		if _, err := f.s.Merge(ctx, projectOptions(), project, "work", MergeOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, gone := range []string{"on-work", "at-one", "at-main"} {
			if _, err := f.s.DeleteBranch(ctx, projectOptions(), project, gone, BranchDeleteOptions{Confirm: gone}); err != nil {
				t.Fatal(err)
			}
		}
		f.wantPushedBy(t, project, "work", of)
		f.wantPushedBy(t, project, "merged", joined)

		// Undelete keeps the record, not the reflog: what came with the branch
		// is still known, what a later push brought is not.
		if _, err := f.s.Delete(ctx, projectOptions(), project, DeleteOptions{Confirm: project}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.Undelete(ctx, projectOptions(), project, UndeleteOptions{As: "apps/back"}); err != nil {
			t.Fatal(err)
		}
		f.wantPushedBy(t, "apps/back", "work", map[string]string{"One": first, "Two": first})
		f.wantPushedBy(t, "apps/back", "merged", joined)

		// A record from before this was kept claims nothing.
		path := f.s.BranchCreationPath("apps/back", "work")
		putFile(t, path, `{"createdAt":"2026-12-10T16:02:11Z","actor":"agent:first","from":"push","fromCommit":"`+two+`"}`)
		f.wantPushedBy(t, "apps/back", "work", nil)
	})
}

// A commit that another ref of the same push brought first is the pusher's too.
func TestLogNamesThePusherAcrossRefsOfOnePush(t *testing.T) {
	eachWay(t, func(t *testing.T, server bool) {
		f := refusedPushFixture(t)
		one := f.commitAfter(f.p.Head, "one.txt", "One")
		two := f.commitAfter(one, "two.txt", "Two")
		updates := []PushUpdate{{Ref: "refs/heads/short", New: one}, {Ref: "refs/heads/long", New: two}, {Ref: "refs/heads/same", New: two}}
		for _, o := range f.pushAll(t, context.Background(), server, updates, nil) {
			if o.Err != nil {
				t.Fatal(o.Err)
			}
		}
		me := f.opts.Actor.String()
		f.wantPushedBy(t, f.p.Project, "short", map[string]string{"One": me})
		f.wantPushedBy(t, f.p.Project, "long", map[string]string{"One": me, "Two": me})
		f.wantPushedBy(t, f.p.Project, "same", map[string]string{"One": me, "Two": me})
	})
}

// Commits an earlier failed push left in the store were there before the push
// that uses them, which may be someone else's: it isn't named for them.
func TestLogNamesNobodyForCommitsTheStoreAlreadyHad(t *testing.T) {
	eachWay(t, func(t *testing.T, server bool) {
		f := refusedPushFixture(t)
		old := f.commitAfter(f.p.Head, "old.txt", "Old")
		f.s.afterReceiveObjects = func() error { return errors.New("killed") }
		if o := f.pushAll(t, context.Background(), server, []PushUpdate{{Ref: "refs/heads/lost", New: old}}, nil)[0]; o.Err == nil {
			t.Fatal("the push went through")
		}
		f.s.afterReceiveObjects = nil
		f.pushAs(t, server, "second", "found", f.commitAfter(old, "new.txt", "New"), "")
		f.wantPushedBy(t, f.p.Project, "found", map[string]string{"New": "agent:second"})
	})
}

// The record stays small: a push that builds on more commits than it holds
// names nobody.
func TestLogNamesNobodyWhenThePushBuildsOnTooMuch(t *testing.T) {
	f := refusedPushFixture(t)
	tree := f.c.git("rev-parse", f.p.Head+"^{tree}")
	chain := func(parent, name string, n int, more []string) []string {
		var made []string
		for i := 0; i < n; i++ {
			args := []string{"commit-tree", tree, "-m", name, "-p", parent}
			if more != nil {
				args = append(args, "-p", more[i])
			}
			parent = f.c.git(args...)
			made = append(made, parent)
		}
		return made
	}
	mains := chain(f.p.Head, "On main", maxPushBoundary+1, nil)
	f.pushAs(t, false, "first", "main", mains[len(mains)-1], f.p.Head)
	for _, test := range []struct {
		branch string
		merges int
		named  bool
	}{
		// Each merge builds on one more commit of main, the first on two.
		{"fits", maxPushBoundary - 1, true},
		{"too-many", maxPushBoundary, false},
	} {
		merges := chain(mains[0], "Merge of "+test.branch, test.merges, mains[1:])
		f.pushAs(t, false, "second", test.branch, merges[len(merges)-1], "")
		got := pushedBy(t, f.s, f.p.Project, test.branch)["Merge of "+test.branch]
		if (got != "") != test.named {
			t.Errorf("%s: pushed by %q", test.branch, got)
		}
		record, err := os.ReadFile(f.s.BranchCreationPath(f.p.Project, test.branch))
		if err != nil || strings.Contains(string(record), "builtOn") != test.named {
			t.Errorf("%s: record %s, %v", test.branch, record, err)
		}
	}
}
