package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

const pushToken = "ghp_T0kenValue123456"

// gitIn runs plain git in dir, with a fixed identity, and returns its output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=x@x", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@x",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRemote(t *testing.T) (dir, url string) {
	t.Helper()
	dir = t.TempDir()
	gitIn(t, dir, "init", "--bare", "-q", "--initial-branch=unused")
	return dir, "file://" + dir
}

// remoteCommit adds a commit on top of a branch of the bare remote, or as a
// new root when the branch doesn't exist, the way someone pushing there would.
func remoteCommit(t *testing.T, remote, branch string) string {
	t.Helper()
	tree := gitIn(t, remote, "hash-object", "-t", "tree", "-w", "/dev/null")
	args := []string{"commit-tree", tree, "-m", "work on the remote"}
	if head, err := exec.Command("git", "-C", remote, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output(); err == nil {
		args = append(args, "-p", strings.TrimSpace(string(head)))
	}
	sha := gitIn(t, remote, args...)
	gitIn(t, remote, "update-ref", "refs/heads/"+branch, sha)
	return sha
}

type pushRig struct {
	s        *Store
	hooks    *RemoteTestHooks
	mu       sync.Mutex
	commands [][]string
}

func newPushRig(t *testing.T) *pushRig {
	t.Helper()
	r := &pushRig{s: projectStore(t)}
	r.hooks = &RemoteTestHooks{RemoteHooks: git.RemoteHooks{AllowFile: true, Observe: func(c *exec.Cmd) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.commands = append(r.commands, append([]string(nil), c.Args...))
	}}}
	return r
}

func (r *pushRig) opts() Options {
	opts := actorOptions("agent:builder-7")
	opts.RemoteTest = r.hooks
	return opts
}

// started counts the git commands push started whose first git verb is verb.
func (r *pushRig) started(verb string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, args := range r.commands {
		for i := 1; i < len(args); i++ {
			if args[i-1] != "-c" && !strings.HasPrefix(args[i], "-") {
				if args[i] == verb {
					n++
				}
				break
			}
		}
	}
	return n
}

func (r *pushRig) push(t *testing.T, project string, in PushOptions) (PushResult, error) {
	t.Helper()
	return r.s.Push(context.Background(), r.opts(), project, in)
}

func refsOf(t *testing.T, gitDir string) string {
	t.Helper()
	return gitIn(t, "", "--git-dir", gitDir, "for-each-ref", "--format=%(refname) %(objectname)")
}

