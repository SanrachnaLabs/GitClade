package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

// undeleteCLI is projectCLI with a clock that moves one minute per command,
// so deleting one path twice gives two deletions.
func undeleteCLI(t *testing.T) (string, func(...string) (int, string, string)) {
	t.Helper()
	store, err := engine.Init(context.Background(), engine.Options{Root: t.TempDir()}, []string{"apps/**/"})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CLADE_ROOT": store.Root, "CLADE_ACTOR": "agent:builder-7", "CLADE_AUTO_MAINTAIN": "0"}
	clock := time.Date(2026, 12, 11, 9, 20, 0, 0, time.UTC)
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		a := newApp(&stdout, &stderr, func(key string) string { return env[key] })
		now := clock
		clock = clock.Add(time.Minute)
		a.now = func() time.Time { return now }
		code := a.run(context.Background(), args)
		return code, strings.ReplaceAll(stdout.String(), store.Root, "<ROOT>"), strings.ReplaceAll(stderr.String(), store.Root, "<ROOT>")
	}
	return store.Root, run
}

func TestUndeleteGoldenOutputs(t *testing.T) {
	root, run := undeleteCLI(t)
	p := "apps/sales-dash"
	must := func(args ...string) string {
		t.Helper()
		code, out, stderr := run(args...)
		if code != 0 {
			t.Fatalf("%v: %d, %s", args, code, stderr)
		}
		return out
	}
	cliFile(t, root, p+"/src/App.tsx", "one\n")
	must("create", p, "--adopt")
	must("branch", "create", p, "region-filter")
	cliFile(t, root, p+"/src/App.tsx", "uncommitted\n")
	must("delete", p, "--confirm", p)
	must("create", p)
	must("delete", p, "--confirm", p)
	golden(t, "deleted", must("deleted", "--prefix", "apps/"))

	code, out, stderr := run("undelete", p)
	if code != 1 || out != "" {
		t.Fatalf("ambiguous: %d, %q", code, out)
	}
	golden(t, "undelete-ambiguous-stderr", stderr)

	must("create", p)
	code, out, stderr = run("undelete", p, "--at", "2026-12-11T09:22:00Z")
	if code != 1 || out != "" {
		t.Fatalf("reused path: %d, %q", code, out)
	}
	golden(t, "undelete-exists-stderr", stderr)

	code, out, stderr = run("undelete", p, "--at", "2026-12-11T09:22:00Z", "--as", "apps/sales-dash-restored")
	if code != 0 {
		t.Fatalf("undelete --as: %d, %s", code, stderr)
	}
	golden(t, "undelete-as", out)
	golden(t, "undelete-as-stderr", stderr)
	if data, err := os.ReadFile(filepath.Join(root, "apps/sales-dash-restored/src/App.tsx")); err != nil || string(data) != "uncommitted\n" {
		t.Fatalf("restored workspace: %q, %v", data, err)
	}
	if code, out, stderr := run("status", "apps/sales-dash-restored"); code != 0 || !strings.Contains(out, "M src/App.tsx") {
		t.Fatalf("status after undelete: %d, %q, %s", code, out, stderr)
	}

	// Each command moves the clock one minute: this delete is at 09:31.
	must("delete", p, "--confirm", p)
	code, out, stderr = run("undelete", p, "--at", "2026-12-11T09:31:00Z")
	if code != 0 || stderr != "" {
		t.Fatalf("undelete: %d, %s", code, stderr)
	}
	golden(t, "undelete", out)
	must("create", "apps/other")
	must("delete", "apps/other", "--confirm", "apps/other")
	if code, out, stderr := run("deleted", "--limit", "1"); code != 0 || !strings.Contains(stderr, "note: more deletions; next page: clade deleted --cursor ") || !strings.Contains(stderr, "--limit 1") ||
		strings.Count(out, "\n") != 2 {
		t.Fatalf("paged deleted: %d, %q, %q", code, out, stderr)
	}
}

func TestUndeleteCLIValidation(t *testing.T) {
	_, run := undeleteCLI(t)
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"undelete"}, 2, "error: INVALID_ARGUMENT: wrong number of arguments for undelete"},
		{[]string{"undelete", "apps/none"}, 1, "error: DELETION_NOT_FOUND: no deleted project apps/none\nhint: clade deleted lists the deleted projects.\n"},
		{[]string{"undelete", "apps/none", "--actor="}, 1, "error: ACTOR_REQUIRED:"},
		{[]string{"undelete", "apps/none", "--at", "noon"}, 1, "error: INVALID_ARGUMENT: invalid --at \"noon\""},
		{[]string{"deleted", "--limit", "0"}, 1, "error: INVALID_ARGUMENT: deleted limit must be in 1..1000"},
		{[]string{"deleted", "--cursor", "bad"}, 1, "error: INVALID_ARGUMENT: invalid deleted cursor"},
		{[]string{"deleted", "apps/x"}, 2, "error: INVALID_ARGUMENT: wrong number of arguments for deleted"},
	} {
		code, out, stderr := run(tc.args...)
		if code != tc.code || out != "" || !strings.HasPrefix(stderr, tc.want) {
			t.Errorf("%v = %d, %q, %q", tc.args, code, out, stderr)
		}
	}
	if code, out, stderr := run("deleted"); code != 0 || stderr != "" || out != "PROJECT                     DELETED AT            BY                BRANCHES\n" {
		t.Fatalf("empty deleted = %d, %q, %q", code, out, stderr)
	}
}
