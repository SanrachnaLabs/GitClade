package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// at returns options whose clock is offset from the fixed test clock, so
// repeated deletes of one path get distinct deleted refs.
func at(offset time.Duration) Options {
	opts := projectOptions()
	base := opts.Now()
	opts.Now = func() time.Time { return base.Add(offset) }
	return opts
}

func TestUndeleteRestoresBranchesWorkspacesAndRecords(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p, b, _, mainCommit := setupConflict(t, s)
	// main has a merge in progress; agent/fix gets a creation record with
	// metadata and some uncommitted, plus ignored, work.
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	branchHeadBefore := branchHead(t, s, p.Project, "agent/fix")
	recorded, err := s.CreateBranch(ctx, projectOptions(), p.Project, "review", BranchCreateOptions{Metadata: []validate.MetadataEntry{{Key: "ticket", Value: "WB-12"}}})
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(b.Workspace, "app.txt"), "uncommitted\n")
	putFile(t, filepath.Join(b.Workspace, ".env"), "ignored secret\n")
	appBefore := readFile(t, filepath.Join(p.Workspace, "app.txt"))

	deleted, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Deleted(ctx, DeletedOptions{Limit: 100})
	if err != nil || len(page.Deletions) != 1 || page.NextCursor != "" {
		t.Fatalf("deleted = %+v, %v", page, err)
	}
	d := page.Deletions[0]
	stamp := strconv.FormatInt(projectOptions().Now().UnixNano(), 10)
	if d.Project != p.Project || d.Stamp != stamp || !d.At.Equal(projectOptions().Now()) || d.Actor != "agent:builder-7" || len(d.Branches) != 3 ||
		d.Branches[0].Branch != MainBranch || d.Branches[0].Tombstone != deleted.Tombstone {
		t.Fatalf("deletion = %+v", d)
	}

	result, err := s.Undelete(ctx, at(time.Minute), p.Project, UndeleteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Project != p.Project || result.Source != p.Project || result.Head != mainCommit.Head || result.Workspace != p.Workspace || len(result.Branches) != 3 {
		t.Fatalf("undelete = %+v", result)
	}
	for _, restored := range result.Branches {
		if restored.Rebuilt || restored.Head != branchHead(t, s, p.Project, restored.Branch) {
			t.Fatalf("branch %+v", restored)
		}
	}
	if !result.Branches[0].Uncommitted || !result.Branches[1].Uncommitted || result.Branches[2].Uncommitted || len(result.Notes) != 1 ||
		!strings.Contains(result.Notes[0], "workspace of main, agent/fix") {
		t.Fatalf("uncommitted flags or notes: %+v", result)
	}
	if branchHead(t, s, p.Project, "agent/fix") != branchHeadBefore || branchHead(t, s, p.Project, "review") != recorded.Head {
		t.Fatal("branch heads not restored")
	}
	if readFile(t, filepath.Join(p.Workspace, "app.txt")) != appBefore || readFile(t, filepath.Join(b.Workspace, "app.txt")) != "uncommitted\n" ||
		readFile(t, filepath.Join(b.Workspace, ".env")) != "ignored secret\n" {
		t.Fatal("workspaces not restored from trash")
	}
	// The merge in progress and the branch record come back too.
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || status.Merge == nil || status.Merge.From != "agent/fix" || len(status.Unresolved) == 0 {
		t.Fatalf("merge state after undelete = %+v, %v", status, err)
	}
	branches, err := s.Branches(ctx, p.Project)
	if err != nil || branches[2].Name != "review" || branches[2].Created == nil || branches[2].Created.Meta[0].Value != "WB-12" {
		t.Fatalf("branch record after undelete = %+v, %v", branches, err)
	}
	// The project works as before: finish the merge.
	putFile(t, filepath.Join(p.Workspace, "app.txt"), "one\nBOTH\nthree\n")
	putFile(t, filepath.Join(p.Workspace, "gone.txt"), "edited\n")
	merged, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Merge agent/fix into main"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Executor().ReadCommit(ctx, merged.Head)
	if err != nil || len(c.Parents) != 2 {
		t.Fatalf("merge after undelete: %+v, %v", c, err)
	}
	// Deleted refs and trash are gone; the reflog records the undelete.
	if refs := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname)", "refs/clade/deleted/"); refs != "" {
		t.Fatalf("deleted refs survive: %s", refs)
	}
	if entries, err := os.ReadDir(filepath.Join(s.Root, ".store", "trash")); err != nil || len(entries) != 0 {
		t.Fatalf("trash survives: %v, %v", entries, err)
	}
	if log := runGit(t, s.Executor(), "reflog", "show", "--format=%gs", s.BranchRef(p.Project, "review")); log != "clade undelete agent:builder-7" {
		t.Fatalf("reflog = %q", log)
	}
	if page, err := s.Deleted(ctx, DeletedOptions{Limit: 100}); err != nil || len(page.Deletions) != 0 {
		t.Fatalf("deleted after undelete = %+v, %v", page, err)
	}
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
	wantCode(t, err, clierr.DeletionNotFound)
}

