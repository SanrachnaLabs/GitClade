package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestRestoreHistoryAndIgnoredFiles(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/restore", map[string]string{"src/file": "old\nkeep\n", ".gitignore": "local/\n"})
	putFile(t, filepath.Join(p.Workspace, "src/file"), "new\nkeep\nextra\n")
	putFile(t, filepath.Join(p.Workspace, "later"), "added later\n")
	second := snapshot(t, s, p.Project, "Later changes", "commit")
	putFile(t, filepath.Join(p.Workspace, "local/ignored"), "leave alone\n")
	putFile(t, filepath.Join(p.Workspace, ".env"), "secret\n")
	result, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD~1", ExpectedHead: strings.ToUpper(second)})
	if err != nil || !result.NewCommit || result.Head == second || result.Target != p.Head || result.DiscardedTree != "" || len(result.Summary.Changes) != 2 {
		t.Fatalf("restore: %+v, %v", result, err)
	}
	if readFile(t, filepath.Join(p.Workspace, "src/file")) != "old\nkeep\n" || readFile(t, filepath.Join(p.Workspace, "local/ignored")) != "leave alone\n" || readFile(t, filepath.Join(p.Workspace, ".env")) != "secret\n" {
		t.Fatal("workspace contents were not restored correctly")
	}
	if _, err := os.Stat(filepath.Join(p.Workspace, "later")); !os.IsNotExist(err) {
		t.Fatalf("later file survived: %v", err)
	}
	c, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil || c.Op != "restore" || c.RestoredFrom != p.Head || c.Subject != "Restore to "+p.Head[:12] || !reflect.DeepEqual(c.Parents, []string{second}) {
		t.Fatalf("restore commit: %+v, %v", c, err)
	}
	if runGit(t, s.Executor(), "rev-parse", result.Head+"^{tree}") != runGit(t, s.Executor(), "rev-parse", p.Head+"^{tree}") {
		t.Fatal("restored commit has the wrong tree")
	}
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("status after restore: %+v, %v", status, err)
	}
	already, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD"})
	if err != nil || !already.AlreadyAt || already.NewCommit || already.Head != result.Head {
		t.Fatalf("already at: %+v, %v", already, err)
	}
	// A different commit with the same tree also needs no new commit.
	already, err = s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: p.Head})
	if err != nil || !already.AlreadyAt || already.NewCommit {
		t.Fatalf("identical target tree: %+v, %v", already, err)
	}
}

func TestRestoreDiscardAndArchiveRecovery(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/discard", map[string]string{"file": "committed\n", "deleted": "keep\n"})
	putFile(t, filepath.Join(p.Workspace, "file"), "uncommitted\n")
	putFile(t, filepath.Join(p.Workspace, "added"), "new work\n")
	if err := os.Remove(filepath.Join(p.Workspace, "deleted")); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{false, true} {
		_, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", DryRun: dry})
		wantCode(t, err, clierr.DirtyWorkspace)
		e := clierr.From(err)
		if !strings.Contains(e.Message, "3 uncommitted changes") || !reflect.DeepEqual(e.HintTexts(), []string{
			"keep them:  clade commit " + p.Project + " -m <message>",
			"drop them:  clade restore " + p.Project + " --rev HEAD --discard",
		}) || !reflect.DeepEqual(e.Details, []string{"A added (+1 -0)", "D deleted (+0 -1)", "M file (+1 -1)"}) {
			t.Fatalf("dirty error: %+v", e)
		}
		if !reflect.DeepEqual(e.Hints[1].Argv, []string{"clade", "restore", p.Project, "--rev", "HEAD", "--discard"}) {
			t.Fatalf("hint argv = %q", e.Hints[1].Argv)
		}
		files, _ := e.Data["files"].([]map[string]any)
		if len(files) != 3 || files[2]["path"] != "file" || files[2]["status"] != "M" || files[2]["added"] != int64(1) {
			t.Fatalf("dirty error data = %v", e.Data)
		}
	}
	result, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true})
	if err != nil || result.NewCommit || result.AlreadyAt || result.Head != p.Head || len(result.DiscardedTree) != 40 {
		t.Fatalf("discard to HEAD: %+v, %v", result, err)
	}
	if readFile(t, filepath.Join(p.Workspace, "file")) != "committed\n" || readFile(t, filepath.Join(p.Workspace, "deleted")) != "keep\n" {
		t.Fatal("HEAD not restored")
	}
	if _, err := os.Stat(filepath.Join(p.Workspace, "added")); !os.IsNotExist(err) {
		t.Fatal("uncommitted addition survived")
	}
	archive, err := s.Executor().Run(ctx, []string{"archive", result.DiscardedTree}, git.RunOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	recovered := map[string]string{}
	r := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		recovered[header.Name] = string(data)
	}
	if !reflect.DeepEqual(recovered, map[string]string{"file": "uncommitted\n", "added": "new work\n"}) {
		t.Fatalf("archive recovery: %v", recovered)
	}
}

