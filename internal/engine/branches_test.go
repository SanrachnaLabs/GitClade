package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func commitOn(t *testing.T, s *Store, project, branch, message string) CommitResult {
	t.Helper()
	result, err := s.Commit(context.Background(), projectOptions(), project, CommitOptions{Branch: branch, Message: message})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func createBranch(t *testing.T, s *Store, project, branch, from string) BranchResult {
	t.Helper()
	result, err := s.CreateBranch(context.Background(), projectOptions(), project, branch, BranchCreateOptions{From: from})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func branchHead(t *testing.T, s *Store, project, branch string) string {
	t.Helper()
	head, err := s.Executor().BranchHead(context.Background(), project, branch)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func TestBranchCreateListAndNames(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/br", map[string]string{"a.txt": "one\n", "src/b.txt": "two\n"})
	b := createBranch(t, s, p.Project, "region-filter", "")
	wantWorkspace := filepath.Join(s.Root, ".store", "branches", "apps", "br", "_b", "region-filter")
	if b.Head != p.Head || b.Workspace != wantWorkspace || readFile(t, filepath.Join(b.Workspace, "src/b.txt")) != "two\n" {
		t.Fatalf("branch = %+v", b)
	}
	if _, err := os.Stat(s.BranchIndexPath(p.Project, "region-filter")); err != nil {
		t.Fatalf("branch index not installed: %v", err)
	}
	// The branch workspace is outside the project area and starts clean.
	status, err := s.StatusBranch(ctx, projectOptions(), p.Project, "region-filter")
	if err != nil || status.Branch != "region-filter" || len(status.Summary.Changes) != 0 || status.Merge != nil {
		t.Fatalf("branch status = %+v, %v", status, err)
	}

	for _, tc := range []struct {
		name string
		code clierr.Code
	}{
		{"main", clierr.BranchExists}, {"region-filter", clierr.BranchExists},
		{"region-filter/x", clierr.BranchNameConflict}, {"Region-Filter", clierr.BranchNameConflict},
		{"a//b", clierr.InvalidBranchName}, {"a b", clierr.InvalidBranchName}, {"-b", clierr.InvalidBranchName},
	} {
		_, err := s.CreateBranch(ctx, projectOptions(), p.Project, tc.name, BranchCreateOptions{})
		wantCode(t, err, tc.code)
	}
	group := createBranch(t, s, p.Project, "agent/run-1", "")
	if !strings.HasSuffix(filepath.ToSlash(group.Workspace), "/_b/agent/run-1") {
		t.Fatalf("grouped workspace = %s", group.Workspace)
	}
	_, err = s.CreateBranch(ctx, projectOptions(), p.Project, "agent", BranchCreateOptions{})
	wantCode(t, err, clierr.BranchNameConflict)
	_, err = s.CreateBranch(ctx, projectOptions(), "apps/missing", "x", BranchCreateOptions{})
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.CreateBranch(ctx, Options{LockTimeout: s0}, p.Project, "no-actor", BranchCreateOptions{})
	wantCode(t, err, clierr.ActorRequired)

	// Commit on the branch, then branch from it and from an older commit.
	putFile(t, filepath.Join(b.Workspace, "a.txt"), "one\nbranch\n")
	c := commitOn(t, s, p.Project, "region-filter", "Branch edit")
	commit, err := s.Executor().ReadCommit(ctx, c.Head)
	if err != nil || commit.Branch != "region-filter" || commit.Op != "commit" {
		t.Fatalf("branch commit = %+v, %v", commit, err)
	}
	if head := branchHead(t, s, p.Project, MainBranch); head != p.Head {
		t.Fatalf("branch commit moved main to %s", head)
	}
	from := createBranch(t, s, p.Project, "from-branch", "@region-filter")
	older := createBranch(t, s, p.Project, "from-old", "@region-filter~1")
	if from.Head != c.Head || older.Head != p.Head {
		t.Fatalf("from revs = %s, %s", from.Head, older.Head)
	}
	_, err = s.CreateBranch(ctx, projectOptions(), p.Project, "nope", BranchCreateOptions{From: "WORKSPACE"})
	wantCode(t, err, clierr.InvalidRevision)
	_, err = s.CreateBranch(ctx, projectOptions(), p.Project, "nope", BranchCreateOptions{From: "@missing"})
	wantCode(t, err, clierr.BranchNotFound)

	putFile(t, filepath.Join(p.Workspace, "main.txt"), "main\n")
	commitOn(t, s, p.Project, "", "Main edit")
	branches, err := s.Branches(ctx, p.Project)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, branch := range branches {
		names = append(names, branch.Name)
	}
	if strings.Join(names, " ") != "main agent/run-1 from-branch from-old region-filter" {
		t.Fatalf("branch order = %v", names)
	}
	rf := branches[4]
	if rf.Ahead != 1 || rf.Behind != 1 || rf.Workspace != b.Workspace || branches[0].Ahead != 0 {
		t.Fatalf("region-filter info = %+v", rf)
	}
	info, err := s.InfoBranch(ctx, p.Project, "region-filter")
	if err != nil || info.Workspace != b.Workspace || info.Head != c.Head || len(info.Branches) != 5 {
		t.Fatalf("info -b = %+v, %v", info, err)
	}
	_, err = s.InfoBranch(ctx, p.Project, "missing")
	wantCode(t, err, clierr.BranchNotFound)
	page, err := s.List(ctx, ListOptions{Limit: 10})
	if err != nil || len(page.Projects) != 1 || page.Projects[0].Branches != 5 {
		t.Fatalf("list = %+v, %v", page, err)
	}
	_, err = s.StatusBranch(ctx, projectOptions(), p.Project, "missing")
	wantCode(t, err, clierr.BranchNotFound)
}

// s0 is a zero lock timeout: tests that fail before locking never wait.
const s0 = 0

func TestBranchDelete(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/del", map[string]string{"a.txt": "one\n"})
	clean := createBranch(t, s, p.Project, "group/clean", "")
	dirty := createBranch(t, s, p.Project, "dirty", "")
	putFile(t, filepath.Join(dirty.Workspace, "wip.txt"), "unsaved\n")

	_, err := s.DeleteBranch(ctx, projectOptions(), p.Project, MainBranch, BranchDeleteOptions{Confirm: MainBranch})
	wantCode(t, err, clierr.CannotDeleteMain)
	_, err = s.DeleteBranch(ctx, projectOptions(), p.Project, "dirty", BranchDeleteOptions{Confirm: "other"})
	wantCode(t, err, clierr.ConfirmationRequired)
	_, err = s.DeleteBranch(ctx, projectOptions(), p.Project, "missing", BranchDeleteOptions{Confirm: "missing"})
	wantCode(t, err, clierr.BranchNotFound)

	result, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "group/clean", BranchDeleteOptions{Confirm: "group/clean"})
	if err != nil || !result.Merged || result.Tombstone != "" || result.Trash == "" {
		t.Fatalf("clean delete = %+v, %v", result, err)
	}
	if got := runGit(t, s.Executor(), "rev-parse", result.Ref); got != clean.Head {
		t.Fatalf("deleted ref = %s, want head %s", got, clean.Head)
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".store", "branches", "apps", "del", "_b", "group")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty group folder left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(result.Trash, "a.txt")); err != nil {
		t.Fatalf("workspace not in trash: %v", err)
	}

	result, err = s.DeleteBranch(ctx, projectOptions(), p.Project, "dirty", BranchDeleteOptions{Confirm: "dirty"})
	if err != nil || result.Tombstone == "" {
		t.Fatalf("dirty delete = %+v, %v", result, err)
	}
	if got := runGit(t, s.Executor(), "show", result.Tombstone+":wip.txt"); got != "unsaved" {
		t.Fatalf("tombstone lost uncommitted work: %q", got)
	}
	if _, err := s.Executor().BranchHead(ctx, p.Project, "dirty"); clierr.From(err).Code != clierr.BranchNotFound {
		t.Fatalf("branch still exists: %v", err)
	}
	// The name is free again and its old commits are no longer readable.
	again := createBranch(t, s, p.Project, "dirty", "")
	if readFile(t, filepath.Join(again.Workspace, "a.txt")) != "one\n" {
		t.Fatal("recreated branch has the wrong content")
	}
	_, err = s.Cat(ctx, p.Project, "wip.txt", CatOptions{Revision: result.Tombstone, MaxBytes: 100})
	wantCode(t, err, clierr.RevisionNotFound)
}

// age sets the times of a folder and everything in it days into the past.
func age(t *testing.T, root string, days int) {
	t.Helper()
	then := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, then, then)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A workspace nobody touched for weeks is trash from the moment it is deleted,
// not from its last edit: maintain may run seconds after the delete.
func TestDeletedBranchStaysInTrashSevenDays(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/idle", map[string]string{"src/a.txt": "a\n"})
	b := createBranch(t, s, p.Project, "agent/idle", "")
	putFile(t, filepath.Join(b.Workspace, ".env"), "SECRET=1\n")
	age(t, b.Workspace, 30)

	result, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "agent/idle", BranchDeleteOptions{Confirm: "agent/idle"})
	if err != nil || result.Tombstone != "" {
		t.Fatalf("delete = %+v, %v (.env must be in no commit)", result, err)
	}
	maintained, err := s.Maintain(ctx, false)
	if err != nil || maintained.TrashRemoved != 0 {
		t.Fatalf("maintain right after the delete = %+v, %v", maintained, err)
	}
	if got := readFile(t, filepath.Join(result.Trash, ".env")); got != "SECRET=1\n" {
		t.Fatalf(".env in trash = %q", got)
	}
	stamp := strconv.FormatInt(projectOptions().Now().UnixNano(), 10)
	container := filepath.Join(s.Root, ".store", "trash", "apps%2Fidle@agent%2Fidle-"+stamp)
	if result.Trash != filepath.Join(container, "agent%2Fidle") {
		t.Fatalf("trash = %s", result.Trash)
	}

	// Seven days after the delete it goes, container and all.
	age(t, container, 8)
	maintained, err = s.Maintain(ctx, false)
	if err != nil || maintained.TrashRemoved != 1 {
		t.Fatalf("maintain eight days later = %+v, %v", maintained, err)
	}
	if _, err := os.Lstat(container); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old trash left: %v", err)
	}
}