func TestUndeleteRebuildsFromTombstoneWhenTrashIsGone(t *testing.T) {
	for _, missingBefore := range []bool{false, true} {
		t.Run(strconv.FormatBool(missingBefore), func(t *testing.T) {
			s := projectStore(t)
			ctx := context.Background()
			p := createProject(t, s, "apps/rebuild", map[string]string{"file": "committed\n", "bin/run": "#!/bin/sh\n"})
			if err := os.Chmod(filepath.Join(p.Workspace, "bin/run"), 0755); err != nil {
				t.Fatal(err)
			}
			snapshot(t, s, p.Project, "Make run executable", "commit")
			head := branchHead(t, s, p.Project, MainBranch)
			if missingBefore {
				// A workspace already missing at delete time has no trash copy.
				if err := os.RemoveAll(p.Workspace); err != nil {
					t.Fatal(err)
				}
			} else {
				putFile(t, filepath.Join(p.Workspace, "file"), "uncommitted\n")
				putFile(t, filepath.Join(p.Workspace, ".env"), "ignored\n")
			}
			deleted, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
			if err != nil {
				t.Fatal(err)
			}
			// clade maintain removes trash after 7 days.
			if err := os.RemoveAll(filepath.Join(s.Root, ".store", "trash")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(s.Root, ".store", "trash"), 0755); err != nil {
				t.Fatal(err)
			}
			result, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Head != head || !result.Branches[0].Rebuilt || result.Branches[0].Uncommitted == missingBefore {
				t.Fatalf("undelete = %+v (tombstone %s)", result, deleted.Tombstone)
			}
			want := "uncommitted\n"
			if missingBefore {
				want = "committed\n"
			}
			if readFile(t, filepath.Join(p.Workspace, "file")) != want {
				t.Fatal("workspace not rebuilt from tombstone")
			}
			if info, err := os.Stat(filepath.Join(p.Workspace, "bin/run")); err != nil || info.Mode()&0100 == 0 {
				t.Fatalf("executable bit lost: %v, %v", info, err)
			}
			if _, err := os.Stat(filepath.Join(p.Workspace, ".env")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("ignored file came back from nowhere")
			}
			if _, err := os.Stat(s.IndexPath(p.Project)); err != nil {
				t.Fatalf("rebuilt workspace has no index cache: %v", err)
			}
			status, err := s.Status(ctx, projectOptions(), p.Project)
			if err != nil || (len(status.Summary.Changes) == 0) == !missingBefore {
				t.Fatalf("status = %+v, %v", status, err)
			}
			if !strings.Contains(strings.Join(result.Notes, "\n"), "ignored files") {
				t.Fatalf("notes = %v", result.Notes)
			}
		})
	}
}