// forkedProject makes a template with two commits and a fork of it with one
// more, so the fork's history is template history plus its own.
func forkedProject(t *testing.T, s *Store) (template, fork ProjectResult) {
	t.Helper()
	template = createProject(t, s, "templates/react", map[string]string{"package.json": "{}\n", "src/App.tsx": "v1\n"})
	commitFile(t, s, template, "agent:builder-7", "template change")
	forked, err := s.Fork(context.Background(), actorOptions("agent:builder-7"), "templates/react", "apps/sales-dash", ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return template, forked
}

func TestPushFirstPushCarriesTheTemplateHistory(t *testing.T) {
	r := newPushRig(t)
	template, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	storeBefore := refsOf(t, r.s.GitDir)

	result, err := r.push(t, fork.Project, PushOptions{Remote: url})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := r.s.Executor().BranchHead(context.Background(), fork.Project, "main")
	if result.Outcome != PushPushed || result.Head != head || result.PreviousRemoteHead != "" || !result.FirstPush || result.Branch != "main" ||
		result.As != "main" || result.Remote != url || result.Actor != "agent:builder-7" {
		t.Fatalf("result = %+v", result)
	}
	total, _ := strconv.Atoi(gitIn(t, remote, "rev-list", "--count", "refs/heads/main"))
	// create + template change + fork commit.
	if total != 3 || result.CommitsSent != total {
		t.Fatalf("remote has %d commits, sent %d", total, result.CommitsSent)
	}
	if got := gitIn(t, remote, "rev-parse", "refs/heads/main"); got != head {
		t.Fatalf("remote main = %s, want %s", got, head)
	}
	templateHead, _ := r.s.Executor().BranchHead(context.Background(), template.Project, "main")
	if got := gitIn(t, remote, "cat-file", "-t", templateHead); got != "commit" {
		t.Fatalf("the template's head isn't on the remote: %s", got)
	}
	if gitIn(t, remote, "merge-base", "--is-ancestor", templateHead, head) != "" {
		t.Fatal("template head is not an ancestor")
	}
	if files := gitIn(t, remote, "ls-tree", "-r", "--name-only", "refs/heads/main"); files != "file\npackage.json\nsrc/App.tsx" {
		t.Fatalf("remote files = %q", files)
	}
	// Nothing in the store changes, and only the one branch goes out.
	if after := refsOf(t, r.s.GitDir); after != storeBefore {
		t.Fatalf("store refs changed:\n%s\n--\n%s", storeBefore, after)
	}
	if refs := refsOf(t, remote); refs != "refs/heads/main "+head {
		t.Fatalf("remote refs = %q", refs)
	}
	if r.started("ls-remote") != 1 || r.started("push") != 1 {
		t.Fatalf("commands = %v", r.commands)
	}
	last := r.commands[len(r.commands)-1]
	args := strings.Join(last, " ")
	if !strings.Contains(args, " push --no-verify --force-with-lease=refs/heads/main: -- "+url+" "+head+":refs/heads/main") {
		t.Fatalf("push argv = %v", last)
	}
}

func TestPushIsSafeToRepeatAndSendsOnlyNewCommits(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	first, err := r.push(t, fork.Project, PushOptions{Remote: url})
	if err != nil {
		t.Fatal(err)
	}

	pushes := r.started("push")
	again, err := r.push(t, fork.Project, PushOptions{Remote: url})
	if err != nil || again.Outcome != PushUpToDate || again.CommitsSent != 0 || again.PreviousRemoteHead != first.Head || again.Head != first.Head {
		t.Fatalf("second push = %+v, %v", again, err)
	}
	if r.started("push") != pushes {
		t.Fatal("an up-to-date push still ran git push")
	}

	// Uncommitted work never goes; two new commits do, and only those.
	commitFile(t, r.s, fork, "agent:builder-7", "one")
	second := commitFile(t, r.s, fork, "agent:builder-7", "two")
	putFile(t, filepath.Join(fork.Workspace, "uncommitted.txt"), "still not\n")
	next, err := r.push(t, fork.Project, PushOptions{Remote: url})
	if err != nil || next.Outcome != PushPushed || next.CommitsSent != 2 || next.PreviousRemoteHead != first.Head || next.FirstPush || next.Head != second.Head {
		t.Fatalf("later push = %+v, %v", next, err)
	}
	if got := gitIn(t, remote, "rev-parse", "refs/heads/main"); got != second.Head {
		t.Fatalf("remote main = %s", got)
	}
	if files := gitIn(t, remote, "ls-tree", "-r", "--name-only", "refs/heads/main"); strings.Contains(files, "uncommitted") {
		t.Fatalf("an uncommitted file was pushed: %q", files)
	}
	if got := gitIn(t, remote, "rev-list", "--count", first.Head+"..refs/heads/main"); got != "2" {
		t.Fatalf("remote gained %s commits", got)
	}
	// The lease names what ls-remote saw.
	args := strings.Join(r.commands[len(r.commands)-1], " ")
	if !strings.Contains(args, "--force-with-lease=refs/heads/main:"+first.Head+" ") {
		t.Fatalf("push argv = %s", args)
	}
}

func TestPushBranchAndAs(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	if _, err := r.s.CreateBranch(context.Background(), actorOptions("agent:builder-7"), fork.Project, "refs/region-filter", BranchCreateOptions{}); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(r.s.BranchWorkspace(fork.Project, "refs/region-filter"), "region.txt"), "r\n")
	if _, err := r.s.Commit(context.Background(), actorOptions("agent:builder-7"), fork.Project, CommitOptions{Branch: "refs/region-filter", Message: "Region"}); err != nil {
		t.Fatal(err)
	}
	branchHead, _ := r.s.Executor().BranchHead(context.Background(), fork.Project, "refs/region-filter")

	result, err := r.push(t, fork.Project, PushOptions{Remote: url, Branch: "refs/region-filter"})
	if err != nil || result.As != "refs/region-filter" || result.Branch != "refs/region-filter" || result.Head != branchHead {
		t.Fatalf("branch push = %+v, %v", result, err)
	}
	result, err = r.push(t, fork.Project, PushOptions{Remote: url, Branch: "refs/region-filter", As: "release/v1"})
	if err != nil || result.As != "release/v1" || !result.FirstPush {
		t.Fatalf("--as push = %+v, %v", result, err)
	}
	if refs := refsOf(t, remote); !strings.Contains(refs, "refs/heads/refs/region-filter "+branchHead) || !strings.Contains(refs, "refs/heads/release/v1 "+branchHead) || strings.Count(refs, "\n") != 1 {
		t.Fatalf("remote refs = %q", refs)
	}
	if _, err := r.push(t, fork.Project, PushOptions{Remote: url, Branch: "nope"}); clierr.From(err).Code != clierr.BranchNotFound {
		t.Fatalf("missing branch = %v", err)
	}
	if _, err := r.push(t, "apps/nope", PushOptions{Remote: url}); clierr.From(err).Code != clierr.ProjectNotFound {
		t.Fatalf("missing project = %v", err)
	}
}

