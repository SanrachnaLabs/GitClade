package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func TestStatusTreeSummary(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/status", map[string]string{
		"modified": "keep\nold\n", "deleted": "one\ntwo\n", "binary": "\x00old", "executable": "echo ok\n", "old name": "renamed\n",
		".gitignore": "node_modules/\n",
	})
	// Status needs no actor and changes neither the ref nor workspace content.
	opts := Options{LockTimeout: time.Second}
	clean, err := s.Status(ctx, opts, p.Project)
	if err != nil || clean.Head != p.Head || len(clean.Summary.Changes) != 0 {
		t.Fatalf("clean status = %+v, %v", clean, err)
	}
	putFile(t, filepath.Join(p.Workspace, "modified"), "keep\nnew\nextra\n")
	putFile(t, filepath.Join(p.Workspace, "added"), "a\nb\nc\n")
	putFile(t, filepath.Join(p.Workspace, "binary"), "\x00new")
	putFile(t, filepath.Join(p.Workspace, "node_modules/ignored"), "ignored\n")
	putFile(t, filepath.Join(p.Workspace, ".env"), "secret\n")
	if err := os.Remove(filepath.Join(p.Workspace, "deleted")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(p.Workspace, "executable"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(p.Workspace, "old name"), filepath.Join(p.Workspace, "new name")); err != nil {
		t.Fatal(err)
	}
	result, err := s.Status(ctx, opts, p.Project)
	if err != nil {
		t.Fatal(err)
	}
	want := ChangeSummary{Additions: 6, Deletions: 4, Changes: []git.FileChange{
		{Path: "added", Status: "A", Additions: 3},
		{Path: "binary", Status: "M", Binary: true},
		{Path: "deleted", Status: "D", Deletions: 2},
		{Path: "executable", Status: "M"},
		{Path: "modified", Status: "M", Additions: 2, Deletions: 1},
		{Path: "new name", Status: "A", Additions: 1},
		{Path: "old name", Status: "D", Deletions: 1},
	}}
	if !reflect.DeepEqual(result.Summary, want) {
		t.Fatalf("summary = %+v; want %+v", result.Summary, want)
	}
	tree := runGit(t, s.WorkspaceExecutor(p.Project), "write-tree")
	// Independent git diff invocation on exactly the trees being summarized.
	numstat := runGit(t, s.Executor(), "diff", "--no-renames", "--numstat", "-z", p.Head, tree, "--")
	if numstat != "3\t0\tadded\x00-\t-\tbinary\x000\t2\tdeleted\x000\t0\texecutable\x002\t1\tmodified\x001\t0\tnew name\x000\t1\told name\x00" {
		t.Fatalf("git diff disagrees: %q", numstat)
	}
	if head := runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)); head != p.Head {
		t.Fatal("status changed head")
	}
	// The engine helper works for any two commits, independently of a workspace.
	committed, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "All changes"})
	if err != nil || !reflect.DeepEqual(committed.Summary, want) {
		t.Fatalf("commit summary = %+v, %v", committed, err)
	}
	summary, err := s.CompareTrees(ctx, p.Head, committed.Head)
	if err != nil || !reflect.DeepEqual(summary, want) {
		t.Fatalf("commit comparison = %+v, %v", summary, err)
	}
	if mode := runGit(t, s.Executor(), "ls-tree", committed.Head, "--", "executable"); !strings.HasPrefix(mode, "100755 ") {
		t.Fatalf("executable mode not committed: %q", mode)
	}
	if files := runGit(t, s.Executor(), "ls-tree", "-r", "--name-only", committed.Head); strings.Contains(files, "deleted") || strings.Contains(files, "node_modules") || strings.Contains(files, ".env") {
		t.Fatalf("wrong committed files: %s", files)
	}
	clean, err = s.Status(ctx, opts, p.Project)
	if err != nil || len(clean.Summary.Changes) != 0 {
		t.Fatalf("status after commit = %+v, %v", clean, err)
	}
}

