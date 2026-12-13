package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func cliFile(t *testing.T, root, path, content string) {
	t.Helper()
	path = filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func numberedLines(prefix string, n int) string {
	var content strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&content, "%s %d\n", prefix, i)
	}
	return content.String()
}

func TestVersionGoldenOutput(t *testing.T) {
	root, run := projectCLI(t)
	p := "apps/sales-dash"
	cliFile(t, root, p+"/src/App.tsx", numberedLines("old app", 5))
	cliFile(t, root, p+"/src/old.ts", numberedLines("old file", 2))
	if code, _, stderr := run("create", p, "--adopt"); code != 0 || stderr != "" {
		t.Fatalf("fixture: %d, %s", code, stderr)
	}
	code, out, stderr := run("status", p, "--actor=")
	if code != 0 || stderr != "" {
		t.Fatalf("clean status: %d, %s", code, stderr)
	}
	golden(t, "status-clean", out)
	oldHead := strings.Split(out, "\n")[2][len("head: "):]
	cliFile(t, root, p+"/src/App.tsx", numberedLines("new app", 30))
	cliFile(t, root, p+"/src/chart.tsx", numberedLines("chart", 12))
	if err := os.Remove(filepath.Join(root, p, "src/old.ts")); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = run("status", p)
	if code != 0 || stderr != "" {
		t.Fatalf("dirty status: %d, %s", code, stderr)
	}
	golden(t, "status-dirty", out)
	code, out, stderr = run("status", p, "--limit", "1")
	if code != 0 {
		t.Fatal(stderr)
	}
	golden(t, "status-truncated", out)
	golden(t, "status-truncated-stderr", stderr)
	if code, _, stderr := run("status", p, "--limit", "1", "-q"); code != 0 || stderr != "" {
		t.Fatalf("quiet status: %d, %s", code, stderr)
	}
	code, out, stderr = run("commit", p, "-m", "Add revenue chart", "--expected-head", oldHead, "--meta", "z=last", "--meta", "A=first")
	if code != 0 || stderr != "" {
		t.Fatalf("commit: %d, %s", code, stderr)
	}
	golden(t, "commit", out)
	code, out, stderr = run("commit", p, "-m", "Retry")
	if code != 0 || stderr != "" {
		t.Fatalf("nothing to commit: %d, %s", code, stderr)
	}
	golden(t, "commit-nothing", out)
	code, out, stderr = run("commit", p, "-m", "Stale", "--expected-head", oldHead)
	if code != 3 || out != "" {
		t.Fatalf("HEAD_MOVED: %d, %q, %s", code, out, stderr)
	}
	golden(t, "commit-head-moved-stderr", stderr)
	code, out, stderr = run("commit", p, "-m", "Empty", "--allow-empty")
	if code != 0 || stderr != "" || !strings.HasSuffix(out, "\n0 files changed (+0 -0)\n") {
		t.Fatalf("allow empty: %d, %q, %s", code, out, stderr)
	}
}

