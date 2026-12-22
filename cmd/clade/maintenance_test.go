package main

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestMaintainCLI(t *testing.T) {
	root, run := projectCLI(t)
	for _, mode := range []string{"default", "full"} {
		args := []string{"maintain", "--actor="}
		if mode == "full" {
			args = append(args, "--full")
		}
		code, stdout, stderr := run(args...)
		if code != 0 || stderr != "" {
			t.Fatalf("maintain %s: %d, %s, %s", mode, code, stdout, stderr)
		}
		stdout = regexp.MustCompile(`(?m)^took: .*`).ReplaceAllString(stdout, "took: <DURATION>")
		golden(t, "maintain-"+mode, stdout)
	}
	held, err := lock.Acquire(context.Background(), lock.MaintenancePath(root), lock.Exclusive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	started := time.Now()
	code, stdout, stderr := run("maintain", "--lock-timeout", "1h")
	if code != 3 || stdout != "" || !strings.HasPrefix(stderr, "error: LOCKED:") || time.Since(started) > time.Second {
		t.Fatalf("locked maintain: %d, %s, %s", code, stdout, stderr)
	}
}

func TestMaintainCLIReportsWhatItCouldNotCleanUp(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: folder permissions don't stop anything")
	}
	root, run := projectCLI(t)
	// An old folder nobody can look into, holding something recent.
	entry := filepath.Join(root, ".store", "trash", "shut")
	if err := os.MkdirAll(entry, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entry, "new"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(entry, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(entry, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(entry, 0755) })

	code, stdout, stderr := run("maintain")
	if code != 0 || !strings.Contains(stdout, "trash removed: 0\n") || !strings.HasPrefix(stderr, "note: kept ") || !strings.Contains(stderr, filepath.Join(".store", "trash", "shut")) {
		t.Fatalf("maintain: %d, %s, %s", code, stdout, stderr)
	}
	code, stdout, stderr = run("maintain", "--json")
	var out struct {
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil || code != 0 || stderr != "" || len(out.Notes) != 1 || !strings.Contains(out.Notes[0], "shut") {
		t.Fatalf("maintain --json: %d, %s, %s, %v", code, stdout, stderr, err)
	}
	if err := os.Chmod(entry, 0755); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr = run("maintain", "--json"); code != 0 || strings.Contains(stdout, `"notes"`) {
		t.Fatalf("maintain without notes: %d, %s, %s", code, stdout, stderr)
	}
}

func seedAutoObjects(t *testing.T, root string) {
	t.Helper()
	e := git.New(git.Config{Root: root, GitDir: filepath.Join(root, ".store", "repo.git")})
	prefix := time.Now().String()
	for n, written := 0, 0; written < 27; n++ {
		content := fmt.Sprintf("sample %s %d\n", prefix, n)
		hash := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
		if hash[0] != 0x17 {
			continue
		}
		if _, err := e.Run(context.Background(), []string{"hash-object", "-w", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(content)}); err != nil {
			t.Fatal(err)
		}
		written++
	}
}

func TestAutomaticMaintenanceAfterWriteLocks(t *testing.T) {
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	root, _ := projectCLI(t)
	for _, step := range []struct {
		args    []string
		project string
		edit    bool
	}{
		{[]string{"create", "apps/auto"}, "apps/auto", false},
		{[]string{"fork", "apps/auto", "apps/fork"}, "apps/fork", false},
		{[]string{"commit", "apps/fork", "-m", "Change"}, "apps/fork", true},
		{[]string{"restore", "apps/fork", "--rev", "HEAD", "--discard"}, "apps/fork", true},
		{[]string{"delete", "apps/fork", "--confirm", "apps/fork"}, "apps/fork", false},
	} {
		t.Run(step.args[0], func(t *testing.T) {
			seedAutoObjects(t, root)
			if step.edit {
				if err := os.WriteFile(filepath.Join(root, step.project, "file"), []byte(time.Now().String()), 0644); err != nil {
					t.Fatal(err)
				}
			}
			maintenanceCalls := 0
			ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
				if args[0] != "repack" {
					return
				}
				maintenanceCalls++
				// Attempt every command lock at the exact point automatic
				// maintenance starts. No waiting masks a lifecycle regression.
				held, err := lock.AcquireAll(context.Background(), 0,
					lock.Request{Path: lock.CreationPath(root), Mode: lock.Exclusive},
					lock.Request{Path: lock.ProjectPath(root, step.project), Mode: lock.Exclusive},
					lock.Request{Path: lock.BranchPath(root, step.project, "main"), Mode: lock.Exclusive})
				if err != nil {
					t.Fatalf("automatic maintenance held command locks: %v", err)
				}
				_ = held.Release()
			})
			code, stdout, stderr := runCLI(ctx, step.args, map[string]string{"CLADE_ROOT": root, "CLADE_ACTOR": "agent:auto"})
			if code != 0 || stdout == "" || maintenanceCalls != 1 || strings.Count(stderr, "note:") != 1 || !strings.Contains(stderr, "automatic maintenance ran") {
				t.Fatalf("%v: code %d, %d repacks, %s, %s", step.args, code, maintenanceCalls, stdout, stderr)
			}
		})
	}
}

