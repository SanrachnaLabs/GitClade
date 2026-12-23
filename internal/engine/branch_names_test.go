package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// after is projectOptions with a later clock, so that deletions in one test get
// stamps of their own.
func after(seconds int) Options {
	opts := projectOptions()
	opts.Now = func() time.Time { return projectOptions().Now().Add(time.Duration(seconds) * time.Second) }
	return opts
}

func wantCleanStore(t *testing.T, s *Store) {
	t.Helper()
	result, err := s.Verify(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range result.Issues {
		if issue.Severity != SeverityInfo {
			t.Errorf("verify: %s %s %s: %s", issue.Severity, issue.Kind, issue.Subject, issue.Detail)
		}
	}
}

// branchLife takes one branch of a project through everything that stores or
// reads its name. The project has file.txt, and no branch of this name yet.
func branchLife(t *testing.T, s *Store, project, name string, seconds int) {
	t.Helper()
	ctx := context.Background()
	opts := projectOptions()
	must := func(step string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s of %s: %v", step, name, err)
		}
	}
	start, err := s.Changes(ctx, ChangesOptions{AllBranches: true})
	must("changes", err)
	b := createBranch(t, s, project, name, "")
	if want := s.BranchWorkspace(project, name); b.Workspace != want {
		t.Fatalf("workspace = %s", b.Workspace)
	}
	putFile(t, filepath.Join(b.Workspace, "file.txt"), "branch\n")
	status, err := s.StatusBranch(ctx, opts, project, name)
	must("status", err)
	if status.Branch != name || len(status.Summary.Changes) != 1 {
		t.Fatalf("status = %+v", status)
	}
	committed := commitOn(t, s, project, name, "Branch edit")
	commit, err := s.Executor().ReadCommit(ctx, committed.Head)
	must("read commit", err)
	if commit.Branch != name {
		t.Fatalf("Clade-Branch = %q", commit.Branch)
	}

	// Both directions, then a conflict with its state file.
	_, err = s.Merge(ctx, opts, project, name, MergeOptions{NoFF: true})
	must("merge into main", err)
	main, err := s.Executor().ReadCommit(ctx, branchHead(t, s, project, MainBranch))
	must("read merge", err)
	if main.MergedFrom != name+"@"+committed.Head {
		t.Fatalf("Clade-Merged-From = %q", main.MergedFrom)
	}
	_, err = s.Merge(ctx, opts, project, MainBranch, MergeOptions{Into: name})
	must("merge from main", err)
	workspace := s.BranchWorkspace(project, MainBranch)
	putFile(t, filepath.Join(workspace, "file.txt"), "from main\n")
	commitOn(t, s, project, "", "Main edit")
	putFile(t, filepath.Join(b.Workspace, "file.txt"), "from branch\n")
	commitOn(t, s, project, name, "Branch edit 2")
	merged, err := s.Merge(ctx, opts, project, MainBranch, MergeOptions{Into: name})
	must("conflicting merge", err)
	state, err := s.readMergeState(project, name)
	must("read merge state", err)
	if merged.Outcome != MergeConflicted || state == nil || state.From != MainBranch {
		t.Fatalf("merge = %+v, state %+v", merged, state)
	}
	wantCleanStore(t, s)

	// A merge in progress survives a project delete and undelete.
	_, err = s.Delete(ctx, after(seconds), project, DeleteOptions{Confirm: project})
	must("project delete", err)
	deleted, err := s.Deleted(ctx, DeletedOptions{Limit: 10, Prefix: project})
	must("deleted", err)
	found := false
	for _, d := range deleted.Deletions {
		for _, branch := range d.Branches {
			found = found || branch.Branch == name
		}
	}
	if !found {
		t.Fatalf("deleted doesn't list %s: %+v", name, deleted)
	}
	restored, err := s.Undelete(ctx, opts, project, UndeleteOptions{})
	must("undelete", err)
	for _, branch := range restored.Branches {
		if branch.Rebuilt {
			t.Fatalf("%s was rebuilt", branch.Branch)
		}
	}
	if again, err := s.readMergeState(project, name); err != nil || again == nil {
		t.Fatalf("merge state after undelete = %+v, %v", again, err)
	}
	putFile(t, filepath.Join(b.Workspace, "file.txt"), "resolved\n")
	resolved := commitOn(t, s, project, name, "Resolve")
	if resolved.MergedFrom != MainBranch {
		t.Fatalf("resolve = %+v", resolved)
	}

	// Revisions, restore, export and ref.
	log, err := s.Log(ctx, project, LogOptions{Branch: name, Revision: "HEAD", Limit: 5})
	must("log", err)
	if log.Entries[0].Commit.SHA != resolved.Head {
		t.Fatalf("log = %+v", log)
	}
	side := createBranch(t, s, project, "side", "@"+name+"~1")
	if side.Head == resolved.Head {
		t.Fatal("@<branch>~1 gave the head")
	}
	_, err = s.DeleteBranch(ctx, after(seconds+1), project, "side", BranchDeleteOptions{Confirm: "side"})
	must("delete side branch", err)
	_, err = s.Restore(ctx, opts, project, RestoreOptions{Branch: name, Revision: "HEAD~1"})
	must("restore", err)
	if readFile(t, filepath.Join(b.Workspace, "file.txt")) != "from branch\n" {
		t.Fatal("restore did not bring back the file")
	}
	to := filepath.Join(t.TempDir(), "out")
	_, err = s.Export(ctx, project, ExportOptions{Branch: name, To: to}, nil)
	must("export", err)
	if readFile(t, filepath.Join(to, "file.txt")) != "from branch\n" {
		t.Fatal("export wrote the wrong files")
	}
	ref, err := s.Ref(ctx, project, name)
	must("ref", err)
	if got := strings.TrimSpace(runGit(t, s.Executor(), "rev-parse", ref.Ref)); got != ref.Head {
		t.Fatalf("ref %s = %s, want %s", ref.Ref, got, ref.Head)
	}

	_, err = s.DeleteBranch(ctx, after(seconds+2), project, name, BranchDeleteOptions{Confirm: name})
	must("branch delete", err)
	if _, err := os.Lstat(b.Workspace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace still there: %v", err)
	}
	changes, err := s.Changes(ctx, ChangesOptions{Since: start.Cursor, AllBranches: true})
	must("changes since", err)
	seen := ""
	for _, c := range changes.Changes {
		if c.Project == project && c.Branch == "side" && c.Op != opDelete {
			t.Fatalf("side = %+v", c)
		}
		if c.Project == project && c.Branch == name {
			seen = c.Op
		}
	}
	// The branch is gone at both ends, so only main's change is left to report.
	if seen != "" {
		t.Fatalf("changes reports a branch that came and went: %s", seen)
	}
	wantCleanStore(t, s)
}