func TestVersionCLIValidation(t *testing.T) {
	root, run := projectCLI(t)
	p := "apps/errors"
	if code, _, stderr := run("create", p); code != 0 {
		t.Fatal(stderr)
	}
	for _, args := range [][]string{
		{"status", p, "--limit", "0"}, {"status", p, "--limit", "10001"}, {"status", p, "--limit", "invalid"},
		{"commit", p, "-m", ""}, {"commit", p, "-m", "Subject\n\nClade-Op: spoof"},
		{"commit", p, "-m", "Message", "--meta", "missing-equals"},
		{"commit", p, "-m", "Message", "--meta", "a=one", "--meta", "a=two"},
		{"commit", p, "-m", "Message", "--meta", "a=bad\nvalue"},
		{"commit", p, "-m", "Message", "--expected-head="},
		{"commit", p, "-m", "Message", "--expected-head", "1234567"},
		{"commit", p, "-m", "Message", "--expected-head", strings.Repeat("z", 40)},
	} {
		code, out, stderr := run(args...)
		if code != 1 || out != "" || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT:") {
			t.Errorf("%v = %d, %q, %q", args, code, out, stderr)
		}
	}
	if code, _, stderr := run("status", p, "--limit", "10000"); code != 0 || stderr != "" {
		t.Fatalf("max limit: %d, %s", code, stderr)
	}
	code, out, stderr := run("commit", p, "-m", "Message", "--actor=")
	if code != 1 || out != "" || !strings.Contains(stderr, "ACTOR_REQUIRED") {
		t.Fatalf("missing actor: %d, %q, %s", code, out, stderr)
	}
	if err := os.RemoveAll(filepath.Join(root, p)); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status", p}, {"commit", p, "-m", "Missing"}} {
		code, out, stderr := run(args...)
		if code != 1 || out != "" || stderr != "error: WORKSPACE_MISSING: workspace is missing for "+p+"\nhint: clade restore "+p+" --rev HEAD --discard\n" {
			t.Fatalf("missing workspace: %d, %q, %s", code, out, stderr)
		}
	}
}

func TestVersionCLIContentAndTruncation(t *testing.T) {
	root, run := projectCLI(t)
	p := "apps/many"
	if code, _, stderr := run("create", p); code != 0 {
		t.Fatal(stderr)
	}
	for i := 0; i < 1001; i++ {
		cliFile(t, root, fmt.Sprintf("%s/file-%04d", p, i), "one\n")
	}
	for _, command := range []string{"status", "commit"} {
		args := []string{command, p}
		if command == "commit" {
			args = append(args, "-m", "Many files")
		}
		code, out, stderr := run(args...)
		if code != 0 || !strings.Contains(out, "1001 files changed (+1001 -0)\n") || strings.Count(out, "  A file-") != 1000 || strings.Contains(out, "  A file-1000") || !strings.HasPrefix(stderr, "note: showing 1000 of 1001 changed files; ") {
			t.Fatalf("%s truncation: %d, %d file lines, %q", command, code, strings.Count(out, "  A file-"), stderr)
		}
	}
	cliFile(t, root, p+"/binary", "\x00binary")
	code, out, stderr := run("status", p)
	if code != 0 || stderr != "" || !strings.HasSuffix(out, "state: dirty, 1 file changed (+0 -0)\n  A binary (binary)\n") {
		t.Fatalf("binary output: %d, %q, %q", code, out, stderr)
	}
	// Real unborn repository: failure diagnostics carry a root-relative action.
	if _, err := git.New(git.Config{Root: root}).Run(context.Background(), []string{"init", "--", filepath.Join(root, p, "sub")}, git.RunOptions{}); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = run("status", p)
	if code != 1 || out != "" || !strings.Contains(stderr, "error: NESTED_REPOSITORY:") || !strings.Contains(stderr, "hint: Delete apps/many/sub/.git (projects can't contain git repositories).\n") {
		t.Fatalf("nested output: %d, %q, %q", code, out, stderr)
	}
}

func TestChangeFormat(t *testing.T) {
	for _, tc := range []struct {
		change git.FileChange
		want   string
	}{
		{git.FileChange{Path: "script", Status: "M"}, "  M script (+0 -0)"},
		{git.FileChange{Path: "binary", Status: "M", Binary: true}, "  M binary (binary)"},
		{git.FileChange{Path: "file with spaces", Status: "A", Additions: 12}, "  A file with spaces (+12 -0)"},
	} {
		if got := formatChange(tc.change); got != tc.want {
			t.Fatalf("format = %q; want %q", got, tc.want)
		}
	}
	if got := formatTotals(engine.ChangeSummary{Changes: []git.FileChange{{}}, Additions: 2, Deletions: 1}); got != "1 file changed (+2 -1)" {
		t.Fatalf("singular total = %q", got)
	}
}
