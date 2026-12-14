package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestStatsOutput(t *testing.T) {
	root, run := projectCLI(t)
	cliFile(t, root, "apps/sales-dash/src/App.tsx", "export default 1\n")
	for _, args := range [][]string{
		{"create", "apps/sales-dash", "--adopt"},
		{"branch", "create", "apps/sales-dash", "region-filter"},
		{"create", "apps/old"},
		{"delete", "apps/old", "--confirm", "apps/old"},
	} {
		if code, _, stderr := run(args...); code != 0 {
			t.Fatalf("%v: %s", args, stderr)
		}
	}
	code, out, stderr := run("stats")
	if code != 0 || stderr != "" {
		t.Fatalf("stats = %d, %s", code, stderr)
	}
	// Object sizes are disk usage, which depends on the filesystem; check
	// those lines by shape and the rest exactly.
	want := regexp.MustCompile(`^projects:           1
branches:           2
deleted projects:   1
deleted branches:   1
merges in progress: 0
objects:            \d+ \(loose \d+\)
packs:              \d+, \d+(\.\d)? (B|KiB|MiB)
loose:              \d+(\.\d)? (B|KiB|MiB)
workspaces:         34 B in 2 files \(tracked files at heads\)
trash:              1 entry, 0 B
$`)
	if !want.MatchString(out) {
		t.Fatalf("stats output:\n%s", out)
	}
	if code, _, stderr := run("stats", "extra"); code != 2 || !strings.Contains(stderr, "wrong number of arguments for stats") {
		t.Fatalf("stats extra = %d, %s", code, stderr)
	}
}

func TestVerifyOutputAndExitCode(t *testing.T) {
	root, run := projectCLI(t)
	for _, args := range [][]string{
		{"create", "apps/sales-dash"},
		{"branch", "create", "apps/sales-dash", "region-filter"},
		{"create", "apps/hr-portal"},
	} {
		if code, _, stderr := run(args...); code != 0 {
			t.Fatalf("%v: %s", args, stderr)
		}
	}
	for _, full := range []bool{false, true} {
		args := []string{"verify"}
		if full {
			args = append(args, "--full")
		}
		if code, out, stderr := run(args...); code != 0 || stderr != "" || out != "0 errors, 0 warnings, 0 info\n" {
			t.Fatalf("clean %v = %d, %q, %q", args, code, out, stderr)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, ".store/branches/apps/sales-dash/_b/region-filter")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".store/branches/apps/hr-portal/_b/old-idea"), 0755); err != nil {
		t.Fatal(err)
	}
	cliFile(t, root, "apps/new-thing/.clade-pending", "")
	cliFile(t, root, "apps/legacy-crm/index.html", "<p>hi</p>\n")
	code, out, stderr := run("verify")
	if code != 1 {
		t.Fatalf("verify = %d, %q, %q", code, out, stderr)
	}
	golden(t, "verify", out)
	golden(t, "verify-stderr", stderr)
	// Warnings and info alone never fail.
	if err := os.MkdirAll(filepath.Join(root, ".store/branches/apps/sales-dash/_b/region-filter"), 0755); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := run("-q", "verify"); code != 0 || stderr != "" || !strings.HasSuffix(out, "0 errors, 2 warnings, 1 info\n") {
		t.Fatalf("warnings only = %d, %q, %q", code, out, stderr)
	}
}