func TestAutomaticMaintenanceSkipQuietAndFailure(t *testing.T) {
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	root, run := projectCLI(t)
	if code, _, stderr := run("create", "apps/auto"); code != 0 {
		t.Fatal(stderr)
	}
	seedAutoObjects(t, root)
	env := map[string]string{"CLADE_ROOT": root, "CLADE_ACTOR": "agent:auto", "CLADE_AUTO_MAINTAIN": "0"}
	maintenanceCalls := 0
	ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
		if args[0] == "count-objects" {
			maintenanceCalls++
		}
	})
	args := []string{"commit", "apps/auto", "-m", "Empty", "--allow-empty"}
	if code, _, stderr := runCLI(ctx, args, env); code != 0 || stderr != "" || maintenanceCalls != 0 {
		t.Fatalf("disabled automatic maintenance: %d, %s", code, stderr)
	}
	delete(env, "CLADE_AUTO_MAINTAIN")
	held, err := lock.Acquire(ctx, lock.MaintenancePath(root), lock.Exclusive, 0)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI(ctx, args, env); code != 0 || stderr != "" || maintenanceCalls != 0 {
		t.Fatalf("busy automatic maintenance: %d, %s", code, stderr)
	}
	_ = held.Release()
	// Status and restore previews do not start automatic maintenance.
	for _, readArgs := range [][]string{{"status", "apps/auto"}, {"restore", "apps/auto", "--rev", "HEAD", "--dry-run"}} {
		if code, _, stderr := runCLI(ctx, readArgs, env); code != 0 || stderr != "" || maintenanceCalls != 0 {
			t.Fatalf("read command ran maintenance: %d, %s", code, stderr)
		}
	}
	if code, _, stderr := runCLI(ctx, append(args, "--quiet"), env); code != 0 || stderr != "" || maintenanceCalls != 2 {
		t.Fatalf("quiet automatic maintenance: %d, %s, %d calls", code, stderr, maintenanceCalls)
	}
	for _, failure := range []string{"git failure", "cancellation"} {
		t.Run(failure, func(t *testing.T) {
			seedAutoObjects(t, root)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			config := filepath.Join(root, ".store", "repo.git", "config")
			original, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.WriteFile(config, original, 0644); err != nil {
					t.Error(err)
				}
			}()
			observed := git.WithInvocationObserver(ctx, func(argv []string) {
				if argv[0] == "count-objects" {
					if failure == "cancellation" {
						cancel()
					} else if err := os.WriteFile(config, []byte("[invalid config\n"), 0644); err != nil {
						t.Fatal(err)
					}
				}
			})
			code, stdout, stderr := runCLI(observed, args, env)
			if code != 0 || !strings.Contains(stdout, "committed ") || !strings.Contains(stderr, "note: automatic maintenance failed:") || strings.Contains(stderr, "error:") {
				t.Fatalf("auto failure changed result: %d, %s, %s", code, stdout, stderr)
			}
		})
	}
	// Read back the write after each failure restored the real store config.
	s, err := engine.OpenStore(context.Background(), engine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Log(context.Background(), "apps/auto", engine.LogOptions{Revision: "HEAD", Limit: 20}); err != nil {
		t.Fatal(err)
	}
}
