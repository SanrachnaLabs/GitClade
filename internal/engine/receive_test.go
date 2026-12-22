package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// cloneFixture is what `clade clone` makes, without the helper: a repository
// with the store's objects through alternates, checked out at the project's head.
type cloneFixture struct {
	t   *testing.T
	s   *Store
	dir string
}

func (c *cloneFixture) git(args ...string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=agent:builder-7", "GIT_AUTHOR_EMAIL=b@agent.clade.invalid", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@x.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (c *cloneFixture) commit(name, content, message string) string {
	c.t.Helper()
	putFile(c.t, filepath.Join(c.dir, name), content)
	c.git("add", "-A")
	c.git("commit", "-q", "-m", message)
	return c.git("rev-parse", "HEAD")
}

func newCloneFixture(t *testing.T, s *Store, project string) *cloneFixture {
	t.Helper()
	c := &cloneFixture{t: t, s: s, dir: t.TempDir()}
	c.git("init", "-q", "--initial-branch=main")
	putFile(t, filepath.Join(c.dir, ".git", "objects", "info", "alternates"), filepath.Join(s.GitDir, "objects")+"\n")
	head, err := s.Executor().ProjectHead(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	c.git("checkout", "-q", "-B", "main", head)
	return c
}

func (c *cloneFixture) request(project, dst, commit, expected string) ReceiveRequest {
	return ReceiveRequest{Project: project, Dst: dst, Commit: commit, Expected: expected, CloneGitDir: filepath.Join(c.dir, ".git")}
}

func TestReceiveKilledAfterObjectCopyRetries(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	c := newCloneFixture(t, s, "apps/site")
	old := branchHead(t, s, "apps/site", MainBranch)
	tip := c.commit("b.txt", "b\n", "Add b")
	workspace := s.WorkspacePath("apps/site")

	killed := errors.New("killed")
	s.afterReceiveObjects = func() error { return killed }
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, old)); !errors.Is(err, killed) {
		t.Fatalf("error = %v", err)
	}
	if got := branchHead(t, s, "apps/site", MainBranch); got != old {
		t.Errorf("main moved to %s", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "b.txt")); err == nil {
		t.Error("the workspace changed")
	}
	// The objects are in the store, unreferenced; a retry is a plain push.
	if ok, err := s.Executor().HasCommit(ctx, tip); err != nil || !ok {
		t.Fatalf("copied objects: %v, %v", ok, err)
	}
	s.afterReceiveObjects = nil
	result, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, old))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ReceiveUpdated || result.Commits != 1 || branchHead(t, s, "apps/site", MainBranch) != tip {
		t.Errorf("result = %+v", result)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "b.txt")); err != nil || string(data) != "b\n" {
		t.Errorf("workspace: %q, %v", data, err)
	}
}

func TestReceiveKilledBeforeRefPutsWorkspaceBack(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	c := newCloneFixture(t, s, "apps/site")
	old := branchHead(t, s, "apps/site", MainBranch)
	tip := c.commit("b.txt", "b\n", "Add b")
	workspace := s.WorkspacePath("apps/site")

	killed := errors.New("killed")
	s.beforeReceiveRef = func() error {
		if _, err := os.Stat(filepath.Join(workspace, "b.txt")); err != nil {
			t.Errorf("the workspace was not updated before the ref: %v", err)
		}
		return killed
	}
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, old)); !errors.Is(err, killed) {
		t.Fatalf("error = %v", err)
	}
	if got := branchHead(t, s, "apps/site", MainBranch); got != old {
		t.Errorf("main moved to %s", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "b.txt")); err == nil {
		t.Error("the workspace kept the pushed file")
	}
	status, err := s.Status(ctx, projectOptions(), "apps/site")
	if err != nil || len(status.Summary.Changes) != 0 {
		t.Errorf("status = %+v, %v", status, err)
	}
	s.beforeReceiveRef = nil
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, old)); err != nil {
		t.Fatal(err)
	}
}

