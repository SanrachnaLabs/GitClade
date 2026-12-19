package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

var shaText = regexp.MustCompile(`[0-9a-f]{12,40}`)

func plainGit(t *testing.T, dir string, args ...string) string {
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

// pushRig is a store with a template, a fork of it, and an empty bare remote
// served over file:// by the test-only hook.
type pushRig struct {
	root, remote, url, project string
	run                        func(...string) (int, string, string)
	hooks                      *engine.RemoteTestHooks
	commands                   []*exec.Cmd
}

func newPushRig(t *testing.T, env map[string]string) *pushRig {
	t.Helper()
	r := &pushRig{project: "apps/sales-dash"}
	r.hooks = &engine.RemoteTestHooks{RemoteHooks: git.RemoteHooks{AllowFile: true, Observe: func(c *exec.Cmd) { r.commands = append(r.commands, c) }}}
	r.root, r.run = projectCLIWith(t, r.hooks, env)
	cliFile(t, r.root, "templates/react/src/App.tsx", "template\n")
	if code, _, stderr := r.run("create", "templates/react", "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := r.run("fork", "templates/react", r.project); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, r.root, r.project+"/src/App.tsx", "mine\n")
	if code, _, stderr := r.run("commit", r.project, "-m", "My change"); code != 0 {
		t.Fatal(stderr)
	}
	r.remote = t.TempDir()
	plainGit(t, r.remote, "init", "--bare", "-q")
	r.url = "file://" + r.remote
	return r
}

func (r *pushRig) mask(s string) string {
	return shaText.ReplaceAllString(strings.NewReplacer(r.url, "<REMOTE>", r.remote, "<REMOTE-DIR>", r.root, "<ROOT>").Replace(s), "<SHA>")
}

func TestPushCommand(t *testing.T) {
	r := newPushRig(t, nil)
	head := plainGit(t, "", "--git-dir", filepath.Join(r.root, ".store", "repo.git"), "rev-parse", "refs/heads/projects/"+r.project+"/_b/main")

	code, stdout, stderr := r.run("push", r.project, "--remote", r.url)
	want := "pushed apps/sales-dash@main (" + head[:12] + ") to " + r.url + " main\nnew on remote: 3 commits (first push)\nactor: agent:builder-7\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("first push = %d, %q, %q\nwant %q", code, stdout, stderr, want)
	}
	golden(t, "push", r.mask(stdout))
	if got := plainGit(t, r.remote, "rev-parse", "refs/heads/main"); got != head {
		t.Fatalf("remote main = %s", got)
	}

	code, stdout, stderr = r.run("push", r.project, "--remote", r.url)
	if code != 0 || stderr != "" || stdout != "already up to date: apps/sales-dash@main ("+head[:12]+") is at "+r.url+" main\nactor: agent:builder-7\n" {
		t.Fatalf("second push = %d, %q, %q", code, stdout, stderr)
	}
	golden(t, "push-up-to-date", r.mask(stdout))

	cliFile(t, r.root, r.project+"/src/App.tsx", "next\n")
	if code, _, stderr := r.run("commit", r.project, "-m", "Next"); code != 0 {
		t.Fatal(stderr)
	}
	code, stdout, _ = r.run("push", r.project, "--remote", r.url, "--as", "release")
	if code != 0 || !strings.Contains(stdout, "new on remote: 4 commits (first push)") || !strings.HasPrefix(stdout, "pushed apps/sales-dash@main (") || !strings.Contains(stdout, " release\n") {
		t.Fatalf("--as push = %d, %q", code, stdout)
	}
	code, stdout, _ = r.run("push", r.project, "--remote", r.url)
	if code != 0 || !strings.Contains(stdout, "new on remote: 1 commit (since "+head[:12]+")\n") {
		t.Fatalf("later push = %d, %q", code, stdout)
	}
}

func TestPushRejectedAndHintsGolden(t *testing.T) {
	r := newPushRig(t, nil)
	if code, _, stderr := r.run("push", r.project, "--remote", r.url); code != 0 {
		t.Fatal(stderr)
	}
	tree := plainGit(t, r.remote, "hash-object", "-t", "tree", "-w", "/dev/null")
	parent := plainGit(t, r.remote, "rev-parse", "refs/heads/main")
	extra := plainGit(t, r.remote, "commit-tree", tree, "-p", parent, "-m", "remote work")
	plainGit(t, r.remote, "update-ref", "refs/heads/main", extra)

	code, stdout, stderr := r.run("push", r.project, "--remote", r.url)
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: REMOTE_REJECTED: ") {
		t.Fatalf("rejected = %d, %q, %q", code, stdout, stderr)
	}
	golden(t, "push-rejected-stderr", r.mask(stderr))
	if got := plainGit(t, r.remote, "rev-parse", "refs/heads/main"); got != extra {
		t.Fatal("remote changed")
	}
	code, _, stderr = r.run("--json", "push", r.project, "--remote", r.url)
	var line struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(stderr), &line); err != nil || code != 1 || line.Error["code"] != "REMOTE_REJECTED" || line.Error["retryable"] != false || line.Error["remote_head"] != extra {
		t.Fatalf("json rejected = %d, %q, %v", code, stderr, err)
	}
}

