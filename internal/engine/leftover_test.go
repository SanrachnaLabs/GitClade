package engine

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// trashed returns the files of that name anywhere in trash, with their content.
func trashed(t *testing.T, s *Store, name string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(filepath.Join(s.Root, ".store", "trash"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == name {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			found = append(found, string(data))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func trashEntries(t *testing.T, s *Store) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.Root, ".store", "trash"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// A folder with no branch may hold the only copy of someone's file.
func TestBranchCreateKeepsALeftoverFolder(t *testing.T) {
	s, p := siteWithEnv(t)
	work := filepath.Join(s.BranchWorkspace(p.Project, "agent/x"), "notes", "work.txt")
	putFile(t, work, "unsaved\n")

	b := createBranch(t, s, p.Project, "agent/x", "")
	if _, err := os.Lstat(filepath.Join(b.Workspace, "notes")); !os.IsNotExist(err) {
		t.Errorf("the new workspace holds the leftover: %v", err)
	}
	if got := trashed(t, s, "work.txt"); len(got) != 1 || got[0] != "unsaved\n" {
		t.Fatalf("work.txt in trash = %q", got)
	}
	// Trash that is no deletion: it lists none, and maintain keeps it for now.
	page, err := s.Deleted(context.Background(), DeletedOptions{Limit: 10})
	if err != nil || len(page.Deletions) != 0 {
		t.Errorf("deletions = %v, %v", page.Deletions, err)
	}
	if _, err := s.Maintain(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := trashed(t, s, "work.txt"); len(got) != 1 {
		t.Errorf("after maintain: work.txt in trash = %q", got)
	}
}

func TestBranchCreateRemovesAnEmptyLeftover(t *testing.T) {
	s, p := siteWithEnv(t)
	if err := os.MkdirAll(filepath.Join(s.BranchWorkspace(p.Project, "agent/x"), "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	createBranch(t, s, p.Project, "agent/x", "")
	if got := trashEntries(t, s); len(got) != 0 {
		t.Errorf("trash = %v", got)
	}
}

func TestBranchCreateFailurePutsTheLeftoverBack(t *testing.T) {
	s, p := siteWithEnv(t)
	work := filepath.Join(s.BranchWorkspace(p.Project, "agent/x"), "work.txt")
	putFile(t, work, "unsaved\n")
	refGit(t, "cat >/dev/null; exit 1", "")
	if _, err := s.CreateBranch(context.Background(), projectOptions(), p.Project, "agent/x", BranchCreateOptions{}); err == nil {
		t.Fatal("the branch was created")
	}
	if data, err := os.ReadFile(work); err != nil || string(data) != "unsaved\n" {
		t.Errorf("leftover = %q, %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(work), "a.txt")); !os.IsNotExist(err) {
		t.Errorf("the new files stayed: %v", err)
	}
	if got := trashEntries(t, s); len(got) != 0 {
		t.Errorf("trash = %v", got)
	}
}

func deletedWithLeftover(t *testing.T) (*Store, ProjectResult, string) {
	t.Helper()
	s, p := siteWithEnv(t)
	divergedBranch(t, s, p.Project)
	if _, err := s.Delete(context.Background(), projectOptions(), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(s.BranchWorkspace(p.Project, "agent/fix"), "work.txt")
	putFile(t, work, "unsaved\n")
	return s, p, work
}

func TestUndeleteKeepsALeftoverFolder(t *testing.T) {
	s, p, _ := deletedWithLeftover(t)
	result, err := s.Undelete(context.Background(), projectOptions(), p.Project, UndeleteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := trashed(t, s, "work.txt"); len(got) != 1 || got[0] != "unsaved\n" {
		t.Fatalf("work.txt in trash = %q", got)
	}
	if len(result.Notes) != 1 {
		t.Errorf("notes = %q", result.Notes)
	}
}

func TestUndeleteFailurePutsTheLeftoverBack(t *testing.T) {
	s, p, work := deletedWithLeftover(t)
	refGit(t, "cat >/dev/null; exit 1", "")
	if _, err := s.Undelete(context.Background(), projectOptions(), p.Project, UndeleteOptions{}); err == nil {
		t.Fatal("undeleted")
	}
	if data, err := os.ReadFile(work); err != nil || string(data) != "unsaved\n" {
		t.Errorf("leftover = %q, %v", data, err)
	}
}
