package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func projectCLI(t *testing.T) (string, func(...string) (int, string, string)) {
	t.Helper()
	return projectCLIWith(t, nil, nil)
}

// projectCLIWith is projectCLI with test hooks for push, and extra environment
// variables, such as CLADE_REMOTE_TOKEN.
// testHelperDir is where clone finds git-remote-clade in tests; the test
// binary is not it, so tests that clone set it to a build of clade.
var testHelperDir string

func projectCLIWith(t *testing.T, hooks *engine.RemoteTestHooks, extraEnv map[string]string) (string, func(...string) (int, string, string)) {
	t.Helper()
	store, err := engine.Init(context.Background(), engine.Options{Root: t.TempDir()}, []string{"apps/**/", "templates/*/"})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CLADE_ROOT": store.Root, "CLADE_ACTOR": "agent:builder-7", "CLADE_SESSION": "sess_123"}
	for k, v := range extraEnv {
		env[k] = v
	}
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		a := newApp(&stdout, &stderr, func(key string) string { return env[key] })
		a.now = func() time.Time { return time.Date(2026, 12, 10, 16, 2, 11, 0, time.UTC) }
		a.remoteTest = hooks
		a.helperDir = testHelperDir
		code := a.run(context.Background(), args)
		return code, stdout.String(), stderr.String()
	}
	return store.Root, run
}

func golden(t *testing.T, name, value string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if os.Getenv("UPDATE_CLADE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != value {
		t.Fatalf("%s:\ngot:  %q\nwant: %q", name, value, want)
	}
}