func TestStagingDoesNotWalkIgnoredDependencies(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/large-deps", map[string]string{"source": "initial\n", ".gitignore": "node_modules/\n"})
	deps := filepath.Join(p.Workspace, "node_modules/dependency")
	if err := os.MkdirAll(deps, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5000; i++ {
		if err := os.WriteFile(filepath.Join(deps, fmt.Sprintf("file-%d", i)), []byte("ignored"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	walks := 0
	s.nestedWalkHook = func() { walks++ }
	for _, dirty := range []bool{false, true} {
		if dirty {
			putFile(t, filepath.Join(p.Workspace, "source"), "changed\n")
		}
		status, err := s.Status(context.Background(), projectOptions(), p.Project)
		if err != nil || len(status.Summary.Changes) > 1 {
			t.Fatalf("status = %+v, %v", status, err)
		}
		if _, err := s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: "Snapshot"}); err != nil {
			t.Fatal(err)
		}
	}
	if walks != 0 {
		t.Fatalf("normal staging walked ignored dependencies %d times", walks)
	}
	// A corrupt index is rebuilt before git add runs, so it needs no walk.
	putFile(t, s.IndexPath(p.Project), "corrupt")
	if _, err := s.Status(context.Background(), projectOptions(), p.Project); err != nil {
		t.Fatal(err)
	}
	if walks != 0 {
		t.Fatalf("corrupt index recovery walked the workspace %d times", walks)
	}
}

func TestStatusNestedRepositories(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%v", committed), func(t *testing.T) {
			s := projectStore(t)
			p := createProject(t, s, "apps/bad", nil)
			sub := filepath.Join(p.Workspace, "sub")
			runGit(t, git.New(git.Config{Root: s.Root}), "init", "--", sub)
			putFile(t, filepath.Join(sub, ".git/hooks/pre-commit"), "exit 99")
			if committed {
				e := git.New(git.Config{Root: s.Root, GitDir: filepath.Join(sub, ".git"), WorkTree: sub})
				putFile(t, filepath.Join(sub, "data"), "nested\n")
				runGit(t, e, "add", "--", ".")
				tree := runGit(t, e, "write-tree")
				sha, err := e.Run(context.Background(), []string{"commit-tree", tree}, git.RunOptions{Stdin: strings.NewReader("Nested\n"), Identity: &git.CommitIdentity{AuthorName: "test", AuthorEmail: "test@example.invalid", CommitterName: "test", CommitterEmail: "test@example.invalid", Time: time.Now()}})
				if err != nil {
					t.Fatal(err)
				}
				runGit(t, e, "update-ref", "HEAD", strings.TrimSpace(string(sha)))
			}
			walks := 0
			s.nestedWalkHook = func() { walks++ }
			_, err := s.Status(context.Background(), projectOptions(), p.Project)
			wantCode(t, err, clierr.NestedRepository)
			want := "Delete apps/bad/sub/.git (projects can't contain git repositories)."
			if !reflect.DeepEqual(clierr.From(err).HintTexts(), []string{want}) {
				t.Fatalf("hint = %v", clierr.From(err).HintTexts())
			}
			if (walks == 0) != committed {
				t.Fatalf("diagnostic walks = %d, committed=%v", walks, committed)
			}
			_, err = s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: "Reject nested"})
			wantCode(t, err, clierr.NestedRepository)
			if runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != p.Head {
				t.Fatal("nested repository changed head")
			}
		})
	}
}

