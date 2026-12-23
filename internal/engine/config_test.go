package engine

// <root>/.store/config: the largest file and the days in trash.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func writeStoreConfig(t *testing.T, s *Store, content string) {
	t.Helper()
	putFile(t, filepath.Join(s.Root, ".store", "config"), content)
}

// configStore has apps/x, whose workspace holds one small file.
func configStore(t *testing.T) (*Store, string) {
	t.Helper()
	s := projectStore(t)
	workspace := s.WorkspacePath("apps/x")
	putFile(t, filepath.Join(workspace, "small"), "small\n")
	if _, err := s.Create(context.Background(), projectOptions(), "apps/x", CreateOptions{Message: "start", Adopt: true}); err != nil {
		t.Fatal(err)
	}
	return s, workspace
}

func commitSized(t *testing.T, s *Store, name string, size int64) error {
	t.Helper()
	path := filepath.Join(s.WorkspacePath("apps/x"), name)
	putFile(t, path, "")
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
	_, err := s.Commit(context.Background(), projectOptions(), "apps/x", CommitOptions{Message: name})
	return err
}

func wantTooLarge(t *testing.T, err error, limit string) {
	t.Helper()
	wantCode(t, err, clierr.FileTooLarge)
	e := clierr.From(err)
	if e.Message != "files are over the "+limit+" limit" {
		t.Errorf("message = %q, want the limit %s", e.Message, limit)
	}
	if hint := e.Hints[0].Text; !strings.Contains(hint, ".gitignore") || !strings.Contains(hint, "limits.maxFileSize") {
		t.Errorf("hint = %q", hint)
	}
}

func TestDefaultFileSizeIs100MiB(t *testing.T) {
	t.Parallel()
	s, _ := configStore(t)
	if err := commitSized(t, s, "at-limit", 100<<20); err != nil {
		t.Fatalf("a file of 100 MiB: %v", err)
	}
	wantTooLarge(t, commitSized(t, s, "over", 100<<20+1), "100 MiB")
}

func TestConfigSetsFileSize(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		value, shown string
		limit        int64
	}{
		{"1500", "1500 bytes", 1500},
		{"2k", "2 KiB", 2 << 10},
		{"3K", "3 KiB", 3 << 10},
		{"1m", "1 MiB", 1 << 20},
		{"1025k", "1025 KiB", 1025 << 10},
		// Over the default: the setting raises the limit too.
		{"1g", "", 101 << 20},
	} {
		test := test
		t.Run(test.value, func(t *testing.T) {
			t.Parallel()
			s, workspace := configStore(t)
			writeStoreConfig(t, s, "# the largest file\n[limits]\n\tmaxFileSize = "+test.value+"\n")
			if err := commitSized(t, s, "at-limit", test.limit); err != nil {
				t.Fatalf("a file at the limit: %v", err)
			}
			if test.shown == "" {
				return
			}
			wantTooLarge(t, commitSized(t, s, "over", test.limit+1), test.shown)
			if readFile(t, filepath.Join(workspace, "small")) != "small\n" {
				t.Error("the workspace changed")
			}
		})
	}
}

