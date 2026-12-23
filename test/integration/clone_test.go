package integration

// Roadmap spec 30: clade clone and the clade:: remote, driven with real git
// against the built binary. git finds git-remote-clade next to clade, on a PATH
// that is put together for the git processes spawned here and no others.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/testutil"
)

// gitEnv is the environment of the plain git a person or agent would run: no
// developer settings, the helper's folder in front of PATH.
func gitEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	env := []string{
		"PATH=" + filepath.Dir(binary) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=someone", "GIT_COMMITTER_EMAIL=someone@example.invalid",
	}
	return append(env, extra...)
}

type clone struct {
	t   *testing.T
	dir string
	env []string
}

// plainGit runs git in dir and returns what it printed.
func (c *clone) git(args ...string) result {
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	cmd.Env = c.env
	return collect(cmd)
}

func (c *clone) mustGit(args ...string) string {
	c.t.Helper()
	r := c.git(args...)
	if r.code != 0 {
		c.t.Fatalf("git %v: exit %d\n%s\n%s", args, r.code, r.stdout, r.stderr)
	}
	return strings.TrimSpace(r.stdout)
}

func (c *clone) write(name, content string) {
	c.t.Helper()
	path := filepath.Join(c.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *clone) commit(name, content, message string) {
	c.t.Helper()
	c.write(name, content)
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", message)
}

// cloneOf makes a clone of a project, as actor agent:integration.
func cloneOf(t *testing.T, root, project string, args ...string) *clone {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work")
	mustRun(t, root, append([]string{"clone", project, dir}, args...)...)
	return &clone{t: t, dir: dir, env: gitEnv(t)}
}

var seededFixture = sync.OnceValues(func() (string, error) {
	// TestMain removes the build directory after all tests have finished.
	root := filepath.Join(filepath.Dir(binary), "seeded-store")
	for _, args := range [][]string{{"init"}, {"create", "apps/site"}} {
		if result := run(root, args...); result.code != 0 {
			return "", fmt.Errorf("clade %v: exit %d (%v)\n%s\n%s", args, result.code, result.err, result.stdout, result.stderr)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "site", "index.html"), []byte("<h1>hi</h1>\n"), 0644); err != nil {
		return "", err
	}
	if result := run(root, "commit", "apps/site", "-m", "Add index"); result.code != 0 {
		return "", fmt.Errorf("seed apps/site: exit %d (%v)\n%s\n%s", result.code, result.err, result.stdout, result.stderr)
	}
	return root, nil
})

// seeded returns a private copy of a store with one apps/site commit.
func seeded(t *testing.T) string {
	t.Helper()
	src, err := seededFixture()
	if err != nil {
		t.Fatalf("seed fixture: %v", err)
	}
	root := t.TempDir()
	if err := testutil.CopyFixture(root, src); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	return root
}

func refSnapshot(t *testing.T, root string) string {
	t.Helper()
	return gitRun(t, root, "for-each-ref", "--format=%(refname) %(objectname)")
}

func jsonLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		lines = append(lines, value)
	}
	return lines
}

func mustContain(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in:\n%s", part, text)
		}
	}
}

func TestCloneShapeAndBranches(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "create", "apps/other")
	mustRun(t, root, "branch", "create", "apps/site", "feature")
	mustRun(t, root, "branch", "create", "apps/other", "secret")
	c := cloneOf(t, root, "apps/site")

	// Only this project's branches, as remote branches of origin.
	branches := c.mustGit("for-each-ref", "--format=%(refname)", "refs/remotes")
	mustContain(t, branches, "refs/remotes/origin/main", "refs/remotes/origin/feature")
	if strings.Contains(branches, "secret") || strings.Contains(branches, "upstream") {
		t.Errorf("remote branches = %s", branches)
	}
	if got := c.mustGit("rev-parse", "--abbrev-ref", "main@{upstream}"); got != "origin/main" {
		t.Errorf("tracking = %s", got)
	}
	if got := c.mustGit("show", "HEAD:index.html"); got != "<h1>hi</h1>" {
		t.Errorf("content = %q", got)
	}
	// The exact config of the spec, and no objects of its own.
	config := c.mustGit("config", "--local", "--list")
	for _, line := range []string{
		"remote.origin.url=clade::apps/site", "remote.origin.fetch=+refs/heads/*:refs/remotes/origin/*",
		"clade.root=" + root, "clade.project=apps/site", "user.name=agent:integration", "user.email=integration@agent.clade.invalid",
	} {
		mustContain(t, config, line+"\n")
	}
	if strings.Contains(config, "remote.upstream") {
		t.Errorf("a project that is not a fork has no upstream:\n%s", config)
	}
	alternates, err := os.ReadFile(filepath.Join(c.dir, ".git", "objects", "info", "alternates"))
	if err != nil || strings.TrimSpace(string(alternates)) != filepath.Join(root, ".store", "repo.git", "objects") {
		t.Errorf("alternates = %q, %v", alternates, err)
	}
	if got := c.mustGit("count-objects", "-v"); !strings.Contains(got, "count: 0\n") || !strings.Contains(got, "in-pack: 0\n") {
		t.Errorf("the clone owns objects:\n%s", got)
	}

	// -b picks the branch, --json describes the clone.
	dir := filepath.Join(t.TempDir(), "feature")
	out := mustRun(t, root, "--json", "clone", "apps/site", dir, "-b", "feature").stdout
	line := jsonLines(t, out)[0]
	if line["project"] != "apps/site" || line["branch"] != "feature" || line["origin"] != "clade::apps/site" ||
		line["dir"] != dir || line["actor"] != "agent:integration" {
		t.Errorf("clone json = %v", line)
	}
	if _, ok := line["upstream"]; ok {
		t.Errorf("upstream in %v", line)
	}
	feature := &clone{t: t, dir: dir, env: gitEnv(t)}
	if got := feature.mustGit("rev-parse", "--abbrev-ref", "HEAD"); got != "feature" {
		t.Errorf("checked out %s", got)
	}
}