func TestOddBranchNameFullLife(t *testing.T) {
	t.Parallel()
	const name = "Release/v1.2_x-y"
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/odd", map[string]string{"file.txt": "one\n"})
	branchLife(t, s, p.Project, name, 10)

	// The change feed names it while it lives, and when it goes.
	createBranch(t, s, p.Project, name, "")
	cursor, err := s.Changes(ctx, ChangesOptions{AllBranches: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteBranch(ctx, after(30), p.Project, name, BranchDeleteOptions{Confirm: name})
	if err != nil {
		t.Fatal(err)
	}
	changes, err := s.Changes(ctx, ChangesOptions{Since: cursor.Cursor, AllBranches: true})
	if err != nil || len(changes.Changes) != 1 || changes.Changes[0].Branch != name || changes.Changes[0].Op != opDelete {
		t.Fatalf("changes = %+v, %v", changes, err)
	}

	// A template's branch of this name: fork it and update from it.
	template := createProject(t, s, "templates/odd", map[string]string{"file.txt": "one\n"})
	tb := createBranch(t, s, template.Project, name, "")
	putFile(t, filepath.Join(tb.Workspace, "file.txt"), "one\ntemplate\n")
	commitOn(t, s, template.Project, name, "Template branch")
	if _, err := s.Fork(ctx, projectOptions(), template.Project, "apps/oddfork", ForkOptions{Branch: name}); err != nil {
		t.Fatal(err)
	}
	info, err := s.Info(ctx, "apps/oddfork")
	if err != nil || info.Parent == nil || info.Parent.Branch != name || !strings.HasPrefix(info.ForkedFrom, template.Project+"@") {
		t.Fatalf("info = %+v, %v", info, err)
	}
	createBranch(t, s, "apps/oddfork", name, "")
	putFile(t, filepath.Join(tb.Workspace, "new.txt"), "new\n")
	commitOn(t, s, template.Project, name, "More template")
	update := doUpdate(t, s, "apps/oddfork", UpdateOptions{Branch: name})
	if readFile(t, filepath.Join(update.Workspace, "new.txt")) != "new\n" {
		t.Fatalf("update = %+v", update)
	}
	updated, err := s.Executor().ReadCommit(ctx, update.Head)
	if err != nil || !strings.HasPrefix(updated.UpdatedFrom, template.Project+"@"+name+"@") {
		t.Fatalf("Clade-Updated-From = %q, %v", updated.UpdatedFrom, err)
	}
	wantCleanStore(t, s)
}

// Branches whose names look like clade's files, its _b marker or its stamps.
func TestBranchNamesThatLookLikeClades(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/like", map[string]string{"file.txt": "one\n"})
	createBranch(t, s, p.Project, "a", "")
	others := []string{"a.index/b", "a.json/b", "a.index.lock-x/c", "a.lock-x"}
	for _, name := range others {
		createBranch(t, s, p.Project, name, "")
	}
	seconds := 10
	for _, name := range []string{"b", "_b/main", "x/_b/main", "_b/x/_b", "123/456", "main.json/_b"} {
		branchLife(t, s, p.Project, name, seconds)
		seconds += 10
	}
	branches, err := s.Branches(ctx, p.Project)
	if err != nil || len(branches) != 6 {
		t.Fatalf("branches = %+v, %v", branches, err)
	}
	// The files of a and of the branches beside it live side by side.
	for _, name := range append([]string{"a"}, others...) {
		// Undelete doesn't bring back the index caches; status writes them.
		if _, err := s.StatusBranch(ctx, projectOptions(), p.Project, name); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{s.BranchIndexPath(p.Project, name), s.BranchCreationPath(p.Project, name)} {
			if info, err := os.Stat(path); err != nil || info.IsDir() {
				t.Fatalf("%s of %s: %v", path, name, err)
			}
		}
	}
	// Branch deletes are not project deletions, whatever the branch is called.
	_, projects, err := s.Executor().DeletedCounts(ctx)
	if err != nil || projects != 0 {
		t.Fatalf("deleted projects = %d, %v", projects, err)
	}
	// Deleting a branch leaves no empty folders behind, a _b part included.
	createBranch(t, s, p.Project, "y/_b/z", "")
	if _, err := s.DeleteBranch(ctx, after(100), p.Project, "y/_b/z", BranchDeleteOptions{Confirm: "y/_b/z"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"branches", "indexes", "branch-created", "merges"} {
		dir := filepath.Join(s.Root, ".store", kind, "apps", "like", "_b", "y")
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there", dir)
		}
	}
	wantCleanStore(t, s)
}

// A deleted branch's record is <branch>/<stamp> in the deleted refs. A name
// that goes on from there could never get a record of its own.
func TestBranchNameThatContinuesADeletedRecord(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/stamp", map[string]string{"file.txt": "one\n"})
	createBranch(t, s, p.Project, "g/a", "")
	deleted, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "g/a", BranchDeleteOptions{Confirm: "g/a"})
	if err != nil {
		t.Fatal(err)
	}
	stamp := deleted.Ref[strings.LastIndex(deleted.Ref, "/")+1:]
	for _, name := range []string{"g/a/" + stamp, "g/a/" + stamp + "/more"} {
		_, err := s.CreateBranch(ctx, projectOptions(), p.Project, name, BranchCreateOptions{})
		wantCode(t, err, clierr.BranchNameConflict)
	}
	// Any other number is just a name, and can be deleted again.
	for _, name := range []string{"g/a/1", "g/" + stamp} {
		createBranch(t, s, p.Project, name, "")
		if _, err := s.DeleteBranch(ctx, after(1), p.Project, name, BranchDeleteOptions{Confirm: name}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBranchNamesAtTheLimit(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	p := createProject(t, s, "apps/limit", map[string]string{"file.txt": "one\n"})
	branchLife(t, s, p.Project, strings.Repeat("P", 200), 10)
	branchLife(t, s, p.Project, "aa/"+strings.Repeat("a/", 98)+"a", 20)
}

func TestBranchNamesThatDifferInCapitals(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/case", map[string]string{"file.txt": "one\n"})
	fix := createBranch(t, s, p.Project, "fix", "")
	putFile(t, filepath.Join(fix.Workspace, "file.txt"), "unsaved\n")
	createBranch(t, s, p.Project, "agent/x", "")
	for _, name := range []string{"Fix", "FIX", "Fix/y", "Agent", "Agent/x", "AGENT/y", "agent/X", "agent/X/y", "Main", "MAIN", "Main/x", "main/x", "agent"} {
		_, err := s.CreateBranch(ctx, projectOptions(), p.Project, name, BranchCreateOptions{})
		if err == nil || clierr.From(err).Code != clierr.BranchNameConflict {
			t.Errorf("create %s: %v", name, err)
		}
	}
	createBranch(t, s, p.Project, "agent/y", "")
	createBranch(t, s, p.Project, "agents/Z", "")

	// Selecting a branch is exact, also where the file system ignores case.
	_, err := s.StatusBranch(ctx, projectOptions(), p.Project, "Fix")
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Branch: "Fix", Message: "no"})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Branch: "Fix", Revision: "HEAD", Discard: true})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.DeleteBranch(ctx, projectOptions(), p.Project, "Fix", BranchDeleteOptions{Confirm: "Fix"})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Merge(ctx, projectOptions(), p.Project, "Fix", MergeOptions{})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Ref(ctx, p.Project, "Fix")
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Log(ctx, p.Project, LogOptions{Revision: "@Fix", Limit: 5})
	wantCode(t, err, clierr.BranchNotFound)
	if readFile(t, filepath.Join(fix.Workspace, "file.txt")) != "unsaved\n" {
		t.Fatal("a command for Fix touched the workspace of fix")
	}

	// A deleted branch doesn't count.
	if _, err := s.DeleteBranch(ctx, projectOptions(), p.Project, "fix", BranchDeleteOptions{Confirm: "fix"}); err != nil {
		t.Fatal(err)
	}
	createBranch(t, s, p.Project, "Fix", "")
	wantCleanStore(t, s)
}