// The name on the outside remote is the outside repository's own: dots,
// capitals and underscores are fine, as git itself allows them.
func TestPushAsAcceptsOrdinaryGitBranchNames(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	head, err := r.s.Executor().BranchHead(context.Background(), fork.Project, "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, as := range []string{"release/v1.2", "Main", "feature/x-y_z"} {
		result, err := r.push(t, fork.Project, PushOptions{Remote: url, As: as})
		if err != nil || result.As != as || !result.FirstPush {
			t.Fatalf("--as %s = %+v, %v", as, result, err)
		}
		if got := gitIn(t, remote, "rev-parse", "refs/heads/"+as); got != head {
			t.Fatalf("remote %s = %s, want %s", as, got, head)
		}
	}
	// Once more: the same name is found again, so it is already up to date.
	if result, err := r.push(t, fork.Project, PushOptions{Remote: url, As: "release/v1.2"}); err != nil || result.Outcome != PushUpToDate {
		t.Fatalf("repeat = %+v, %v", result, err)
	}
}

func TestPushRefusesAnUnknownRemoteHead(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	first, err := r.push(t, fork.Project, PushOptions{Remote: url})
	if err != nil {
		t.Fatal(err)
	}
	extra := remoteCommit(t, remote, "main")
	before := refsOf(t, remote)
	commitFile(t, r.s, fork, "agent:builder-7", "local work")

	pushes := r.started("push")
	_, err = r.push(t, fork.Project, PushOptions{Remote: url})
	e := clierr.From(err)
	if e.Code != clierr.RemoteRejected || e.Retryable || clierr.ExitCode(err) != 1 {
		t.Fatalf("err = %+v", e)
	}
	if hint := e.HintTexts()[0]; !strings.Contains(hint, "never seen") || !strings.Contains(hint, extra[:12]) || !strings.Contains(hint, "--as <name>") {
		t.Fatalf("hint = %q", hint)
	}
	if e.Data["remote_head"] != extra || e.Data["known_in_project"] != false || len(e.Details) != 1 || !strings.Contains(e.Details[0], extra) {
		t.Fatalf("data = %v, details = %v", e.Data, e.Details)
	}
	if r.started("push") != pushes {
		t.Fatal("git push ran although the remote head is unknown")
	}
	if after := refsOf(t, remote); after != before {
		t.Fatalf("remote changed:\n%s\n--\n%s", before, after)
	}

	// The same push to a new branch works, and the remote keeps its commit.
	moved, err := r.push(t, fork.Project, PushOptions{Remote: url, As: "from-store"})
	if err != nil || !moved.FirstPush {
		t.Fatalf("--as push = %+v, %v", moved, err)
	}
	if got := gitIn(t, remote, "rev-parse", "refs/heads/main"); got != extra || first.Head == extra {
		t.Fatalf("remote main = %s", got)
	}
}