func TestDeleteBranchFailureLeavesNoTrash(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/back", map[string]string{"a.txt": "a\n"})
	b := createBranch(t, s, p.Project, "agent/back", "")
	putFile(t, filepath.Join(b.Workspace, ".env"), "SECRET=1\n")
	trash := filepath.Join(s.Root, ".store", "trash")
	noTrash := func() {
		t.Helper()
		if entries, err := os.ReadDir(trash); err != nil || len(entries) != 0 {
			t.Fatalf("trash = %v, %v", entries, err)
		}
	}
	moved := false
	s.beforeDeleteRefs = func() {
		_, err := os.Lstat(b.Workspace)
		moved = errors.Is(err, os.ErrNotExist)
		// A deleted ref in the way makes the real ref transaction fail.
		ref := "refs/clade/deleted/" + p.Project + "/_b/agent/back/" + strconv.FormatInt(projectOptions().Now().UnixNano(), 10)
		runGit(t, s.Executor(), "update-ref", ref, p.Head)
	}
	_, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "agent/back", BranchDeleteOptions{Confirm: "agent/back"})
	wantCode(t, err, clierr.GitFailed)
	if !moved {
		t.Fatal("the failure was injected before the workspace moved")
	}
	if got := readFile(t, filepath.Join(b.Workspace, ".env")); got != "SECRET=1\n" {
		t.Fatalf(".env = %q", got)
	}
	if got := branchHead(t, s, p.Project, "agent/back"); got != b.Head {
		t.Fatalf("head = %s", got)
	}
	noTrash()

	// A workspace that is already gone leaves nothing to keep.
	s.beforeDeleteRefs = nil
	gone := createBranch(t, s, p.Project, "gone", "")
	if err := os.RemoveAll(gone.Workspace); err != nil {
		t.Fatal(err)
	}
	result, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "gone", BranchDeleteOptions{Confirm: "gone"})
	if err != nil || result.Trash != "" {
		t.Fatalf("delete of a missing workspace = %+v, %v", result, err)
	}
	noTrash()
}

