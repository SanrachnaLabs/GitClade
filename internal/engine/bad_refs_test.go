package engine

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// badRefs are names only plain git can give a ref under clade's prefixes. (Git
// itself refuses a space.)
var badRefs = []string{
	"refs/clade/deleted/apps/x/_b/a@b/1",
	"refs/clade/deleted/apps/x/_b/main/nostamp",
	"refs/heads/projects/Bad_Project/_b/main",
	"refs/heads/projects/apps/café/_b/main",
	"refs/heads/projects/apps/loose",
	"refs/heads/projects/apps/x/_b/-dash",
	"refs/heads/projects/apps/x/_b/HEAD",
	"refs/heads/projects/apps/x/_b/a@b",
	"refs/heads/projects/apps/x/_b/café",
	"refs/heads/projects/apps/x/_b/grp/a+b",
}

func badRefStore(t *testing.T) (*Store, ProjectResult) {
	t.Helper()
	s := projectStore(t)
	p := createProject(t, s, "apps/x", map[string]string{"file.txt": "one\n"})
	createBranch(t, s, p.Project, "good", "")
	for _, ref := range badRefs {
		runGit(t, s.Executor(), "update-ref", ref, p.Head)
	}
	return s, p
}

func badRefIssues(t *testing.T, s *Store) []string {
	t.Helper()
	result, err := s.Verify(context.Background(), false)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	var got []string
	for _, issue := range result.Issues {
		if issue.Kind == "bad_ref" {
			if issue.Severity != SeverityError || !strings.Contains(issue.Detail, "update-ref") {
				t.Errorf("issue = %+v", issue)
			}
			got = append(got, issue.Subject)
		} else if issue.Severity != SeverityInfo {
			t.Errorf("verify also found %+v", issue)
		}
	}
	sort.Strings(got)
	return got
}

func TestBadRefsDoNotBreakListings(t *testing.T) {
	t.Parallel()
	s, p := badRefStore(t)
	ctx := context.Background()
	page, err := s.List(ctx, ListOptions{Limit: 10})
	if err != nil || len(page.Projects) != 1 || page.Projects[0].Project != p.Project || page.Projects[0].Branches != 2 {
		t.Fatalf("list = %+v, %v", page, err)
	}
	info, err := s.Info(ctx, p.Project)
	if err != nil || len(info.Branches) != 2 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	branches, err := s.Branches(ctx, p.Project)
	if err != nil || len(branches) != 2 {
		t.Fatalf("branch list = %+v, %v", branches, err)
	}
	stats, err := s.Stats(ctx)
	if err != nil || stats.Projects != 1 || stats.Branches != 2 || stats.DeletedBranches != 0 || stats.DeletedProjects != 0 {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
	if got := badRefIssues(t, s); strings.Join(got, " ") != strings.Join(badRefs, " ") {
		t.Fatalf("verify reports %q, want %q", got, badRefs)
	}
	deleted, err := s.Deleted(ctx, DeletedOptions{Limit: 10})
	if err != nil || len(deleted.Deletions) != 0 {
		t.Fatalf("deleted = %+v, %v", deleted, err)
	}
	cursor, err := s.Changes(ctx, ChangesOptions{AllBranches: true})
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, s.Executor(), "update-ref", "refs/heads/projects/apps/x/_b/new@one", p.Head)
	runGit(t, s.Executor(), "update-ref", "-d", "refs/heads/projects/apps/x/_b/a@b")
	changes, err := s.Changes(ctx, ChangesOptions{Since: cursor.Cursor, AllBranches: true})
	if err != nil || len(changes.Changes) != 0 {
		t.Fatalf("changes = %+v, %v", changes, err)
	}
}

