package engine

import (
	"bytes"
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
	"github.com/SanrachnaLabs/GitClade/internal/testutil"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func projectOptions() Options {
	return Options{Actor: Actor{Kind: "agent", ID: "builder-7"}, Session: "sess_123", LockTimeout: 30 * time.Second, Now: func() time.Time { return time.Date(2026, 12, 10, 16, 2, 11, 0, time.UTC) }}
}

var projectFixtureDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if projectFixtureDir != "" {
		_ = os.RemoveAll(projectFixtureDir)
	}
	os.Exit(code)
}

var projectFixture = sync.OnceValues(func() (string, error) {
	root, err := os.MkdirTemp("", "clade-project-fixture-")
	if err != nil {
		return "", err
	}
	projectFixtureDir = root
	_, err = Init(context.Background(), Options{Root: root}, []string{"apps/**/", "templates/*/", "f1/**/"})
	return root, err
})

func projectStore(t *testing.T) *Store {
	t.Helper()
	src, err := projectFixture()
	if err != nil {
		t.Fatalf("init fixture: %v", err)
	}
	root := t.TempDir()
	if err := testutil.CopyFixture(root, src); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return storeAt(root)
}

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, err error, code clierr.Code) {
	t.Helper()
	if err == nil || clierr.From(err).Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func createProject(t *testing.T, s *Store, project string, files map[string]string) ProjectResult {
	t.Helper()
	for path, content := range files {
		putFile(t, filepath.Join(s.WorkspacePath(project), path), content)
	}
	result, err := s.Create(context.Background(), projectOptions(), project, CreateOptions{Message: "Create project", Adopt: len(files) > 0})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// Build later history through the shared primitives without implementing a
// later CLI step. The same lock contract as production staging applies.
func snapshot(t *testing.T, s *Store, project, message, op string) string {
	t.Helper()
	ctx := context.Background()
	locks, err := lock.AcquireAll(ctx, time.Second, lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Shared}, lock.Request{Path: s.BranchLockPath(project), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Release()
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := s.stage(ctx, project, MainBranch, head)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := s.writeCommit(ctx, projectOptions(), commitInput{Tree: tree, Parent: head, Message: message, Op: op})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), sha, head, op, projectOptions().Actor.String()); err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestCreateAndCommitEncoding(t *testing.T) {
	s := projectStore(t)
	empty := createProject(t, s, "apps/empty", nil)
	if got := runGit(t, s.Executor(), "ls-tree", "-r", empty.Head); got != "" {
		t.Fatalf("empty tree = %q", got)
	}
	// Git can resolve its synthetic empty tree even when no object exists;
	// fsck must see a physically stored tree reachable from the empty commit.
	runGit(t, s.Executor(), "fsck", "--strict")
	result := createProject(t, s, "apps/adopt", map[string]string{"src/app.txt": "hello\n", "node_modules/dep/file": "ignored", ".env": "secret", ".env.example": "example", ".clade-pending": "old marker", ".gitignore": "!.clade-pending\nnode_modules/\n"})
	if got := runGit(t, s.Executor(), "ls-tree", "-r", "--name-only", result.Head); got != ".env.example\n.gitignore\nsrc/app.txt" {
		t.Fatalf("committed files = %q", got)
	}
	if _, err := os.Stat(filepath.Join(result.Workspace, ".clade-pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending marker remains: %v", err)
	}
	if readFile(t, filepath.Join(result.Workspace, ".env")) != "secret" {
		t.Fatal("ignored file changed")
	}
	raw := runGit(t, s.Executor(), "cat-file", "commit", result.Head)
	for _, value := range []string{"author agent:builder-7 <builder-7@agent.clade.invalid> 1796918531 +0000", "committer clade <clade@system.clade.invalid> 1796918531 +0000", "\n\nCreate project\n\nClade-Actor: agent:builder-7\nClade-Session: sess_123\nClade-Op: create\nClade-Branch: main"} {
		if !strings.Contains(raw, value) {
			t.Fatalf("commit missing %q:\n%s", value, raw)
		}
	}
	if strings.Contains(raw, "\nparent ") || strings.Contains(raw, "Clade-Eligible-By") {
		t.Fatalf("unexpected fields: %s", raw)
	}
	commit, err := s.Executor().ReadCommit(context.Background(), result.Head)
	if err != nil || commit.Actor != "agent:builder-7" || commit.Session != "sess_123" || commit.Op != "create" || commit.Subject != "Create project" || commit.Body != "" || len(commit.Parents) != 0 {
		t.Fatalf("commit = %+v, %v", commit, err)
	}
	if reflog := runGit(t, s.Executor(), "reflog", "show", "--format=%gs", s.MainRef("apps/adopt")); reflog != "clade create agent:builder-7" {
		t.Fatalf("reflog = %q", reflog)
	}
}

// A new store leaves out only .env files. Everything else is each project's
// choice, made in its .gitignore.
func TestDefaultStoreIgnoreLeavesTheRestToProjects(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		files     []string
		gitignore string
		want      string
	}{
		{name: "build output and logs", files: []string{"build/x", "dist/x", "coverage/x", "app.log", ".env"}, want: "app.log\nbuild/x\ncoverage/x\ndist/x"},
		{name: "project gitignore", files: []string{"node_modules/x", "dist/x", "src/app.js"}, gitignore: "node_modules/\ndist/\n", want: ".gitignore\nsrc/app.js"},
		{name: "env files", files: []string{".env.example", ".env.local", "src/app.js"}, want: ".env.example\nsrc/app.js"},
		{name: "gitignore re-includes env", files: []string{".env", "src/app.js"}, gitignore: "!.env\n", want: ".gitignore\nsrc/app.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := createProject(t, s, "apps/"+strings.ReplaceAll(tc.name, " ", "-"), nil)
			if tc.gitignore != "" {
				putFile(t, filepath.Join(p.Workspace, ".gitignore"), tc.gitignore)
			}
			for _, file := range tc.files {
				putFile(t, filepath.Join(p.Workspace, file), "x\n")
			}
			result, err := s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Add files"})
			if err != nil {
				t.Fatal(err)
			}
			if got := runGit(t, s.Executor(), "ls-tree", "-r", "--name-only", result.Head); got != tc.want {
				t.Fatalf("committed files = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestCreateErrors(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	opts := projectOptions()
	existing := createProject(t, s, "apps/a", nil)
	for _, tc := range []struct {
		project string
		input   CreateOptions
		code    clierr.Code
	}{
		{"apps/a", CreateOptions{Message: "Create project"}, clierr.ProjectExists},
		{"apps/a/b", CreateOptions{Message: "Create project"}, clierr.ProjectNested},
		{"other/path", CreateOptions{Message: "Create project"}, clierr.ProjectPathNotAllowed},
		{"../x", CreateOptions{Message: "Create project"}, clierr.InvalidProjectID},
		{"apps/invalid-message", CreateOptions{Message: "subject\n\nClade-Op: fake"}, clierr.InvalidArgument},
	} {
		_, err := s.Create(ctx, opts, tc.project, tc.input)
		wantCode(t, err, tc.code)
		if tc.code == clierr.ProjectNested && !strings.Contains(err.Error(), "apps/a") {
			t.Fatal("nested error omits existing project")
		}
		if tc.code == clierr.ProjectExists && !strings.Contains(strings.Join(clierr.From(err).Details, ""), existing.Head) {
			t.Fatal("existing head missing")
		}
	}
	createProject(t, s, "f1/parent/child", nil)
	_, err := s.Create(ctx, opts, "f1/parent", CreateOptions{Message: "Create project", Adopt: true})
	wantCode(t, err, clierr.ProjectNested)
	createProject(t, s, "apps/ab", nil) // not nested under apps/a
	putFile(t, filepath.Join(s.WorkspacePath("apps/untracked"), "keep"), "keep")
	_, err = s.Create(ctx, opts, "apps/untracked", CreateOptions{Message: "Create project"})
	wantCode(t, err, clierr.WorkspaceExists)
	if !strings.Contains(strings.Join(clierr.From(err).HintTexts(), ""), "clade create apps/untracked --adopt") {
		t.Fatal("adopt hint missing")
	}
	_, err = s.Create(ctx, Options{}, "apps/no-actor", CreateOptions{Message: "Create project"})
	wantCode(t, err, clierr.ActorRequired)
	opts.Session = "bad session"
	_, err = s.Create(ctx, opts, "apps/bad-session", CreateOptions{Message: "Create project"})
	wantCode(t, err, clierr.InvalidArgument)
	putFile(t, s.PatternFile, "apps/**/\n!apps/blocked/\n")
	_, err = s.Create(ctx, projectOptions(), "apps/blocked/child", CreateOptions{Message: "Create project"})
	wantCode(t, err, clierr.ProjectPathNotAllowed)
	putFile(t, s.PatternFile, "apps/**/\nmarker\n")
	_, err = s.Create(ctx, projectOptions(), "apps/new", CreateOptions{Message: "Create project"})
	wantCode(t, err, clierr.InvalidPatternFile)
	if _, err = s.Info(ctx, "apps/a"); err != nil {
		t.Fatalf("existing project depends on changed patterns: %v", err)
	}
	_, err = s.Info(ctx, "apps/absent")
	wantCode(t, err, clierr.ProjectNotFound)
}

func TestStagingErrorsPreserveAdoptedFiles(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"nested unborn", "nested committed", "symlink", "large", "newline", "tab", "count"} {
		t.Run(kind, func(t *testing.T) {
			s := projectStore(t)
			project := "apps/bad"
			workspace := s.WorkspacePath(project)
			putFile(t, filepath.Join(workspace, "keep"), "keep")
			putFile(t, filepath.Join(workspace, ".clade-pending"), "preserve on error")
			code := clierr.NestedRepository
			switch kind {
			case "nested unborn", "nested committed":
				sub := filepath.Join(workspace, "sub")
				if err := os.Mkdir(sub, 0755); err != nil {
					t.Fatal(err)
				}
				bootstrap := git.New(git.Config{Root: s.Root})
				runGit(t, bootstrap, "init", "--", sub)
				putFile(t, filepath.Join(sub, ".git/hooks/pre-commit"), "exit 99")
				if kind == "nested committed" {
					nested := git.New(git.Config{Root: s.Root, GitDir: filepath.Join(sub, ".git"), WorkTree: sub})
					putFile(t, filepath.Join(sub, "data"), "nested")
					runGit(t, nested, "add", "--", ".")
					_, err := nested.Run(context.Background(), []string{"commit", "-m", "nested"}, git.RunOptions{Identity: &git.CommitIdentity{AuthorName: "test", AuthorEmail: "test@example.invalid", CommitterName: "test", CommitterEmail: "test@example.invalid", Time: time.Now()}})
					if err != nil {
						t.Fatal(err)
					}
				}
			case "symlink":
				code = clierr.SymlinkNotAllowed
				if err := os.Symlink("/outside", filepath.Join(workspace, "link")); err != nil {
					t.Fatal(err)
				}
			case "large":
				code = clierr.FileTooLarge
				s.stagingLimits = &stageLimits{files: MaxFiles, bytes: 8}
				putFile(t, filepath.Join(workspace, "large"), "more than eight bytes")
			case "newline", "tab":
				code = clierr.InvalidPath
				separator := "\n"
				if kind == "tab" {
					separator = "\t"
				}
				putFile(t, filepath.Join(workspace, "bad"+separator+"name"), "data")
			case "count":
				code = clierr.TooManyFiles
				s.stagingLimits = &stageLimits{files: 1, bytes: MaxFileBytes}
				putFile(t, filepath.Join(workspace, "extra"), "data")
			}
			_, err := s.Create(context.Background(), projectOptions(), project, CreateOptions{Message: "Create project", Adopt: true})
			wantCode(t, err, code)
			if len(clierr.From(err).Details) == 0 {
				t.Fatal("offending paths missing")
			}
			if readFile(t, filepath.Join(workspace, "keep")) != "keep" || readFile(t, filepath.Join(workspace, ".clade-pending")) != "preserve on error" {
				t.Fatal("adopt failure changed existing workspace")
			}
			_, err = s.Executor().ProjectHead(context.Background(), project)
			wantCode(t, err, clierr.ProjectNotFound)
		})
	}
}

func TestIndexRecoveryAndIgnoredRepositories(t *testing.T) {
	s := projectStore(t)
	p := "apps/recovery"
	result := createProject(t, s, p, map[string]string{"data": "original", ".gitignore": "node_modules/\n"})
	putFile(t, filepath.Join(result.Workspace, "node_modules/dep/.git/hooks/pre-commit"), "ignored")
	for _, kind := range []string{"missing", "corrupt", "lock"} {
		t.Run(kind, func(t *testing.T) {
			l, err := lock.Acquire(context.Background(), s.BranchLockPath(p), lock.Exclusive, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Release()
			switch kind {
			case "missing":
				if err := os.Remove(s.IndexPath(p)); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				putFile(t, s.IndexPath(p), "corrupt")
			case "lock":
				putFile(t, s.IndexPath(p)+".lock", "left by killed process")
			}
			putFile(t, filepath.Join(result.Workspace, "data"), kind)
			tree, err := s.stage(context.Background(), p, MainBranch, result.Head)
			if err != nil {
				t.Fatal(err)
			}
			if got := runGit(t, s.Executor(), "show", tree+":data"); got != kind {
				t.Fatalf("snapshot = %q", got)
			}
			if _, err := os.Stat(s.IndexPath(p) + ".lock"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("index lock remains: %v", err)
			}
		})
	}
}

func TestForkRevisionsAndOrigin(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	source := createProject(t, s, "templates/react", map[string]string{"data": "initial"})
	putFile(t, filepath.Join(source.Workspace, "data"), "second")
	second := snapshot(t, s, source.Project, "Second", "commit")
	putFile(t, filepath.Join(source.Workspace, "data"), "uncommitted")
	for i, rev := range []string{"HEAD", "HEAD~1", source.Head[:12]} {
		p := fmt.Sprintf("apps/fork-%d", i)
		result, err := s.Fork(ctx, projectOptions(), source.Project, p, ForkOptions{Revision: rev})
		if err != nil {
			t.Fatal(err)
		}
		want := source.Head
		content := "initial"
		if rev == "HEAD" {
			want = second
			content = "second"
		}
		if got := readFile(t, filepath.Join(result.Workspace, "data")); got != content {
			t.Fatalf("workspace content = %q", got)
		}
		if got := runGit(t, s.Executor(), "rev-parse", result.Head+"^{tree}"); got != runGit(t, s.Executor(), "rev-parse", want+"^{tree}") {
			t.Fatal("fork tree differs from source")
		}
		commit, err := s.Executor().ReadCommit(ctx, result.Head)
		if err != nil || !reflect.DeepEqual(commit.Parents, []string{want}) || commit.Op != "fork" || commit.ForkedFrom != source.Project+"@main@"+want || commit.Subject != "Fork from "+source.Project+"@"+want[:12] {
			t.Fatalf("fork commit = %+v, %v", commit, err)
		}
		if _, err := os.Stat(filepath.Join(result.Workspace, ".clade-pending")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("pending marker remains")
		}
		snapshot(t, s, p, "Later work", "commit")
		info, err := s.Info(ctx, p)
		if err != nil || info.ForkedFrom != source.Project+"@"+want[:12] {
			t.Fatalf("fork info = %+v, %v", info, err)
		}
	}
	// A fork's inherited history is reachable, including by a source SHA.
	_, err := s.Fork(ctx, projectOptions(), "apps/fork-0", "apps/inherited", ForkOptions{Revision: source.Head})
	if err != nil {
		t.Fatal(err)
	}
	other := createProject(t, s, "apps/other", map[string]string{"secret": "other project"})
	for _, rev := range []string{other.Head, other.Head[:7], "HEAD~2", runGit(t, s.Executor(), "rev-parse", source.Head+"^{tree}"), runGit(t, s.Executor(), "rev-parse", source.Head+":data"), strings.Repeat("f", 40)} {
		_, err := s.Fork(ctx, projectOptions(), source.Project, "apps/rejected", ForkOptions{Revision: rev})
		wantCode(t, err, clierr.RevisionNotFound)
	}
	_, err = s.Fork(ctx, projectOptions(), source.Project, "apps/rejected", ForkOptions{Revision: "@main~1~2"})
	wantCode(t, err, clierr.InvalidRevision)
	_, err = s.Fork(ctx, projectOptions(), source.Project, "apps/rejected", ForkOptions{Revision: "@no-such-branch"})
	wantCode(t, err, clierr.BranchNotFound)
}

func TestForkDestinationErrors(t *testing.T) {
	s := projectStore(t)
	source := createProject(t, s, "templates/react", map[string]string{"file": "data"})
	createProject(t, s, "apps/existing", nil)
	createProject(t, s, "f1/parent/child", nil)
	putFile(t, filepath.Join(s.WorkspacePath("apps/untracked"), "keep"), "keep")
	for _, tc := range []struct {
		p    string
		code clierr.Code
	}{{"other/path", clierr.ProjectPathNotAllowed}, {"apps/existing/child", clierr.ProjectNested}, {"f1/parent", clierr.ProjectNested}, {"apps/existing", clierr.ProjectExists}, {"apps/untracked", clierr.WorkspaceExists}, {"apps/_bad", clierr.InvalidProjectID}} {
		_, err := s.Fork(context.Background(), projectOptions(), source.Project, tc.p, ForkOptions{})
		wantCode(t, err, tc.code)
	}
	if readFile(t, filepath.Join(s.WorkspacePath("apps/untracked"), "keep")) != "keep" {
		t.Fatal("fork changed destination")
	}
	entries, err := os.ReadDir(filepath.Join(s.Root, ".store/tmp"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("temp files remain: %v, %v", entries, err)
	}
}

func TestListPagingAndInfo(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	for _, p := range []string{"apps/z", "templates/a", "apps/a", "apps/m"} {
		createProject(t, s, p, map[string]string{"id": p})
	}
	page, err := s.List(ctx, ListOptions{Limit: 2})
	if err != nil || len(page.Projects) != 2 || page.Projects[0].Project != "apps/a" || page.Projects[1].Project != "apps/m" || page.NextCursor == "" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	page, err = s.List(ctx, ListOptions{Limit: 2, Cursor: page.NextCursor})
	if err != nil || len(page.Projects) != 2 || page.Projects[0].Project != "apps/z" || page.Projects[1].Project != "templates/a" || page.NextCursor != "" {
		t.Fatalf("page 2 = %+v, %v", page, err)
	}
	page, err = s.List(ctx, ListOptions{Prefix: "apps/", Limit: 1})
	if err != nil || len(page.Projects) != 1 {
		t.Fatal(err)
	}
	page, err = s.List(ctx, ListOptions{Prefix: "apps/", Limit: 10, Cursor: page.NextCursor})
	if err != nil || len(page.Projects) != 2 || page.NextCursor != "" {
		t.Fatalf("prefix page = %+v, %v", page, err)
	}
	for _, input := range []ListOptions{{Limit: 0}, {Limit: 1001}, {Limit: 1, Cursor: "bad cursor"}, {Limit: 1, Cursor: "Li4veA"}, {Limit: 1, Cursor: "YQ=="}} {
		_, err := s.List(ctx, input)
		wantCode(t, err, clierr.InvalidArgument)
	}
	info, err := s.Info(ctx, "apps/a")
	if err != nil || info.ForkedFrom != "" || info.WorkspaceMissing || info.Updated.Format(time.RFC3339) != "2026-12-10T16:02:11Z" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if err := os.RemoveAll(info.Workspace); err != nil {
		t.Fatal(err)
	}
	info, err = s.Info(ctx, "apps/a")
	if err != nil || !info.WorkspaceMissing {
		t.Fatalf("missing workspace = %+v, %v", info, err)
	}
	// Other ref suffixes never become projects in this version.
	runGit(t, s.Executor(), "update-ref", "refs/heads/projects/apps/ghost/_b/other", info.Head)
	page, err = s.List(ctx, ListOptions{Limit: 100})
	if err != nil || len(page.Projects) != 4 {
		t.Fatalf("non-main ref counted: %+v, %v", page, err)
	}
}

func TestCommitMetadataAndParser(t *testing.T) {
	s := projectStore(t)
	project := createProject(t, s, "apps/metadata", nil)
	tree := runGit(t, s.Executor(), "rev-parse", project.Head+"^{tree}")
	sha, err := s.writeCommit(context.Background(), projectOptions(), commitInput{Tree: tree, Parent: project.Head, Message: "Subject\n\nParagraph one.\n\nParagraph two.  \n", Op: "restore", RestoredFrom: project.Head, ForkedFrom: "templates/a@main@" + project.Head, Metadata: []validate.MetadataEntry{{Key: "z", Value: "last"}, {Key: "A", Value: "first"}}})
	if err != nil {
		t.Fatal(err)
	}
	raw := runGit(t, s.Executor(), "cat-file", "commit", sha)
	want := "Clade-Actor: agent:builder-7\nClade-Session: sess_123\nClade-Op: restore\nClade-Branch: main\nClade-Restored-From: " + project.Head + "\nClade-Forked-From: templates/a@main@" + project.Head + "\nClade-Meta-A: first\nClade-Meta-z: last"
	if !strings.HasSuffix(raw, want) {
		t.Fatalf("trailer order:\n%s", raw)
	}
	c, err := s.Executor().ReadCommit(context.Background(), sha)
	if err != nil || c.Body != "Paragraph one.\n\nParagraph two." || c.Metadata["A"] != "first" || c.RestoredFrom != project.Head {
		t.Fatalf("parsed = %+v, %v", c, err)
	}
	opts := projectOptions()
	opts.Session = ""
	sha, err = s.writeCommit(context.Background(), opts, commitInput{Tree: tree, Message: "No session", Op: "create"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(runGit(t, s.Executor(), "cat-file", "commit", sha), "Clade-Session:") {
		t.Fatal("unset session emitted")
	}
}

func TestCreateForkRollbackAndCAS(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	source := createProject(t, s, "templates/react", map[string]string{"data": "source"})
	for _, fork := range []bool{false, true} {
		p := "apps/create-race"
		if fork {
			p = "apps/fork-race"
		}
		opts := projectOptions()
		opts.Now = func() time.Time {
			if err := s.Executor().UpdateRef(ctx, s.MainRef(p), source.Head, "", "create", opts.Actor.String()); err != nil {
				t.Fatal(err)
			}
			return time.Now()
		}
		var err error
		if fork {
			_, err = s.Fork(ctx, opts, source.Project, p, ForkOptions{})
		} else {
			_, err = s.Create(ctx, opts, p, CreateOptions{Message: "Create project"})
		}
		wantCode(t, err, clierr.HeadMoved)
		if clierr.ExitCode(err) != 3 {
			t.Fatal("CAS error not retryable")
		}
		if _, err := os.Stat(s.WorkspacePath(p)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed write left workspace: %v", err)
		}
		if got, err := s.Executor().ProjectHead(ctx, p); err != nil || got != source.Head {
			t.Fatalf("changed racing ref: %s, %v", got, err)
		}
	}
	// Cancellation after staging removes only newly created directories; an
	// adopted workspace and its original marker are preserved on failure.
	for _, adopt := range []bool{false, true} {
		p := "f1/new/child"
		if adopt {
			p = "apps/adopt-failure"
			putFile(t, filepath.Join(s.WorkspacePath(p), "keep"), "keep")
		}
		ctx, cancel := context.WithCancel(context.Background())
		opts := projectOptions()
		opts.Now = func() time.Time { cancel(); return time.Now() }
		_, err := s.Create(ctx, opts, p, CreateOptions{Message: "Create project", Adopt: adopt})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel = %v", err)
		}
		if adopt {
			if readFile(t, filepath.Join(s.WorkspacePath(p), "keep")) != "keep" {
				t.Fatal("adopt data lost")
			}
		} else if _, err := os.Stat(filepath.Join(s.Root, "f1")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created parent remains: %v", err)
		}
	}
}

func TestConcurrentCreates(t *testing.T) {
	// Full 20-process coverage lives in test/integration; keep this focused
	// on concurrent calls sharing one Store instance.
	s := projectStore(t)
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Create(context.Background(), projectOptions(), fmt.Sprintf("apps/project-%d", i), CreateOptions{Message: "Create project"})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.List(context.Background(), ListOptions{Limit: 100})
	if err != nil || len(page.Projects) != 6 {
		t.Fatalf("projects = %+v, %v", page, err)
	}
	errs = make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Create(context.Background(), projectOptions(), "apps/same", CreateOptions{Message: "Create project"})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	succeeded, exists := 0, 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if clierr.From(err).Code == clierr.ProjectExists {
			exists++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || exists != 1 {
		t.Fatalf("success=%d exists=%d", succeeded, exists)
	}
}

func TestStagingDetailsBounded(t *testing.T) {
	s := projectStore(t)
	s.stagingLimits = &stageLimits{files: 1, bytes: MaxFileBytes}
	for i := 0; i < 55; i++ {
		putFile(t, filepath.Join(s.WorkspacePath("apps/many"), fmt.Sprintf("file-%02d", i)), "data")
	}
	_, err := s.Create(context.Background(), projectOptions(), "apps/many", CreateOptions{Message: "Create project", Adopt: true})
	wantCode(t, err, clierr.TooManyFiles)
	var output bytes.Buffer
	clierr.Print(&output, err)
	if !strings.Contains(output.String(), "  … and 5 more\n") || strings.Count(output.String(), "  file-") != 50 {
		t.Fatalf("details not bounded: %s", output.String())
	}
}

func TestWorkspaceSymlinksAndForkInstallFailure(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	outside := t.TempDir()
	putFile(t, filepath.Join(outside, "keep"), "outside data")
	if err := os.Symlink(outside, s.WorkspacePath("apps")); err != nil {
		t.Fatal(err)
	}
	_, err := s.Create(ctx, projectOptions(), "apps/new", CreateOptions{Message: "Create project", Adopt: true})
	wantCode(t, err, clierr.SymlinkNotAllowed)
	if readFile(t, filepath.Join(outside, "keep")) != "outside data" {
		t.Fatal("external data changed")
	}
	if err := os.Remove(s.WorkspacePath("apps")); err != nil {
		t.Fatal(err)
	}
	source := createProject(t, s, "templates/react", map[string]string{"file": "source"})
	// A filesystem failure after the workspace rename still rolls it back.
	p := "apps/install-failure"
	putFile(t, filepath.Dir(s.IndexPath(p)), "block the index directory")
	_, err = s.Fork(ctx, projectOptions(), source.Project, p, ForkOptions{})
	if err == nil {
		t.Fatal("fork unexpectedly installed index")
	}
	if _, err := os.Stat(s.WorkspacePath(p)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renamed folder remains after index failure: %v", err)
	}
	_, err = s.Executor().ProjectHead(ctx, p)
	wantCode(t, err, clierr.ProjectNotFound)
	if readFile(t, filepath.Dir(s.IndexPath(p))) != "block the index directory" {
		t.Fatal("preexisting file removed")
	}
}

func TestOriginUsesNearestCreateOrFork(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	source := createProject(t, s, "templates/react", nil)
	first, err := s.Fork(ctx, projectOptions(), source.Project, "apps/first", ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Fork(ctx, projectOptions(), first.Project, "apps/second", ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snapshot(t, s, second.Project, "Later work", "commit")
	info, err := s.Info(ctx, second.Project)
	if err != nil || info.ForkedFrom != first.Project+"@"+first.Head[:12] {
		t.Fatalf("nearest origin = %+v, %v", info, err)
	}
	// The same first-parent rule stops at a nearer create marker as well.
	snapshot(t, s, second.Project, "New origin", "create")
	info, err = s.Info(ctx, second.Project)
	if err != nil || info.ForkedFrom != "" {
		t.Fatalf("create origin = %+v, %v", info, err)
	}
}