func TestMergeOutcomes(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/merge", map[string]string{"shared.txt": "a\nb\nc\n"})
	b := createBranch(t, s, p.Project, "feature", "")

	_, err := s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{Into: "feature"})
	wantCode(t, err, clierr.InvalidArgument)
	_, err = s.Merge(ctx, projectOptions(), p.Project, "missing", MergeOptions{})
	wantCode(t, err, clierr.BranchNotFound)
	up, err := s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{})
	if err != nil || up.Outcome != MergeUpToDate || up.Head != p.Head {
		t.Fatalf("up to date = %+v, %v", up, err)
	}

	putFile(t, filepath.Join(b.Workspace, "feature.txt"), "new\n")
	f1 := commitOn(t, s, p.Project, "feature", "Feature 1")
	// An uncommitted change on the source branch is never merged.
	putFile(t, filepath.Join(b.Workspace, "uncommitted.txt"), "no\n")
	dry, err := s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{DryRun: true})
	if err != nil || dry.Outcome != MergeFastForward || dry.Head != p.Head || branchHead(t, s, p.Project, MainBranch) != p.Head {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if _, err := os.Stat(filepath.Join(p.Workspace, "feature.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run changed the workspace")
	}
	_, err = s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{ExpectedHead: f1.Head})
	wantCode(t, err, clierr.HeadMoved)
	ff, err := s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{ExpectedHead: p.Head})
	if err != nil || ff.Outcome != MergeFastForward || ff.Head != f1.Head || branchHead(t, s, p.Project, MainBranch) != f1.Head {
		t.Fatalf("fast-forward = %+v, %v", ff, err)
	}
	if readFile(t, filepath.Join(p.Workspace, "feature.txt")) != "new\n" {
		t.Fatal("fast-forward did not update the workspace")
	}
	if _, err := os.Stat(filepath.Join(p.Workspace, "uncommitted.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("uncommitted source change was merged")
	}

	// Different files on each side merge cleanly into a merge commit.
	putFile(t, filepath.Join(b.Workspace, "shared.txt"), "a\nb\nc\nfeature\n")
	f2 := commitOn(t, s, p.Project, "feature", "Feature 2")
	putFile(t, filepath.Join(p.Workspace, "main.txt"), "main\n")
	m := commitOn(t, s, p.Project, "", "Main work")
	putFile(t, filepath.Join(p.Workspace, "dirty.txt"), "x\n")
	_, err = s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{})
	wantCode(t, err, clierr.DirtyWorkspace)
	if err := os.Remove(filepath.Join(p.Workspace, "dirty.txt")); err != nil {
		t.Fatal(err)
	}
	merged, err := s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{})
	if err != nil || merged.Outcome != MergeMerged || merged.Previous != m.Head {
		t.Fatalf("clean merge = %+v, %v", merged, err)
	}
	commit, err := s.Executor().ReadCommit(ctx, merged.Head)
	if err != nil || commit.Op != "merge" || commit.Branch != MainBranch || commit.MergedFrom != "feature@"+f2.Head ||
		len(commit.Parents) != 2 || commit.Parents[0] != m.Head || commit.Parents[1] != f2.Head || commit.Subject != "Merge feature into main" {
		t.Fatalf("merge commit = %+v, %v", commit, err)
	}
	if readFile(t, filepath.Join(p.Workspace, "shared.txt")) != "a\nb\nc\nfeature\n" || readFile(t, filepath.Join(p.Workspace, "main.txt")) != "main\n" {
		t.Fatal("merge result not in workspace")
	}
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("workspace not clean after merge: %+v, %v", status, err)
	}

	// Update the branch from main, then --no-ff forces a merge commit.
	back, err := s.Merge(ctx, projectOptions(), p.Project, MainBranch, MergeOptions{Into: "feature"})
	if err != nil || back.Outcome != MergeFastForward || branchHead(t, s, p.Project, "feature") != merged.Head {
		t.Fatalf("main into feature = %+v, %v", back, err)
	}
	putFile(t, filepath.Join(b.Workspace, "late.txt"), "late\n")
	f3 := commitOn(t, s, p.Project, "feature", "Late")
	noff, err := s.Merge(ctx, projectOptions(), p.Project, "feature", MergeOptions{NoFF: true, Message: "Ship late"})
	if err != nil || noff.Outcome != MergeMerged {
		t.Fatalf("no-ff = %+v, %v", noff, err)
	}
	commit, err = s.Executor().ReadCommit(ctx, noff.Head)
	if err != nil || len(commit.Parents) != 2 || commit.Parents[1] != f3.Head || commit.Subject != "Ship late" {
		t.Fatalf("no-ff commit = %+v, %v", commit, err)
	}
}