func TestCloneTargets(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	taken := t.TempDir()
	if err := os.WriteFile(filepath.Join(taken, "file"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	r := run(root, "clone", "apps/site", taken)
	if r.code == 0 || !strings.Contains(r.stderr, "CLONE_TARGET_EXISTS") {
		t.Errorf("non-empty target: %d %s", r.code, r.stderr)
	}
	// An empty folder is fine.
	mustRun(t, root, "clone", "apps/site", t.TempDir())
	// Inside the store, also through a link, is not allowed.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{filepath.Join(root, "inside"), filepath.Join(root, "apps", "site", "sub"), filepath.Join(link, "viaLink")} {
		r := run(root, "clone", "apps/site", target)
		if r.code == 0 || !strings.Contains(r.stderr, "CLONE_TARGET_NOT_ALLOWED") {
			t.Errorf("%s: %d %s", target, r.code, r.stderr)
		}
		if _, err := os.Stat(target); err == nil {
			t.Errorf("%s was created", target)
		}
	}
	// A refused or failed clone leaves nothing behind.
	missing := filepath.Join(t.TempDir(), "never")
	if r := run(root, "clone", "apps/nowhere", missing); r.code == 0 || !strings.Contains(r.stderr, "PROJECT_NOT_FOUND") {
		t.Errorf("missing project: %d %s", r.code, r.stderr)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("clone of a missing project created a folder")
	}
}

func TestCloneWithoutActor(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	dir := filepath.Join(t.TempDir(), "plain")
	cmd := exec.Command(binary, "--root", root, "clone", "apps/site", dir)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	if r := collect(cmd); r.code != 0 {
		t.Fatalf("clone without actor: %d\n%s", r.code, r.stderr)
	}
	c := &clone{t: t, dir: dir, env: gitEnv(t)}
	if r := c.git("config", "--local", "--get", "user.name"); r.code == 0 {
		t.Errorf("user.name = %q without an actor", r.stdout)
	}
}

func TestCloneUpstreamOfFork(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	mustRun(t, root, "fork", "apps/site", "apps/gone")
	mustRun(t, root, "emancipate", "apps/gone", "-m", "own way")

	c := cloneOf(t, root, "apps/fork")
	mustContain(t, c.mustGit("config", "--local", "--list"), "remote.upstream.url=clade::apps/site\n", "remote.upstream.fetch=+refs/heads/main:refs/remotes/upstream/main\n")
	if got := c.mustGit("for-each-ref", "--format=%(refname)", "refs/remotes/upstream"); !strings.Contains(got, "refs/remotes/upstream/main") {
		t.Errorf("upstream refs = %s", got)
	}
	line := jsonLines(t, mustRun(t, root, "--json", "clone", "apps/fork", filepath.Join(t.TempDir(), "j")).stdout)[0]
	if line["upstream"] != "clade::apps/site" {
		t.Errorf("clone json = %v", line)
	}

	gone := cloneOf(t, root, "apps/gone")
	if strings.Contains(gone.mustGit("config", "--local", "--list"), "remote.upstream") {
		t.Error("an emancipated project has no upstream remote")
	}
}

func TestPushMainMovesBranchAndWorkspace(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	cursor := jsonLines(t, mustRun(t, root, "--json", "changes").stdout)[0]["cursor"].(string)
	before := gitRun(t, root, "rev-parse", mainRef("apps/site"))
	c.commit("about.html", "<p>about</p>\n", "Add about page")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	head := c.mustGit("rev-parse", "HEAD")
	if got := gitRun(t, root, "rev-parse", mainRef("apps/site")); got != head || got == before {
		t.Errorf("main = %s, want %s", got, head)
	}
	if data, err := os.ReadFile(filepath.Join(root, "apps", "site", "about.html")); err != nil || string(data) != "<p>about</p>\n" {
		t.Errorf("workspace: %q, %v", data, err)
	}
	if out := mustRun(t, root, "status", "apps/site").stdout; !strings.Contains(out, "clean") {
		t.Errorf("status:\n%s", out)
	}
	if reflog := gitRun(t, root, "reflog", "show", "--format=%gs", mainRef("apps/site")); !strings.HasPrefix(reflog, "clade push agent:integration") {
		t.Errorf("reflog:\n%s", reflog)
	}

	// log: author as actor, op commit, pushed.
	log := mustRun(t, root, "log", "apps/site").stdout
	first := strings.Split(log, "\n")[0]
	mustContain(t, first, "agent:integration", "commit", "Add about page")
	entries := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--limit", "2").stdout)
	if entries[0]["pushed"] != true || entries[0]["op"] != "commit" || entries[0]["actor"] != "agent:integration" || entries[0]["subject"] != "Add about page" {
		t.Errorf("log json = %v", entries[0])
	}
	if _, ok := entries[1]["pushed"]; ok {
		t.Errorf("a commit made by clade is not pushed: %v", entries[1])
	}
	if _, ok := entries[0]["pushed_by"]; ok {
		t.Errorf("author pushed their own commit: %v", entries[0])
	}

	// changes shows the push.
	changes := mustRun(t, root, "--json", "changes", "--since", cursor, "--project", "apps/site").stdout
	pushes := 0
	for _, line := range jsonLines(t, changes) {
		if line["op"] == "push" {
			pushes++
			if line["actor"] != "agent:integration" {
				t.Errorf("push entry = %v", line)
			}
		}
	}
	if pushes != 1 {
		t.Errorf("changes has %d push entries:\n%s", pushes, changes)
	}
	fsck(t, root)
}

func TestPushedByAnotherActor(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.mustGit("config", "user.name", "agent:author")
	c.commit("a.txt", "a\n", "Authored elsewhere")
	// The push is made as somebody else.
	c.env = append(c.env, "CLADE_ACTOR=user:pusher")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	first := strings.Split(mustRun(t, root, "log", "apps/site").stdout, "\n")[0]
	mustContain(t, first, "agent:author", "pushed by user:pusher")
	entry := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--limit", "1").stdout)[0]
	if entry["pushed_by"] != "user:pusher" || entry["actor"] != "agent:author" {
		t.Errorf("log json = %v", entry)
	}
}

// Branches made by one push from a clone on the store's machine share commits:
// both name who pushed them, whichever branch brought them in.
func TestPushedByForBranchesOfOnePush(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.mustGit("config", "user.name", "Jane Doe")
	c.mustGit("checkout", "-q", "-b", "one")
	c.commit("one.txt", "1\n", "One")
	c.mustGit("checkout", "-q", "-b", "two")
	c.commit("two.txt", "2\n", "Two")
	c.env = append(c.env, "CLADE_ACTOR=user:pusher")
	c.mustGit("push", "-q", "origin", "one", "two")
	for branch, want := range map[string]int{"one": 1, "two": 2} {
		text := mustRun(t, root, "log", "apps/site", "-b", branch).stdout
		if got := strings.Count(text, "(pushed by user:pusher)"); got != want {
			t.Errorf("%s: %d commits name the pusher, want %d:\n%s", branch, got, want, text)
		}
	}
}

func TestPushNewBranchDeleteAndRefusals(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.mustGit("switch", "-q", "-c", "agent/fix")
	c.commit("fix.txt", "fix\n", "Fix it")
	if r := c.git("push", "-u", "origin", "agent/fix"); r.code != 0 {
		t.Fatalf("push new branch: %d\n%s", r.code, r.stderr)
	}
	head := c.mustGit("rev-parse", "HEAD")
	if got := gitRun(t, root, "rev-parse", "refs/heads/projects/apps/site/_b/agent/fix"); got != head {
		t.Errorf("branch = %s, want %s", got, head)
	}
	workspace := filepath.Join(root, ".store", "branches", "apps", "site", "_b", "agent", "fix")
	if data, err := os.ReadFile(filepath.Join(workspace, "fix.txt")); err != nil || string(data) != "fix\n" {
		t.Errorf("workspace of the new branch: %q, %v", data, err)
	}
	list := mustRun(t, root, "branch", "list", "apps/site").stdout
	mustContain(t, list, "agent/fix", "agent:integration")
	if got := c.mustGit("rev-parse", "--abbrev-ref", "agent/fix@{upstream}"); got != "origin/agent/fix" {
		t.Errorf("tracking = %s", got)
	}

	// Refusals: main, force, tags, odd refs.
	c.mustGit("switch", "-q", "main")
	if r := c.git("push", "origin", ":main"); r.code == 0 || !strings.Contains(r.stderr, "CANNOT_DELETE_MAIN") {
		t.Errorf("delete main: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("tag", "v1")
	if r := c.git("push", "origin", "v1"); r.code == 0 || !strings.Contains(r.stderr, "REF_NOT_ALLOWED") {
		t.Errorf("tag: %d\n%s", r.code, r.stderr)
	}
	if r := c.git("push", "origin", "main:refs/notes/x"); r.code == 0 || !strings.Contains(r.stderr, "REF_NOT_ALLOWED") {
		t.Errorf("notes ref: %d\n%s", r.code, r.stderr)
	}
	if r := c.git("push", "origin", "main:refs/heads/a+b"); r.code == 0 || !strings.Contains(r.stderr, "INVALID_BRANCH_NAME") {
		t.Errorf("bad name: %d\n%s", r.code, r.stderr)
	}
	// Forced push of a rewritten branch.
	c.mustGit("switch", "-q", "agent/fix")
	c.mustGit("reset", "-q", "--hard", "HEAD~1")
	c.commit("other.txt", "o\n", "Rewrite")
	r := c.git("push", "--force", "origin", "agent/fix")
	if r.code == 0 || !strings.Contains(r.stderr, "NON_FAST_FORWARD") {
		t.Errorf("force push: %d\n%s", r.code, r.stderr)
	}
	if got := gitRun(t, root, "rev-parse", "refs/heads/projects/apps/site/_b/agent/fix"); got != head {
		t.Errorf("branch moved to %s", got)
	}

	// Deleting a branch is a soft delete with a tombstone.
	if r := c.git("push", "origin", ":agent/fix"); r.code != 0 {
		t.Fatalf("delete: %d\n%s", r.code, r.stderr)
	}
	if out := gitRun(t, root, "for-each-ref", "refs/heads/projects/apps/site/_b/agent/fix"); out != "" {
		t.Errorf("branch still there: %s", out)
	}
	if out := gitRun(t, root, "for-each-ref", "refs/clade/deleted/apps/site/_b/agent/fix/"); !strings.Contains(out, head) {
		t.Errorf("tombstones: %q", out)
	}
	if _, err := os.Stat(workspace); err == nil {
		t.Error("the workspace of a deleted branch is still there")
	}
	fsck(t, root)
}

func TestPushBehindThenPull(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.commit("mine.txt", "mine\n", "My change")
	// Someone commits through clade first.
	if err := os.WriteFile(filepath.Join(root, "apps", "site", "theirs.txt"), []byte("theirs\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/site", "-m", "Their change")
	theirs := gitRun(t, root, "rev-parse", mainRef("apps/site"))

	r := c.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatalf("push over someone else's commit succeeded:\n%s", r.stderr)
	}
	if got := gitRun(t, root, "rev-parse", mainRef("apps/site")); got != theirs {
		t.Errorf("main moved to %s", got)
	}
	// Even a forced push is a non-fast-forward.
	if r := c.git("push", "--force", "origin", "main"); r.code == 0 || !strings.Contains(r.stderr, "NON_FAST_FORWARD") {
		t.Errorf("force push: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("pull", "--no-rebase", "--no-edit", "-q")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push after pull: %d\n%s", r.code, r.stderr)
	}
	if got, want := gitRun(t, root, "rev-parse", mainRef("apps/site")), c.mustGit("rev-parse", "HEAD"); got != want {
		t.Errorf("main = %s, want %s", got, want)
	}
	for _, name := range []string{"mine.txt", "theirs.txt"} {
		if _, err := os.Stat(filepath.Join(root, "apps", "site", name)); err != nil {
			t.Errorf("workspace lacks %s", name)
		}
	}
	fsck(t, root)
}

func TestPushRefusesBadHistory(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	snapshot := refSnapshot(t, root)

	// A secret added in an old commit and deleted again is still refused.
	c.commit(".env", "SECRET=1\n", "Add env")
	c.mustGit("rm", "-q", "--cached", ".env")
	c.mustGit("commit", "-q", "-m", "Remove env")
	r := c.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatal("history with .env was accepted")
	}
	mustContain(t, r.stderr, "IGNORED_FILE_PUSHED", ".env", "git reset --soft origin/main", "git rm --cached",
		"The store never versions these files (see .store/ignore). Keep them out of git too")
	if got := refSnapshot(t, root); got != snapshot {
		t.Errorf("a refused push changed the store:\n%s\n--\n%s", snapshot, got)
	}
	// The hint works: one clean commit.
	c.mustGit("reset", "-q", "--soft", "origin/main")
	c.mustGit("rm", "-q", "--cached", "--ignore-unmatch", "--", ".env")
	c.write("kept.txt", "k\n")
	c.mustGit("add", "kept.txt")
	c.mustGit("commit", "-q", "-m", "Clean")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push after the fix: %d\n%s", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "apps", "site", ".env")); err == nil {
		t.Error(".env reached the workspace")
	}
	fsck(t, root)
}

func TestPushRefusesCladeTrailersAndAuthors(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	snapshot := refSnapshot(t, root)

	c.write("a.txt", "a\n")
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", "Sneaky\n\nClade-Op: merge\nClade-Actor: user:boss")
	r := c.git("push", "origin", "main")
	mustContain(t, r.stderr, "TRAILER_NOT_ALLOWED", "Clade-Op: merge", "git commit --amend")
	c.mustGit("commit", "-q", "--amend", "-m", "Honest")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("after amend: %d\n%s", r.code, r.stderr)
	}

	c.write("b.txt", "b\n")
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", "Other author", "--author", "Some Body <body@example.invalid>")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("another author: %d\n%s", r.code, r.stderr)
	}
	if refSnapshot(t, root) == snapshot {
		t.Error("nothing was pushed")
	}
	entries := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--limit", "2").stdout)
	if entries[0]["actor"] != "Some Body" || entries[0]["subject"] != "Other author" {
		t.Errorf("log = %v", entries[0])
	}
}