func TestPushRefusesADivergedRemoteHeadTheStoreKnows(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	if _, err := r.s.CreateBranch(context.Background(), actorOptions("agent:builder-7"), fork.Project, "side", BranchCreateOptions{}); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(r.s.BranchWorkspace(fork.Project, "side"), "side.txt"), "s\n")
	if _, err := r.s.Commit(context.Background(), actorOptions("agent:builder-7"), fork.Project, CommitOptions{Branch: "side", Message: "Side"}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r.s, fork, "agent:builder-7", "main moves on")
	if _, err := r.push(t, fork.Project, PushOptions{Remote: url}); err != nil {
		t.Fatal(err)
	}
	sideHead, _ := r.s.Executor().BranchHead(context.Background(), fork.Project, "side")
	before := refsOf(t, remote)
	// side is not a descendant of the remote's main: a force would lose a commit.
	_, err := r.push(t, fork.Project, PushOptions{Remote: url, Branch: "side", As: "main"})
	e := clierr.From(err)
	if e.Code != clierr.RemoteRejected || e.Data["known_in_project"] != true || strings.Contains(e.HintTexts()[0], "never seen") || !strings.Contains(e.HintTexts()[0], "The remote has commits the store doesn't") {
		t.Fatalf("err = %+v", e)
	}
	if want := []string{"clade", "push", fork.Project, "--remote", url, "--as", "<name>"}; strings.Join(e.Hints[1].Argv, " ") != strings.Join(want, " ") {
		t.Fatalf("hint argv = %v", e.Hints[1].Argv)
	}
	if refsOf(t, remote) != before {
		t.Fatal("remote changed")
	}

	// A commit of an unmerged branch of the same project is known too: the
	// remote's "unmerged" is at side, and main is not a descendant of it.
	if _, err := r.push(t, fork.Project, PushOptions{Remote: url, Branch: "side", As: "unmerged"}); err != nil {
		t.Fatal(err)
	}
	_, err = r.push(t, fork.Project, PushOptions{Remote: url, As: "unmerged"})
	e = clierr.From(err)
	if e.Code != clierr.RemoteRejected || e.Data["remote_head"] != sideHead || e.Data["known_in_project"] != true || strings.Contains(e.HintTexts()[0], "never seen") {
		t.Fatalf("unmerged-branch err = %+v", e)
	}
}