func setupConflict(t *testing.T, s *Store) (ProjectResult, BranchResult, CommitResult, CommitResult) {
	t.Helper()
	p := createProject(t, s, "apps/conflict", map[string]string{"app.txt": "one\ntwo\nthree\n", "gone.txt": "keep me\n"})
	b := createBranch(t, s, p.Project, "agent/fix", "")
	putFile(t, filepath.Join(b.Workspace, "app.txt"), "one\nAGENT\nthree\n")
	if err := os.Remove(filepath.Join(b.Workspace, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	from := commitOn(t, s, p.Project, "agent/fix", "Agent edit")
	putFile(t, filepath.Join(p.Workspace, "app.txt"), "one\nHUMAN\nthree\n")
	putFile(t, filepath.Join(p.Workspace, "gone.txt"), "edited\n")
	main := commitOn(t, s, p.Project, "", "Human edit")
	return p, b, from, main
}

func TestMergeConflictLifecycle(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p, _, from, main := setupConflict(t, s)

	dry, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{DryRun: true})
	if err != nil || dry.Outcome != MergeConflicted || len(dry.Conflicts) != 2 {
		t.Fatalf("dry conflict = %+v, %v", dry, err)
	}
	if _, err := os.Stat(s.MergeStatePath(p.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run wrote merge state")
	}
	result, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{})
	if err != nil || result.Outcome != MergeConflicted || result.Head != main.Head || branchHead(t, s, p.Project, MainBranch) != main.Head {
		t.Fatalf("conflict = %+v, %v", result, err)
	}
	want := []git.Conflict{{Path: "app.txt", Kind: git.ConflictContent}, {Path: "gone.txt", Kind: git.ConflictModifyDelete}}
	for i, c := range result.Conflicts {
		if c.Path != want[i].Path || c.Kind != want[i].Kind {
			t.Fatalf("conflicts = %+v", result.Conflicts)
		}
	}
	if msg := result.Conflicts[1].Message; strings.Contains(msg, from.Head) || !strings.Contains(msg, "agent/fix") {
		t.Fatalf("conflict message not labelled with branch names: %q", msg)
	}
	text := readFile(t, filepath.Join(p.Workspace, "app.txt"))
	if !strings.Contains(text, "<<<<<<< main\nHUMAN\n||||||| ") || !strings.Contains(text, "=======\nAGENT\n>>>>>>> agent/fix\n") {
		t.Fatalf("conflict markers = %q", text)
	}
	if readFile(t, filepath.Join(p.Workspace, "gone.txt")) != "edited\n" {
		t.Fatal("modify/delete should leave the modified file")
	}

	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || status.Merge == nil || status.Merge.From != "agent/fix" || status.Merge.FromCommit != from.Head ||
		status.Merge.Base != main.Head || strings.Join(status.Unresolved, ",") != "app.txt" {
		t.Fatalf("merging status = %+v, %v", status, err)
	}
	branches, err := s.Branches(ctx, p.Project)
	if err != nil || branches[0].Merging != "agent/fix" {
		t.Fatalf("branch list merging = %+v, %v", branches, err)
	}
	_, err = s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{})
	wantCode(t, err, clierr.MergeInProgress)
	_, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Merge"})
	wantCode(t, err, clierr.UnresolvedConflicts)
	_, err = s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD"})
	wantCode(t, err, clierr.DirtyWorkspace)

	putFile(t, filepath.Join(p.Workspace, "app.txt"), "one\nHUMAN+AGENT\nthree\n")
	if err := os.Remove(filepath.Join(p.Workspace, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	done, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Merge agent/fix into main"})
	if err != nil || done.MergedFrom != "agent/fix" || done.MergedCommit != from.Head {
		t.Fatalf("finish merge = %+v, %v", done, err)
	}
	commit, err := s.Executor().ReadCommit(ctx, done.Head)
	if err != nil || commit.Op != "merge" || len(commit.Parents) != 2 || commit.Parents[0] != main.Head || commit.Parents[1] != from.Head ||
		commit.MergedFrom != "agent/fix@"+from.Head {
		t.Fatalf("merge commit = %+v, %v", commit, err)
	}
	if _, err := os.Stat(s.MergeStatePath(p.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("merge state not removed")
	}
	again, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{})
	if err != nil || again.Outcome != MergeUpToDate {
		t.Fatalf("merge after finishing = %+v, %v", again, err)
	}
	if b, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "agent/fix", BranchDeleteOptions{Confirm: "agent/fix"}); err != nil || !b.Merged {
		t.Fatalf("delete merged branch = %+v, %v", b, err)
	}
}

func TestMergeAbortAndMarkerOverride(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p, _, from, main := setupConflict(t, s)
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	aborted, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true})
	if err != nil || aborted.MergeAborted != "agent/fix" || aborted.NewCommit || branchHead(t, s, p.Project, MainBranch) != main.Head {
		t.Fatalf("abort = %+v, %v", aborted, err)
	}
	if readFile(t, filepath.Join(p.Workspace, "app.txt")) != "one\nHUMAN\nthree\n" {
		t.Fatal("abort did not reset the workspace")
	}
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || status.Merge != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("status after abort = %+v, %v", status, err)
	}

	// --allow-conflict-markers commits the markers on purpose.
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	done, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Keep markers", AllowConflictMarkers: true})
	if err != nil || done.MergedCommit != from.Head {
		t.Fatalf("commit with markers = %+v, %v", done, err)
	}
}

