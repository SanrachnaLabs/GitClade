package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestDeleteTombstoneTrashAndReuse(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/delete", map[string]string{"file": "committed\n", "removed": "old\n"})
	putFile(t, filepath.Join(p.Workspace, "file"), "uncommitted\n")
	putFile(t, filepath.Join(p.Workspace, "added"), "new work\n")
	putFile(t, filepath.Join(p.Workspace, ".env"), "ignored secret\n")
	if err := os.Remove(filepath.Join(p.Workspace, "removed")); err != nil {
		t.Fatal(err)
	}
	result, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
	if err != nil {
		t.Fatal(err)
	}
	stamp := strconv.FormatInt(projectOptions().Now().UnixNano(), 10)
	if result.Ref != "refs/clade/deleted/"+p.Project+"/_b/main/"+stamp || result.Trash != filepath.Join(s.Root, ".store/trash/apps%2Fdelete-"+stamp, "main") {
		t.Fatalf("delete paths: %+v", result)
	}
	c, err := s.Executor().ReadCommit(ctx, result.Tombstone)
	if err != nil || c.Op != "delete" || c.Subject != "Delete project" || c.Actor != projectOptions().Actor.String() || !reflect.DeepEqual(c.Parents, []string{p.Head}) {
		t.Fatalf("tombstone: %+v, %v", c, err)
	}
	if runGit(t, s.Executor(), "show", result.Tombstone+":file") != "uncommitted" || runGit(t, s.Executor(), "show", result.Tombstone+":added") != "new work" || runGit(t, s.Executor(), "ls-tree", "--name-only", result.Tombstone) != "added\nfile" {
		t.Fatal("tombstone lost uncommitted work or captured ignored work")
	}
	if readFile(t, filepath.Join(result.Trash, "file")) != "uncommitted\n" || readFile(t, filepath.Join(result.Trash, "added")) != "new work\n" || readFile(t, filepath.Join(result.Trash, ".env")) != "ignored secret\n" {
		t.Fatal("trash lost workspace files")
	}
	for _, path := range []string{p.Workspace, s.IndexPath(p.Project)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("deleted path survives: %s: %v", path, err)
		}
	}
	for _, path := range []string{s.CreationLockPath(), s.ProjectLockPath(p.Project), s.BranchLockPath(p.Project)} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("lock file was removed: %v", err)
		}
	}
	if runGit(t, s.Executor(), "rev-parse", result.Ref) != result.Tombstone || runGit(t, s.Executor(), "for-each-ref", "--format=%(refname)", "refs/heads/projects/") != "" {
		t.Fatal("delete ref transaction did not preserve tombstone and remove head")
	}
	if runGit(t, s.Executor(), "reflog", "show", "--format=%gs", result.Ref) != "clade delete agent:builder-7" {
		t.Fatal("delete reflog message is wrong")
	}
	page, err := s.List(ctx, ListOptions{Limit: 100})
	if err != nil || len(page.Projects) != 0 {
		t.Fatalf("deleted project listed: %+v, %v", page, err)
	}
	_, err = s.Info(ctx, p.Project)
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.committedRevision(ctx, p.Project, "", p.Head)
	wantCode(t, err, clierr.ProjectNotFound)
	created, err := s.Create(ctx, projectOptions(), p.Project, CreateOptions{Message: "Reuse ID"})
	if err != nil || created.Project != p.Project {
		t.Fatalf("reuse: %+v, %v", created, err)
	}
	if runGit(t, s.Executor(), "rev-list", "--count", s.MainRef(p.Project)) != "1" {
		t.Fatal("reuse inherited deleted history")
	}
}

func TestDeleteMissingAndCleanWorkspace(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			s := projectStore(t)
			p := createProject(t, s, "apps/missing", map[string]string{"file": "saved\n"})
			if missing {
				if err := os.RemoveAll(p.Workspace); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.Delete(context.Background(), projectOptions(), p.Project, DeleteOptions{Confirm: p.Project, Message: "Retired"})
			if err != nil || (result.Trash == "") != missing || result.Tombstone == p.Head {
				t.Fatalf("delete: %+v, %v", result, err)
			}
			if runGit(t, s.Executor(), "rev-parse", result.Tombstone+"^{tree}") != runGit(t, s.Executor(), "rev-parse", p.Head+"^{tree}") {
				t.Fatal("clean or missing workspace tree not preserved")
			}
			c, err := s.Executor().ReadCommit(context.Background(), result.Tombstone)
			if err != nil || c.Subject != "Retired" || c.Op != "delete" {
				t.Fatalf("custom message: %+v, %v", c, err)
			}
			_, err = s.Fork(context.Background(), projectOptions(), createProject(t, s, "apps/source", nil).Project, p.Project, ForkOptions{})
			if err != nil {
				t.Fatalf("fork ID reuse: %v", err)
			}
		})
	}
}

