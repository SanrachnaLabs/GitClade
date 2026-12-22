package engine

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func TestWorkspaceGitInvocationCounts(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/count", map[string]string{"file": "initial\n"})
	opts := projectOptions()
	opts.Root = s.Root
	// Warm the version cache as a preceding CLI command would. Count the
	// subsequent OpenStore as well as the command, so --version cannot hide.
	if _, err := OpenStore(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	var calls []string
	ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
		if args[0] == "--literal-pathspecs" {
			calls = append(calls, args[1])
		} else {
			calls = append(calls, args[0])
		}
	})
	for _, command := range []string{"commit", "status", "clean commit"} {
		t.Run(command, func(t *testing.T) {
			calls = nil
			opened, err := OpenStore(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			// read-tree starts the snapshot from the head (01 §7), so that a
			// file an earlier command saw can still be ignored.
			// Two ls-files: one lists what the store's ignore rules alone
			// match (they override .gitignore), one reads the index.
			want := []string{"rev-parse", "read-tree", "add", "ls-files", "ls-files", "write-tree", "diff-tree"}
			if command == "status" {
				_, err = opened.Status(ctx, opts, p.Project)
			} else {
				if command == "commit" {
					putFile(t, filepath.Join(p.Workspace, "file"), "changed\n")
					want = append(want, "commit-tree", "update-ref")
				}
				_, err = opened.Commit(ctx, opts, p.Project, CommitOptions{Message: "Count calls"})
			}
			if err != nil || !reflect.DeepEqual(calls, want) {
				t.Fatalf("%s: calls %v, error %v; want %v", command, calls, err, want)
			}
		})
	}
}

func TestInitAlwaysChecksGitVersion(t *testing.T) {
	opts := Options{Root: t.TempDir()}
	s, err := Init(context.Background(), opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Executor().CheckVersionCached(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := 0
	ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
		if args[0] == "--version" {
			calls++
		}
	})
	_, err = Init(ctx, opts, nil)
	wantCode(t, err, clierr.StoreExists)
	if calls != 1 {
		t.Fatalf("init skipped forced version check: %d calls", calls)
	}
}

func TestStagingSizesMeasureStoredBlobs(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/sizes", map[string]string{".gitattributes": "*.txt text eol=lf\n"})
	s.stagingLimits = &stageLimits{files: 10, bytes: 32}
	// The workspace file exceeds the limit; its normalized staged blob does
	// not. Reading filesystem/index stat sizes would incorrectly reject it.
	putFile(t, filepath.Join(p.Workspace, "lines.txt"), "a\r\na\r\na\r\na\r\na\r\na\r\na\r\na\r\na\r\na\r\na\r\n")
	if _, err := s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: "Normalized"}); err != nil {
		t.Fatal(err)
	}
}