func TestHasConflictMarkers(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"clean", "one\ntwo\n", false},
		{"markdown heading underline", "Install\n=======\n\nRun it.\n", false},
		{"separator only", "a\n=======\nb\n", false},
		{"marker without label", "<<<<<<<\n", false},
		{"full block", "<<<<<<< main\nA\n||||||| base\nO\n=======\nB\n>>>>>>> agent/fix\n", true},
		{"opening left behind", "<<<<<<< main\nA\n", true},
		{"base left behind", "A\n||||||| base\n", true},
		{"closing left behind", "B\n>>>>>>> agent/fix\n", true},
		{"crlf", "<<<<<<< main\r\nA\r\n", true},
	} {
		if got := hasConflictMarkers([]byte(tc.text)); got != tc.want {
			t.Errorf("%s: hasConflictMarkers = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMergeResolvedHeadingUnderlineCommits(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p, _, from, _ := setupConflict(t, s)
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	// Resolved by hand; the kept text has a setext heading underline.
	putFile(t, filepath.Join(p.Workspace, "app.txt"), "Title\n=======\nHUMAN+AGENT\n")
	done, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Merge agent/fix into main"})
	if err != nil || done.MergedCommit != from.Head {
		t.Fatalf("commit resolved merge = %+v, %v", done, err)
	}
}

func TestStaleMergeState(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p, _, _, _ := setupConflict(t, s)
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(s.MergeStatePath(p.Project, MainBranch))
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(p.Workspace, "app.txt"), "resolved\n")
	if _, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Merge"}); err != nil {
		t.Fatal(err)
	}
	// A crash after the CAS leaves the file: the next command removes it.
	putFile(t, s.MergeStatePath(p.Project, MainBranch), string(state))
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || status.Merge != nil {
		t.Fatalf("stale state not cleaned: %+v, %v", status, err)
	}
	if _, err := os.Stat(s.MergeStatePath(p.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale merge state file kept")
	}
	// A state that matches neither the base nor the finished merge can't be
	// trusted; restore --discard still clears it.
	commitOn(t, s, p.Project, "", "Unrelated")
	putFile(t, filepath.Join(p.Workspace, "x.txt"), "x\n")
	commitOn(t, s, p.Project, "", "Another")
	putFile(t, s.MergeStatePath(p.Project, MainBranch), string(state))
	_, err = s.Status(ctx, projectOptions(), p.Project)
	wantCode(t, err, clierr.Internal)
	_, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "x"})
	wantCode(t, err, clierr.Internal)
	if _, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Status(ctx, projectOptions(), p.Project); err != nil {
		t.Fatalf("status after clearing stale state: %v", err)
	}
	putFile(t, s.MergeStatePath(p.Project, MainBranch), "{not json")
	_, err = s.Status(ctx, projectOptions(), p.Project)
	wantCode(t, err, clierr.Internal)
	if _, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true}); err != nil {
		t.Fatalf("restore must clear a corrupt merge state: %v", err)
	}
}

func TestBranchRevisionsAndReachability(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/revs", map[string]string{"a.txt": "main\n"})
	b := createBranch(t, s, p.Project, "side", "")
	putFile(t, filepath.Join(b.Workspace, "a.txt"), "side\n")
	side := commitOn(t, s, p.Project, "side", "Side")
	// A commit that exists only on another branch is readable by SHA from
	// main, and @branch names it directly.
	for _, input := range []CatOptions{{Revision: side.Head[:10]}, {Revision: "@side"}, {Branch: "side", Revision: "HEAD"}} {
		input.MaxBytes = 100
		got, err := s.Cat(ctx, p.Project, "a.txt", input)
		if err != nil || string(got.Data) != "side\n" {
			t.Fatalf("cat %+v = %q, %v", input, got.Data, err)
		}
	}
	got, err := s.Cat(ctx, p.Project, "a.txt", CatOptions{Branch: "side", Revision: "@main", MaxBytes: 100})
	if err != nil || string(got.Data) != "main\n" {
		t.Fatalf("cat @main from side = %q, %v", got.Data, err)
	}
	diff, err := s.Diff(ctx, projectOptions(), p.Project, DiffOptions{Branch: "side", From: "@main", To: "HEAD", Context: 3, MaxBytes: 4096})
	if err != nil || len(diff.Summary.Changes) != 1 {
		t.Fatalf("diff @main..side = %+v, %v", diff, err)
	}
	log, err := s.Log(ctx, p.Project, LogOptions{Branch: "side", Revision: "HEAD", Limit: 10})
	if err != nil || log.Entries[0].Commit.SHA != side.Head || len(log.Entries) != 2 {
		t.Fatalf("log -b side = %+v, %v", log, err)
	}
	// Restore main to the branch's content.
	restored, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "@side"})
	if err != nil || !restored.NewCommit || readFile(t, filepath.Join(p.Workspace, "a.txt")) != "side\n" {
		t.Fatalf("restore @side = %+v, %v", restored, err)
	}
	other := createProject(t, s, "apps/other", map[string]string{"a.txt": "other\n"})
	_, err = s.Cat(ctx, p.Project, "a.txt", CatOptions{Revision: other.Head, MaxBytes: 100})
	wantCode(t, err, clierr.RevisionNotFound)
}