func TestPushJSON(t *testing.T) {
	r := newPushRig(t, nil)
	code, stdout, stderr := r.run("--json", "push", r.project, "--remote", r.url)
	objects := jsonLines(t, stdout)
	if code != 0 || stderr != "" || len(objects) != 1 {
		t.Fatalf("push = %d, %q, %q", code, stdout, stderr)
	}
	o := objects[0]
	if o["project"] != r.project || o["branch"] != "main" || o["remote"] != r.url || o["as"] != "main" || o["outcome"] != "pushed" ||
		len(o["head"].(string)) != 40 || o["previous_remote_head"] != nil || o["commits_sent"] != float64(3) || o["actor"] != "agent:builder-7" {
		t.Fatalf("push object = %v", o)
	}
	if _, present := o["previous_remote_head"]; !present {
		t.Fatalf("previous_remote_head must be present as null: %s", stdout)
	}
	code, stdout, _ = r.run("--json", "push", r.project, "--remote", r.url)
	o = jsonLines(t, stdout)[0]
	if code != 0 || o["outcome"] != "up_to_date" || o["previous_remote_head"] != o["head"] || o["commits_sent"] != float64(0) {
		t.Fatalf("up to date = %d, %v", code, o)
	}
}

func TestPushNeedsAnActorAndARemote(t *testing.T) {
	r := newPushRig(t, nil)
	// An explicit empty --actor overrides CLADE_ACTOR.
	code, stdout, stderr := r.run("push", r.project, "--remote", r.url, "--actor=")
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: ACTOR_REQUIRED:") || len(r.commands) != 0 {
		t.Fatalf("no actor = %d, %q, %q (%d git commands)", code, stdout, stderr, len(r.commands))
	}
	if plainGit(t, r.remote, "for-each-ref") != "" {
		t.Fatal("the remote changed")
	}
	if code, _, stderr := r.run("push", r.project); code != 2 || !strings.Contains(stderr, "missing required flag -remote") {
		t.Fatalf("missing --remote = %d, %q", code, stderr)
	}
	if code, _, stderr := r.run("push", "--remote", r.url); code != 2 || !strings.Contains(stderr, "wrong number of arguments") {
		t.Fatalf("missing project = %d, %q", code, stderr)
	}
}

func TestPushRejectsBadInputWithoutStartingGit(t *testing.T) {
	r := newPushRig(t, nil)
	// If a check failed to stop a command, this stand-in runs, never the network.
	r.hooks.Program = "/usr/bin/false"
	for _, args := range [][]string{
		{"--remote", "ext::sh -c touch /tmp/pwned"}, {"--remote", "/tmp/repo.git"},
		{"--remote", "-oProxyCommand=touch /tmp/pwned"}, {"--remote", "--upload-pack=x"}, {"--remote", "https://github.com/a/b\n"},
		{"--remote", "git@github.com:a/b.git", "--as", "Not Valid"}, {"--remote", "git@github.com:a/b.git", "--timeout", "-1s"},
		{"--remote", "git@github.com:a/b.git", "--timeout", "0s"},
	} {
		code, stdout, stderr := r.run(append([]string{"push", r.project}, args...)...)
		wantCode := "INVALID_ARGUMENT"
		if len(args) > 3 && args[2] == "--as" {
			wantCode = "INVALID_BRANCH_NAME"
		}
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: "+wantCode+":") || len(r.commands) != 0 {
			t.Fatalf("%v = %d, %q, %q (%d git commands)", args, code, stdout, stderr, len(r.commands))
		}
	}
}

// The test switch exists only in tests. The same commands without it, which
// is how the clade binary runs, refuse file:// and local paths.
func TestPushWithoutTheTestSwitchRefusesFileURLs(t *testing.T) {
	rig := newPushRig(t, nil)
	env := map[string]string{"CLADE_ROOT": rig.root, "CLADE_ACTOR": "agent:builder-7"}
	plain := func(args ...string) (int, string, string) { return runCLI(context.Background(), args, env) }
	before := plainGit(t, rig.remote, "for-each-ref")
	for _, remote := range []string{rig.url, "file:///", rig.remote, "ext::sh -c touch /tmp/pwned"} {
		code, stdout, stderr := plain("push", rig.project, "--remote", remote)
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: remote URL ") || len(rig.commands) != 0 {
			t.Fatalf("%s = %d, %q, %q", remote, code, stdout, stderr)
		}
	}
	if plainGit(t, rig.remote, "for-each-ref") != before {
		t.Fatal("remote changed")
	}
}

