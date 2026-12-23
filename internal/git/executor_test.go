package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func testExecutor(t *testing.T) *Executor {
	t.Helper()
	root := t.TempDir()
	// macOS exposes /var through /private/var; git reports canonical paths.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".store", "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, ".store", "repo.git")
	bootstrap := New(Config{Root: root})
	if _, err := bootstrap.Run(context.Background(), []string{"init", "--bare", "--initial-branch=clade-unused", "--", repo}, RunOptions{}); err != nil {
		t.Fatal(Failure(err))
	}
	return New(Config{Root: root, GitDir: repo})
}

func mustRun(t *testing.T, executor *Executor, args ...string) string {
	t.Helper()
	out, err := executor.Run(context.Background(), args, RunOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("git %v: %v", args, Failure(err))
	}
	return strings.TrimSpace(string(out))
}

func TestHardenedEnvironment(t *testing.T) {
	// Deliberately poison parent environment, including config-injection channels.
	parentHome := t.TempDir()
	config := "[alias]\n clade-injected = !echo INJECTED\n[core]\n hooksPath = /bogus/hooks\n fsmonitor = /bogus/monitor\n"
	if err := os.WriteFile(filepath.Join(parentHome, ".gitconfig"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", parentHome)
	t.Setenv("GIT_DIR", "/bogus")
	t.Setenv("GIT_WORK_TREE", "/bogus")
	t.Setenv("GIT_INDEX_FILE", "/bogus")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(parentHome, ".gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "alias.clade-injected")
	t.Setenv("GIT_CONFIG_VALUE_0", "!echo INJECTED")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'alias.clade-injected'='!echo INJECTED'")
	t.Setenv("GIT_OPTIONAL_LOCKS", "0")
	t.Setenv("LC_ALL", "a-nonexistent-locale")
	executor := testExecutor(t)
	// Even a .gitconfig in the executor's HOME must be ignored.
	if err := os.WriteFile(filepath.Join(executor.config.Root, ".store", "tmp", ".gitconfig"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if got := mustRun(t, executor, "rev-parse", "--absolute-git-dir"); got != executor.config.GitDir {
		t.Fatalf("parent GIT_DIR leaked: %q", got)
	}
	if got := mustRun(t, executor, "config", "--get", "core.hooksPath"); got != "/dev/null" {
		t.Fatalf("hooks override = %q", got)
	}
	for key, want := range map[string]string{
		"core.fsmonitor": "false", "core.autocrlf": "false", "core.safecrlf": "false", "core.quotePath": "false",
		"core.excludesFile": filepath.Join(executor.config.Root, ".store", "ignore"),
		"gc.auto":           "0", "maintenance.auto": "false", "advice.detachedHead": "false",
		"pack.windowMemory": "100m",
	} {
		if got := mustRun(t, executor, "config", "--get", key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	out, err := executor.Run(context.Background(), []string{"config", "--get", "alias.clade-injected"}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
	if err != nil || len(out) != 0 {
		t.Fatalf("global alias leaked: %q, %v", out, err)
	}
	// Config inspection alone could miss aliases read by command dispatch.
	out, err = executor.Run(context.Background(), []string{"clade-injected"}, RunOptions{ReadOnly: true})
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.ExitCode != 1 || bytes.Contains(out, []byte("INJECTED")) {
		t.Fatalf("global alias executed: %q, %v", out, err)
	}
}

func TestExactEnvironment(t *testing.T) {
	executor := New(Config{Root: "/store", GitDir: "/repo", WorkTree: "/workspace", IndexFile: "/index"})
	want := []string{
		"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "HOME=/store/.store/tmp",
		"GIT_DIR=/repo", "GIT_WORK_TREE=/workspace", "GIT_INDEX_FILE=/index",
	}
	if got := executor.environment(false); !reflect.DeepEqual(got, want) {
		t.Fatalf("write environment = %v, want %v", got, want)
	}
	want = append(want, "GIT_OPTIONAL_LOCKS=0")
	if got := executor.environment(true); !reflect.DeepEqual(got, want) {
		t.Fatalf("read environment = %v, want %v", got, want)
	}
	bootstrap := New(Config{Root: "/store"})
	for _, entry := range bootstrap.environment(false) {
		if strings.HasPrefix(entry, "GIT_DIR=") || strings.HasPrefix(entry, "GIT_WORK_TREE=") || strings.HasPrefix(entry, "GIT_INDEX_FILE=") {
			t.Fatalf("unexpected optional variable: %s", entry)
		}
	}
}

func TestConfigOverridesArePerCall(t *testing.T) {
	executor := testExecutor(t)
	rules := filepath.Join(executor.config.Root, "private-rules")
	out, err := executor.Run(context.Background(), []string{"config", "--get", "core.excludesFile"}, RunOptions{
		ReadOnly: true, ConfigOverrides: []string{"core.excludesFile=" + rules},
	})
	if err != nil || strings.TrimSpace(string(out)) != rules {
		t.Fatalf("override = %q, %v", out, err)
	}
	if got := mustRun(t, executor, "config", "--get", "core.excludesFile"); got != filepath.Join(executor.config.Root, ".store", "ignore") {
		t.Fatalf("per-call override leaked: %q", got)
	}
	if got := mustRun(t, executor, "config", "--get", "core.hooksPath"); got != "/dev/null" {
		t.Fatalf("hardening weakened: %q", got)
	}
}

func TestNonzeroAndAllowedExit(t *testing.T) {
	executor := testExecutor(t)
	out, err := executor.Run(context.Background(), []string{"rev-parse", "--verify", "refs/heads/missing"}, RunOptions{ReadOnly: true})
	var commandErr *CommandError
	if !errors.As(err, &commandErr) || commandErr.ExitCode != 128 || commandErr.Stderr == "" || len(out) != 0 {
		t.Fatalf("nonzero = %q, %#v", out, err)
	}
	if strings.Contains(commandErr.Error(), commandErr.Stderr) || !strings.Contains(commandErr.Error(), "128") {
		t.Fatalf("Error exposes diagnostics: %s", commandErr.Error())
	}
	failure := clierr.From(Failure(fmt.Errorf("wrapped: %w", err)))
	if failure.Code != clierr.GitFailed || len(failure.Details) == 0 || !errors.Is(failure, commandErr.Cause) {
		t.Fatalf("failure conversion = %+v", failure)
	}
	if _, err := executor.Run(context.Background(), []string{"rev-parse", "--verify", "refs/heads/missing"}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{128}}); err != nil {
		t.Fatalf("allowed exit = %v", err)
	}
	if _, err := executor.Run(context.Background(), []string{"rev-parse", "--verify", "refs/heads/missing"}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}}); err == nil {
		t.Fatal("unexpected exit accepted")
	}
	// Real git emits the full unknown subcommand in its diagnostic.
	_, err = executor.Run(context.Background(), []string{strings.Repeat("x", 5000)}, RunOptions{ReadOnly: true})
	if !errors.As(err, &commandErr) || len(commandErr.Stderr) != maxStderrBytes {
		t.Fatalf("stderr not bounded to 2 KiB: %#v", err)
	}
}

func TestWorkspaceAndStdin(t *testing.T) {
	executor := testExecutor(t)
	workspace := filepath.Join(executor.config.Root, "apps", "demo")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	executor = New(Config{Root: executor.config.Root, GitDir: executor.config.GitDir, WorkTree: workspace, IndexFile: filepath.Join(executor.config.Root, ".store", "custom.index")})
	if got := mustRun(t, executor, "rev-parse", "--show-toplevel"); got != workspace {
		t.Fatalf("work tree = %q, want %q", got, workspace)
	}
	if _, err := executor.Run(context.Background(), []string{"read-tree", "--empty"}, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executor.config.IndexFile); err != nil {
		t.Fatalf("explicit index not written: %v", err)
	}
	content := "hello from stdin\n"
	sha, err := executor.Run(context.Background(), []string{"hash-object", "-w", "--stdin"}, RunOptions{Stdin: strings.NewReader(content)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := executor.Run(context.Background(), []string{"cat-file", "blob", strings.TrimSpace(string(sha))}, RunOptions{ReadOnly: true})
	if err != nil || string(got) != content {
		t.Fatalf("stdin roundtrip = %q, %v", got, err)
	}
}

func TestCancelWaitingGit(t *testing.T) {
	for _, pipe := range []string{"os.Pipe", "io.Pipe"} {
		t.Run(pipe, func(t *testing.T) { testCancelWaitingGit(t, pipe) })
	}
}

func testCancelWaitingGit(t *testing.T, pipe string) {
	executor := testExecutor(t)
	var reader io.ReadCloser
	var writer io.WriteCloser
	if pipe == "os.Pipe" {
		var err error
		reader, writer, err = os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
	} else {
		reader, writer = io.Pipe()
	}
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := executor.Run(ctx, []string{"cat-file", "--batch"}, RunOptions{Stdin: reader, ReadOnly: true})
		done <- err
	}()
	// More than a pipe buffer ensures git has actually started and consumed input.
	written := make(chan error, 1)
	go func() {
		_, err := writer.Write([]byte(strings.Repeat("missing-object\n", 8192)))
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("git did not consume stdin")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || clierr.From(err).Code != clierr.Interrupted {
			t.Fatalf("cancelled command = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not terminate waiting git")
	}
}

func TestCancelKillsProcessGroup(t *testing.T) {
	executor := testExecutor(t)
	pidFile := filepath.Join(executor.config.Root, "child.pid")
	// This trusted, repository-local alias is a real git process spawning a
	// helper. It makes readiness observable without replacing or mocking git.
	alias := "!sleep 30 & child=$!; echo \"$child\" > '" + strings.ReplaceAll(pidFile, "'", "'\\''") + "'; wait \"$child\""
	if _, err := executor.Run(context.Background(), []string{"config", "--local", "alias.clade-wait", alias}, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := executor.Run(ctx, []string{"clade-wait"}, RunOptions{ReadOnly: true})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for time.Now().Before(deadline) {
		content, err := os.ReadFile(pidFile)
		if err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(content)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("git helper did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("git process group did not exit")
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("helper process %d survived cancellation", pid)
}

func TestCancelledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := New(Config{Root: t.TempDir()}).Run(ctx, []string{"--version"}, RunOptions{ReadOnly: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("already cancelled context = %v", err)
	}
}

func TestGitRetainsLocksUntilChildExits(t *testing.T) {
	executor := testExecutor(t)
	path := lock.BranchPath(executor.config.Root, "apps/retained", "main")
	group, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: path, Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer group.Release()
	ctx, cancel := context.WithCancel(group.Context(context.Background()))
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	done := make(chan error, 1)
	go func() {
		_, err := executor.Run(ctx, []string{"cat-file", "--batch"}, RunOptions{Stdin: reader, ReadOnly: true})
		done <- err
	}()
	written := make(chan error, 1)
	go func() {
		_, err := writer.Write([]byte(strings.Repeat("missing-object\n", 8192)))
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("git did not start reading")
	}
	// Closing the parent's descriptors models SIGKILL, which runs no Release:
	// the live git child must retain the flock so another writer cannot remove
	// its index.lock.
	for _, file := range lock.InheritedFiles(ctx) {
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	held, err := lock.Acquire(context.Background(), path, lock.Exclusive, 0)
	if held != nil {
		_ = held.Release()
	}
	if err == nil || clierr.From(err).Code != clierr.Locked {
		t.Fatalf("git child did not retain flock: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel git: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not release child")
	}
	held, err = lock.Acquire(context.Background(), path, lock.Exclusive, time.Second)
	if err != nil {
		t.Fatalf("git retained flock after exit: %v", err)
	}
	_ = held.Release()
}

func TestMissingGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := New(Config{Root: t.TempDir()}).Version(context.Background())
	if err == nil || clierr.From(err).Code != clierr.GitUnsupported {
		t.Fatalf("missing git = %v", err)
	}
}