// An empty folder left in other capitals is reused by macOS as it was written.
func TestLeftoverFolderInOtherCapitals(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	p := createProject(t, s, "apps/folder", map[string]string{"file.txt": "one\n"})
	for _, kind := range []string{"branches", "indexes", "merges", "branch-created"} {
		if err := os.MkdirAll(filepath.Join(s.Root, ".store", kind, "apps", "folder", "_b", "agent"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".store", "branches", "apps", "folder", "_b", "Agent")); os.IsNotExist(err) {
		t.Skip("this file system tells capitals apart, so the folder isn't reused")
	}
	b := createBranch(t, s, p.Project, "Agent/y", "")
	putFile(t, filepath.Join(b.Workspace, "file.txt"), "two\n")
	commitOn(t, s, p.Project, "Agent/y", "Edit")
	wantCleanStore(t, s)
}

func TestSimultaneousCreatesThatDifferInCapitals(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	p := createProject(t, s, "apps/race", map[string]string{"file.txt": "one\n"})
	for i, pair := range [][2]string{{"race", "Race"}, {"One/x", "one/y"}, {"group", "Group/x"}, {"v_A", "v_a"}} {
		var wg sync.WaitGroup
		var errs [2]error
		for j := range pair {
			j := j // go.mod is at 1.21
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[j] = s.CreateBranch(context.Background(), projectOptions(), p.Project, pair[j], BranchCreateOptions{})
			}()
		}
		wg.Wait()
		failed := errs[0]
		if failed == nil {
			failed = errs[1]
		}
		if (errs[0] == nil) == (errs[1] == nil) || clierr.From(failed).Code != clierr.BranchNameConflict {
			t.Fatalf("round %d, %v: %v and %v", i, pair, errs[0], errs[1])
		}
	}
}