func TestReceiveHeadMovedAndRefRules(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	c := newCloneFixture(t, s, "apps/site")
	seen := branchHead(t, s, "apps/site", MainBranch)
	tip := c.commit("b.txt", "b\n", "Add b")

	// Somebody commits through clade after the client listed the refs.
	putFile(t, filepath.Join(s.WorkspacePath("apps/site"), "c.txt"), "c\n")
	if _, err := s.Commit(ctx, projectOptions(), "apps/site", CommitOptions{Message: "Theirs"}); err != nil {
		t.Fatal(err)
	}
	theirs := branchHead(t, s, "apps/site", MainBranch)
	_, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, seen))
	wantCode(t, err, clierr.HeadMoved)
	if !clierr.From(err).Retryable {
		t.Error("HEAD_MOVED of a push must be retryable")
	}
	// Without a listing the client has no opinion, and the push is not a descendant.
	_, err = s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, ""))
	wantCode(t, err, clierr.NonFastForward)
	if got := branchHead(t, s, "apps/site", MainBranch); got != theirs {
		t.Errorf("main = %s", got)
	}

	// A branch that appeared since the listing is HEAD_MOVED as well.
	createBranch(t, s, "apps/site", "taken", "HEAD")
	_, err = s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/taken", tip, ""))
	if code := clierr.From(err).Code; code != clierr.HeadMoved && code != clierr.NonFastForward {
		t.Errorf("existing branch: %v", err)
	}

	for _, test := range []struct {
		dst, commit string
		code        clierr.Code
	}{
		{"refs/tags/v1", tip, clierr.RefNotAllowed},
		{"refs/heads/Bad", tip, clierr.InvalidBranchName},
		{"refs/heads/main", "", clierr.CannotDeleteMain},
	} {
		_, err := s.Receive(ctx, projectOptions(), c.request("apps/site", test.dst, test.commit, ""))
		wantCode(t, err, test.code)
	}
	// Read-only wins over everything else; an actor is needed to write.
	req := c.request("apps/site", "refs/heads/main", tip, "")
	req.ReadOnly = true
	_, err = s.Receive(ctx, projectOptions(), req)
	wantCode(t, err, clierr.UpstreamReadOnly)
	_, err = s.Receive(ctx, Options{LockTimeout: projectOptions().LockTimeout}, c.request("apps/site", "refs/heads/new", tip, ""))
	wantCode(t, err, clierr.ActorRequired)
}

// staleDelete is a branch the client listed at seen, with a workspace holding
// an ignored file, and a clone to push from.
func staleDelete(t *testing.T) (s *Store, c *cloneFixture, workspace, seen string) {
	t.Helper()
	s = projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	c = newCloneFixture(t, s, "apps/site")
	b := createBranch(t, s, "apps/site", "agent/fix", "")
	putFile(t, filepath.Join(b.Workspace, ".env"), "SECRET=1\n")
	return s, c, b.Workspace, b.Head
}

// untouched fails unless every ref is as it was, the workspace is in place and
// nothing went to trash.
func untouched(t *testing.T, s *Store, workspace, refs string) {
	t.Helper()
	if got := runGit(t, s.Executor(), "for-each-ref"); got != refs {
		t.Errorf("refs changed:\n%s\nwant:\n%s", got, refs)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".env")); err != nil {
		t.Errorf("workspace: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(s.Root, ".store", "trash")); err != nil || len(entries) != 0 {
		t.Errorf("trash = %v, %v", entries, err)
	}
}

func TestReceiveStaleDeleteIsRefused(t *testing.T) {
	t.Parallel()
	s, c, workspace, seen := staleDelete(t)
	ctx := context.Background()
	// A colleague commits after the client listed the branches.
	putFile(t, filepath.Join(workspace, "theirs.txt"), "theirs\n")
	theirs := commitOn(t, s, "apps/site", "agent/fix", "Theirs").Head
	refs := runGit(t, s.Executor(), "for-each-ref")
	for _, dryRun := range []bool{true, false} {
		req := c.request("apps/site", "refs/heads/agent/fix", "", seen)
		req.DryRun = dryRun
		_, err := s.Receive(ctx, projectOptions(), req)
		wantCode(t, err, clierr.HeadMoved)
		failure := clierr.From(err)
		if !failure.Retryable || failure.Data["expected"] != seen || failure.Data["head"] != theirs {
			t.Errorf("dry run %v: %+v", dryRun, failure)
		}
		untouched(t, s, workspace, refs)
	}
	// The head the client sees now deletes; a dry run says so and does nothing.
	req := c.request("apps/site", "refs/heads/agent/fix", "", theirs)
	req.DryRun = true
	if result, err := s.Receive(ctx, projectOptions(), req); err != nil || result.Outcome != ReceiveDeleted || result.Changed() {
		t.Fatalf("dry run = %+v, %v", result, err)
	}
	untouched(t, s, workspace, refs)
	req.DryRun = false
	if result, err := s.Receive(ctx, projectOptions(), req); err != nil || result.Outcome != ReceiveDeleted || result.Previous != theirs {
		t.Fatalf("delete = %+v, %v", result, err)
	}
	if got := runGit(t, s.Executor(), "for-each-ref", "refs/heads/projects/apps/site/_b/agent/fix"); got != "" {
		t.Errorf("branch left: %s", got)
	}
}