func TestDeleteValidationAndStagingFailures(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/errors", map[string]string{"file": "saved\n"})
	for _, confirm := range []string{"", "apps/other", "APPS/errors", p.Project + "/"} {
		_, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: confirm})
		wantCode(t, err, clierr.ConfirmationRequired)
		if !reflect.DeepEqual(clierr.From(err).HintTexts(), []string{"clade delete " + p.Project + " --confirm " + p.Project}) {
			t.Fatalf("confirmation hint: %v", err)
		}
	}
	_, err := s.Delete(ctx, Options{}, p.Project, DeleteOptions{Confirm: p.Project})
	wantCode(t, err, clierr.ActorRequired)
	_, err = s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project, Message: "Bad\nClade-Actor: fake"})
	wantCode(t, err, clierr.InvalidArgument)
	for _, kind := range []string{"large", "nested"} {
		if kind == "large" {
			s.stagingLimits = &stageLimits{bytes: 1}
			putFile(t, filepath.Join(p.Workspace, "large"), "new content\n")
		} else {
			s.stagingLimits = nil
			runGit(t, git.New(git.Config{Root: s.Root}), "init", "--", filepath.Join(p.Workspace, "nested"))
		}
		_, err = s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
		code := clierr.FileTooLarge
		if kind == "nested" {
			code = clierr.NestedRepository
		}
		wantCode(t, err, code)
		if readFile(t, filepath.Join(p.Workspace, "file")) != "saved\n" || runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != p.Head || runGit(t, s.Executor(), "for-each-ref", "--format=%(refname)", "refs/clade/deleted/") != "" {
			t.Fatal("staging failure deleted workspace or changed refs")
		}
	}
}

func TestDeleteRefFailureRollsBackWorkspace(t *testing.T) {
	for _, cas := range []bool{false, true} {
		t.Run(fmt.Sprint(cas), func(t *testing.T) {
			s := projectStore(t)
			ctx := context.Background()
			p := createProject(t, s, "apps/rollback", map[string]string{"file": "before\n"})
			putFile(t, filepath.Join(p.Workspace, "file"), "uncommitted\n")
			ref := "refs/clade/deleted/" + p.Project + "/_b/main/" + strconv.FormatInt(projectOptions().Now().UnixNano(), 10)
			current := p.Head
			s.beforeDeleteRefs = func() {
				if _, err := os.Stat(p.Workspace); !os.IsNotExist(err) {
					t.Fatal("failure injected before rename")
				}
				if cas {
					var err error
					current, err = s.writeCommit(ctx, projectOptions(), commitInput{Tree: runGit(t, s.Executor(), "rev-parse", p.Head+"^{tree}"), Parent: p.Head, Message: "Operator", Op: "commit"})
					if err != nil {
						t.Fatal(err)
					}
					runGit(t, s.Executor(), "update-ref", s.MainRef(p.Project), current, p.Head)
				} else {
					// Collision makes a real update-ref transaction fail atomically.
					runGit(t, s.Executor(), "update-ref", ref, p.Head)
				}
			}
			_, err := s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
			code := clierr.GitFailed
			if cas {
				code = clierr.HeadMoved
			}
			wantCode(t, err, code)
			if readFile(t, filepath.Join(p.Workspace, "file")) != "uncommitted\n" || runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)) != current {
				t.Fatal("failed transaction did not roll workspace back or changed head")
			}
			refs := runGit(t, s.Executor(), "for-each-ref", "--format=%(objectname)", "refs/clade/deleted/")
			if (cas && refs != "") || (!cas && refs != p.Head) {
				t.Fatalf("failed transaction changed deleted refs: %s", refs)
			}
			entries, err := os.ReadDir(filepath.Join(s.Root, ".store/trash"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("rollback left trash: %v, %v", entries, err)
			}
		})
	}
}

func TestDeleteLockOrder(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/locks", nil)
	for _, path := range []string{s.CreationLockPath(), s.ProjectLockPath(p.Project), s.BranchLockPath(p.Project)} {
		held, err := lock.Acquire(ctx, path, lock.Exclusive, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		opts := projectOptions()
		opts.LockTimeout = 0
		_, err = s.Delete(ctx, opts, p.Project, DeleteOptions{Confirm: p.Project})
		wantCode(t, err, clierr.Locked)
		held.Release()
	}
	if !strings.Contains(runGit(t, s.Executor(), "for-each-ref", "--format=%(refname)", "refs/heads/projects/"), p.Project) {
		t.Fatal("lock failure deleted project")
	}
}