func TestPushDoesNotRevealAnotherProjectsCommit(t *testing.T) {
	r := newPushRig(t)
	a := createProject(t, r.s, "apps/alpha", map[string]string{"a.txt": "alpha\n"})
	b := createProject(t, r.s, "apps/beta", map[string]string{"b.txt": "beta\n"})
	commitFile(t, r.s, b, "agent:builder-7", "beta only")
	betaHead, _ := r.s.Executor().BranchHead(context.Background(), b.Project, "main")
	alphaHead, _ := r.s.Executor().BranchHead(context.Background(), a.Project, "main")
	alphaHeads, err := r.s.heads(context.Background(), a.Project, alphaHead)
	if err != nil {
		t.Fatal(err)
	}
	if reachable, err := r.s.Executor().ReachableInProject(context.Background(), alphaHeads, betaHead); err != nil || reachable {
		t.Fatalf("beta's commit reachable from alpha = %v, %v", reachable, err)
	}
	if has, err := r.s.Executor().HasCommit(context.Background(), betaHead); err != nil || !has {
		t.Fatalf("the shared store should hold beta's commit: %v, %v", has, err)
	}

	// Remote branch "known-elsewhere" is at beta's commit (pushed from beta); "unknown" is at a
	// commit that exists nowhere in the store.
	remote, url := newRemote(t)
	if _, err := r.push(t, b.Project, PushOptions{Remote: url, As: "known-elsewhere"}); err != nil {
		t.Fatal(err)
	}
	unknown := remoteCommit(t, remote, "unknown")
	before := refsOf(t, remote)

	_, errElsewhere := r.push(t, a.Project, PushOptions{Remote: url, As: "known-elsewhere"})
	_, errUnknown := r.push(t, a.Project, PushOptions{Remote: url, As: "unknown"})
	elsewhere, never := clierr.From(errElsewhere), clierr.From(errUnknown)
	if elsewhere.Code != clierr.RemoteRejected || never.Code != clierr.RemoteRejected {
		t.Fatalf("errors = %v, %v", errElsewhere, errUnknown)
	}
	if elsewhere.Data["known_in_project"] != false || never.Data["known_in_project"] != false {
		t.Fatalf("data = %v, %v", elsewhere.Data, never.Data)
	}
	// Apart from the remote's own branch name and head, the two are the same.
	normalize := func(e *clierr.Error, as, sha string) string {
		text := strings.Join(append(append([]string{e.Message}, e.Details...), e.HintTexts()...), "\n")
		return strings.NewReplacer(sha, "<SHA>", sha[:12], "<SHA12>", as, "<AS>").Replace(text)
	}
	if got, want := normalize(elsewhere, "known-elsewhere", betaHead), normalize(never, "unknown", unknown); got != want {
		t.Fatalf("another project's commit changes the error:\n%s\n--\n%s", got, want)
	}
	if hint := elsewhere.HintTexts()[0]; !strings.Contains(hint, "never seen") {
		t.Fatalf("hint = %q", hint)
	}
	if refsOf(t, remote) != before {
		t.Fatal("remote changed")
	}
}

func TestPushLeaseFailsWhenTheRemoteMovesBetweenSteps(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	remote, url := newRemote(t)
	if _, err := r.push(t, fork.Project, PushOptions{Remote: url}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r.s, fork, "agent:builder-7", "next")
	var moved string
	r.hooks.AfterListRemote = func() { moved = remoteCommit(t, remote, "main") }

	_, err := r.push(t, fork.Project, PushOptions{Remote: url})
	e := clierr.From(err)
	if e.Code != clierr.RemoteRejected || len(e.Details) == 0 || !strings.Contains(strings.Join(e.Details, "\n"), "stale info") {
		t.Fatalf("err = %+v", e)
	}
	if got := gitIn(t, remote, "rev-parse", "refs/heads/main"); got != moved {
		t.Fatalf("remote main = %s, want the commit that moved it, %s", got, moved)
	}

	// The same for a first push: the branch must not exist when git pushes.
	remote2, url2 := newRemote(t)
	r.hooks.AfterListRemote = func() { moved = remoteCommit(t, remote2, "main") }
	_, err = r.push(t, fork.Project, PushOptions{Remote: url2})
	if e := clierr.From(err); e.Code != clierr.RemoteRejected {
		t.Fatalf("first-push race = %+v", e)
	}
	if got := gitIn(t, remote2, "rev-parse", "refs/heads/main"); got != moved {
		t.Fatalf("remote main = %s, want %s", got, moved)
	}
}