func TestCommitLifecycleAndMetadata(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/commit", map[string]string{"file": "before\n"})
	putFile(t, filepath.Join(p.Workspace, "file"), "after\n")
	result, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Subject\n\nBody.  \n", ExpectedHead: p.Head, Metadata: []validate.MetadataEntry{{Key: "z", Value: "last=1"}, {Key: "A", Value: "first"}}})
	if err != nil || result.NothingToCommit || result.Previous != p.Head || result.Head == p.Head || len(result.Summary.Changes) != 1 {
		t.Fatalf("commit = %+v, %v", result, err)
	}
	c, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil || !reflect.DeepEqual(c.Parents, []string{p.Head}) || c.Op != "commit" || c.Actor != "agent:builder-7" || c.Session != "sess_123" || c.Subject != "Subject" || c.Body != "Body." || c.Metadata["z"] != "last=1" || c.Metadata["A"] != "first" {
		t.Fatalf("parsed commit = %+v, %v", c, err)
	}
	raw := runGit(t, s.Executor(), "cat-file", "commit", result.Head)
	if !strings.HasSuffix(raw, "Clade-Op: commit\nClade-Branch: main\nClade-Meta-A: first\nClade-Meta-z: last=1") {
		t.Fatalf("audit trailers = %s", raw)
	}
	clockCalled := false
	opts := projectOptions()
	opts.Now = func() time.Time { clockCalled = true; return time.Now() }
	clean, err := s.Commit(ctx, opts, p.Project, CommitOptions{Message: "No changes"})
	if err != nil || !clean.NothingToCommit || clean.Head != result.Head || clockCalled {
		t.Fatalf("nothing to commit = %+v, %v; wrote commit=%v", clean, err, clockCalled)
	}
	if got := runGit(t, s.Executor(), "rev-list", "--count", s.MainRef(p.Project)); got != "2" {
		t.Fatalf("nothing to commit advanced ref: count=%s", got)
	}
	empty, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Allow empty", AllowEmpty: true, ExpectedHead: strings.ToUpper(result.Head)})
	if err != nil || empty.NothingToCommit || empty.Previous != result.Head || empty.Head == result.Head || len(empty.Summary.Changes) != 0 {
		t.Fatalf("allow empty = %+v, %v", empty, err)
	}
	if got := runGit(t, s.Executor(), "rev-list", "--count", s.MainRef(p.Project)); got != "3" {
		t.Fatalf("allow empty count = %s", got)
	}
}

func TestVersionErrorsAndLocks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/errors", map[string]string{"file": "before\n"})
	for _, input := range []CommitOptions{
		{Message: ""}, {Message: "Subject\n\nClade-Actor: spoof"},
		{Message: "Subject", Metadata: []validate.MetadataEntry{{Key: "a", Value: "one"}, {Key: "a", Value: "two"}}},
		{Message: "Subject", Metadata: []validate.MetadataEntry{{Key: "a", Value: "bad\nvalue"}}},
		{Message: "Subject", ExpectedHead: p.Head[:12]}, {Message: "Subject", ExpectedHead: strings.Repeat("g", 40)},
	} {
		_, err := s.Commit(ctx, projectOptions(), p.Project, input)
		wantCode(t, err, clierr.InvalidArgument)
	}
	_, err := s.Commit(ctx, Options{}, p.Project, CommitOptions{Message: "No actor"})
	wantCode(t, err, clierr.ActorRequired)
	opts := projectOptions()
	opts.Session = "bad session"
	_, err = s.Commit(ctx, opts, p.Project, CommitOptions{Message: "Bad session"})
	wantCode(t, err, clierr.InvalidArgument)
	_, err = s.Status(ctx, projectOptions(), "../bad")
	wantCode(t, err, clierr.InvalidProjectID)
	_, err = s.Commit(ctx, projectOptions(), "../bad", CommitOptions{Message: "Invalid project"})
	wantCode(t, err, clierr.InvalidProjectID)
	for _, commit := range []bool{false, true} {
		if commit {
			_, err = s.Commit(ctx, projectOptions(), "apps/missing", CommitOptions{Message: "Missing"})
		} else {
			_, err = s.Status(ctx, projectOptions(), "apps/missing")
		}
		wantCode(t, err, clierr.ProjectNotFound)
	}
	putFile(t, filepath.Join(p.Workspace, "file"), "after\n")
	indexBefore := readFile(t, s.IndexPath(p.Project))
	expected := strings.Repeat("f", 40)
	_, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Stale", ExpectedHead: expected})
	wantCode(t, err, clierr.HeadMoved)
	if clierr.ExitCode(err) != 3 || !reflect.DeepEqual(clierr.From(err).Details, []string{"expected: " + expected, "head: " + p.Head}) || clierr.From(err).Hints[0].Text != "clade diff "+p.Project+" --from "+expected+" --to "+p.Head || !strings.Contains(clierr.From(err).Hints[1].Text, "--expected-head "+p.Head) {
		t.Fatalf("HEAD_MOVED = %+v", clierr.From(err))
	}
	if indexBefore != readFile(t, s.IndexPath(p.Project)) {
		t.Fatal("expected-head mismatch staged the workspace")
	}
	for _, path := range []string{s.ProjectLockPath(p.Project), s.BranchLockPath(p.Project)} {
		held, err := lock.Acquire(ctx, path, lock.Exclusive, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		opts := projectOptions()
		opts.LockTimeout = 0
		_, err = s.Status(ctx, opts, p.Project)
		wantCode(t, err, clierr.Locked)
		_, err = s.Commit(ctx, opts, p.Project, CommitOptions{Message: "Locked"})
		wantCode(t, err, clierr.Locked)
		if err := held.Release(); err != nil {
			t.Fatal(err)
		}
	}
	// A shared project lock does not block status or commit.
	held, err := lock.Acquire(ctx, s.ProjectLockPath(p.Project), lock.Shared, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Status(ctx, projectOptions(), p.Project); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Shared"}); err != nil {
		t.Fatal(err)
	}
	held.Release()
	if err := os.RemoveAll(p.Workspace); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{false, true} {
		if commit {
			_, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Missing workspace"})
		} else {
			_, err = s.Status(ctx, projectOptions(), p.Project)
		}
		wantCode(t, err, clierr.WorkspaceMissing)
		if clierr.From(err).Hints[0].Text != "clade restore "+p.Project+" --rev HEAD --discard" {
			t.Fatalf("missing workspace hint = %v", err)
		}
	}
}