// Maintain keeps what a ref clade can't read points at.
func TestMaintainKeepsBadRefs(t *testing.T) {
	t.Parallel()
	s, p := badRefStore(t)
	tree := strings.TrimSpace(runGit(t, s.Executor(), "rev-parse", p.Head+"^{tree}"))
	// Named here, because git can't work out a name on every machine.
	commitTree := func(message string) string {
		return strings.TrimSpace(runGit(t, s.Executor(), "-c", "user.name=test", "-c", "user.email=test@example.invalid",
			"commit-tree", "-m", message, tree))
	}
	only := commitTree("only here")
	runGit(t, s.Executor(), "update-ref", "refs/heads/projects/apps/x/_b/only@here", only)
	// The control: no ref points at this one, so maintain removes it.
	loose := commitTree("nowhere")
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, sha := range []string{only, loose} {
		if err := os.Chtimes(filepath.Join(s.GitDir, "objects", sha[:2], sha[2:]), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Maintain(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	runGit(t, s.Executor(), "cat-file", "-e", only)
	if _, err := s.Executor().Run(context.Background(), []string{"cat-file", "-e", loose}, git.RunOptions{ReadOnly: true}); err == nil {
		t.Fatal("maintain pruned nothing, so this test shows nothing")
	}
}

func TestNewBranchMayNotClashWithABadRef(t *testing.T) {
	t.Parallel()
	s, p := badRefStore(t)
	for _, name := range []string{"grp", "Grp/c"} {
		_, err := s.CreateBranch(context.Background(), projectOptions(), p.Project, name, BranchCreateOptions{})
		wantCode(t, err, clierr.BranchNameConflict)
	}
	createBranch(t, s, p.Project, "grp/c", "")
}

// A project delete leaves the refs it can't read, says so, and deletes no
// folder that could hold the work of one.
func TestDeleteSaysWhichRefsStay(t *testing.T) {
	t.Parallel()
	s, p := badRefStore(t)
	ctx := context.Background()
	// A branch renamed with plain git leaves its workspace under the old name.
	b := createBranch(t, s, p.Project, "renamed", "")
	putFile(t, filepath.Join(b.Workspace, "file.txt"), "unsaved\n")
	runGit(t, s.Executor(), "update-ref", s.BranchRef(p.Project, "renamed@old"), b.Head)
	runGit(t, s.Executor(), "update-ref", "-d", s.BranchRef(p.Project, "renamed"))
	result, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(result.Notes, "\n")
	for _, name := range []string{"a@b", "café", "grp/a+b", "renamed@old"} {
		if !strings.Contains(notes, s.BranchRef(p.Project, name)) {
			t.Errorf("notes don't name %s:\n%s", name, notes)
		}
		runGit(t, s.Executor(), "rev-parse", "--verify", s.BranchRef(p.Project, name))
	}
	var kept []string
	_ = filepath.Walk(filepath.Join(s.Root, ".store"), func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(filepath.ToSlash(path), "renamed/file.txt") {
			kept = append(kept, path)
		}
		return nil
	})
	if len(kept) != 1 || readFile(t, kept[0]) != "unsaved\n" || !strings.Contains(notes, "trash") {
		t.Fatalf("the workspace of renamed: %v, notes:\n%s", kept, notes)
	}
	if _, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, kept[0]) != "unsaved\n" {
		t.Fatal("undelete removed the kept folder")
	}
}

// Plain git can make two branches that differ only in capitals.
func TestRefsThatDifferInCapitals(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/two", map[string]string{"file.txt": "one\n"})
	createBranch(t, s, p.Project, "fix", "")
	runGit(t, s.Executor(), "update-ref", s.BranchRef(p.Project, "Fix"), p.Head)
	result, err := s.Verify(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, issue := range result.Issues {
		found = found || issue.Kind == "bad_ref" && strings.HasSuffix(issue.Subject, "/_b/fix") && strings.Contains(issue.Detail, "Fix")
	}
	if !found {
		t.Fatalf("issues = %+v", result.Issues)
	}
	_, err = s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
	wantCode(t, err, clierr.BranchNameConflict)
}
