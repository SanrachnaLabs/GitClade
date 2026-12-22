package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func treeFileList(t *testing.T, s *Store, commit string) []string {
	t.Helper()
	return strings.Split(runGit(t, s.Executor(), "ls-tree", "-r", "--name-only", commit), "\n")
}

func wantTracked(t *testing.T, s *Store, commit, path string, want bool) {
	t.Helper()
	got := false
	for _, file := range treeFileList(t, s, commit) {
		got = got || file == path
	}
	if got != want {
		t.Fatalf("%s in commit = %v, want %v; files = %q", path, got, want, treeFileList(t, s, commit))
	}
}

func statusOf(t *testing.T, s *Store, project string) StatusResult {
	t.Helper()
	result, err := s.Status(context.Background(), projectOptions(), project)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return result
}

func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// A command that only looks must not make git treat a file as tracked (01 §7).
func TestIgnoreRuleAppliesToFilesSeenBefore(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	p := createProject(t, s, "apps/leak", map[string]string{"app.txt": "a\n"})
	secret := filepath.Join(p.Workspace, "secrets/k")
	putFile(t, secret, "key\n")
	if got := statusOf(t, s, p.Project); len(got.Summary.Changes) != 1 {
		t.Fatalf("status before the rule = %+v", got.Summary)
	}
	putFile(t, filepath.Join(p.Workspace, ".gitignore"), "secrets/\n")
	result := commitOn(t, s, p.Project, "", "Add ignore rule")
	wantTracked(t, s, result.Head, "secrets/k", false)
	if readFile(t, secret) != "key\n" {
		t.Fatal("ignored file changed on disk")
	}
}

// The hint of a refused commit says to ignore the file: doing so must work.
func TestIgnoringARefusedFileUnblocksTheWorkspace(t *testing.T) {
	cases := []struct {
		name, path string
		code       clierr.Code
		make       func(t *testing.T, s *Store, workspace string)
	}{
		{"symlink", "link", clierr.SymlinkNotAllowed, func(t *testing.T, _ *Store, workspace string) {
			if err := os.Symlink("/outside", filepath.Join(workspace, "link")); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversized", "big", clierr.FileTooLarge, func(t *testing.T, s *Store, workspace string) {
			s.stagingLimits = &stageLimits{files: MaxFiles, bytes: 16}
			putFile(t, filepath.Join(workspace, "big"), strings.Repeat("x", 64))
		}},
		{"nested repository", "sub", clierr.NestedRepository, func(t *testing.T, s *Store, workspace string) {
			sub := filepath.Join(workspace, "sub")
			runGit(t, git.New(git.Config{Root: s.Root}), "init", "--", sub)
			runGit(t, git.New(git.Config{Root: s.Root}), "-C", sub, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "inner")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := projectStore(t)
			ctx := context.Background()
			p := createProject(t, s, "apps/refused", map[string]string{"app.txt": "a\n"})
			tc.make(t, s, p.Workspace)
			_, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Refused"})
			wantCode(t, err, tc.code)
			putFile(t, filepath.Join(p.Workspace, ".gitignore"), tc.path+"\n")
			statusOf(t, s, p.Project)
			result := commitOn(t, s, p.Project, "", "Ignore it")
			wantTracked(t, s, result.Head, tc.path, false)
			putFile(t, filepath.Join(p.Workspace, "app.txt"), "changed\n")
			if _, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true}); err != nil {
				t.Fatalf("restore --discard: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(p.Workspace, tc.path)); err != nil {
				t.Fatalf("ignored %s is gone: %v", tc.path, err)
			}
		})
	}
}

func TestHeadFileMatchedByGitignoreStaysTracked(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	p := createProject(t, s, "apps/tracked", map[string]string{"x.gen": "1\n"})
	edit(t, s, p.Project, "Ignore generated files", map[string]string{".gitignore": "*.gen\n"})
	path := filepath.Join(p.Workspace, "x.gen")

	result := edit(t, s, p.Project, "Edit it", map[string]string{"x.gen": "2\n"})
	if got := runGit(t, s.Executor(), "show", result.Head+":x.gen"); got != "2" {
		t.Fatalf("committed %q", got)
	}
	removeFile(t, path)
	if got := statusOf(t, s, p.Project); len(got.Summary.Changes) != 1 || got.Summary.Changes[0].Status != "D" {
		t.Fatalf("status with the file deleted = %+v", got.Summary)
	}
	putFile(t, path, "2\n")
	if got := statusOf(t, s, p.Project); len(got.Summary.Changes) != 0 {
		t.Fatalf("status with the file back = %+v", got.Summary)
	}
}