// Build the real binary and try every way a user might switch file:// on.
func TestBuiltBinaryRefusesFileURLs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	goTool := filepath.Join(runtime.GOROOT(), "bin", "go")
	binary := filepath.Join(t.TempDir(), "clade")
	if out, err := exec.Command(goTool, "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	rig := newPushRig(t, nil)
	before := plainGit(t, rig.remote, "for-each-ref")
	for _, extra := range [][]string{
		nil,
		{"CLADE_ALLOW_FILE=1", "CLADE_TEST=1", "CLADE_TEST_ALLOW_FILE=1", "CLADE_REMOTE_ALLOW_FILE=1", "GIT_ALLOW_PROTOCOL=file", "CLADE_ALLOW_FILE_REMOTE=1", "CLADE_REMOTE_TEST=1"},
	} {
		for _, flag := range [][]string{nil, {"--allow-file"}, {"--test-allow-file"}} {
			args := append([]string{"--root", rig.root, "--actor", "agent:builder-7", "push", rig.project, "--remote", rig.url}, flag...)
			cmd := exec.Command(binary, args...)
			cmd.Env = append(os.Environ(), extra...)
			out, err := cmd.CombinedOutput()
			text := string(out)
			code := 0
			if exitErr, ok := err.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			}
			// A made-up flag is a usage error, and file:// is refused either way.
			if code == 0 || strings.Contains(text, "pushed") || (flag == nil && !strings.HasPrefix(text, "error: INVALID_ARGUMENT: remote URL ")) {
				t.Fatalf("%v with %v = %d, %q", args, extra, code, text)
			}
		}
	}
	if plainGit(t, rig.remote, "for-each-ref") != before {
		t.Fatal("remote changed")
	}
}

func TestPushTokenReachesGitOnlyThroughTheEnvironment(t *testing.T) {
	const token = "ghp_CliTokenValue987"
	rig := newPushRig(t, map[string]string{"CLADE_REMOTE_TOKEN": token, "SSH_AUTH_SOCK": "/run/agent.sock", "GIT_SSH_COMMAND": "ssh -i /k", "HOME": "/home/me", "GIT_ASKPASS": "/bad"})
	script := filepath.Join(t.TempDir(), "fake-git")
	body := "#!/bin/sh\ncase \"$*\" in *ls-remote*) exit 0;; esac\necho \"fatal: Authentication failed $GIT_CONFIG_VALUE_0 " + token + "\" >&2\nexit 128\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	rig.hooks.Program = script
	url := "https://x-access-token:" + token + "@github.com/acme/sales-dash.git"
	for _, args := range [][]string{{"push", rig.project, "--remote", url}, {"--json", "push", rig.project, "--remote", url}} {
		code, stdout, stderr := rig.run(args...)
		if code != 1 || strings.Contains(stdout+stderr, token) || !strings.Contains(stderr, "REMOTE_AUTH_FAILED") || !strings.Contains(stderr, "Authentication failed") {
			t.Fatalf("%v = %d, %q, %q", args, code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, "ZW4tYWNjZXNz") {
			t.Fatal("base64 token in output")
		}
	}
	for _, cmd := range rig.commands {
		joined := strings.Join(cmd.Args, " ")
		env := strings.Join(cmd.Env, "\n")
		if strings.Contains(joined, token) || !strings.Contains(env, "GIT_CONFIG_VALUE_0=Authorization: Basic ") ||
			!strings.Contains(env, "SSH_AUTH_SOCK=/run/agent.sock") || !strings.Contains(env, "GIT_SSH_COMMAND=ssh -i /k") ||
			strings.Contains(env, "/home/me") || strings.Contains(env, "/bad") || strings.Contains(env, "GIT_ASKPASS=/bad") {
			t.Fatalf("argv %q env %q", joined, env)
		}
	}
	code, _, stderr := rig.run("push", rig.project, "--remote", "https://u:pw@github.com/a/b.git")
	if code != 1 || !strings.Contains(stderr, "REMOTE_AUTH_FAILED") {
		t.Fatalf("credentials in url = %d, %q", code, stderr)
	}
}

func TestPushUnreachableIsRetryable(t *testing.T) {
	rig := newPushRig(t, nil)
	script := filepath.Join(t.TempDir(), "fake-git")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'fatal: unable to access x: Could not resolve host: nope.invalid' >&2\nexit 128\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rig.hooks.Program = script
	code, _, stderr := rig.run("push", rig.project, "--remote", "https://nope.invalid/x.git")
	if code != 3 || !strings.HasPrefix(stderr, "error: REMOTE_UNREACHABLE: ") || !strings.Contains(stderr, "  fatal: unable to access x") || !strings.Contains(stderr, "hint: Check the URL and network, then retry.") {
		t.Fatalf("unreachable = %d, %q", code, stderr)
	}
	code, _, stderr = rig.run("--json", "push", rig.project, "--remote", "https://nope.invalid/x.git", "--timeout", "1m")
	var line struct{ Error map[string]any }
	if err := json.Unmarshal([]byte(stderr), &line); err != nil || code != 3 || line.Error["retryable"] != true || line.Error["exit_code"] != float64(3) {
		t.Fatalf("json = %d, %q", code, stderr)
	}
}