func TestProjectDeleteRemovesAllBranches(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/gone", map[string]string{"a.txt": "a\n"})
	b := createBranch(t, s, p.Project, "g/one", "")
	createBranch(t, s, p.Project, "two", "")
	putFile(t, filepath.Join(b.Workspace, "wip.txt"), "wip\n")
	result, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
	if err != nil || len(result.Branches) != 3 || result.Branches[0].Branch != MainBranch || result.Ref != result.Branches[0].Ref {
		t.Fatalf("delete = %+v, %v", result, err)
	}
	for _, branch := range result.Branches {
		if _, err := os.Stat(branch.Trash); err != nil {
			t.Fatalf("%s not in trash: %v", branch.Branch, err)
		}
		runGit(t, s.Executor(), "rev-parse", branch.Ref)
	}
	if got := runGit(t, s.Executor(), "show", result.Branches[1].Tombstone+":wip.txt"); got != "wip" {
		t.Fatalf("branch tombstone = %q", got)
	}
	if out := runGit(t, s.Executor(), "for-each-ref", "refs/heads/projects/apps/gone/"); out != "" {
		t.Fatalf("branch refs left: %s", out)
	}
	for _, dir := range []string{"branches", "indexes"} {
		if _, err := os.Stat(filepath.Join(s.Root, ".store", dir, "apps", "gone", "_b")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left behind: %v", dir, err)
		}
	}
	again := createProject(t, s, p.Project, nil)
	branches, err := s.Branches(ctx, again.Project)
	if err != nil || len(branches) != 1 {
		t.Fatalf("recreated project branches = %+v, %v", branches, err)
	}
}

func TestConcurrentClashingBranchNames(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/race", map[string]string{"a.txt": "a\n"})
	for round := 0; round < 5; round++ {
		names := []string{"g" + string(rune('a'+round)), "g" + string(rune('a'+round)) + "/x"}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, name := range names {
			wg.Add(1)
			go func(i int, name string) {
				defer wg.Done()
				_, errs[i] = s.CreateBranch(context.Background(), projectOptions(), p.Project, name, BranchCreateOptions{})
			}(i, name)
		}
		wg.Wait()
		ok := 0
		for i, err := range errs {
			if err == nil {
				ok++
				if readFile(t, filepath.Join(s.BranchWorkspace(p.Project, names[i]), "a.txt")) != "a\n" {
					t.Fatalf("round %d: workspace of %s damaged", round, names[i])
				}
			} else if clierr.From(err).Code != clierr.BranchNameConflict {
				t.Fatalf("round %d: %s: %v", round, names[i], err)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d of the clashing names were created: %v", round, ok, errs)
		}
	}
}

// Files ignored only by the app's own .gitignore can still be tracked by a
// branch that drops the rule; merge and restore then refuse rather than
// overwrite the local copy. (The store's rules can't be dropped: see
// TestStoreIgnoreRulesWin.)
func TestMergeAndRestoreKeepIgnoredFiles(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/ignored", map[string]string{"a.txt": "a\n", ".gitignore": "local.json\nvendor/\nnotes\n"})
	b := createBranch(t, s, p.Project, "track-local", "")
	putFile(t, filepath.Join(b.Workspace, ".gitignore"), "vendor/\nnotes\n")
	putFile(t, filepath.Join(b.Workspace, "local.json"), "BRANCH=1\n")
	commitOn(t, s, p.Project, "track-local", "Track local.json")
	putFile(t, filepath.Join(p.Workspace, "local.json"), "MY_SECRET=keep\n")
	before := branchHead(t, s, p.Project, MainBranch)

	for _, input := range []MergeOptions{{DryRun: true}, {}} {
		_, err := s.Merge(ctx, projectOptions(), p.Project, "track-local", input)
		wantCode(t, err, clierr.IgnoredFilesInTheWay)
		if e := clierr.From(err); len(e.Details) != 1 || e.Details[0] != "local.json" {
			t.Fatalf("details = %v", e.Details)
		}
	}
	_, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "@track-local"})
	wantCode(t, err, clierr.IgnoredFilesInTheWay)
	// Main moved on too: the merge is a real merge, checked the same way.
	putFile(t, filepath.Join(p.Workspace, "main.txt"), "main\n")
	commitOn(t, s, p.Project, "", "Main work")
	_, err = s.Merge(ctx, projectOptions(), p.Project, "track-local", MergeOptions{})
	wantCode(t, err, clierr.IgnoredFilesInTheWay)
	if readFile(t, filepath.Join(p.Workspace, "local.json")) != "MY_SECRET=keep\n" || branchHead(t, s, p.Project, MainBranch) == before {
		t.Fatal("ignored file overwritten or main head wrong")
	}
	if _, err := os.Stat(s.MergeStatePath(p.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused merge left merge state")
	}
	// Once the file is moved away, the merge goes through.
	if err := os.Remove(filepath.Join(p.Workspace, "local.json")); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Merge(ctx, projectOptions(), p.Project, "track-local", MergeOptions{}); err != nil || result.Outcome != MergeMerged {
		t.Fatalf("merge after moving the file = %+v, %v", result, err)
	}

	// An ignored folder where the target has a file (vendor), and an ignored
	// file where the target has a folder (notes).
	putFile(t, filepath.Join(b.Workspace, ".gitignore"), "# nothing ignored here\n")
	putFile(t, filepath.Join(b.Workspace, "vendor"), "now a file\n")
	putFile(t, filepath.Join(b.Workspace, "notes/today.txt"), "x\n")
	putFile(t, filepath.Join(p.Workspace, "vendor/dep/index.js"), "dep\n")
	putFile(t, filepath.Join(p.Workspace, "notes"), "local notes\n")
	if status, err := s.Status(ctx, projectOptions(), p.Project); err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("fixture files must be ignored on main: %+v, %v", status, err)
	}
	commitOn(t, s, p.Project, "track-local", "Replace vendor")
	_, err = s.Merge(ctx, projectOptions(), p.Project, "track-local", MergeOptions{})
	wantCode(t, err, clierr.IgnoredFilesInTheWay)
	if e := clierr.From(err); strings.Join(e.Details, ",") != "notes,vendor/dep/index.js" {
		t.Fatalf("folder obstruction details = %v", e.Details)
	}
}