func TestUndeleteAtAsAndDestination(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/twice", map[string]string{"file": "first\n"})
	first := p.Head
	if _, err := s.Delete(ctx, at(0), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	second := createProject(t, s, p.Project, map[string]string{"file": "second\n"})
	if _, err := s.Delete(ctx, at(1500*time.Millisecond), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	// A branch deleted on its own is not a project deletion.
	other := createProject(t, s, "apps/other", nil)
	createBranch(t, s, other.Project, "agent/x", "")
	if _, err := s.DeleteBranch(ctx, projectOptions(), other.Project, "agent/x", BranchDeleteOptions{Confirm: "agent/x"}); err != nil {
		t.Fatal(err)
	}
	page, err := s.Deleted(ctx, DeletedOptions{Limit: 100})
	if err != nil || len(page.Deletions) != 2 || !page.Deletions[0].At.Before(page.Deletions[1].At) {
		t.Fatalf("deleted = %+v, %v", page, err)
	}
	// Pagination and prefix.
	one, err := s.Deleted(ctx, DeletedOptions{Limit: 1})
	if err != nil || len(one.Deletions) != 1 || one.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", one, err)
	}
	next, err := s.Deleted(ctx, DeletedOptions{Limit: 1, Cursor: one.NextCursor})
	if err != nil || len(next.Deletions) != 1 || next.NextCursor != "" || next.Deletions[0].Stamp != page.Deletions[1].Stamp {
		t.Fatalf("second page = %+v, %v", next, err)
	}
	if none, err := s.Deleted(ctx, DeletedOptions{Limit: 10, Prefix: "apps/other"}); err != nil || len(none.Deletions) != 0 {
		t.Fatalf("prefix = %+v, %v", none, err)
	}
	for _, bad := range []string{"%%%", "YXBwcy90d2ljZQ", "QVBQUy94QDE"} {
		_, err := s.Deleted(ctx, DeletedOptions{Limit: 1, Cursor: bad})
		wantCode(t, err, clierr.InvalidArgument)
	}
	_, err = s.Deleted(ctx, DeletedOptions{Limit: 0})
	wantCode(t, err, clierr.InvalidArgument)

	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
	wantCode(t, err, clierr.AmbiguousDeletion)
	if e := clierr.From(err); len(e.Details) != 2 || !strings.Contains(e.Hints[0].Text, "--at "+page.Deletions[1].At.Format(time.RFC3339Nano)) {
		t.Fatalf("ambiguous error = %+v", e)
	}
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: "2020-01-01T00:00:00Z"})
	wantCode(t, err, clierr.DeletionNotFound)
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: "yesterday"})
	wantCode(t, err, clierr.InvalidArgument)

	// The path is in use again: PROJECT_EXISTS, with a hint to use --as.
	createProject(t, s, p.Project, nil)
	firstAt := page.Deletions[0].At.Format(time.RFC3339)
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: firstAt})
	wantCode(t, err, clierr.ProjectExists)
	if hints := clierr.From(err).Hints; len(hints) != 1 || !strings.Contains(hints[0].Text, "--as "+p.Project+"-restored") {
		t.Fatalf("hints = %v", hints)
	}
	// A leftover folder at the --as path: WORKSPACE_EXISTS.
	putFile(t, filepath.Join(s.Root, "apps/first/stray"), "x\n")
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: firstAt, As: "apps/first"})
	wantCode(t, err, clierr.WorkspaceExists)
	// A path no pattern allows.
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: firstAt, As: "elsewhere/first"})
	wantCode(t, err, clierr.ProjectPathNotAllowed)
	// Inside an existing project.
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: firstAt, As: p.Project + "/inner"})
	wantCode(t, err, clierr.ProjectNested)

	restored, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: firstAt, As: "apps/first-restored"})
	if err != nil || restored.Head != first || restored.Project != "apps/first-restored" || readFile(t, filepath.Join(restored.Workspace, "file")) != "first\n" {
		t.Fatalf("--as = %+v, %v", restored, err)
	}
	if log, err := s.Log(ctx, restored.Project, LogOptions{Revision: "HEAD", Limit: 10}); err != nil || len(log.Entries) != 1 {
		t.Fatalf("restored history = %+v, %v", log, err)
	}
	// The other deletion, picked by its exact stamp, is now the only one.
	secondStamp := page.Deletions[1].Stamp
	restored, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: secondStamp, As: "apps/second"})
	if err != nil || restored.Head != second.Head {
		t.Fatalf("--at stamp = %+v, %v", restored, err)
	}
	if page, err := s.Deleted(ctx, DeletedOptions{Limit: 100}); err != nil || len(page.Deletions) != 0 {
		t.Fatalf("deleted after both = %+v, %v", page, err)
	}
}