func TestPushContentRules(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.write("link", "x")
	if err := os.Remove(filepath.Join(c.dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("index.html", filepath.Join(c.dir, "link")); err != nil {
		t.Fatal(err)
	}
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", "A link")
	if r := c.git("push", "origin", "main"); r.code == 0 || !strings.Contains(r.stderr, "SYMLINK_NOT_ALLOWED") {
		t.Errorf("symlink: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("reset", "-q", "--hard", "origin/main")

	big := strings.Repeat("x", 100<<20+1)
	c.commit("big.bin", big, "Big")
	if r := c.git("push", "origin", "main"); r.code == 0 || !strings.Contains(r.stderr, "FILE_TOO_LARGE") {
		t.Errorf("big file: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("reset", "-q", "--hard", "origin/main")

	// The operator's own rules are checked, not only the default ones.
	rules, err := os.OpenFile(filepath.Join(root, ".store", "ignore"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rules.WriteString("node_modules/\n")
	if err := errors.Join(err, rules.Close()); err != nil {
		t.Fatal(err)
	}
	c.commit("node_modules/pkg/index.js", "x\n", "Dependencies")
	if r := c.git("push", "origin", "main"); r.code == 0 || !strings.Contains(r.stderr, "IGNORED_FILE_PUSHED") {
		t.Errorf("node_modules: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("reset", "-q", "--hard", "origin/main")

	// Build output is the project's choice: the default rules don't refuse it.
	c.commit("dist/app.js", "x\n", "Build output")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Errorf("dist: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("reset", "-q", "--hard", "origin/main")

	// A message of only whitespace is not a subject.
	c.write("c.txt", "c\n")
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "--allow-empty-message", "--cleanup=verbatim", "-m", "  ")
	if r := c.git("push", "origin", "main"); r.code == 0 || !strings.Contains(r.stderr, "INVALID_ARGUMENT") {
		t.Errorf("empty subject: %d\n%s", r.code, r.stderr)
	}
}

func TestPushUpstreamMergeCountsAsUpdate(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	if err := os.WriteFile(filepath.Join(root, "apps", "site", "template.txt"), []byte("new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/site", "-m", "Template change")
	if out := mustRun(t, root, "forks", "apps/site", "--behind").stdout; !strings.Contains(out, "apps/fork") || !strings.Contains(out, "1 behind") {
		t.Fatalf("fork should be behind:\n%s", out)
	}

	c := cloneOf(t, root, "apps/fork")
	c.mustGit("fetch", "-q", "upstream")
	c.mustGit("merge", "-q", "--no-edit", "upstream/main")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	out := mustRun(t, root, "forks", "apps/site", "--behind").stdout
	mustContain(t, out, "0 forks")
	if data, err := os.ReadFile(filepath.Join(root, "apps", "fork", "template.txt")); err != nil || string(data) != "new\n" {
		t.Errorf("workspace: %q, %v", data, err)
	}
	// --missing reads ancestry too: the template's commit is in the fork now.
	if out := mustRun(t, root, "forks", "apps/site", "--missing", "HEAD").stdout; !strings.Contains(out, "0 of 1 fork don't have") {
		t.Errorf("forks --missing:\n%s", out)
	}
}

func TestPushMergeChangingOwnedPath(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	if err := os.WriteFile(filepath.Join(root, "apps", "fork", ".clade-own"), []byte("brand.txt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "fork", "brand.txt"), []byte("mine\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/fork", "-m", "Own brand")
	// The template changes brand.txt as well as another file.
	if err := os.WriteFile(filepath.Join(root, "apps", "site", "brand.txt"), []byte("theirs\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "apps", "site", "other.txt"), []byte("o\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/site", "-m", "Template change")

	c := cloneOf(t, root, "apps/fork")
	c.mustGit("fetch", "-q", "upstream")
	// Taking the template's brand.txt changes an owned path.
	c.mustGit("merge", "-q", "--no-edit", "-X", "theirs", "upstream/main")
	snapshot := refSnapshot(t, root)
	// brand.txt was added by the fork only after the fork point: a modify/add
	// merge may conflict; make the merge take the template's file explicitly.
	if got := c.mustGit("show", "HEAD:brand.txt"); got != "theirs" {
		c.mustGit("checkout", "upstream/main", "--", "brand.txt")
		c.mustGit("commit", "-q", "--amend", "--no-edit")
	}
	r := c.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatalf("a merge that changes an owned path was accepted")
	}
	mustContain(t, r.stderr, "OWNED_PATH_CHANGED", "brand.txt", "git checkout HEAD^1 -- brand.txt && git commit --amend --no-edit")
	if refSnapshot(t, root) != snapshot {
		t.Error("store changed")
	}
	// The hint fixes it.
	c.mustGit("checkout", "HEAD^1", "--", "brand.txt")
	c.mustGit("commit", "-q", "--amend", "--no-edit")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("after the fix: %d\n%s", r.code, r.stderr)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "apps", "fork", "brand.txt")); string(data) != "mine\n" {
		t.Errorf("brand.txt = %q", data)
	}
	if out := mustRun(t, root, "forks", "apps/site", "--behind").stdout; !strings.Contains(out, "0 forks") {
		t.Errorf("forks:\n%s", out)
	}
}

func TestPushCrossProjectHistory(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "create", "apps/other")
	if err := os.WriteFile(filepath.Join(root, "apps", "other", "o.txt"), []byte("o\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/other", "-m", "Other work")
	otherHead := gitRun(t, root, "rev-parse", mainRef("apps/other"))

	// The other project's objects are visible through the shared store; building
	// on them and pushing is refused.
	c := cloneOf(t, root, "apps/site")
	c.mustGit("switch", "-q", "-c", "mixed", otherHead)
	c.commit("mixed.txt", "m\n", "Built on another project")
	snapshot := refSnapshot(t, root)
	r := c.git("push", "origin", "mixed")
	if r.code == 0 {
		t.Fatal("cross-project history accepted")
	}
	mustContain(t, r.stderr, "CROSS_PROJECT_HISTORY", "Recreate the change on top of")
	if refSnapshot(t, root) != snapshot {
		t.Error("store changed")
	}
	// Recreating the change on the project's own history works, and an earlier
	// refused push does not stand in its way.
	c.mustGit("switch", "-q", "-c", "clean", "origin/main")
	c.commit("mixed.txt", "m\n", "Recreated")
	if r := c.git("push", "origin", "clean"); r.code != 0 {
		t.Fatalf("clean push: %d\n%s", r.code, r.stderr)
	}
}

func TestPushToUpstreamIsRefused(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	c := cloneOf(t, root, "apps/fork")
	c.commit("x.txt", "x\n", "Change")
	snapshot := refSnapshot(t, root)
	for _, args := range [][]string{{"push", "upstream", "main:main"}, {"push", "upstream", "HEAD:refs/heads/mine"}, {"push", "upstream", ":main"}} {
		r := c.git(args...)
		if r.code == 0 || !strings.Contains(r.stderr, "UPSTREAM_READ_ONLY") {
			t.Errorf("git %v: %d\n%s", args, r.code, r.stderr)
		}
	}
	if refSnapshot(t, root) != snapshot {
		t.Error("store changed")
	}
}

func TestPushRefusesDirtyWorkspaceAndMerge(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.commit("new.txt", "n\n", "Change")
	// Uncommitted work in the clade workspace.
	workspace := filepath.Join(root, "apps", "site")
	if err := os.WriteFile(filepath.Join(workspace, "draft.txt"), []byte("draft\n"), 0644); err != nil {
		t.Fatal(err)
	}
	snapshot := refSnapshot(t, root)
	r := c.git("push", "origin", "main")
	if r.code == 0 {
		t.Fatal("push over uncommitted work was accepted")
	}
	mustContain(t, r.stderr, "DIRTY_WORKSPACE", "draft.txt")
	if refSnapshot(t, root) != snapshot {
		t.Error("store refs changed")
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "draft.txt")); err != nil || string(data) != "draft\n" {
		t.Errorf("the draft was touched: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "new.txt")); err == nil {
		t.Error("the workspace was updated")
	}
	// Committing the draft makes the clone stale; after pull it goes through.
	mustRun(t, root, "commit", "apps/site", "-m", "Draft")
	c.mustGit("pull", "--no-rebase", "--no-edit", "-q")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
}

func TestCloneSurvivesMaintenance(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	c.commit("one.txt", "1\n", "One")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	// gc in the clone, and a full maintenance of the store.
	c.mustGit("gc", "-q", "--prune=now")
	mustRun(t, root, "maintain", "--full")
	if out := c.mustGit("fsck", "--connectivity-only"); strings.Contains(out, "missing") {
		t.Errorf("fsck:\n%s", out)
	}
	c.mustGit("fetch", "-q", "origin")
	c.commit("two.txt", "2\n", "Two")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push after maintenance: %d\n%s", r.code, r.stderr)
	}
	if got := c.mustGit("log", "--format=%s", "-3"); got != "Two\nOne\nAdd index" {
		t.Errorf("log:\n%s", got)
	}
	fsck(t, root)
}

func TestHelperRootFromEnvironment(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	// ls-remote needs no clone: the store comes from CLADE_ROOT, and a project
	// that is not a clone's own is read-only.
	cmd := exec.Command("git", "ls-remote", "clade::apps/site")
	cmd.Env = gitEnv(t, "CLADE_ROOT="+root)
	r := collect(cmd)
	if r.code != 0 {
		t.Fatalf("ls-remote: %d\n%s", r.code, r.stderr)
	}
	mustContain(t, r.stdout, "refs/heads/main", "HEAD")
	if got, want := strings.Fields(r.stdout)[0], gitRun(t, root, "rev-parse", mainRef("apps/site")); got != want {
		t.Errorf("head = %s, want %s", got, want)
	}
	cmd = exec.Command("git", "ls-remote", "clade::apps/site")
	cmd.Env = gitEnv(t)
	if r := collect(cmd); r.code == 0 || !strings.Contains(r.stderr, "STORE_NOT_FOUND") {
		t.Errorf("no root: %d\n%s", r.code, r.stderr)
	}
}

// storeCounts reads the store's loose-object and pack counts.
func storeCounts(t *testing.T, root string) (loose, packs int) {
	t.Helper()
	for _, line := range strings.Split(gitRun(t, root, "count-objects", "-v"), "\n") {
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "count":
			loose, _ = strconv.Atoi(value)
		case "packs":
			packs, _ = strconv.Atoi(value)
		}
	}
	return loose, packs
}

// commitMany commits count new small files in one commit.
func (c *clone) commitMany(prefix string, count int, message string) {
	c.t.Helper()
	for i := 0; i < count; i++ {
		c.write(fmt.Sprintf("%s/f%03d.txt", prefix, i), fmt.Sprintf("%s %d\n", prefix, i))
	}
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", message)
}

// addPacks puts small packs into the store until it has n of them, without
// going through clade, the way many earlier pushes would have.
func addPacks(t *testing.T, root string, n int) {
	t.Helper()
	gitDir := filepath.Join(root, ".store", "repo.git")
	for {
		if _, packs := storeCounts(t, root); packs >= n {
			return
		}
		filler := fmt.Sprintf("filler %d\n", time.Now().UnixNano())
		run := func(stdin string, args ...string) string {
			cmd := exec.Command("git", append([]string{"--git-dir", gitDir}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
			cmd.Stdin = strings.NewReader(stdin)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return string(out)
		}
		sha := strings.TrimSpace(run(filler, "hash-object", "-w", "--stdin"))
		run(sha+"\n", "pack-objects", "-q", filepath.Join(gitDir, "objects", "pack", "pack"))
	}
}

func TestPushSmallIsLooseLargeIsOnePack(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	looseBefore, packsBefore := storeCounts(t, root)

	c.commit("small.txt", "small\n", "A small push")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	loose, packs := storeCounts(t, root)
	if packs != packsBefore || loose < looseBefore+3 {
		t.Errorf("small push: loose %d -> %d, packs %d -> %d; want only loose objects", looseBefore, loose, packsBefore, packs)
	}

	c.commitMany("many", 120, "A large push")
	looseBefore = loose
	r := c.git("push", "origin", "main")
	if r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	loose, packs = storeCounts(t, root)
	if packs != packsBefore+1 || loose != looseBefore {
		t.Errorf("large push: loose %d -> %d, packs %d -> %d; want one new pack", looseBefore, loose, packsBefore, packs)
	}
	if head := c.mustGit("rev-parse", "HEAD"); gitRun(t, root, "rev-parse", mainRef("apps/site")) != head {
		t.Error("main did not move")
	}
	fsck(t, root)
}

func TestPushesTriggerAutoMaintenance(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	// 49 packs; each large push adds one, and the 51st pack is over git's
	// gc.autoPackLimit of 50.
	addPacks(t, root, 49)
	c.commitMany("one", 120, "First large push")
	r := c.git("push", "origin", "main")
	if r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	if _, packs := storeCounts(t, root); packs != 50 || strings.Contains(r.stderr, "automatic maintenance") {
		t.Fatalf("at the limit: %d packs\n%s", packs, r.stderr)
	}
	c.commitMany("two", 120, "Second large push")
	r = c.git("push", "origin", "main")
	if r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	mustContain(t, r.stderr, "automatic maintenance ran")
	if _, packs := storeCounts(t, root); packs > 10 {
		t.Errorf("packs after maintenance = %d", packs)
	}
	// The push itself is whole: the branch moved, and the clone is in step.
	if head := c.mustGit("rev-parse", "HEAD"); gitRun(t, root, "rev-parse", mainRef("apps/site")) != head {
		t.Error("main did not move")
	}
	if got := c.mustGit("rev-parse", "origin/main"); got != c.mustGit("rev-parse", "HEAD") {
		t.Errorf("origin/main = %s", got)
	}
	fsck(t, root)
}

func TestPushAutoMaintenanceCanBeDisabledAndSkipsNoChange(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	addPacks(t, root, 60)
	c.env = append(c.env, "CLADE_AUTO_MAINTAIN=0")
	c.commitMany("one", 120, "A large push")
	r := c.git("push", "origin", "main")
	if r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	if _, packs := storeCounts(t, root); packs != 61 || strings.Contains(r.stderr, "automatic maintenance") {
		t.Errorf("disabled: %d packs\n%s", packs, r.stderr)
	}
	// A push that changes no ref doesn't run it either, even when enabled.
	c.env = c.env[:len(c.env)-1]
	if r := c.git("push", "origin", "main"); r.code != 0 || strings.Contains(r.stderr, "automatic maintenance") {
		t.Errorf("up to date: %d\n%s", r.code, r.stderr)
	}
	if _, packs := storeCounts(t, root); packs != 61 {
		t.Errorf("packs = %d", packs)
	}
	// The next push that moves a ref does.
	c.commit("next.txt", "next\n", "Next")
	r = c.git("push", "origin", "main")
	if r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.stderr)
	}
	mustContain(t, r.stderr, "automatic maintenance ran")
}

func TestPushMergeDirectionAgainstUpstream(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	// The fork has work of its own, and the template moves on.
	if err := os.WriteFile(filepath.Join(root, "apps", "fork", "mine.txt"), []byte("mine\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/fork", "-m", "Fork work")
	if err := os.WriteFile(filepath.Join(root, "apps", "site", "template.txt"), []byte("new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "commit", "apps/site", "-m", "Template change")

	c := cloneOf(t, root, "apps/fork")
	c.mustGit("fetch", "-q", "upstream")
	storeMain := func() string { return gitRun(t, root, "rev-parse", mainRef("apps/fork")) }
	before := storeMain()

	// Merging the project into the template's branch makes the template's
	// history the first-parent line of the project.
	c.mustGit("checkout", "-q", "-b", "x", "upstream/main")
	c.mustGit("merge", "-q", "--no-edit", "main")
	if parents := c.mustGit("log", "-1", "--format=%P"); !strings.HasPrefix(parents, c.mustGit("rev-parse", "upstream/main")) {
		t.Fatalf("test setup: upstream is not the first parent: %s", parents)
	}
	snapshot := refSnapshot(t, root)
	r := c.git("push", "origin", "x:main")
	if r.code == 0 {
		t.Fatal("a merge with the upstream as its first parent was accepted")
	}
	mustContain(t, r.stderr, "CROSS_PROJECT_HISTORY", "of the upstream")
	if storeMain() != before || refSnapshot(t, root) != snapshot {
		t.Error("store changed")
	}
	// The same through a new branch name.
	if r := c.git("push", "origin", "x"); r.code == 0 || !strings.Contains(r.stderr, "CROSS_PROJECT_HISTORY") {
		t.Errorf("new branch: %d\n%s", r.code, r.stderr)
	}
	if refSnapshot(t, root) != snapshot {
		t.Error("store changed")
	}

	// A commit of its own on top of the template first changes nothing.
	c.mustGit("checkout", "-q", "-b", "y", "upstream/main")
	c.commit("y.txt", "y\n", "Commit on the template")
	c.mustGit("merge", "-q", "--no-edit", "main")
	if r := c.git("push", "origin", "y"); r.code == 0 || !strings.Contains(r.stderr, "CROSS_PROJECT_HISTORY") {
		t.Errorf("merge on a template-based line: %d\n%s", r.code, r.stderr)
	}
	if refSnapshot(t, root) != snapshot {
		t.Error("store changed")
	}

	// The usual direction, from the project's own branch, is accepted.
	c.mustGit("checkout", "-q", "main")
	c.mustGit("merge", "-q", "--no-edit", "upstream/main")
	if r := c.git("push", "origin", "main"); r.code != 0 {
		t.Fatalf("normal merge: %d\n%s", r.code, r.stderr)
	}
	if storeMain() != c.mustGit("rev-parse", "HEAD") {
		t.Error("main did not move")
	}
	if out := mustRun(t, root, "forks", "apps/site", "--behind").stdout; !strings.Contains(out, "0 forks") {
		t.Errorf("forks:\n%s", out)
	}

	// Branches that point at a template commit, or that carry plain commits on
	// top of one, are not merges and are taken as before.
	c.mustGit("checkout", "-q", "main")
	if r := c.git("push", "origin", "upstream/main:refs/heads/tracking"); r.code != 0 {
		t.Fatalf("branch at an upstream commit: %d\n%s", r.code, r.stderr)
	}
	c.mustGit("checkout", "-q", "-b", "on-template", "upstream/main")
	c.commit("on-template.txt", "x\n", "Commit on the template")
	if r := c.git("push", "origin", "on-template"); r.code != 0 {
		t.Fatalf("commit on top of the upstream: %d\n%s", r.code, r.stderr)
	}
}