// generatedMerge starts a merge of a branch that tracks x.gen, which its
// .gitignore matches, into main. It conflicts on app.txt. main tracks own.gen,
// which the same rule matches.
func generatedMerge(t *testing.T) (*Store, ProjectResult) {
	t.Helper()
	s := projectStore(t)
	p := createProject(t, s, "apps/merge", map[string]string{"app.txt": "one\n", "own.gen": "own\n"})
	b := createBranch(t, s, p.Project, "feature", "")
	putFile(t, filepath.Join(b.Workspace, "x.gen"), "theirs\n")
	putFile(t, filepath.Join(b.Workspace, "app.txt"), "feature\n")
	commitOn(t, s, p.Project, "feature", "Add generated file")
	putFile(t, filepath.Join(b.Workspace, ".gitignore"), "*.gen\n")
	commitOn(t, s, p.Project, "feature", "Ignore generated files")
	edit(t, s, p.Project, "Mine", map[string]string{"app.txt": "main\n"})
	result, err := s.Merge(context.Background(), projectOptions(), p.Project, "feature", MergeOptions{})
	if err != nil || result.Outcome != MergeConflicted {
		t.Fatalf("merge = %+v, %v", result, err)
	}
	return s, p
}

func finishMerge(t *testing.T, s *Store, p ProjectResult) CommitResult {
	t.Helper()
	putFile(t, filepath.Join(p.Workspace, "app.txt"), "resolved\n")
	return commitOn(t, s, p.Project, "", "Merge feature into main")
}

func TestMergeKeepsIgnoredFilesBothSidesTrack(t *testing.T) {
	cases := map[string]func(t *testing.T, s *Store, p ProjectResult){
		"status only": func(t *testing.T, s *Store, p ProjectResult) { statusOf(t, s, p.Project) },
		"deleted, seen, written again": func(t *testing.T, s *Store, p ProjectResult) {
			for _, name := range []string{"x.gen", "own.gen"} {
				content := workspaceFile(t, s, p.Project, name)
				removeFile(t, filepath.Join(p.Workspace, name))
				statusOf(t, s, p.Project)
				putFile(t, filepath.Join(p.Workspace, name), content)
			}
			statusOf(t, s, p.Project)
		},
		"index lost":    func(t *testing.T, s *Store, p ProjectResult) { removeFile(t, s.IndexPath(p.Project)) },
		"index corrupt": func(t *testing.T, s *Store, p ProjectResult) { putFile(t, s.IndexPath(p.Project), "corrupt") },
	}
	for name, disturb := range cases {
		t.Run(name, func(t *testing.T) {
			s, p := generatedMerge(t)
			disturb(t, s, p)
			result := finishMerge(t, s, p)
			wantTracked(t, s, result.Head, "x.gen", true)
			wantTracked(t, s, result.Head, "own.gen", true)
		})
	}
}

func TestIgnoreRuleAppliesDuringAMerge(t *testing.T) {
	t.Parallel()
	s, p := generatedMerge(t)
	secret := filepath.Join(p.Workspace, "secrets/k")
	putFile(t, secret, "key\n")
	statusOf(t, s, p.Project)
	putFile(t, filepath.Join(p.Workspace, ".gitignore"), "*.gen\nsecrets/\n")
	result := finishMerge(t, s, p)
	wantTracked(t, s, result.Head, "secrets/k", false)
	wantTracked(t, s, result.Head, "x.gen", true)
	if readFile(t, secret) != "key\n" {
		t.Fatal("ignored file changed on disk")
	}
}

