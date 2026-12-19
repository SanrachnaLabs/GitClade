// Package integration drives a single built clade binary through real OS
// processes. No build tag is needed; -short skips the two heaviest scenarios.
package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

var binary string

func TestMain(m *testing.M) {
	if role := os.Getenv("CLADE_TEST_WORKER"); role != "" {
		if err := worker(role); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// TestMain has no *testing.T, so own and remove its temporary build dir.
	dir, err := os.MkdirTemp("", "clade-integration-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "clade")
	build := exec.Command("go", "build", "-o", binary, "./cmd/clade")
	build.Dir = filepath.Join("..", "..")
	if output, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build clade: %v\n%s", err, output)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	// git finds clade:: remotes through a program called git-remote-clade: the
	// same binary under that name, next to clade (spec 30).
	if err := os.Symlink(binary, filepath.Join(dir, "git-remote-clade")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	code           int
	stdout, stderr string
	duration       time.Duration
	err            error
}

func collect(cmd *exec.Cmd) result {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	started := time.Now()
	err := cmd.Run()
	code := 0
	if err != nil {
		code = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
	}
	return result{code, stdout.String(), stderr.String(), time.Since(started), err}
}

func command(root string, args ...string) *exec.Cmd {
	cmd := exec.Command(binary, append([]string{"--root", root, "--actor", "agent:integration"}, args...)...)
	// Do not let a developer's CLADE_* settings change fixture behaviour.
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "CLADE_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	return cmd
}

func run(root string, args ...string) result { return collect(command(root, args...)) }

func mustRun(t *testing.T, root string, args ...string) result {
	t.Helper()
	r := run(root, args...)
	if r.code != 0 {
		t.Fatalf("clade %v: exit %d (%v)\n%s\n%s", args, r.code, r.err, r.stdout, r.stderr)
	}
	return r
}

func store(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mustRun(t, root, "init")
	return root
}

func gitRun(t *testing.T, root string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := git.New(git.Config{Root: root, GitDir: filepath.Join(root, ".store", "repo.git")})
	out, err := e.Run(ctx, args, git.RunOptions{ReadOnly: true})
	if err != nil {
		failure := clierr.From(git.Failure(err))
		t.Fatalf("git %v: %v\n%s\n%s", args, failure, strings.Join(failure.Details, "\n"), out)
	}
	return strings.TrimSpace(string(out))
}

func mainRef(project string) string { return "refs/heads/projects/" + project + "/_b/main" }

func fsck(t *testing.T, root string) { t.Helper(); gitRun(t, root, "fsck", "--strict") }

func parallel(n int, work func(int) result) []result {
	start, done := make(chan struct{}), make(chan struct {
		i int
		r result
	}, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			<-start
			done <- struct {
				i int
				r result
			}{i, work(i)}
		}(i)
	}
	close(start)
	results := make([]result, n)
	for range results {
		r := <-done
		results[r.i] = r.r
	}
	return results
}

func workerCommand(root, role string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "CLADE_TEST_WORKER="+role, "CLADE_TEST_BINARY="+binary, "CLADE_TEST_ROOT="+root)
	return cmd
}

func worker(role string) error {
	binary = os.Getenv("CLADE_TEST_BINARY")
	root := os.Getenv("CLADE_TEST_ROOT")
	switch role {
	case "writer":
		// One OS process per agent, repeatedly editing its own file then
		// invoking clade as another process, just like a shell agent would.
		project, id, timeout := os.Args[1], os.Args[2], os.Args[3]
		for step := 1; step <= 10; step++ {
			name := "writer-" + id
			// Atomic replacement avoids deliberately presenting half-written
			// files to another agent's snapshot (04 §4).
			tmp := filepath.Join(root, ".store", "tmp", name+"-"+strings.ReplaceAll(project, "/", "-"))
			if err := os.WriteFile(tmp, []byte(strconv.Itoa(step)+"\n"), 0644); err != nil {
				return err
			}
			if err := os.Rename(tmp, filepath.Join(root, project, name)); err != nil {
				return err
			}
			r := run(root, "commit", project, "-m", fmt.Sprintf("Writer %s step %d", id, step), "--lock-timeout", timeout)
			if r.code == 3 && strings.HasPrefix(r.stderr, "error: LOCKED:") && timeout == "1ms" {
				fmt.Println("LOCKED")
				continue
			}
			if r.code != 0 {
				return fmt.Errorf("writer %s step %d: exit %d: %s", id, step, r.code, r.stderr)
			}
		}
	case "reader":
		stop, ready := os.Args[1], os.Args[2]
		for iteration := 0; iteration < 1000; iteration++ {
			for _, args := range [][]string{{"list"}, {"log", "apps/p-0", "--limit", "1"}} {
				r := run(root, append(args, "--lock-timeout", "2s")...)
				if r.code != 0 || r.duration > 2*time.Second {
					return fmt.Errorf("reader %v: exit %d, %s: %s", args, r.code, r.duration, r.stderr)
				}
			}
			if iteration == 0 {
				if err := os.WriteFile(ready, nil, 0600); err != nil {
					return err
				}
			}
			if _, err := os.Stat(stop); err == nil {
				fmt.Println(iteration + 1)
				return nil
			}
		}
		return fmt.Errorf("reader did not receive stop signal")
	default:
		return fmt.Errorf("unknown worker role %q", role)
	}
	return nil
}

func waitFor(t *testing.T, description string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("timed out waiting for " + description)
}