func TestPushValidatesBeforeAnyProcessStarts(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	var inExecutor int
	var mu sync.Mutex
	ctx := git.WithInvocationObserver(context.Background(), func([]string) { mu.Lock(); inExecutor++; mu.Unlock() })
	good := "https://github.com/acme/sales-dash.git"

	for name, in := range map[string]PushOptions{
		"ext helper":        {Remote: "ext::sh -c touch% /tmp/pwned"},
		"fd helper":         {Remote: "fd::3"},
		"local path":        {Remote: "/tmp/some/repo.git"},
		"relative path":     {Remote: "../repo.git"},
		"option":            {Remote: "-oProxyCommand=touch /tmp/pwned"},
		"upload-pack":       {Remote: "--upload-pack=touch /tmp/pwned"},
		"ssh option host":   {Remote: "ssh://-oProxyCommand=x/p"},
		"control chars":     {Remote: "https://github.com/a/b\nhttps://evil/x"},
		"http":              {Remote: "http://github.com/acme/x"},
		"empty":             {Remote: ""},
		"bad as":            {Remote: good, As: "Bad Name"},
		"as dash":           {Remote: good, As: "-delete"},
		"as dots":           {Remote: good, As: "../../etc"},
		"as colon":          {Remote: good, As: "main:other"},
		"as full ref":       {Remote: good, As: "refs/heads/main"},
		"as HEAD":           {Remote: good, As: "HEAD"},
		"as reflog":         {Remote: good, As: "main@{1}"},
		"as lock":           {Remote: good, As: "x.lock"},
		"as trailing slash": {Remote: good, As: "x/"},
		"as empty part":     {Remote: good, As: "a//b"},
		"as glob":           {Remote: good, As: "rel*"},
		"as control":        {Remote: good, As: "a\x01b"},
		"negative timeout":  {Remote: good, Timeout: -time.Second},
		"newline token":     {Remote: good, Auth: git.RemoteAuth{Token: "a\nb"}},
	} {
		t.Run(name, func(t *testing.T) {
			// A real binary has no hooks; the rig's only allow file://, so check both.
			for _, opts := range []Options{r.opts(), actorOptions("agent:builder-7")} {
				_, err := r.s.Push(ctx, opts, fork.Project, in)
				code := clierr.From(err).Code
				if code != clierr.InvalidArgument && code != clierr.InvalidBranchName {
					t.Fatalf("err = %v", err)
				}
			}
		})
	}
	// A real binary has no test switch, so a file URL is refused outright.
	if _, err := r.s.Push(ctx, actorOptions("agent:builder-7"), fork.Project, PushOptions{Remote: "file:///etc"}); clierr.From(err).Code != clierr.InvalidArgument {
		t.Fatalf("file:///etc = %v", err)
	}
	// Even the test switch only admits file URLs that name a path.
	if _, err := r.s.Push(ctx, r.opts(), fork.Project, PushOptions{Remote: "file://host/x"}); err == nil {
		t.Fatal("file://host accepted")
	}
	if len(r.commands) != 0 || inExecutor != 0 {
		t.Fatalf("processes started: remote %v, store executor %d", r.commands, inExecutor)
	}

	// No actor: refused before anything runs.
	opts := r.opts()
	opts.Actor = Actor{}
	if _, err := r.s.Push(ctx, opts, fork.Project, PushOptions{Remote: good}); clierr.From(err).Code != clierr.ActorRequired {
		t.Fatalf("no actor = %v", err)
	}
	if len(r.commands) != 0 || inExecutor != 0 {
		t.Fatalf("processes started without an actor: %v %d", r.commands, inExecutor)
	}
}

func TestPushRealBinaryHasNoFileTransport(t *testing.T) {
	s := projectStore(t)
	_, fork := forkedProject(t, s)
	remote, url := newRemote(t)
	before := refsOf(t, remote)
	_, err := s.Push(context.Background(), actorOptions("agent:builder-7"), fork.Project, PushOptions{Remote: url})
	if clierr.From(err).Code != clierr.InvalidArgument || refsOf(t, remote) != before {
		t.Fatalf("file:// without hooks = %v", err)
	}
}