func TestUndeleteAtFractionalTime(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/frac", nil)
	if _, err := s.Delete(ctx, at(250*time.Millisecond), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	when := at(250 * time.Millisecond).Now()
	_, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: when.Add(time.Millisecond).Format(time.RFC3339Nano)})
	wantCode(t, err, clierr.DeletionNotFound)
	if _, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{At: when.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
}

func TestUndeleteRefFailureRollsBack(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/rollback", map[string]string{"file": "saved\n"})
	b := createBranch(t, s, p.Project, "agent/x", "")
	putFile(t, filepath.Join(p.Workspace, "file"), "uncommitted\n")
	deleted, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
	if err != nil {
		t.Fatal(err)
	}
	refsBefore := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)", "refs/clade/deleted/")
	s.beforeUndeleteRefs = func() {
		if readFile(t, filepath.Join(p.Workspace, "file")) != "uncommitted\n" {
			t.Fatal("failure injected before the workspace moved")
		}
		// A ref in the way makes the real transaction fail atomically.
		runGit(t, s.Executor(), "update-ref", s.BranchRef(p.Project, "agent/x"), p.Head)
	}
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
	wantCode(t, err, clierr.GitFailed)
	s.beforeUndeleteRefs = nil
	if after := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)", "refs/clade/deleted/"); after != refsBefore {
		t.Fatalf("deleted refs changed: %s", after)
	}
	for _, path := range []string{p.Workspace, b.Workspace} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rollback left %s: %v", path, err)
		}
	}
	if readFile(t, filepath.Join(deleted.Trash, "file")) != "uncommitted\n" {
		t.Fatal("rollback did not put the workspace back in trash")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(deleted.Trash), ".branch-created", "agent", "x@.json")); err != nil {
		t.Fatalf("rollback did not put the branch record back in trash: %v", err)
	}
	runGit(t, s.Executor(), "update-ref", "-d", s.BranchRef(p.Project, "agent/x"))
	if _, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{}); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
	if readFile(t, filepath.Join(p.Workspace, "file")) != "uncommitted\n" {
		t.Fatal("retry lost the workspace")
	}
}

func TestUndeleteValidationAndLocks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/valid", nil)
	if _, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Undelete(ctx, Options{}, p.Project, UndeleteOptions{})
	wantCode(t, err, clierr.ActorRequired)
	_, err = s.Undelete(ctx, projectOptions(), "Apps/Valid", UndeleteOptions{})
	wantCode(t, err, clierr.InvalidProjectID)
	_, err = s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{As: "apps/_b"})
	wantCode(t, err, clierr.InvalidProjectID)
	held, err := lock.Acquire(ctx, s.CreationLockPath(), lock.Exclusive, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	opts := projectOptions()
	opts.LockTimeout = 0
	_, err = s.Undelete(ctx, opts, p.Project, UndeleteOptions{})
	wantCode(t, err, clierr.Locked)
	held.Release()
	if result, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{}); err != nil || !reflect.DeepEqual(result.Notes, []string(nil)) {
		t.Fatalf("undelete = %+v, %v", result, err)
	}
}