func TestUndeleteRefusesBranchThatDiffersInCapitals(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/back", map[string]string{"file.txt": "one\n"})
	createBranch(t, s, p.Project, "fix", "")
	if _, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	// Only plain git can leave a branch in a project that has no main.
	runGit(t, s.Executor(), "update-ref", s.BranchRef(p.Project, "Fix"), p.Head)
	_, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
	wantCode(t, err, clierr.BranchNameConflict)
	refs := strings.Fields(runGit(t, s.Executor(), "for-each-ref", "--format=%(refname)", "refs/heads/"))
	sort.Strings(refs)
	if len(refs) != 1 {
		t.Fatalf("a refused undelete changed the refs: %v", refs)
	}
}

func TestRolloutConflictBranchThatDiffersInCapitals(t *testing.T) {
	t.Parallel()
	s, template, fork := templateAndFork(t, map[string]string{"file.txt": "one\n"})
	ctx := context.Background()
	createBranch(t, s, fork.Project, "fix", "")
	edit(t, s, fork.Project, "Mine", map[string]string{"file.txt": "mine\n"})
	edit(t, s, template.Project, "Theirs", map[string]string{"file.txt": "theirs\n"})
	report, err := s.Rollout(ctx, projectOptions(), template.Project, RolloutOptions{ConflictsToBranch: "Fix"})
	if err != nil || len(report.Results) != 1 || report.Results[0].Code != string(clierr.BranchNameConflict) {
		t.Fatalf("rollout = %+v, %v", report, err)
	}
}
