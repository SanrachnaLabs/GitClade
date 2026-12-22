package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// A real Ctrl-C to the real binary while it merges. A git in front of the real
// one stops at a chosen command and says so, and the test interrupts then.
func TestSigintDuringAMerge(t *testing.T) {
	binary := builtClade(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	type merge struct {
		root, reached string
		env           []string
		clade         func(args ...string) string
		cmd           *exec.Cmd
		stderr        *bytes.Buffer
		done          chan error
	}
	// start makes a store with a branch to merge, and runs the merge until git
	// is asked for match; onMatch is what that git then does.
	start := func(t *testing.T, match, onMatch string) *merge {
		t.Helper()
		m := &merge{root: filepath.Join(t.TempDir(), "store"), stderr: &bytes.Buffer{}, done: make(chan error, 1)}
		if _, err := engine.Init(context.Background(), engine.Options{Root: m.root}, []string{"apps/*/"}); err != nil {
			t.Fatal(err)
		}
		m.env = append(os.Environ(), "CLADE_ROOT="+m.root, "CLADE_ACTOR=agent:test", "CLADE_AUTO_MAINTAIN=0")
		m.clade = func(args ...string) string {
			t.Helper()
			cmd := exec.Command(binary, args...)
			cmd.Env = m.env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("clade %v: %v\n%s", args, err, out)
			}
			return string(out)
		}
		m.clade("create", "apps/site")
		m.clade("branch", "create", "apps/site", "agent/x")
		file := filepath.Join(m.root, ".store", "branches", "apps", "site", "_b", "agent", "x", "new.txt")
		if err := os.WriteFile(file, []byte("new\n"), 0644); err != nil {
			t.Fatal(err)
		}
		m.clade("commit", "apps/site", "-b", "agent/x", "-m", "Add new")

		dir := t.TempDir()
		m.reached = filepath.Join(dir, "reached")
		script := "#!/bin/sh\nREAL='" + realGit + "'\nREACHED='" + m.reached + "'\n" +
			"case \"$*\" in *'" + match + "'*) " + onMatch + " ;; esac\nexec \"$REAL\" \"$@\"\n"
		if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		m.cmd = exec.Command(binary, "merge", "apps/site", "agent/x", "--no-ff")
		m.cmd.Env = append(m.env, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		m.cmd.Stderr = m.stderr
		if err := m.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { m.done <- m.cmd.Wait() }()
		t.Cleanup(func() {
			_ = m.cmd.Process.Kill()
			// git is in its own process group, led by the script.
			if data, err := os.ReadFile(m.reached); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 1 {
					_ = syscall.Kill(-pid, syscall.SIGKILL)
				}
			}
		})
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if data, err := os.ReadFile(m.reached); err == nil && len(data) > 0 {
				return m
			}
			if time.Now().After(deadline) {
				t.Fatalf("git %s never ran: %s", match, m.stderr)
			}
		}
	}
	interrupt := func(t *testing.T, m *merge) {
		t.Helper()
		if err := m.cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(t *testing.T, m *merge) error {
		t.Helper()
		select {
		case err := <-m.done:
			return err
		case <-time.After(20 * time.Second):
			t.Fatal("clade did not exit")
			return nil
		}
	}
	state := func(t *testing.T, m *merge) (merged, file, clean bool) {
		t.Helper()
		log := m.clade("log", "apps/site")
		_, err := os.Stat(filepath.Join(m.root, "apps", "site", "new.txt"))
		return strings.Contains(log, "Merge agent/x into main"), err == nil, strings.Contains(m.clade("status", "apps/site"), "clean")
	}

	t.Run("before the files change it stops", func(t *testing.T) {
		m := start(t, "commit-tree", `echo $$ >"$REACHED"; sleep 30`)
		interrupt(t, m)
		var exit *exec.ExitError
		if err := wait(t, m); !errors.As(err, &exit) || exit.ExitCode() != 130 {
			t.Fatalf("exit = %v\n%s", err, m.stderr)
		}
		if merged, file, clean := state(t, m); merged || file || !clean {
			t.Errorf("merged %v, file %v, clean %v\n%s", merged, file, clean, m.stderr)
		}
	})
	t.Run("after the files changed it finishes", func(t *testing.T) {
		m := start(t, "read-tree --reset", `"$REAL" "$@"; s=$?; echo $$ >"$REACHED"; sleep 1; exit $s`)
		interrupt(t, m)
		if err := wait(t, m); err != nil {
			t.Errorf("exit = %v\n%s", err, m.stderr)
		}
		if merged, file, clean := state(t, m); !merged || !file || !clean {
			t.Errorf("merged %v, file %v, clean %v\n%s", merged, file, clean, m.stderr)
		}
	})
	t.Run("a second interrupt ends it", func(t *testing.T) {
		m := start(t, "read-tree --reset", `"$REAL" "$@"; echo $$ >"$REACHED"; sleep 60`)
		interrupt(t, m)
		select {
		case err := <-m.done:
			t.Fatalf("one interrupt ended it: %v\n%s", err, m.stderr)
		case <-time.After(500 * time.Millisecond):
		}
		interrupt(t, m)
		var exit *exec.ExitError
		if err := wait(t, m); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
			t.Fatalf("exit = %v\n%s", err, m.stderr)
		}
	})
}

// A write that finished although Ctrl-C arrived reports success, and doesn't
// go on to maintain the store.
func TestFinishedWriteStartsNoMaintenanceAfterCtrlC(t *testing.T) {
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	root, run := projectCLI(t)
	if code, _, stderr := run("create", "apps/auto"); code != 0 {
		t.Fatal(stderr)
	}
	seedAutoObjects(t, root)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observed := git.WithInvocationObserver(ctx, func(args []string) {
		if slices.Contains(args, "update-ref") {
			cancel()
		}
	})
	env := map[string]string{"CLADE_ROOT": root, "CLADE_ACTOR": "agent:auto"}
	code, stdout, stderr := runCLI(observed, []string{"commit", "apps/auto", "-m", "Empty", "--allow-empty"}, env)
	if code != 0 || !strings.Contains(stdout, "committed ") || stderr != "" {
		t.Errorf("code %d, %q, %q", code, stdout, stderr)
	}
}