func TestVersionWorkspaceBoundaries(t *testing.T) {
	for _, kind := range []string{"file", "workspace symlink", "ancestor symlink", "content symlink", "newline", "large", "count"} {
		t.Run(kind, func(t *testing.T) {
			s := projectStore(t)
			p := createProject(t, s, "apps/bounds", map[string]string{"data": "before\n"})
			code := clierr.SymlinkNotAllowed
			switch kind {
			case "file", "workspace symlink", "ancestor symlink":
				path := p.Workspace
				if kind == "ancestor symlink" {
					path = filepath.Dir(path)
				}
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
				if kind == "file" {
					code = clierr.WorkspaceMissing
					putFile(t, path, "not a directory")
				} else if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Fatal(err)
				}
			case "content symlink":
				if err := os.Symlink("/outside", filepath.Join(p.Workspace, "link")); err != nil {
					t.Fatal(err)
				}
			case "newline":
				code = clierr.InvalidPath
				putFile(t, filepath.Join(p.Workspace, "bad\nname"), "data")
			case "large":
				code = clierr.FileTooLarge
				s.stagingLimits = &stageLimits{files: MaxFiles, bytes: 2}
			case "count":
				code = clierr.TooManyFiles
				s.stagingLimits = &stageLimits{files: 1, bytes: MaxFileBytes}
				putFile(t, filepath.Join(p.Workspace, "extra"), "data")
			}
			_, err := s.Status(context.Background(), projectOptions(), p.Project)
			wantCode(t, err, code)
			_, err = s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: "Unsafe content"})
			wantCode(t, err, code)
			if runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != p.Head {
				t.Fatal("content error changed head")
			}
		})
	}
}

func TestConcurrentCommitsSameProject(t *testing.T) {
	// The integration suite covers 8 processes x 10 iterations. Here exercise
	// repeated concurrent calls sharing one Store with a smaller fixture.
	s := projectStore(t)
	p := createProject(t, s, "apps/concurrent", nil)
	type outcome struct {
		result CommitResult
		err    error
	}
	done := make(chan outcome, 12)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 3; j++ {
				// Atomic replacement keeps unrelated live writers from exposing
				// truncated files to another goroutine's git add.
				tmp := filepath.Join(s.Root, ".store/tmp", fmt.Sprintf("writer-%d", i))
				err := os.WriteFile(tmp, []byte(fmt.Sprintf("version %d\n", j)), 0644)
				if err == nil {
					err = os.Rename(tmp, filepath.Join(p.Workspace, fmt.Sprintf("file-%d", i)))
				}
				var result CommitResult
				if err == nil {
					result, err = s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: fmt.Sprintf("Writer %d iteration %d", i, j)})
				}
				done <- outcome{result, err}
				if err != nil {
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(done)
	successes, calls := 0, 0
	for outcome := range done {
		calls++
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		if !outcome.result.NothingToCommit {
			successes++
		}
	}
	if calls != 12 {
		t.Fatalf("commit calls = %d", calls)
	}
	history := strings.Split(runGit(t, s.Executor(), "rev-list", "--parents", s.MainRef(p.Project)), "\n")
	if len(history) != 1+successes {
		t.Fatalf("history length = %d, successes=%d", len(history), successes)
	}
	for i, line := range history {
		fields := strings.Fields(line)
		if i == len(history)-1 {
			if len(fields) != 1 || fields[0] != p.Head {
				t.Fatalf("invalid root: %s", line)
			}
		} else if len(fields) != 2 || fields[1] != strings.Fields(history[i+1])[0] {
			t.Fatalf("nonlinear history: %s", line)
		}
	}
	for i := 0; i < 4; i++ {
		if content := runGit(t, s.Executor(), "show", s.MainRef(p.Project)+fmt.Sprintf(":file-%d", i)); content != "version 2" {
			t.Fatalf("lost file-%d: %q", i, content)
		}
	}
}

