package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

func TestRestoreDeleteGoldenOutputs(t *testing.T) {
	root, run := projectCLI(t)
	p := "apps/sales-dash"
	cliFile(t, root, p+"/src/App.tsx", numberedLines("old", 2))
	if code, _, stderr := run("create", p, "--adopt"); code != 0 || stderr != "" {
		t.Fatalf("fixture: %d, %s", code, stderr)
	}
	cliFile(t, root, p+"/src/App.tsx", numberedLines("new", 4))
	cliFile(t, root, p+"/src/chart.tsx", numberedLines("chart", 2))
	if code, _, stderr := run("commit", p, "-m", "Add chart"); code != 0 || stderr != "" {
		t.Fatalf("fixture commit: %d, %s", code, stderr)
	}
	check := func(name string, args ...string) {
		t.Helper()
		code, out, stderr := run(args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: %d, %s", args, code, stderr)
		}
		golden(t, name, strings.ReplaceAll(out, root, "<ROOT>"))
	}
	check("restore-dry-run", "restore", p, "--rev", "HEAD~1", "--dry-run")
	check("restore-commit", "restore", p, "--rev", "HEAD~1")
	check("restore-already-at", "restore", p, "--rev", "HEAD")
	cliFile(t, root, p+"/src/App.tsx", "dirty\n")
	code, out, stderr := run("restore", p, "--rev", "HEAD", "--dry-run")
	if code != 1 || out != "" {
		t.Fatalf("dirty: %d, %q, %s", code, out, stderr)
	}
	golden(t, "restore-dirty-stderr", stderr)
	check("restore-no-commit", "restore", p, "--rev", "HEAD", "--discard")
	check("restore-dry-run-no-commit", "restore", p, "--rev", "HEAD", "--dry-run")
	check("delete", "delete", p, "--confirm", p)
	code, out, stderr = run("info", p)
	if code != 1 || out != "" || !strings.HasPrefix(stderr, "error: PROJECT_NOT_FOUND:") {
		t.Fatalf("info after deletion: %d, %q, %s", code, out, stderr)
	}
	if code, out, stderr := run("list"); code != 0 || strings.Contains(out, p) || len(strings.Split(strings.TrimSpace(out), "\n")) != 1 || stderr != "" {
		t.Fatalf("list after deletion: %d, %q, %s", code, out, stderr)
	}
	if code, _, stderr := run("create", p); code != 0 || stderr != "" {
		t.Fatalf("reuse ID: %d, %s", code, stderr)
	}
	// Cover deletion with no workspace (and therefore no trash line).
	missing := "apps/missing"
	if code, _, stderr := run("create", missing); code != 0 {
		t.Fatal(stderr)
	}
	if err := os.RemoveAll(filepath.Join(root, missing)); err != nil {
		t.Fatal(err)
	}
	check("delete-missing", "delete", missing, "--confirm", missing)
}

func TestRestoreDeleteCLIValidation(t *testing.T) {
	root, run := projectCLI(t)
	p := "apps/errors"
	if code, _, stderr := run("create", p); code != 0 {
		t.Fatal(stderr)
	}
	for _, confirm := range []string{"", "apps/wrong", "APPS/errors"} {
		args := []string{"delete", p}
		if confirm != "" {
			args = append(args, "--confirm", confirm)
		}
		code, out, stderr := run(args...)
		want := "error: CONFIRMATION_REQUIRED: deleting " + p + " requires exact confirmation\nhint: clade delete " + p + " --confirm " + p + "\n"
		if code != 1 || out != "" || stderr != want {
			t.Fatalf("confirmation: %d, %q, %s", code, out, stderr)
		}
	}
	for _, args := range [][]string{
		{"restore", p, "--rev=", "--discard"},
		{"restore", p, "--rev", "WORKSPACE"},
		{"restore", p, "--rev", "HEAD", "--expected-head="},
		{"restore", p, "--rev", "HEAD", "--expected-head", "1234567"},
		{"restore", p, "--rev", "HEAD", "-m", ""},
		{"restore", p, "--rev", "HEAD", "-m", "Bad\nClade-Op: spoof"},
		{"delete", p, "--confirm", p, "-m", ""},
	} {
		code, out, stderr := run(args...)
		if code != 1 || out != "" || !strings.HasPrefix(stderr, "error: INVALID_") || strings.Contains(stderr, "  reason: ") {
			t.Errorf("validation %v: %d, %q, %s", args, code, out, stderr)
		}
	}
	for _, args := range [][]string{
		{"restore", p, "--rev", "HEAD", "--dry-run", "--actor="},
		{"delete", p, "--confirm", p, "--actor="},
	} {
		code, out, stderr := run(args...)
		if code != 1 || out != "" || !strings.HasPrefix(stderr, "error: ACTOR_REQUIRED:") {
			t.Fatalf("actor validation %v: %d, %q, %s", args, code, out, stderr)
		}
	}
	code, out, stderr := run("restore", p, "--rev", "HEAD", "--expected-head", strings.Repeat("f", 40))
	if code != 3 || out != "" || !strings.HasPrefix(stderr, "error: HEAD_MOVED:") {
		t.Fatalf("expected head: %d, %q, %s", code, out, stderr)
	}
	store, err := engine.OpenStore(context.Background(), engine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 52; i++ {
		cliFile(t, root, fmt.Sprintf("%s/file-%02d", p, i), "new\n")
	}
	head, err := store.Executor().ProjectHead(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	code, out, stderr = run("restore", p, "--rev", "HEAD", "--dry-run")
	if code != 1 || out != "" || !strings.Contains(stderr, "52 uncommitted changes") || !strings.Contains(stderr, "  A file-49 (+1 -0)\n  … and 2 more\n") || strings.Contains(stderr, "A file-50") {
		t.Fatalf("bounded dirty output: %d, %q, %s", code, out, stderr)
	}
	if current, err := store.Executor().ProjectHead(context.Background(), p); err != nil || current != head {
		t.Fatalf("validation changed ref: %s, %v", current, err)
	}
}