func TestRestoreDryRunAndMissingWorkspace(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/deep/preview", map[string]string{"file": "old\n"})
	putFile(t, filepath.Join(p.Workspace, "file"), "committed\n")
	head := snapshot(t, s, p.Project, "Second", "commit")
	putFile(t, filepath.Join(p.Workspace, "file"), "dirty\n")
	putFile(t, filepath.Join(p.Workspace, "extra"), "extra\n")
	indexBefore := readFile(t, s.IndexPath(p.Project))
	for _, rev := range []string{"HEAD~1", "HEAD"} {
		result, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: rev, Discard: true, DryRun: true})
		if err != nil || !result.DryRun || result.NewCommit != (rev == "HEAD~1") || len(result.Summary.Changes) != 2 {
			t.Fatalf("preview: %+v, %v", result, err)
		}
		if readFile(t, filepath.Join(p.Workspace, "file")) != "dirty\n" || readFile(t, filepath.Join(p.Workspace, "extra")) != "extra\n" || readFile(t, s.IndexPath(p.Project)) != indexBefore || runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != head {
			t.Fatal("preview changed workspace, index or ref")
		}
	}
	if err := os.RemoveAll(filepath.Join(s.Root, "apps")); err != nil {
		t.Fatal(err)
	}
	_, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD"})
	wantCode(t, err, clierr.DirtyWorkspace)
	result, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true, DryRun: true})
	if err != nil || result.NewCommit || len(result.Summary.Changes) != 1 {
		t.Fatalf("missing preview: %+v, %v", result, err)
	}
	if _, err := os.Stat(p.Workspace); !os.IsNotExist(err) || readFile(t, s.IndexPath(p.Project)) != indexBefore {
		t.Fatal("preview recreated missing workspace or changed index")
	}
	result, err = s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true})
	if err != nil || result.NewCommit || result.Head != head || result.DiscardedTree == "" || readFile(t, filepath.Join(p.Workspace, "file")) != "committed\n" {
		t.Fatalf("missing restore: %+v, %v", result, err)
	}
}

func TestRestoreValidationReachabilityAndLocks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/source", map[string]string{"file": "source\n"})
	fork, err := s.Fork(ctx, projectOptions(), p.Project, "apps/fork", ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(fork.Workspace, "file"), "fork\n")
	snapshot(t, s, fork.Project, "Fork changes", "commit")
	result, err := s.Restore(ctx, projectOptions(), fork.Project, RestoreOptions{Revision: p.Head, Message: "Inherited restore"})
	if err != nil || !result.NewCommit || result.Target != p.Head || readFile(t, filepath.Join(fork.Workspace, "file")) != "source\n" {
		t.Fatalf("inherited restore: %+v, %v", result, err)
	}
	c, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil || c.Subject != "Inherited restore" {
		t.Fatalf("custom message: %+v, %v", c, err)
	}
	other := createProject(t, s, "apps/other", nil)
	_, err = s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: other.Head})
	wantCode(t, err, clierr.RevisionNotFound)
	for _, rev := range []string{"", "WORKSPACE", "@main~0", "--output=x"} {
		_, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: rev})
		wantCode(t, err, clierr.InvalidRevision)
	}
	for _, dry := range []bool{false, true} {
		_, err := s.Restore(ctx, Options{}, p.Project, RestoreOptions{Revision: "HEAD", DryRun: dry})
		wantCode(t, err, clierr.ActorRequired)
	}
	index := readFile(t, s.IndexPath(p.Project))
	_, err = s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", ExpectedHead: other.Head})
	wantCode(t, err, clierr.HeadMoved)
	if clierr.ExitCode(err) != 3 || readFile(t, s.IndexPath(p.Project)) != index {
		t.Fatal("expected-head check changed index or wrong exit code")
	}
	for _, input := range []RestoreOptions{{Revision: "HEAD", ExpectedHead: p.Head[:12]}, {Revision: "HEAD", Message: "bad\nClade-Op: fake"}} {
		_, err := s.Restore(ctx, projectOptions(), p.Project, input)
		wantCode(t, err, clierr.InvalidArgument)
	}
	for _, path := range []string{s.ProjectLockPath(p.Project), s.BranchLockPath(p.Project)} {
		held, err := lock.Acquire(ctx, path, lock.Exclusive, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		opts := projectOptions()
		opts.LockTimeout = 0
		_, err = s.Restore(ctx, opts, p.Project, RestoreOptions{Revision: "HEAD"})
		wantCode(t, err, clierr.Locked)
		held.Release()
	}
}

func TestRestoreFailurePreservesRefAndGivesRecovery(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/failure", map[string]string{"file": "old\n"})
	putFile(t, filepath.Join(p.Workspace, "file"), "new\n")
	head := snapshot(t, s, p.Project, "Second", "commit")
	// Inject a real git failure at the workspace-update boundary.
	s.beforeRestoreWorkspace = func() { putFile(t, s.IndexPath(p.Project)+".lock", "blocked") }
	_, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD~1", Discard: true})
	wantCode(t, err, clierr.GitFailed)
	if runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != head || !strings.Contains(strings.Join(clierr.From(err).HintTexts(), "\n"), "clade restore "+p.Project+" --rev HEAD --discard") {
		t.Fatalf("failed restore: %+v", clierr.From(err))
	}
}