func TestBadConfig(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, content string
		want          []string
	}{
		{"size", "[limits]\nmaxFileSize = lots\n", []string{"limits.maxFileSize", `"lots"`}},
		{"size zero", "[limits]\nmaxFileSize = 0\n", []string{"limits.maxFileSize"}},
		{"size overflow", "[limits]\nmaxFileSize = 9999999999999g\n", []string{"limits.maxFileSize"}},
		{"size without value", "[limits]\nmaxFileSize\n", []string{"limits.maxFileSize"}},
		{"days", "[trash]\nkeepDays = -1\n", []string{"trash.keepDays", `"-1"`}},
		{"days word", "[trash]\nkeepDays = week\n", []string{"trash.keepDays"}},
		{"unknown key", "[trash]\nkeepDay = 3\n", []string{"trash.keepday"}},
		{"include", "[include]\npath = other\n", []string{"include.path"}},
		{"syntax", "[limits\nmaxFileSize = 1m\n", []string{"line 1"}},
		{"unreadable", "", nil},
	} {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s, workspace := configStore(t)
			if test.name == "unreadable" {
				if err := os.Mkdir(filepath.Join(s.Root, ".store", "config"), 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				writeStoreConfig(t, s, test.content)
			}
			check := func(err error) {
				t.Helper()
				wantCode(t, err, "INVALID_CONFIG")
				e := clierr.From(err)
				for _, want := range append(test.want, ".store/config") {
					if !strings.Contains(e.Message, want) {
						t.Errorf("message = %q, want %q", e.Message, want)
					}
				}
				if len(e.Hints) == 0 || !strings.Contains(e.Hints[0].Text, "limits.maxFileSize") || !strings.Contains(e.Hints[0].Text, "trash.keepDays") {
					t.Errorf("hints don't name the valid keys: %v", e.Hints)
				}
			}
			head := branchHead(t, s, "apps/x", "main")
			putFile(t, filepath.Join(workspace, "new"), "new\n")
			_, err := s.Commit(context.Background(), projectOptions(), "apps/x", CommitOptions{Message: "new"})
			check(err)
			if branchHead(t, s, "apps/x", "main") != head {
				t.Error("a refused commit moved the branch")
			}

			// maintain deletes nothing, however old.
			var old []string
			for _, dir := range []string{"trash", "tmp"} {
				path := filepath.Join(s.Root, ".store", dir, "old")
				putFile(t, filepath.Join(path, "file"), "x")
				then := time.Now().Add(-365 * 24 * time.Hour)
				for _, p := range []string{filepath.Join(path, "file"), path} {
					if err := os.Chtimes(p, then, then); err != nil {
						t.Fatal(err)
					}
				}
				old = append(old, path)
			}
			_, err = s.Maintain(context.Background(), false)
			check(err)
			for _, path := range old {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("maintain removed %s: %v", path, err)
				}
			}
		})
	}
}

// trashEntry makes a trash entry that was last changed so many days ago.
func trashEntry(t *testing.T, s *Store, name string, days int) string {
	t.Helper()
	path := filepath.Join(s.Root, ".store", "trash", name)
	putFile(t, filepath.Join(path, "file"), name)
	then := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	for _, p := range []string{filepath.Join(path, "file"), path} {
		if err := os.Chtimes(p, then, then); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestConfigSetsDaysInTrash(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, content string
		kept, gone    []int
	}{
		{"default", "", []int{6}, []int{8}},
		{"longer", "[trash]\nkeepDays = 30\n", []int{8, 29}, []int{31}},
		{"shorter", "[trash]\nkeepDays = 1\n", []int{0}, []int{2}},
		// -1: dated in the future, as unpacked files can be.
		{"zero", "[trash]\nkeepDays = 0\n", nil, []int{0, -3}},
		{"huge", "[trash]\nkeepDays = 1000000000\n", []int{10000}, nil},
	} {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s := projectStore(t)
			if test.content != "" {
				writeStoreConfig(t, s, test.content)
			}
			var kept, gone []string
			for _, days := range test.kept {
				kept = append(kept, trashEntry(t, s, "kept"+strings.Repeat("x", len(kept)), days))
			}
			for _, days := range test.gone {
				gone = append(gone, trashEntry(t, s, "gone"+strings.Repeat("x", len(gone)), days))
			}
			result, err := s.Maintain(context.Background(), false)
			if err != nil || result.TrashRemoved != len(gone) {
				t.Fatalf("removed %d, %v; want %d", result.TrashRemoved, err, len(gone))
			}
			for _, path := range kept {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("removed %s", path)
				}
			}
		})
	}
}