// fakeGit stands in for git, so https remotes can be tried without a network.
func fakeGit(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPushNeverLeaksTheToken(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	var cmds []*exec.Cmd
	r.hooks.Observe = func(c *exec.Cmd) { cmds = append(cmds, c) }
	url := "https://x-access-token:" + pushToken + "@github.com/acme/sales-dash.git"
	auth := git.RemoteAuth{Token: pushToken}

	check := func(t *testing.T, err error, wantCode clierr.Code) {
		t.Helper()
		e := clierr.From(err)
		if e.Code != wantCode {
			t.Fatalf("err = %+v", e)
		}
		var text strings.Builder
		clierr.Print(&text, err)
		line, _ := json.Marshal(clierr.JSONError(err, nil))
		text.Write(line)
		for _, c := range cmds {
			text.WriteString(strings.Join(c.Args, " "))
		}
		for _, secret := range []string{pushToken, "eC1hY2Nlc3MtdG9rZW46", "x-access-token:" + pushToken} {
			if strings.Contains(text.String(), secret) {
				t.Fatalf("secret %q leaked:\n%s", secret, text.String())
			}
		}
		if !strings.Contains(strings.Join(cmds[len(cmds)-1].Env, "\n"), "GIT_CONFIG_VALUE_0=Authorization: Basic ") {
			t.Fatalf("the token never reached git's environment: %v", cmds[len(cmds)-1].Env)
		}
	}

	t.Run("auth failure echoes the credentials", func(t *testing.T) {
		cmds = nil
		r.hooks.Program = fakeGit(t, `echo "fatal: Authentication failed for 'https://x-access-token:`+pushToken+`@github.com/acme/sales-dash.git/' ($GIT_CONFIG_VALUE_0)" >&2; exit 128`)
		_, err := r.push(t, fork.Project, PushOptions{Remote: url, Auth: auth})
		check(t, err, clierr.RemoteAuthFailed)
		if details := clierr.From(err).Details; len(details) != 1 || !strings.Contains(details[0], "Authentication failed") {
			t.Fatalf("details = %v", details)
		}
	})
	t.Run("rejected push echoes the header", func(t *testing.T) {
		cmds = nil
		r.hooks.Program = fakeGit(t, `case "$*" in *ls-remote*) exit 0;; esac
echo " ! [rejected] main -> main (fetch first) $GIT_CONFIG_VALUE_0 `+pushToken+`" >&2; exit 1`)
		_, err := r.push(t, fork.Project, PushOptions{Remote: url, Auth: auth})
		check(t, err, clierr.RemoteRejected)
	})
	t.Run("unrecognised failure", func(t *testing.T) {
		cmds = nil
		r.hooks.Program = fakeGit(t, `echo "fatal: odd failure $GIT_CONFIG_VALUE_0" >&2; exit 128`)
		_, err := r.push(t, fork.Project, PushOptions{Remote: url, Auth: auth})
		check(t, err, clierr.GitFailed)
	})
	t.Run("credentials in the URL never reach git", func(t *testing.T) {
		cmds = nil
		r.hooks.Program = fakeGit(t, `echo "fatal: unable to access: Could not resolve host" >&2; exit 128`)
		_, err := r.push(t, fork.Project, PushOptions{Remote: "https://bob:hunter2@github.com/acme/x.git"})
		if clierr.From(err).Code != clierr.RemoteUnreachable {
			t.Fatal(err)
		}
		for _, c := range cmds {
			if joined := strings.Join(c.Args, " "); strings.Contains(joined, "hunter2") || strings.Contains(joined, "bob") || !strings.Contains(joined, "https://github.com/acme/x.git") {
				t.Fatalf("argv = %s", joined)
			}
		}
	})
	t.Run("success shows no secret and no userinfo", func(t *testing.T) {
		cmds = nil
		r.hooks.Program = fakeGit(t, `case "$*" in *ls-remote*) exit 0;; esac
exit 0`)
		result, err := r.push(t, fork.Project, PushOptions{Remote: url, Auth: auth})
		if err != nil || result.Remote != "https://github.com/acme/sales-dash.git" || !result.CredentialsIgnored || result.Outcome != PushPushed {
			t.Fatalf("result = %+v, %v", result, err)
		}
		data, _ := json.Marshal(result)
		if strings.Contains(string(data), pushToken) {
			t.Fatalf("result leaks: %s", data)
		}
	})
}

func TestPushTokenStaysOffNonHTTPSTransports(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	var cmds []*exec.Cmd
	r.hooks.Observe = func(c *exec.Cmd) { cmds = append(cmds, c) }
	r.hooks.Program = fakeGit(t, `echo "ssh: Could not resolve hostname h" >&2; exit 128`)
	for _, remote := range []string{"git@github.com:acme/x.git", "ssh://git@github.com/acme/x.git"} {
		_, err := r.push(t, fork.Project, PushOptions{Remote: remote, Auth: git.RemoteAuth{Token: pushToken, SSHAuthSock: "/run/agent", SSHCommand: "ssh -i k"}})
		if clierr.From(err).Code != clierr.RemoteUnreachable {
			t.Fatalf("%s: %v", remote, err)
		}
	}
	for _, c := range cmds {
		env := strings.Join(c.Env, "\n")
		if strings.Contains(env, pushToken) || strings.Contains(env, "GIT_CONFIG_COUNT") || !strings.Contains(env, "SSH_AUTH_SOCK=/run/agent") || !strings.Contains(env, "GIT_SSH_COMMAND=ssh -i k") {
			t.Fatalf("env = %v", c.Env)
		}
	}
}

func TestPushTimeoutIsUnreachable(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	r.hooks.Program = fakeGit(t, "sleep 60")
	start := time.Now()
	_, err := r.push(t, fork.Project, PushOptions{Remote: "https://github.com/acme/x.git", Timeout: 300 * time.Millisecond})
	e := clierr.From(err)
	if e.Code != clierr.RemoteUnreachable || !e.Retryable || clierr.ExitCode(err) != 3 || time.Since(start) > 20*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a timeout must not look like an interruption")
	}
	// The caller cancelling is still an interruption.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	_, err = r.s.Push(ctx, r.opts(), fork.Project, PushOptions{Remote: "https://github.com/acme/x.git"})
	if clierr.From(err).Code != clierr.Interrupted {
		t.Fatalf("cancelled push = %v", err)
	}
}

func TestPushTakesNoStoreLock(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	_, url := newRemote(t)
	// A writer holding the project and branch exclusively doesn't stop a push.
	locks, err := lock.AcquireAll(context.Background(), time.Second,
		lock.Request{Path: r.s.ProjectLockPath(fork.Project), Mode: lock.Exclusive},
		lock.Request{Path: r.s.BranchLockPath(fork.Project), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Release()
	opts := r.opts()
	opts.LockTimeout = 0
	if result, err := r.s.Push(context.Background(), opts, fork.Project, PushOptions{Remote: url}); err != nil || result.Outcome != PushPushed {
		t.Fatalf("push under a held lock = %+v, %v", result, err)
	}
}

func TestPushDoesNotTouchTheChangeFeed(t *testing.T) {
	r := newPushRig(t)
	_, fork := forkedProject(t, r.s)
	_, url := newRemote(t)
	cursor := newCursor(t, r.s)
	if _, err := r.push(t, fork.Project, PushOptions{Remote: url}); err != nil {
		t.Fatal(err)
	}
	if result, _ := poll(t, r.s, cursor, ChangesOptions{AllBranches: true}); len(result.Changes) != 0 {
		t.Fatalf("push changed the store: %+v", result.Changes)
	}
}