// The store's .store/ignore wins over an app's .gitignore: an app can add
// ignores but never re-include what the store ignores, whether the rule is
// written locally or arrives through a merge.
func TestStoreIgnoreRulesWin(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	// The operator's own rules, on top of the default .env ones.
	putFile(t, s.IgnoreFile, readFile(t, s.IgnoreFile)+"node_modules/\n*.log\n")
	p := createProject(t, s, "apps/rules", map[string]string{"a.txt": "a\n"})
	reinclude := "!.env\n!.env.*\n!node_modules/\n!*.log\n.env.example\nlocal-only.txt\n"
	putFile(t, filepath.Join(p.Workspace, ".gitignore"), reinclude)
	for path, content := range map[string]string{".env": "SECRET=1\n", ".env.local": "x\n", ".env.example": "EXAMPLE=\n",
		"node_modules/dep/index.js": "dep\n", "logs/app.log": "log\n", "local-only.txt": "mine\n", "src/app.js": "app\n"} {
		putFile(t, filepath.Join(p.Workspace, path), content)
	}
	// An unborn nested repository inside the re-included node_modules makes
	// git add fail; staging must skip the folder rather than report it.
	if out, err := exec.Command("git", "init", "-q", filepath.Join(p.Workspace, "node_modules", "dep")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.Remove(s.IndexPath(p.Project)); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil {
		t.Fatal(err)
	}
	var changed []string
	for _, change := range status.Summary.Changes {
		changed = append(changed, change.Path)
	}
	if strings.Join(changed, ",") != ".gitignore,src/app.js" {
		t.Fatalf("staged = %v (the store's ignores must win; the app's own ignores still apply)", changed)
	}

	// Merging a branch that re-includes .env leaves main's secret ignored.
	main2 := createProject(t, s, "apps/merge-rules", map[string]string{"a.txt": "a\n"})
	b := createBranch(t, s, main2.Project, "unignore", "")
	putFile(t, filepath.Join(b.Workspace, ".gitignore"), "!.env\n")
	putFile(t, filepath.Join(b.Workspace, ".env"), "BRANCH=1\n")
	c := commitOn(t, s, main2.Project, "unignore", "Try to track .env")
	if _, err := s.Cat(ctx, main2.Project, ".env", CatOptions{Revision: c.Head, MaxBytes: 100}); clierr.From(err).Code != clierr.PathNotFound {
		t.Fatalf("branch commit tracked .env: %v", err)
	}
	putFile(t, filepath.Join(main2.Workspace, ".env"), "MY_SECRET=keep\n")
	if result, err := s.Merge(ctx, projectOptions(), main2.Project, "unignore", MergeOptions{}); err != nil || result.Outcome != MergeFastForward {
		t.Fatalf("merge = %+v, %v", result, err)
	}
	status, err = s.Status(ctx, projectOptions(), main2.Project)
	if err != nil || len(status.Summary.Changes) != 0 || readFile(t, filepath.Join(main2.Workspace, ".env")) != "MY_SECRET=keep\n" {
		t.Fatalf("after merge: %+v, %v", status, err)
	}
}

func TestManyBranchesInParallel(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/many", map[string]string{"a.txt": "a\n"})
	// There is no branch limit: 120 branches, created 8 at a time, while
	// main keeps moving (branch create doesn't depend on main's head).
	const count, workers = 120, 8
	names := make(chan string)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range names {
				if _, err := s.CreateBranch(ctx, projectOptions(), p.Project, name, BranchCreateOptions{}); err != nil {
					t.Errorf("create %s: %v", name, err)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			putFile(t, filepath.Join(p.Workspace, "a.txt"), fmt.Sprintf("main %d\n", i))
			if _, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "move main"}); err != nil {
				t.Error(err)
			}
		}
	}()
	for i := 0; i < count; i++ {
		names <- fmt.Sprintf("agent-%d/run", i)
	}
	close(names)
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	branches, err := s.Branches(ctx, p.Project)
	if err != nil || len(branches) != count+1 {
		t.Fatalf("branches = %d, %v", len(branches), err)
	}
	// A commit that only the last branch (by name) reaches is found by SHA
	// from main, in one reachability check across all 121 heads.
	last := branches[len(branches)-1].Name
	putFile(t, filepath.Join(s.BranchWorkspace(p.Project, last), "a.txt"), "only here\n")
	only := commitOn(t, s, p.Project, last, "Only on one branch")
	got, err := s.Cat(ctx, p.Project, "a.txt", CatOptions{Revision: only.Head[:12], MaxBytes: 100})
	if err != nil || string(got.Data) != "only here\n" {
		t.Fatalf("cat by SHA = %q, %v", got.Data, err)
	}
	other := createProject(t, s, "apps/many-other", map[string]string{"a.txt": "x\n"})
	_, err = s.Cat(ctx, p.Project, "a.txt", CatOptions{Revision: other.Head, MaxBytes: 100})
	wantCode(t, err, clierr.RevisionNotFound)
}