// With no days in trash, a delete or undelete that is still running must keep
// what it may have to put back.
func TestMaintainLeavesTrashInUse(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"delete", "branch delete", "undelete"} {
		what := what
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s, workspace := configStore(t)
			writeStoreConfig(t, s, "[trash]\nkeepDays = 0\n")
			putFile(t, filepath.Join(s.Root, "apps", "x", ".gitignore"), "secret\n")
			if _, err := s.Commit(ctx, projectOptions(), "apps/x", CommitOptions{Message: "ignore"}); err != nil {
				t.Fatal(err)
			}
			ran := false
			maintain := func() {
				ran = true
				result, err := s.Maintain(ctx, false)
				if err != nil || result.TrashRemoved != 0 {
					t.Errorf("maintain during %s removed %d entries, %v", what, result.TrashRemoved, err)
				}
			}
			var err error
			switch what {
			case "delete":
				putFile(t, filepath.Join(workspace, "secret"), "ignored")
				s.beforeDeleteRefs = maintain
				_, err = s.Delete(ctx, projectOptions(), "apps/x", DeleteOptions{Confirm: "apps/x"})
			case "branch delete":
				created := createBranch(t, s, "apps/x", "side", "")
				putFile(t, filepath.Join(created.Workspace, "secret"), "ignored")
				s.beforeDeleteRefs = maintain
				_, err = s.DeleteBranch(ctx, projectOptions(), "apps/x", "side", BranchDeleteOptions{Confirm: "side"})
			case "undelete":
				putFile(t, filepath.Join(workspace, "secret"), "ignored")
				if _, err := s.Delete(ctx, projectOptions(), "apps/x", DeleteOptions{Confirm: "apps/x"}); err != nil {
					t.Fatal(err)
				}
				s.beforeUndeleteRefs = maintain
				_, err = s.Undelete(ctx, projectOptions(), "apps/x", UndeleteOptions{})
			}
			if err != nil || !ran {
				t.Fatalf("%s: ran %v, %v", what, ran, err)
			}
			// Once the command is done, the next run removes what is left.
			if _, err := s.Maintain(ctx, false); err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(filepath.Join(s.Root, ".store", "trash")); err != nil || len(entries) != 0 {
				t.Errorf("trash = %v, %v", entries, err)
			}
		})
	}
}

// A folder with no branch that create or undelete set aside must stay in trash
// until the command is over: it goes back if the command fails.
func TestMaintainLeavesLeftoverFolderInUse(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"create", "failed create", "undelete"} {
		what := what
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s, _ := configStore(t)
			writeStoreConfig(t, s, "[trash]\nkeepDays = 0\n")
			if what == "undelete" {
				createBranch(t, s, "apps/x", "side", "")
				if _, err := s.Delete(ctx, projectOptions(), "apps/x", DeleteOptions{Confirm: "apps/x"}); err != nil {
					t.Fatal(err)
				}
			}
			first := ""
			if what == "failed create" {
				first = mainHead(t, s, "apps/x")
				edit(t, s, "apps/x", "more", map[string]string{"small": "more\n"})
			}
			leftover := filepath.Join(s.BranchWorkspace("apps/x", "side"), "only-copy")
			putFile(t, leftover, "mine\n")
			ran := false
			maintain := func() {
				ran = true
				result, err := s.Maintain(ctx, false)
				if err != nil || result.TrashRemoved != 0 {
					t.Errorf("maintain during %s removed %d entries, %v", what, result.TrashRemoved, err)
				}
			}
			// The ref of a new branch is written after the folder was set aside.
			observed := git.WithInvocationObserver(ctx, func(args []string) {
				if ran || !strings.Contains(strings.Join(args, " "), "update-ref -m clade branch-create ") {
					return
				}
				maintain()
				if what == "failed create" { // someone else made the ref
					runGit(t, s.Executor(), "update-ref", s.BranchRef("apps/x", "side"), first)
				}
			})
			var err error
			if what == "undelete" {
				s.beforeUndeleteRefs = maintain
				_, err = s.Undelete(ctx, projectOptions(), "apps/x", UndeleteOptions{})
			} else {
				_, err = s.CreateBranch(observed, projectOptions(), "apps/x", "side", BranchCreateOptions{})
			}
			if failed := what == "failed create"; !ran || failed != (err != nil) {
				t.Fatalf("%s: ran %v, %v", what, ran, err)
			}
			if what == "failed create" {
				if got := readFile(t, leftover); got != "mine\n" {
					t.Fatalf("put back = %q", got)
				}
			}
			// Once the command is done, the next run removes what is left.
			if _, err := s.Maintain(ctx, false); err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(filepath.Join(s.Root, ".store", "trash")); err != nil || len(entries) != 0 {
				t.Errorf("trash = %v, %v", entries, err)
			}
		})
	}
}

