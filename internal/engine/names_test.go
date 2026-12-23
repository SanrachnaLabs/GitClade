package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The file of one branch must never be where the folder of another goes.
func TestPerBranchFilesNeverClashWithFolders(t *testing.T) {
	t.Parallel()
	s := storeAt("/store")
	for name, path := range map[string]func(project, branch string) string{
		"index": s.BranchIndexPath, "creation record": s.BranchCreationPath, "merge state": s.MergeStatePath,
		"lock": s.branchLockPath,
	} {
		file := path("apps/x", "a")
		for _, other := range []string{"a.index/b", "a.json/b"} {
			if folder := filepath.Dir(path("apps/x", other)); strings.EqualFold(folder, file) {
				t.Errorf("%s of branch a is %s, the folder that %s needs", name, file, other)
			}
		}
	}
}

// longProject is a project ID of 255 bytes and longBranch a branch name of 200.
var (
	longProject = "apps/" + strings.Repeat("a", 63) + "/" + strings.Repeat("b", 63) + "/" + strings.Repeat("c", 63) + "/" + strings.Repeat("d", 58)
	longBranch  = strings.Repeat("e", 63) + "/" + strings.Repeat("f", 63) + "/" + strings.Repeat("g", 63) + "/" + strings.Repeat("h", 8)
)

func TestTrashNamesAlwaysFit(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	if len(longProject) != 255 || len(longBranch) != 200 {
		t.Fatalf("lengths = %d, %d", len(longProject), len(longBranch))
	}
	p := createProject(t, s, longProject, map[string]string{"file": "one\n"})
	b := createBranch(t, s, p.Project, longBranch, "")
	putFile(t, filepath.Join(b.Workspace, ".env"), "only copy\n")
	deleted, err := s.DeleteBranch(ctx, projectOptions(), p.Project, longBranch, BranchDeleteOptions{Confirm: longBranch})
	if err != nil {
		t.Fatalf("branch delete: %v", err)
	}
	if readFile(t, filepath.Join(deleted.Trash, ".env")) != "only copy\n" {
		t.Fatalf("trash = %s", deleted.Trash)
	}
	b = createBranch(t, s, p.Project, longBranch, "")
	putFile(t, filepath.Join(b.Workspace, ".env"), "only copy\n")
	later := projectOptions() // a stamp of its own, as the fixed clock would repeat the last
	later.Now = func() time.Time { return projectOptions().Now().Add(time.Second) }
	if _, err := s.Delete(ctx, later, p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatalf("project delete: %v", err)
	}
	restored, err := s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
	if err != nil {
		t.Fatalf("undelete: %v", err)
	}
	for _, branch := range restored.Branches {
		if branch.Rebuilt {
			t.Fatalf("%s was rebuilt: undelete didn't find the trash copy", branch.Branch)
		}
	}
	if readFile(t, filepath.Join(b.Workspace, ".env")) != "only copy\n" {
		t.Fatal(".env did not come back")
	}
}

// A file among the merge states or creation records that clade doesn't read,
// such as one under a name an earlier build used, is reported, never ignored.
func TestVerifyReportsUnknownBranchFiles(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	p := createProject(t, s, "apps/old", map[string]string{"file": "one\n"})
	createBranch(t, s, p.Project, "a", "")
	want := []string{".store/branch-created/apps/old/_b/a.json", ".store/merges/apps/old/_b/a.json"}
	for _, path := range want {
		full := filepath.Join(s.Root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		putFile(t, full, `{"from":"main","fromCommit":"`+p.Head+`","base":"`+p.Head+`"}`)
	}
	result, err := s.Verify(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, issue := range result.Issues {
		if issue.Kind == "unknown_file" && issue.Severity == SeverityWarning {
			got = append(got, issue.Subject)
		}
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("unknown files = %v, want %v; all issues %+v", got, want, result.Issues)
	}
}
