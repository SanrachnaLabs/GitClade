package git

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

const testToken = "tok_s3cr3t-Value/+="

func fakeProgram(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func remoteConfig(t *testing.T) Config {
	t.Helper()
	root := t.TempDir()
	return Config{Root: root, GitDir: filepath.Join(root, ".store", "repo.git")}
}

func TestClassifyRemote(t *testing.T) {
	for _, test := range []struct {
		name, stderr string
		want         clierr.Code
	}{
		{"https auth", "remote: Invalid username or password.\nfatal: Authentication failed for 'https://github.com/acme/x.git/'", clierr.RemoteAuthFailed},
		{"no username", "fatal: could not read Username for 'https://github.com': terminal prompts disabled", clierr.RemoteAuthFailed},
		{"no password", "fatal: could not read Password for 'https://x@github.com': No such device or address", clierr.RemoteAuthFailed},
		{"ssh key", "git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.", clierr.RemoteAuthFailed},
		{"401", "fatal: unable to access 'https://h/x.git/': The requested URL returned error: 401", clierr.RemoteAuthFailed},
		{"403", "remote: Permission to acme/x.git denied to bob.\nfatal: unable to access 'https://github.com/acme/x.git/': The requested URL returned error: 403", clierr.RemoteAuthFailed},
		{"prompts disabled", "fatal: terminal prompts disabled", clierr.RemoteAuthFailed},
		{"dns", "fatal: unable to access 'https://nope.invalid/x.git/': Could not resolve host: nope.invalid", clierr.RemoteUnreachable},
		{"ssh dns", "ssh: Could not resolve hostname nope.invalid: nodename nor servname provided", clierr.RemoteUnreachable},
		{"refused", "ssh: connect to host 127.0.0.1 port 22: Connection refused\nfatal: Could not read from remote repository.", clierr.RemoteUnreachable},
		{"curl refused", "fatal: unable to access 'https://127.0.0.1/x.git/': Failed to connect to 127.0.0.1 port 443: Connection refused", clierr.RemoteUnreachable},
		{"timed out", "ssh: connect to host h port 22: Operation timed out", clierr.RemoteUnreachable},
		{"unable to access", "fatal: unable to access 'https://h/x.git/': SSL connect error", clierr.RemoteUnreachable},
		{"503", "fatal: unable to access 'https://h/x.git/': The requested URL returned error: 503", clierr.RemoteUnreachable},
		{"404 is not a network problem", "fatal: unable to access 'https://h/x.git/': The requested URL returned error: 404", ""},
		{"non-ff", " ! [rejected]        abc -> main (non-fast-forward)\nerror: failed to push some refs to 'x'", clierr.RemoteRejected},
		{"fetch first", " ! [rejected]        abc -> main (fetch first)", clierr.RemoteRejected},
		{"stale", " ! [rejected]        abc -> main (stale info)", clierr.RemoteRejected},
		{"remote rejected", " ! [remote rejected] abc -> main (protected branch hook declined)", clierr.RemoteRejected},
		{"rejected before access", "remote: rejected\nfatal: unable to access x", clierr.RemoteRejected},
		{"unrelated", "fatal: not a git repository", ""},
		{"empty", "", ""},
		{"case", "FATAL: AUTHENTICATION FAILED", clierr.RemoteAuthFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ClassifyRemote(test.stderr); got != test.want {
				t.Fatalf("ClassifyRemote = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRemoteFailureMapsCodesAndKeepsDetails(t *testing.T) {
	failure := func(stderr string) *clierr.Error {
		t.Helper()
		return clierr.From(RemoteFailure(&CommandError{ExitCode: 128, Stderr: stderr}))
	}
	auth := failure("fatal: Authentication failed\n")
	if auth.Code != clierr.RemoteAuthFailed || auth.Retryable || len(auth.Details) != 1 || !strings.Contains(auth.HintTexts()[0], "CLADE_REMOTE_TOKEN") {
		t.Fatalf("auth = %+v", auth)
	}
	down := failure("fatal: unable to access 'x': Could not resolve host: h\nsecond line")
	if down.Code != clierr.RemoteUnreachable || !down.Retryable || clierr.ExitCode(down) != 3 || len(down.Details) != 2 || down.HintTexts()[0] != "Check the URL and network, then retry." {
		t.Fatalf("unreachable = %+v", down)
	}
	rejected := failure(" ! [rejected] a -> b (fetch first)")
	if rejected.Code != clierr.RemoteRejected || rejected.Retryable || clierr.ExitCode(rejected) != 1 || !strings.Contains(rejected.HintTexts()[0], "--as <name>") {
		t.Fatalf("rejected = %+v", rejected)
	}
	other := failure("fatal: something else")
	if other.Code != clierr.GitFailed || len(other.Details) != 1 {
		t.Fatalf("other = %+v", other)
	}
	if err := RemoteFailure(context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("non-git error changed: %v", err)
	}
}

func envNames(env []string) []string {
	names := make([]string, len(env))
	for i, kv := range env {
		names[i], _, _ = strings.Cut(kv, "=")
	}
	sort.Strings(names)
	return names
}

func TestRemoteCommandIsHardenedAndNarrow(t *testing.T) {
	t.Setenv("GIT_ASKPASS", "/evil/askpass")
	t.Setenv("SSH_ASKPASS", "/evil/askpass")
	t.Setenv("HTTPS_PROXY", "http://proxy")
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /from/process/env")
	t.Setenv("SSH_AUTH_SOCK", "/from/process/env")
	t.Setenv("GIT_CONFIG_COUNT", "9")
	t.Setenv("GIT_EXEC_PATH", "/evil")
	config := remoteConfig(t)
	var seen *exec.Cmd
	hooks := &RemoteHooks{Observe: func(c *exec.Cmd) { seen = c }}
	runner := NewRemote(config, RemoteAuth{Token: testToken, SSHAuthSock: "/run/agent.sock", SSHCommand: "ssh -i /k"}, hooks)
	cmd := runner.command(context.Background(), []string{"push", "--", "https://h/x.git", "abc:refs/heads/main"})
	if seen != cmd {
		t.Fatal("Observe did not see the command")
	}

	env := map[string]string{}
	for _, kv := range cmd.Env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := env[k]; dup {
			t.Fatalf("duplicate %s", k)
		}
		env[k] = v
	}
	wantNames := []string{"GIT_ASKPASS", "GIT_ATTR_NOSYSTEM", "GIT_CONFIG_COUNT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_KEY_0", "GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_VALUE_0", "GIT_DIR", "GIT_OPTIONAL_LOCKS", "GIT_SSH_COMMAND", "GIT_TERMINAL_PROMPT", "HOME", "LC_ALL", "PATH",
		"SSH_ASKPASS", "SSH_ASKPASS_REQUIRE", "SSH_AUTH_SOCK"}
	if got := envNames(cmd.Env); strings.Join(got, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("environment names = %v\nwant %v", got, wantNames)
	}
	wantValues := map[string]string{
		"GIT_ASKPASS": "", "SSH_ASKPASS": "", "SSH_ASKPASS_REQUIRE": "never", "GIT_TERMINAL_PROMPT": "0", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_ATTR_NOSYSTEM": "1", "SSH_AUTH_SOCK": "/run/agent.sock", "GIT_SSH_COMMAND": "ssh -i /k",
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "http.extraHeader", "GIT_DIR": config.GitDir, "HOME": filepath.Join(config.Root, ".store", "tmp"),
		"GIT_CONFIG_VALUE_0": "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+testToken)),
	}
	for k, want := range wantValues {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}

	// The token is in the environment of the process only, never in argv.
	for _, arg := range cmd.Args {
		for _, secret := range []string{testToken, base64.StdEncoding.EncodeToString([]byte("x-access-token:" + testToken)), "Authorization"} {
			if strings.Contains(arg, secret) {
				t.Fatalf("argv leaks %q: %v", secret, cmd.Args)
			}
		}
	}
	args := strings.Join(cmd.Args, " ")
	for _, setting := range []string{"protocol.allow=never", "protocol.https.allow=always", "protocol.ssh.allow=always", "credential.helper=",
		"http.followRedirects=false", "core.hooksPath=/dev/null", "core.fsmonitor=false"} {
		if !strings.Contains(args, "-c "+setting+" ") {
			t.Errorf("missing -c %s in %v", setting, cmd.Args)
		}
	}
	if strings.Contains(args, "protocol.file") {
		t.Errorf("file protocol enabled without the test switch: %v", cmd.Args)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || cmd.Stdin != nil {
		t.Errorf("process group / stdin: %+v, %v", cmd.SysProcAttr, cmd.Stdin)
	}
}

func TestRemoteCommandDefaults(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/from/process/env")
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /from/process/env")
	runner := NewRemote(remoteConfig(t), RemoteAuth{}, nil)
	cmd := runner.command(context.Background(), []string{"ls-remote"})
	env := strings.Join(cmd.Env, "\n")
	// The process environment is never read here: only what the caller passes.
	if strings.Contains(env, "/from/process/env") || strings.Contains(env, "SSH_AUTH_SOCK") || strings.Contains(env, "GIT_CONFIG_COUNT") ||
		!strings.Contains(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes") {
		t.Fatalf("environment = %v", cmd.Env)
	}
	if cmd.Args[0] != "git" && filepath.Base(cmd.Path) != "git" {
		t.Fatalf("program = %v", cmd.Args)
	}
	allow := NewRemote(remoteConfig(t), RemoteAuth{}, &RemoteHooks{AllowFile: true}).command(context.Background(), nil)
	if !strings.Contains(strings.Join(allow.Args, " "), "-c protocol.file.allow=always") {
		t.Fatalf("AllowFile did not enable file: %v", allow.Args)
	}
}

func TestRemoteRedactsTokenBeforeCutting(t *testing.T) {
	header := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + testToken))
	bare := base64.StdEncoding.EncodeToString([]byte(testToken))
	// The secret sits where the 2 KiB cut would fall, so cutting first would
	// leave half of it behind.
	padding := strings.Repeat("x", maxRemoteDetail-8)
	script := "echo '" + padding + testToken + " " + header + " " + bare + " Authorization: Basic abc123 https://user:pw@h/x' >&2; exit 128"
	runner := NewRemote(remoteConfig(t), RemoteAuth{Token: testToken}, &RemoteHooks{Program: fakeProgram(t, script)})
	_, err := runner.Run(context.Background(), []string{"push"})
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.ExitCode != 128 {
		t.Fatalf("err = %v", err)
	}
	if len(commandErr.Stderr) > maxRemoteDetail {
		t.Fatalf("stderr is %d bytes", len(commandErr.Stderr))
	}
	for _, secret := range []string{testToken, testToken[:6], header, bare, "abc123", "pw@"} {
		if strings.Contains(commandErr.Stderr, secret) {
			t.Fatalf("stderr still has %q: %q", secret, commandErr.Stderr)
		}
	}

	short := NewRemote(remoteConfig(t), RemoteAuth{Token: testToken}, &RemoteHooks{Program: fakeProgram(t,
		"echo 'fatal: Authentication failed for https://x-access-token:"+testToken+"@h/x with "+header+"' >&2; exit 128")})
	_, err = short.Run(context.Background(), nil)
	failure := clierr.From(RemoteFailure(err))
	if failure.Code != clierr.RemoteAuthFailed || len(failure.Details) != 1 || strings.Contains(failure.Details[0], testToken) || strings.Contains(failure.Details[0], header) {
		t.Fatalf("failure = %+v", failure)
	}
}

func TestRemoteChildSeesOnlyTheNarrowEnvironment(t *testing.T) {
	t.Setenv("SECRET_FROM_CALLER", "leak")
	dump := filepath.Join(t.TempDir(), "env")
	script := `env > "` + dump + `"; echo "$@" > "` + dump + `.args"`
	runner := NewRemote(remoteConfig(t), RemoteAuth{Token: testToken}, &RemoteHooks{Program: fakeProgram(t, script)})
	if _, err := runner.Run(context.Background(), []string{"ls-remote", "--", "https://h/x.git", "refs/heads/main"}); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(dump)
	if strings.Contains(string(env), "SECRET_FROM_CALLER") || !strings.Contains(string(env), "GIT_CONFIG_KEY_0=http.extraHeader") {
		t.Fatalf("child environment:\n%s", env)
	}
	args, _ := os.ReadFile(dump + ".args")
	if strings.Contains(string(args), testToken) || !strings.Contains(string(args), "ls-remote -- https://h/x.git refs/heads/main") {
		t.Fatalf("child args: %s", args)
	}
}

func TestRemoteTimeoutKillsTheProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// The helper stands in for git-remote-https or ssh: a child of git that
	// outlives it unless the whole group is killed.
	script := `sleep 60 &
echo $! > "` + pidFile + `"
sleep 60`
	runner := NewRemote(remoteConfig(t), RemoteAuth{}, &RemoteHooks{Program: fakeProgram(t, script)})
	ctx, cancel := WithRemoteTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := runner.Run(ctx, []string{"push"})
	elapsed := time.Since(start)
	failure := clierr.From(err)
	if failure.Code != clierr.RemoteUnreachable || !failure.Retryable || clierr.ExitCode(err) != 3 {
		t.Fatalf("err = %v", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d survived the timeout", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRemoteCallerCancellationIsNotUnreachable(t *testing.T) {
	runner := NewRemote(remoteConfig(t), RemoteAuth{}, &RemoteHooks{Program: fakeProgram(t, "sleep 60")})
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := WithRemoteTimeout(parent, time.Minute)
	defer cancel()
	go func() { time.Sleep(100 * time.Millisecond); cancelParent() }()
	_, err := runner.Run(ctx, nil)
	if !errors.Is(err, context.Canceled) || clierr.From(err).Code != clierr.Interrupted {
		t.Fatalf("err = %v", err)
	}
}

// Of the caller's network settings, those that reach a remote are passed on,
// and none that weakens the check of its certificate.
func TestRemoteCommandPassesProxyAndCertificateSettings(t *testing.T) {
	names := []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
		"GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "SSL_CERT_FILE", "SSL_CERT_DIR"}
	network := map[string]string{"GIT_SSL_NO_VERIFY": "1", "GIT_SSL_CERT": "/c", "CLADE_CA_FILE": "/ca", "GIT_EXEC_PATH": "/evil", "ALL_PROXY": "p"}
	for _, name := range names {
		network[name] = "value-of-" + name
	}
	env := NewRemote(remoteConfig(t), RemoteAuth{Network: network}, nil).command(context.Background(), []string{"push"}).Env
	got := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		got[name] = value
	}
	for _, name := range names {
		if got[name] != "value-of-"+name {
			t.Errorf("%s = %q", name, got[name])
		}
	}
	for _, name := range []string{"GIT_SSL_NO_VERIFY", "GIT_SSL_CERT", "CLADE_CA_FILE", "GIT_EXEC_PATH", "ALL_PROXY"} {
		if value, ok := got[name]; ok {
			t.Errorf("%s = %q was passed on", name, value)
		}
	}
}

func TestRemoteRedactsProxyPasswords(t *testing.T) {
	for _, test := range []struct {
		proxy   string
		secrets []string
	}{
		{"http://bob:hunter2@proxy.test:3128", []string{"hunter2", base64.StdEncoding.EncodeToString([]byte("bob:hunter2"))}},
		{"bob:hunter2@proxy.test:3128", []string{"hunter2"}},
		{"http://bob:p%40ssw%3Ard@proxy.test", []string{"p%40ssw%3Ard", "p@ssw:rd", base64.StdEncoding.EncodeToString([]byte("bob:p@ssw:rd"))}},
		{"http://bob:pa@ssword@proxy.test", []string{"pa@ssword"}},
		{"http://t0ken-as-user@proxy.test", []string{"t0ken-as-user"}},
		{"http://bob:abc@proxy.test", []string{"bob:abc", "abc@"}},
	} {
		echo := "cannot use proxy " + test.proxy + " or " + strings.Join(test.secrets, " or ") + " for host"
		runner := NewRemote(remoteConfig(t), RemoteAuth{Network: map[string]string{"https_proxy": test.proxy}},
			&RemoteHooks{Program: fakeProgram(t, "echo '"+echo+"' >&2; exit 128")})
		_, err := runner.Run(context.Background(), []string{"push"})
		var commandErr *CommandError
		if !errors.As(err, &commandErr) {
			t.Fatalf("%s: %v", test.proxy, err)
		}
		for _, secret := range test.secrets {
			if strings.Contains(commandErr.Stderr, secret) {
				t.Errorf("%s: stderr still has %q: %q", test.proxy, secret, commandErr.Stderr)
			}
		}
		if !strings.HasPrefix(commandErr.Stderr, "cannot use proxy ") || !strings.Contains(commandErr.Stderr, "for host") {
			t.Errorf("%s: the message is lost: %q", test.proxy, commandErr.Stderr)
		}
	}
	// A proxy with no password blots out nothing.
	plain := NewRemote(remoteConfig(t), RemoteAuth{Network: map[string]string{"https_proxy": "http://proxy.test:3128", "NO_PROXY": "a@b"}},
		&RemoteHooks{Program: fakeProgram(t, "echo 'proxy.test:3128 is down' >&2; exit 128")})
	_, err := plain.Run(context.Background(), nil)
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.Stderr != "proxy.test:3128 is down\n" {
		t.Fatalf("%v", err)
	}
}