func TestConcurrentCommitsDifferentProjects(t *testing.T) {
	// The process suite covers 20 projects. Four are sufficient here to cover
	// independent indexes, expected heads and ref updates on a shared Store.
	s := projectStore(t)
	projects := make([]ProjectResult, 4)
	for i := range projects {
		projects[i] = createProject(t, s, fmt.Sprintf("apps/project-%d", i), map[string]string{"data": "before\n"})
		putFile(t, filepath.Join(projects[i].Workspace, "data"), "after\n")
	}
	done := make(chan error, len(projects))
	for _, p := range projects {
		go func(p ProjectResult) {
			result, err := s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: "Parallel", ExpectedHead: p.Head})
			if err == nil && (result.NothingToCommit || result.Previous != p.Head) {
				err = fmt.Errorf("wrong commit result for %s: %+v", p.Project, result)
			}
			done <- err
		}(p)
	}
	for range projects {
		if err := <-done; err != nil {
			t.Fatalf("parallel commit: %+v; details=%v", err, clierr.From(err).Details)
		}
	}
	for _, p := range projects {
		if count := runGit(t, s.Executor(), "rev-list", "--count", s.MainRef(p.Project)); count != "2" {
			t.Fatalf("wrong history length for %s: %s", p.Project, count)
		}
	}
}

func TestExpectedHeadRaceAndCommitCAS(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/race", nil)
	putFile(t, filepath.Join(p.Workspace, "data"), "changed\n")
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := s.Commit(context.Background(), projectOptions(), p.Project, CommitOptions{Message: "Race", ExpectedHead: p.Head})
			done <- err
		}()
	}
	successes, moved := 0, 0
	for i := 0; i < 2; i++ {
		err := <-done
		if err == nil {
			successes++
		} else if clierr.From(err).Code == clierr.HeadMoved {
			moved++
		} else {
			t.Fatal(err)
		}
	}
	if successes != 1 || moved != 1 {
		t.Fatalf("race successes=%d moved=%d", successes, moved)
	}
	head := runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project))
	putFile(t, filepath.Join(p.Workspace, "data"), "CAS conflict\n")
	opts := projectOptions()
	opts.Now = func() time.Time {
		// Simulate an operator moving the ref without taking clade locks.
		runGit(t, s.Executor(), "update-ref", s.MainRef(p.Project), p.Head, head)
		return time.Now()
	}
	_, err := s.Commit(context.Background(), opts, p.Project, CommitOptions{Message: "Must not overwrite operator"})
	wantCode(t, err, clierr.HeadMoved)
	if runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != p.Head {
		t.Fatal("failed CAS overwrote the operator's ref")
	}
	ctx, cancel := context.WithCancel(context.Background())
	opts.Now = func() time.Time { cancel(); return time.Now() }
	_, err = s.Commit(ctx, opts, p.Project, CommitOptions{Message: "Cancelled"})
	if !errors.Is(err, context.Canceled) || runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != p.Head {
		t.Fatalf("cancelled commit = %v", err)
	}
	// The cancellation and CAS failures released both flocks.
	if _, err := s.Status(context.Background(), projectOptions(), p.Project); err != nil {
		t.Fatal(err)
	}
}
