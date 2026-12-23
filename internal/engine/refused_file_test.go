package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// A file over the limit must not reach the store: maintain would keep it there
// for two weeks.
func TestRefusedFileLeavesNoObject(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	opts := projectOptions()
	s.stagingLimits = &stageLimits{bytes: 1000}
	stored := func() string { return runGit(t, s.Executor(), "count-objects", "-v") }
	big, small := strings.Repeat("big\n", 1000), "small\n"

	empty := stored()
	putFile(t, filepath.Join(s.WorkspacePath("apps/site"), "big.bin"), big)
	_, err := s.Create(ctx, opts, "apps/site", CreateOptions{Message: "Create", Adopt: true})
	wantCode(t, err, clierr.FileTooLarge)
	if got := stored(); got != empty {
		t.Fatalf("a refused create stored objects:\n%s\nwas:\n%s", got, empty)
	}
	if err := os.Remove(filepath.Join(s.WorkspacePath("apps/site"), "big.bin")); err != nil {
		t.Fatal(err)
	}

	p := createProject(t, s, "apps/two", map[string]string{"a.txt": "a\n"})
	before := stored()
	putFile(t, filepath.Join(p.Workspace, "big.bin"), big)
	putFile(t, filepath.Join(p.Workspace, "small.txt"), small)
	_, err = s.Status(ctx, opts, p.Project)
	wantCode(t, err, clierr.FileTooLarge)
	_, err = s.Commit(ctx, opts, p.Project, CommitOptions{Message: "Big"})
	wantCode(t, err, clierr.FileTooLarge)
	if got := stored(); got != before {
		t.Fatalf("a refused file left objects:\n%s\nwas:\n%s", got, before)
	}
	if left, err := filepath.Glob(filepath.Join(s.Root, ".store", "tmp", "quarantine-*")); err != nil || len(left) != 0 {
		t.Fatalf("scratch left: %v, %v", left, err)
	}

	// Ignored, the same file is no one's business, and the rest is committed.
	putFile(t, filepath.Join(p.Workspace, ".gitignore"), "big.bin\n")
	result, err := s.Commit(ctx, opts, p.Project, CommitOptions{Message: "Small"})
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, s.Executor(), "cat-file", "blob", result.Head+":small.txt"); got != "small" {
		t.Fatalf("small.txt = %q", got)
	}
	runGit(t, s.Executor(), "fsck", "--full")
}

// What is committed already stays accepted, also when a merge brings it.
func TestCommittedFileOverTheLimitStaysAccepted(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	opts := projectOptions()
	p := createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n", "old.bin": strings.Repeat("old\n", 1000)})
	work := createBranch(t, s, p.Project, "side", "").Workspace
	putFile(t, filepath.Join(work, "incoming.bin"), strings.Repeat("new\n", 1000))
	putFile(t, filepath.Join(work, "a.txt"), "theirs\n")
	commitOn(t, s, p.Project, "side", "Side")
	putFile(t, filepath.Join(p.Workspace, "a.txt"), "ours\n")
	commitOn(t, s, p.Project, "", "Ours")

	s.stagingLimits = &stageLimits{bytes: 1000}
	merged, err := s.Merge(ctx, opts, p.Project, "side", MergeOptions{})
	if err != nil || merged.Outcome != MergeConflicted {
		t.Fatalf("merge = %+v, %v", merged, err)
	}
	putFile(t, filepath.Join(p.Workspace, "a.txt"), "both\n")
	if _, err := s.Commit(ctx, opts, p.Project, CommitOptions{Message: "Merge"}); err != nil {
		t.Fatal(err)
	}
	if status, err := s.Status(ctx, opts, p.Project); err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("status = %+v, %v", status, err)
	}
}