func TestReceiveDeleteRules(t *testing.T) {
	t.Parallel()
	s, c, workspace, seen := staleDelete(t)
	ctx := context.Background()
	refs := runGit(t, s.Executor(), "for-each-ref")
	other := strings.Repeat("1", 40)
	for _, dryRun := range []bool{true, false} {
		for _, test := range []struct {
			dst, expected string
			code          clierr.Code
		}{
			{"refs/heads/agent/fix", "not-a-commit", clierr.InvalidArgument},
			{"refs/heads/agent/fix", seen[:12], clierr.InvalidArgument},
			{"refs/heads/main", other, clierr.CannotDeleteMain},
			{"refs/heads/missing", other, clierr.BranchNotFound},
			{"refs/heads/missing", "", clierr.BranchNotFound},
		} {
			req := c.request("apps/site", test.dst, "", test.expected)
			req.DryRun = dryRun
			// A dry run of deleting main writes nothing either way.
			_, err := s.Receive(ctx, projectOptions(), req)
			wantCode(t, err, test.code)
		}
	}
	untouched(t, s, workspace, refs)
	// A client that never listed the branches has no expected head to give.
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/agent/fix", "", "")); err != nil {
		t.Fatal(err)
	}
}

// The head that counts is the one under the branch lock: a branch that advances
// after the push's first look at it is not deleted.
func TestReceiveDeleteChecksHeadUnderLock(t *testing.T) {
	t.Parallel()
	s, c, workspace, seen := staleDelete(t)
	ctx := context.Background()
	held, err := lock.Acquire(ctx, s.branchLockPath("apps/site", "agent/fix"), lock.Exclusive, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	done := make(chan error, 1)
	go func() {
		_, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/agent/fix", "", seen))
		done <- err
	}()
	// The delete takes the name lock just before the branch lock, after its
	// first look: once that lock is busy, the look has happened.
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		probe, err := lock.Acquire(ctx, s.nameLockPath("apps/site", "agent/fix"), lock.Exclusive, 0)
		if err != nil {
			wantCode(t, err, clierr.Locked)
			break
		}
		if err := probe.Release(); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the delete never reached the locks")
		}
	}
	theirs, err := s.writeCommit(ctx, projectOptions(), commitInput{Tree: runGit(t, s.Executor(), "rev-parse", seen+"^{tree}"), Parent: seen, Message: "Theirs", Op: "commit", Branch: "agent/fix"})
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, s.Executor(), "update-ref", s.BranchRef("apps/site", "agent/fix"), theirs, seen)
	refs := runGit(t, s.Executor(), "for-each-ref")
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	wantCode(t, <-done, clierr.HeadMoved)
	untouched(t, s, workspace, refs)
}

func TestReceiveNewBranchRecordsPush(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	c := newCloneFixture(t, s, "apps/site")
	tip := c.commit("b.txt", "b\n", "Add b")
	result, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/agent/fix", tip, ""))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != ReceiveCreated || branchHead(t, s, "apps/site", "agent/fix") != tip {
		t.Errorf("result = %+v", result)
	}
	record, err := s.readBranchCreation("apps/site", "agent/fix")
	if err != nil || record == nil || record.From != "push" || record.FromCommit != tip {
		t.Errorf("creation record = %+v, %v", record, err)
	}
	if data, err := os.ReadFile(filepath.Join(s.BranchWorkspace("apps/site", "agent/fix"), "b.txt")); err != nil || string(data) != "b\n" {
		t.Errorf("workspace: %q, %v", data, err)
	}
	// Deleting it again.
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/agent/fix", "", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Executor().BranchHead(ctx, "apps/site", "agent/fix"); clierr.From(err).Code != clierr.BranchNotFound {
		t.Errorf("branch after delete: %v", err)
	}
}

// objectCounts reads the store's loose-object and pack counts.
func objectCounts(t *testing.T, s *Store) (loose, packs int64) {
	t.Helper()
	stats, err := s.Executor().ObjectStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return stats.Loose, stats.Packs
}

