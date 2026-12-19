package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBranchWorkflowCLI walks the review flow an agent and a person would
// use: branch, commit there, compare with main, merge, then a conflict that
// is resolved and committed. Output is pinned by golden files.
func TestBranchWorkflowCLI(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	p := "apps/sales-dash"
	cliFile(t, root, p+"/src/App.tsx", "one\ntwo\nthree\n")
	if code, _, stderr := run("create", p, "--adopt"); code != 0 {
		t.Fatalf("fixture: %s", stderr)
	}
	check := func(name string, wantCode int, args ...string) (string, string) {
		t.Helper()
		code, out, stderr := run(args...)
		if code != wantCode {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
		golden(t, name, strings.ReplaceAll(out, root, "<ROOT>"))
		if stderr != "" {
			golden(t, name+"-stderr", strings.ReplaceAll(stderr, root, "<ROOT>"))
		}
		return out, stderr
	}
	check("branch-create", 0, "branch", "create", p, "region-filter", "--meta", "ticket=WB-12", "--meta", "reason=region filter for sales")
	branchDir := filepath.Join(".store", "branches", p, "_b", "region-filter")
	cliFile(t, root, branchDir+"/src/App.tsx", "one\nREGION\nthree\n")
	check("branch-status", 0, "status", p, "-b", "region-filter")
	check("branch-commit", 0, "commit", p, "-b", "region-filter", "-m", "Add region filter")
	check("branch-diff", 0, "diff", p, "-b", "region-filter", "--from", "@main", "--to", "HEAD")
	check("branch-list", 0, "branch", "list", p)
	check("branch-list-full", 0, "branch", "list", p, "--full")
	check("merge-dry-run", 0, "merge", p, "region-filter", "--dry-run")
	check("merge-fast-forward", 0, "merge", p, "region-filter")
	check("merge-up-to-date", 0, "merge", p, "region-filter")

	// Both sides change the same line.
	check("branch-create-group", 0, "branch", "create", p, "agent/run-1")
	cliFile(t, root, filepath.Join(".store", "branches", p, "_b", "agent", "run-1", "src/App.tsx"), "one\nAGENT\nthree\n")
	if code, _, stderr := run("commit", p, "-b", "agent/run-1", "-m", "Agent edit"); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, p+"/src/App.tsx", "one\nHUMAN\nthree\n")
	if code, _, stderr := run("commit", p, "-m", "Human edit"); code != 0 {
		t.Fatal(stderr)
	}
	check("merge-conflict", 4, "merge", p, "agent/run-1")
	check("merge-status", 0, "status", p)
	check("merge-in-progress", 1, "merge", p, "agent/run-1")
	check("merge-unresolved", 1, "commit", p, "-m", "Merge agent/run-1 into main")
	check("info-merging", 0, "info", p, "-b", "agent/run-1")
	cliFile(t, root, p+"/src/App.tsx", "one\nHUMAN+AGENT\nthree\n")
	check("merge-commit", 0, "commit", p, "-m", "Merge agent/run-1 into main")
	check("merge-log", 0, "log", p, "--full", "--limit", "1")
	check("branch-delete", 0, "branch", "delete", p, "agent/run-1", "--confirm", "agent/run-1")
	if _, err := os.Stat(filepath.Join(root, ".store", "branches", p, "_b", "agent")); !os.IsNotExist(err) {
		t.Fatalf("empty group folder left: %v", err)
	}
	check("branch-delete-main", 1, "branch", "delete", p, "main", "--confirm", "main")
	check("branch-create-clash", 1, "branch", "create", p, "region-filter/x")
	check("delete-branches", 0, "delete", p, "--confirm", p)
}

func TestMergeAbortCLI(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	p := "apps/abort"
	cliFile(t, root, p+"/a.txt", "a\nb\nc\n")
	if code, _, stderr := run("create", p, "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := run("branch", "create", p, "side"); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, filepath.Join(".store", "branches", p, "_b", "side", "a.txt"), "a\nSIDE\nc\n")
	cliFile(t, root, p+"/a.txt", "a\nMAIN\nc\n")
	for _, args := range [][]string{{"commit", p, "-b", "side", "-m", "side"}, {"commit", p, "-m", "main"}} {
		if code, _, stderr := run(args...); code != 0 {
			t.Fatal(stderr)
		}
	}
	// Merging main into the branch puts the conflict in the branch workspace.
	code, out, stderr := run("merge", p, "main", "--into", "side")
	if code != 4 || !strings.Contains(out, "CONFLICT merging main") || !strings.Contains(stderr, "clade restore "+p+" -b side --rev HEAD --discard") || strings.Contains(stderr, "error:") {
		t.Fatalf("merge into side = %d, %q, %q", code, out, stderr)
	}
	code, out, stderr = run("restore", p, "-b", "side", "--rev", "HEAD")
	if code != 1 || !strings.Contains(stderr, "DIRTY_WORKSPACE: a merge of main is in progress on "+p+"@side") {
		t.Fatalf("restore without discard = %d, %q, %q", code, out, stderr)
	}
	code, out, stderr = run("restore", p, "-b", "side", "--rev", "HEAD", "--discard")
	if code != 0 || !strings.Contains(out, "merge aborted: main\n") {
		t.Fatalf("abort = %d, %q, %q", code, out, stderr)
	}
	code, out, _ = run("status", p, "-b", "side")
	if code != 0 || !strings.Contains(out, "state: clean\n") || strings.Contains(out, "merging") {
		t.Fatalf("status after abort = %d, %q", code, out)
	}
}