// The file is read by git once in a command, and again only when it changes.
func TestConfigCostsAtMostOneGitProcess(t *testing.T) {
	t.Parallel()
	s, workspace := configStore(t)
	count := func(message string) int {
		t.Helper()
		parsed := 0
		ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
			if len(args) > 0 && args[0] == "config" {
				parsed++
			}
		})
		putFile(t, filepath.Join(workspace, message), message)
		if _, err := s.Commit(ctx, projectOptions(), "apps/x", CommitOptions{Message: message}); err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	if n := count("none"); n != 0 {
		t.Errorf("without a file: %d git config processes", n)
	}
	writeStoreConfig(t, s, "[limits]\nmaxFileSize = 1m\n")
	if first, second := count("first"), count("second"); first != 1 || second != 0 {
		t.Errorf("git config processes: %d, then %d; want 1, then 0", first, second)
	}
	writeStoreConfig(t, s, "[limits]\nmaxFileSize = 2m\n")
	if n := count("changed"); n != 1 {
		t.Errorf("after an edit: %d git config processes", n)
	}
}

// Lowering the limit must not block a project that already has a bigger file.
func TestLoweredFileSizeKeepsCommittedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, workspace := configStore(t)
	if err := commitSized(t, s, "big", 3000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBranch(ctx, projectOptions(), "apps/x", "side", BranchCreateOptions{}); err != nil {
		t.Fatal(err)
	}
	side := s.BranchWorkspace("apps/x", "side")
	putFile(t, filepath.Join(side, "other-big"), strings.Repeat("o", 4000))
	putFile(t, filepath.Join(side, "small"), "side\n")
	if _, err := s.Commit(ctx, projectOptions(), "apps/x", CommitOptions{Branch: "side", Message: "side"}); err != nil {
		t.Fatal(err)
	}
	writeStoreConfig(t, s, "[limits]\n\tmaxFileSize = 1k\n")

	putFile(t, filepath.Join(workspace, "small"), "main\n")
	if err := os.Rename(filepath.Join(workspace, "big"), filepath.Join(workspace, "renamed")); err != nil {
		t.Fatal(err)
	}
	if err := commitSized(t, s, "tiny", 1); err != nil {
		t.Fatalf("commit next to a committed big file: %v", err)
	}
	// A merge that stops at a conflict stages the other side's big file.
	merged, err := s.Merge(ctx, projectOptions(), "apps/x", "side", MergeOptions{Message: "merge"})
	if err != nil || merged.Outcome != MergeConflicted {
		t.Fatalf("merge: %+v, %v", merged, err)
	}
	putFile(t, filepath.Join(workspace, "small"), "both\n")
	if err := commitSized(t, s, "tiny", 2); err != nil {
		t.Fatalf("commit of the merge: %v", err)
	}
	// Changed content is new content.
	wantTooLarge(t, commitSized(t, s, "renamed", 2999), "1 KiB")
	if err := os.Remove(filepath.Join(workspace, "renamed")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete(ctx, projectOptions(), "apps/x", DeleteOptions{Confirm: "apps/x"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
}