func TestLongBranchNamesKeepFullDefaultMessages(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/long", map[string]string{"a.txt": "a\n"})
	long := strings.Repeat("a", 63) + "/" + strings.Repeat("b", 63) + "/" + strings.Repeat("c", 63)
	b := createBranch(t, s, p.Project, long, "")
	putFile(t, filepath.Join(b.Workspace, "a.txt"), "long\n")
	commitOn(t, s, p.Project, long, "Long")
	putFile(t, filepath.Join(p.Workspace, "m.txt"), "m\n")
	commitOn(t, s, p.Project, "", "Main")
	result, err := s.Merge(ctx, projectOptions(), p.Project, long, MergeOptions{})
	if err != nil || result.Outcome != MergeMerged {
		t.Fatalf("merge = %+v, %v", result, err)
	}
	commit, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil || commit.Subject != "Merge "+long+" into main" {
		t.Fatalf("subject = %q (%d), %v", commit.Subject, len([]rune(commit.Subject)), err)
	}
	putFile(t, filepath.Join(b.Workspace, "wip.txt"), "wip\n")
	if _, err := s.DeleteBranch(ctx, projectOptions(), p.Project, long, BranchDeleteOptions{Confirm: long}); err != nil {
		t.Fatalf("delete long branch: %v", err)
	}
}

func TestBranchCreationRecord(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/record", map[string]string{"a.txt": "a\n"})
	opts := projectOptions()
	meta := []validate.MetadataEntry{{Key: "ticket", Value: "WB-12"}, {Key: "reason", Value: "region filter for sales"}}
	if _, err := s.CreateBranch(ctx, opts, p.Project, "agent/run-1", BranchCreateOptions{From: "HEAD", Metadata: meta}); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateBranch(ctx, opts, p.Project, "bad-meta", BranchCreateOptions{Metadata: []validate.MetadataEntry{{Key: "bad key", Value: "x"}}})
	wantCode(t, err, clierr.InvalidArgument)
	if _, err := os.Stat(s.BranchWorkspace(p.Project, "bad-meta")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rejected create left a workspace")
	}

	branches, err := s.Branches(ctx, p.Project)
	if err != nil || len(branches) != 2 || branches[0].Created != nil {
		t.Fatalf("branches = %+v, %v", branches, err)
	}
	got := branches[1].Created
	want := &BranchCreation{CreatedAt: opts.Now().UTC(), Actor: "agent:builder-7", Session: "sess_123", From: "HEAD", FromCommit: p.Head,
		Meta: []BranchMeta{{"ticket", "WB-12"}, {"reason", "region filter for sales"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("record = %+v, want %+v", got, want)
	}
	// A record that can't be read hides the details; listing still works.
	putFile(t, s.BranchCreationPath(p.Project, "agent/run-1"), "{not json")
	if branches, err := s.Branches(ctx, p.Project); err != nil || branches[1].Created != nil {
		t.Fatalf("corrupt record = %+v, %v", branches, err)
	}

	// Deleting the branch removes its record and the now-empty group folders.
	if _, err := s.DeleteBranch(ctx, opts, p.Project, "agent/run-1", BranchDeleteOptions{Confirm: "agent/run-1"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"branch-created", "indexes", "branches"} {
		if _, err := os.Stat(filepath.Join(s.Root, ".store", dir, "apps", "record", "_b", "agent")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s/agent left behind: %v", dir, err)
		}
	}
	// A new branch of the same name gets its own record.
	again, err := s.CreateBranch(ctx, Options{Actor: opts.Actor, Now: opts.Now, LockTimeout: opts.LockTimeout}, p.Project, "agent/run-1", BranchCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	record, err := s.readBranchCreation(p.Project, again.Branch)
	if err != nil || record == nil || record.Session != "" || len(record.Meta) != 0 || record.From != "@main" {
		t.Fatalf("recreated record = %+v, %v", record, err)
	}
	// The fixed test clock would reuse the branch delete's deleted-ref name.
	later := opts
	later.Now = func() time.Time { return opts.Now().Add(time.Second) }
	if _, err := s.Delete(ctx, later, p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".store", "branch-created", "apps", "record", "_b")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("project delete left branch records: %v", err)
	}
}