func TestProjectGoldenOutput(t *testing.T) {
	root, run := projectCLI(t)
	if err := os.MkdirAll(filepath.Join(root, "templates/react"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "templates/react/index.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if code, out, err := run("create", "templates/react", "--adopt", "-m", "Template"); code != 0 || err != "" {
		t.Fatalf("fixture = %d, %q, %q", code, out, err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"create", []string{"create", "apps/hr-portal"}},
		{"fork", []string{"fork", "templates/react", "apps/sales-dash"}},
		{"list", []string{"list"}},
		{"info", []string{"info", "apps/sales-dash"}},
	} {
		code, out, err := run(tc.args...)
		if code != 0 || err != "" {
			t.Fatalf("%v = %d, %q, %q", tc.args, code, out, err)
		}
		golden(t, tc.name, strings.ReplaceAll(out, root, "<ROOT>"))
	}
	if err := os.RemoveAll(filepath.Join(root, "apps/sales-dash")); err != nil {
		t.Fatal(err)
	}
	code, out, err := run("info", "apps/sales-dash")
	if code != 0 {
		t.Fatal(err)
	}
	golden(t, "info-missing", strings.ReplaceAll(out, root, "<ROOT>"))
	golden(t, "info-missing-stderr", err)
	code, _, err = run("info", "apps/sales-dash", "-q")
	if code != 0 || err != "" {
		t.Fatalf("quiet info = %d, %q", code, err)
	}
}

func TestProjectListCLI(t *testing.T) {
	_, run := projectCLI(t)
	code, out, err := run("list")
	if code != 0 || err != "" || out != "PROJECT                     HEAD          BRANCHES  UPDATED\n" {
		t.Fatalf("empty list = %d, %q, %q", code, out, err)
	}
	for _, p := range []string{"apps/z", "apps/a", "apps/m"} {
		if code, _, err := run("create", p); code != 0 {
			t.Fatal(err)
		}
	}
	code, out, err = run("list", "--prefix", "apps/", "--limit", "1")
	if code != 0 || !strings.Contains(out, "apps/a ") || err != "note: more projects; next page: clade list --cursor YXBwcy9h --prefix apps/ --limit 1\n" {
		t.Fatalf("page = %d, %q, %q", code, out, err)
	}
	// Execute the continuation verbatim and check both remaining pages.
	for _, p := range []string{"apps/m", "apps/z"} {
		next := strings.TrimSuffix(strings.TrimPrefix(err, "note: more projects; next page: clade "), "\n")
		code, out, err = run(strings.Fields(next)...)
		if code != 0 || !strings.Contains(out, p+" ") {
			t.Fatalf("next page = %d, %q, %q", code, out, err)
		}
	}
	if err != "" {
		t.Fatalf("last page note = %q", err)
	}
	code, _, err = run("list", "--limit", "1", "-q")
	if code != 0 || err != "" {
		t.Fatalf("quiet page = %d, %q", code, err)
	}
	code, out, err = run("list", "--prefix", "unmatched plain string")
	if code != 0 || err != "" || strings.Count(out, "\n") != 1 {
		t.Fatalf("plain prefix = %d, %q, %q", code, out, err)
	}
}

func TestProjectCLIErrors(t *testing.T) {
	root, run := projectCLI(t)
	if code, _, err := run("create", "apps/existing"); code != 0 {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "apps/untracked"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args      []string
		code      int
		errorCode string
	}{
		{[]string{"create", "apps/existing"}, 1, "PROJECT_EXISTS"},
		{[]string{"create", "apps/existing/child"}, 1, "PROJECT_NESTED"},
		{[]string{"create", "apps/untracked"}, 1, "WORKSPACE_EXISTS"},
		{[]string{"create", "elsewhere/new"}, 1, "PROJECT_PATH_NOT_ALLOWED"},
		{[]string{"create", "apps/Bad"}, 1, "INVALID_PROJECT_ID"},
		{[]string{"create", "apps/new", "-m", ""}, 1, "INVALID_ARGUMENT"},
		{[]string{"create", "apps/new", "-m", "Subject\n\nClade-Actor: spoof"}, 1, "INVALID_ARGUMENT"},
		{[]string{"fork", "apps/existing", "apps/new", "-m", ""}, 1, "INVALID_ARGUMENT"},
		{[]string{"fork", "apps/missing", "apps/new"}, 1, "PROJECT_NOT_FOUND"},
		{[]string{"fork", "apps/existing", "apps/new", "--rev", "HEAD~1"}, 1, "REVISION_NOT_FOUND"},
		{[]string{"fork", "apps/existing", "apps/new", "--rev", "--output=x"}, 1, "INVALID_REVISION"},
		{[]string{"fork", "apps/existing", "apps/existing"}, 1, "PROJECT_EXISTS"},
		{[]string{"fork", "apps/existing", "apps/untracked"}, 1, "WORKSPACE_EXISTS"},
		{[]string{"fork", "apps/existing", "elsewhere/new"}, 1, "PROJECT_PATH_NOT_ALLOWED"},
		{[]string{"info", "apps/missing"}, 1, "PROJECT_NOT_FOUND"},
		{[]string{"list", "--limit", "0"}, 1, "INVALID_ARGUMENT"},
		{[]string{"list", "--limit", "1001"}, 1, "INVALID_ARGUMENT"},
		{[]string{"list", "--cursor", "bad cursor"}, 1, "INVALID_ARGUMENT"},
	} {
		code, out, err := run(tc.args...)
		if code != tc.code || out != "" || !strings.HasPrefix(err, "error: "+tc.errorCode+":") {
			t.Errorf("%v = %d, %q, %q", tc.args, code, out, err)
		}
	}
	// The workspace error's adopt hint is an executable recovery command.
	_, _, err := run("create", "apps/untracked")
	hint := strings.TrimSuffix(strings.Split(err, "hint: ")[1], "\n")
	if code, _, err := run(strings.Fields(strings.TrimPrefix(hint, "clade "))...); code != 0 {
		t.Fatalf("hint %q failed: %s", hint, err)
	}
	// The global timeout reaches the engine's ordered lock acquisition.
	l, errLock := lock.Acquire(context.Background(), lock.CreationPath(root), lock.Exclusive, time.Second)
	if errLock != nil {
		t.Fatal(errLock)
	}
	defer l.Release()
	code, out, err := run("create", "apps/locked", "--lock-timeout", "0")
	if code != 3 || out != "" || !strings.HasPrefix(err, "error: LOCKED:") {
		t.Fatalf("locked = %d, %q, %q", code, out, err)
	}
}

func TestProjectStagingCLI(t *testing.T) {
	for _, kind := range []string{"symlink", "newline", "nested"} {
		t.Run(kind, func(t *testing.T) {
			root, run := projectCLI(t)
			workspace := filepath.Join(root, "apps/bad")
			if err := os.MkdirAll(workspace, 0755); err != nil {
				t.Fatal(err)
			}
			want := ""
			switch kind {
			case "symlink":
				want = "SYMLINK_NOT_ALLOWED"
				if err := os.Symlink("/outside", filepath.Join(workspace, "link")); err != nil {
					t.Fatal(err)
				}
			case "newline":
				want = "INVALID_PATH"
				if err := os.WriteFile(filepath.Join(workspace, "bad\nname"), nil, 0644); err != nil {
					t.Fatal(err)
				}
			case "nested":
				want = "NESTED_REPOSITORY"
				if _, err := git.New(git.Config{Root: root}).Run(context.Background(), []string{"init", "--", filepath.Join(workspace, "sub")}, git.RunOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			code, out, err := run("create", "apps/bad", "--adopt")
			if code != 1 || out != "" || !strings.Contains(err, fmt.Sprintf("error: %s:", want)) {
				t.Fatalf("staging = %d, %q, %q", code, out, err)
			}
		})
	}
}