func TestAbortedMergeLeavesNoMergedFiles(t *testing.T) {
	t.Parallel()
	s, p := generatedMerge(t)
	ctx := context.Background()
	statusOf(t, s, p.Project)
	preview, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(preview.Summary, result.Summary) {
		t.Fatalf("preview = %+v; restore did %+v", preview.Summary, result.Summary)
	}
	if _, err := os.Stat(filepath.Join(p.Workspace, "x.gen")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("merged-in file left behind: %v", err)
	}
	if got := statusOf(t, s, p.Project); len(got.Summary.Changes) != 0 || got.Merge != nil {
		t.Fatalf("status after abort = %+v", got)
	}
}

// generatedUpdate is a fork whose update conflicts on app.txt and brings x.gen,
// which the template's .gitignore matches.
func generatedUpdate(t *testing.T, own string) (*Store, ProjectResult) {
	t.Helper()
	s, _, fork := templateAndFork(t, map[string]string{"app.txt": "one\n"})
	mine := map[string]string{"app.txt": "mine\n"}
	if own != "" {
		mine[".clade-own"] = own
	}
	edit(t, s, fork.Project, "Mine", mine)
	edit(t, s, "templates/react", "Add generated file", map[string]string{"x.gen": "theirs\n", "app.txt": "theirs\n"})
	edit(t, s, "templates/react", "Ignore generated files", map[string]string{".gitignore": "*.gen\n"})
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeConflicted {
		t.Fatalf("update = %+v", r)
	}
	return s, fork
}

func TestUpdateKeepsIgnoredUpstreamFile(t *testing.T) {
	t.Parallel()
	s, fork := generatedUpdate(t, "")
	statusOf(t, s, fork.Project)
	result := finishMerge(t, s, fork)
	wantTracked(t, s, result.Head, "x.gen", true)
}

// A file the update kept out (an owned path) is the user's own: ignored, it
// must stay out of the commit until it is taken from upstream.
func TestUpdateOwnedIgnoredFile(t *testing.T) {
	t.Run("own local file stays out", func(t *testing.T) {
		s, fork := generatedUpdate(t, "x.gen\n")
		putFile(t, filepath.Join(fork.Workspace, ".gitignore"), "*.gen\n")
		putFile(t, filepath.Join(fork.Workspace, "x.gen"), "local secret\n")
		statusOf(t, s, fork.Project)
		result := finishMerge(t, s, fork)
		wantTracked(t, s, result.Head, "x.gen", false)
	})
	t.Run("taken from upstream is kept", func(t *testing.T) {
		s, fork := generatedUpdate(t, "x.gen\n")
		settle(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"x.gen"}})
		statusOf(t, s, fork.Project)
		result := finishMerge(t, s, fork)
		wantTracked(t, s, result.Head, "x.gen", true)
	})
}

// Resetting the index must keep its stat data, or every command reads every
// file. A clean filter records what git hashes.
func TestStagingDoesNotHashUnchangedFiles(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	log := filepath.Join(t.TempDir(), "hashed")
	runGit(t, s.Executor(), "config", "filter.probe.clean", "echo %f >>'"+log+"'; cat")
	workspace := s.WorkspacePath("apps/hashing")
	past := time.Now().Add(-time.Hour) // files as new as the index are re-read
	files := map[string]string{".gitattributes": "* filter=probe\n", "same": "1\n", "changed": "1\n"}
	for name, content := range files {
		putFile(t, filepath.Join(workspace, name), content)
		if err := os.Chtimes(filepath.Join(workspace, name), past, past); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.Create(context.Background(), projectOptions(), "apps/hashing", CreateOptions{Message: "Create", Adopt: true})
	if err != nil {
		t.Fatal(err)
	}
	removeFile(t, log)
	statusOf(t, s, p.Project)
	if data, err := os.ReadFile(log); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clean status hashed %q (%v)", data, err)
	}
	// Changed again after being indexed: the reset must not give up and rebuild.
	for _, content := range []string{"22\n", "333\n"} {
		putFile(t, filepath.Join(workspace, "changed"), content)
		statusOf(t, s, p.Project)
	}
	if data := readFile(t, log); strings.Contains(data, "same") || !strings.Contains(data, "changed") {
		t.Fatalf("hashed %q", data)
	}
}