func TestReceiveSmallPushIsLooseLargePushIsPack(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	ctx := context.Background()
	c := newCloneFixture(t, s, "apps/site")

	// A small push becomes loose objects and adds no pack, whether or not it
	// carries deltas against objects the store has (a thin pack).
	old := branchHead(t, s, "apps/site", MainBranch)
	big := strings.Repeat("a line of text that deltas well\n", 400)
	c.commit("big.txt", big, "Add big")
	old = c.git("rev-parse", "HEAD")
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", old, branchHead(t, s, "apps/site", MainBranch))); err != nil {
		t.Fatal(err)
	}
	looseBefore, packsBefore := objectCounts(t, s)
	tip := c.commit("big.txt", big+"one more line\n", "Edit big")
	result, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, old))
	if err != nil {
		t.Fatal(err)
	}
	loose, packs := objectCounts(t, s)
	if result.Packed || result.Objects < 3 || result.Objects >= git.UnpackLimit || packs != packsBefore || loose != looseBefore+int64(result.Objects) {
		t.Errorf("small push: %+v, loose %d -> %d, packs %d -> %d", result, looseBefore, loose, packsBefore, packs)
	}
	if got := branchHead(t, s, "apps/site", MainBranch); got != tip {
		t.Errorf("main = %s", got)
	}

	// A push of git.UnpackLimit objects or more is kept as one pack, thin too.
	files := map[string]string{}
	for i := 0; i < git.UnpackLimit; i++ {
		files[fmt.Sprintf("many/f%03d.txt", i)] = fmt.Sprintf("file %d\n", i)
	}
	for name, content := range files {
		putFile(t, filepath.Join(c.dir, name), content)
	}
	putFile(t, filepath.Join(c.dir, "big.txt"), big+"one more line\nand another\n")
	c.git("add", "-A")
	c.git("commit", "-q", "-m", "Add many")
	next := c.git("rev-parse", "HEAD")
	looseBefore, packsBefore = objectCounts(t, s)
	result, err = s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", next, tip))
	if err != nil {
		t.Fatal(err)
	}
	loose, packs = objectCounts(t, s)
	if !result.Packed || result.Objects < git.UnpackLimit || packs != packsBefore+1 || loose != looseBefore {
		t.Errorf("large push: %+v, loose %d -> %d, packs %d -> %d", result, looseBefore, loose, packsBefore, packs)
	}
	if got := branchHead(t, s, "apps/site", MainBranch); got != next {
		t.Errorf("main = %s", got)
	}
	if _, err := s.Executor().Run(ctx, []string{"fsck", "--strict"}, git.RunOptions{ReadOnly: true}); err != nil {
		t.Errorf("fsck: %v", err)
	}
}

func TestAutoMaintainCountsPacks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	limit := 2
	s.autoPackLimit = &limit
	addPack := func(n int) {
		t.Helper()
		sha, err := s.Executor().Run(ctx, []string{"hash-object", "-w", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(fmt.Sprintf("filler %d\n", n))})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Executor().Run(ctx, []string{"pack-objects", "-q", filepath.Join(s.GitDir, "objects", "pack", "pack")}, git.RunOptions{Stdin: bytes.NewReader(sha)}); err != nil {
			t.Fatal(err)
		}
	}
	_, base := objectCounts(t, s)
	for n := 0; int64(n) < int64(limit)-base; n++ {
		addPack(n)
	}
	if _, packs := objectCounts(t, s); packs != int64(limit) {
		t.Fatalf("packs = %d", packs)
	}
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	if note := s.AutoMaintain(ctx); note != "" {
		t.Fatalf("at the limit: %q", note)
	}
	addPack(100)
	addPack(101)
	t.Setenv("CLADE_AUTO_MAINTAIN", "0")
	if note := s.AutoMaintain(ctx); note != "" {
		t.Fatalf("disabled: %q", note)
	}
	if _, packs := objectCounts(t, s); packs <= int64(limit) {
		t.Fatalf("disabled maintenance repacked: %d", packs)
	}
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	if note := s.AutoMaintain(ctx); !strings.Contains(note, "automatic maintenance ran") {
		t.Fatalf("over the limit: %q", note)
	}
	if _, packs := objectCounts(t, s); packs > int64(limit) {
		t.Errorf("packs after maintenance = %d", packs)
	}
}
