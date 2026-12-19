package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

var (
	timeText  = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ`)
	timeField = regexp.MustCompile(`"time":"[^"]*"`)
)

// feedCLI makes a store with one project and returns a cursor taken before
// the changes a test makes.
func feedCLI(t *testing.T) (string, func(...string) (int, string, string), string, string) {
	t.Helper()
	root, run := projectCLI(t)
	p := "apps/sales-dash"
	cliFile(t, root, p+"/src/App.tsx", "one\n")
	if code, _, stderr := run("create", p, "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	return root, run, p, freshCursor(t, run)
}

func freshCursor(t *testing.T, run func(...string) (int, string, string)) string {
	t.Helper()
	code, out, stderr := run("changes")
	cursor, ok := strings.CutPrefix(strings.TrimSuffix(out, "\n"), "cursor: ")
	if code != 0 || stderr != "" || !ok || len(cursor) != 64 {
		t.Fatalf("fresh cursor = %d, %q, %q", code, out, stderr)
	}
	return cursor
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// sortedFeed orders the change lines, leaving the cursor line last: lines
// from the same second come in name order, which a golden file can't pin to
// the order the test made them in.
func sortedFeed(out string) string {
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	sort.Strings(lines[:len(lines)-1])
	return strings.Join(lines, "\n") + "\n"
}

func errorObjectOf(t *testing.T, stderr string) map[string]any {
	t.Helper()
	lines := jsonLines(t, stderr)
	if len(lines) != 1 || lines[0]["error"] == nil {
		t.Fatalf("not one error object: %q", stderr)
	}
	return lines[0]["error"].(map[string]any)
}

func TestChangesTextOutput(t *testing.T) {
	root, run, p, cursor := feedCLI(t)
	// Nothing changed: only the cursor, the same one.
	if code, out, stderr := run("changes", "--since", cursor); code != 0 || out != "cursor: "+cursor+"\n" || stderr != "" {
		t.Fatalf("quiet = %d, %q, %q", code, out, stderr)
	}
	cliFile(t, root, p+"/src/App.tsx", "two\n")
	run("commit", p, "-m", "Two")
	cliFile(t, root, p+"/src/App.tsx", "three\n")
	run("commit", p, "-m", "Three")
	if code, _, stderr := run("create", "apps/hr-portal"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := run("--actor", "user:sahil", "branch", "create", p, "region-filter"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr := run("changes", "--since", cursor, "--all-branches")
	if code != 0 || stderr != "" {
		t.Fatalf("changes = %d, %q, %q", code, out, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[3], "cursor: ") {
		t.Fatalf("lines = %q", lines)
	}
	for _, line := range lines[:3] {
		if !timeText.MatchString(line) {
			t.Fatalf("line without a time: %q", line)
		}
	}
	golden(t, "changes", sortedFeed(regexp.MustCompile(`(?m)^\S+Z`).ReplaceAllString(out, "<TIME>")))
	// The cursor printed is the one to pass next, and it names a quiet state.
	next := strings.TrimPrefix(lines[3], "cursor: ")
	if code, out, _ := run("changes", "--since", next, "--all-branches"); code != 0 || out != "cursor: "+next+"\n" {
		t.Fatalf("after = %d, %q", code, out)
	}
	// Default is main only.
	_, mainOnly, _ := run("changes", "--since", cursor)
	if strings.Contains(mainOnly, "region-filter") || !strings.Contains(mainOnly, "apps/hr-portal") {
		t.Fatalf("main only = %q", mainOnly)
	}
	// --project keeps matching projects.
	_, filtered, _ := run("changes", "--since", cursor, "--project", "apps/hr-*", "--project", "nothing")
	if strings.Count(filtered, "\n") != 2 || !strings.Contains(filtered, "apps/hr-portal") {
		t.Fatalf("filtered = %q", filtered)
	}
}

func TestChangesLimitNoteAndOmitted(t *testing.T) {
	_, run, _, cursor := feedCLI(t)
	for _, name := range []string{"apps/one", "apps/two", "apps/three"} {
		if code, _, stderr := run("create", name); code != 0 {
			t.Fatal(stderr)
		}
	}
	code, out, stderr := run("changes", "--since", cursor, "--limit", "2")
	if code != 0 || strings.Count(out, "\n") != 3 || stderr != "note: 1 more change not shown; the next call with the cursor below picks up from there. clade list shows every current head.\n" {
		t.Fatalf("limit = %d, %q, %q", code, out, stderr)
	}
	if code, _, stderr := run("-q", "changes", "--since", cursor, "--limit", "1"); code != 0 || stderr != "" {
		t.Fatalf("quiet limit = %d, %q", code, stderr)
	}
	code, out, stderr = run("--json", "changes", "--since", cursor, "--limit", "2")
	objects := jsonLines(t, out)
	last := objects[len(objects)-1]
	if code != 0 || len(objects) != 3 || last["omitted"] != float64(1) || last["cursor"] == nil || !strings.Contains(stderr, `"note":"1 more change not shown;`) {
		t.Fatalf("json limit = %d, %q, %q", code, out, stderr)
	}
	// The cursor of the cut call leaves the omitted change pending: the next
	// call returns it, and the one after that nothing, with the same cursor as
	// the current state.
	code, out, _ = run("changes", "--since", last["cursor"].(string), "--limit", "2")
	if code != 0 || strings.Count(out, "\n") != 2 || !strings.Contains(out, "\ncursor: ") && !strings.HasPrefix(out, "cursor: ") {
		t.Fatalf("after cut = %d, %q", code, out)
	}
	rest := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	next := strings.TrimPrefix(rest[len(rest)-1], "cursor: ")
	shown := map[string]bool{}
	for _, o := range objects[:2] {
		shown[o["project"].(string)] = true
	}
	for _, name := range []string{"apps/one", "apps/two", "apps/three"} {
		if !shown[name] && !strings.Contains(rest[0], name) {
			t.Fatalf("omitted %s not in %q", name, rest[0])
		}
		if shown[name] && strings.Contains(rest[0], name) {
			t.Fatalf("%s repeated in %q", name, rest[0])
		}
	}
	if code, out, _ := run("changes", "--since", next, "--limit", "2"); code != 0 || out != "cursor: "+freshCursor(t, run)+"\n" || out != "cursor: "+next+"\n" {
		t.Fatalf("after walk = %d, %q", code, out)
	}
	for _, bad := range []string{"0", "10001", "-3", "x"} {
		if code, _, stderr := run("changes", "--since", cursor, "--limit", bad); code == 0 || !strings.Contains(stderr, "INVALID_ARGUMENT") {
			t.Fatalf("--limit %s = %d, %q", bad, code, stderr)
		}
	}
}

func TestChangesErrors(t *testing.T) {
	_, run, _, cursor := feedCLI(t)
	code, out, stderr := run("changes", "--since", "nope")
	if code != 1 || out != "" || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: --since needs a cursor printed by clade changes") {
		t.Fatalf("malformed = %d, %q, %q", code, out, stderr)
	}
	expired := strings.Repeat("0", 64)
	code, out, stderr = run("changes", "--since", expired)
	if code != 1 || out != "" {
		t.Fatalf("expired = %d, %q, %q", code, out, stderr)
	}
	golden(t, "changes-expired-stderr", stderr)
	code, _, stderr = run("--json", "changes", "--since", expired)
	e := errorObjectOf(t, stderr)
	if code != 1 || e["code"] != "CURSOR_EXPIRED" || e["retryable"] != false || e["cursor"] != expired {
		t.Fatalf("json expired = %d, %v", code, e)
	}
	if hints := e["hints"].([]any); len(hints) != 2 || hints[0].(map[string]any)["argv"].([]any)[1] != "changes" {
		t.Fatalf("hints = %v", hints)
	}
	for _, args := range [][]string{
		{"--wait", "1s"},                            // no cursor
		{"--since", cursor, "--wait", "6m"},         // over five minutes
		{"--since", cursor, "--wait", "-1s"},        // negative
		{"--since", cursor, "--wait", "soon"},       // not a duration
		{"--since", cursor, "--project", "#apps"},   // a comment is no pattern
		{"--since", cursor, "--project", ""},        // empty
		{"--since", cursor, "--limit"},              // missing value
		{"--since"},                                 // missing value
		{"--since", cursor, "--all-branches=maybe"}, // not a bool
	} {
		if code, _, stderr := run(append([]string{"changes"}, args...)...); code == 0 || !strings.Contains(stderr, "error:") {
			t.Fatalf("changes %v = %d, %q", args, code, stderr)
		}
	}
	if code, _, stderr := run("changes", "extra"); code != 2 || !strings.Contains(stderr, "wrong number of arguments for changes") {
		t.Fatalf("extra argument = %d, %q", code, stderr)
	}
	// A reading command: no actor needed, and no lock taken even when the
	// store is locked.
	if code, _, stderr := run("--actor", "", "--lock-timeout", "0", "changes", "--since", cursor); code != 0 {
		t.Fatalf("without actor = %d, %q", code, stderr)
	}
}

func TestChangesWaitCommand(t *testing.T) {
	root, run, p, cursor := feedCLI(t)
	started := time.Now()
	code, out, stderr := run("changes", "--since", cursor, "--wait", "1s")
	if code != 0 || out != "cursor: "+cursor+"\n" || stderr != "" || time.Since(started) < 900*time.Millisecond {
		t.Fatalf("timeout = %d, %q, %q after %s", code, out, stderr, time.Since(started))
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		cliFile(t, root, p+"/src/App.tsx", "woke\n")
		run("commit", p, "-m", "Wake")
	}()
	started = time.Now()
	code, out, stderr = run("changes", "--since", cursor, "--wait", "1m")
	if code != 0 || stderr != "" || !strings.Contains(out, "apps/sales-dash  main") || time.Since(started) > 30*time.Second {
		t.Fatalf("woken = %d, %q, %q after %s", code, out, stderr, time.Since(started))
	}
	// Ctrl-C while waiting: exit 130 and no snapshot half-written.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	env := map[string]string{"CLADE_ROOT": root, "CLADE_ACTOR": "agent:builder-7"}
	next := strings.TrimPrefix(strings.TrimSpace(out[strings.Index(out, "cursor: "):]), "cursor: ")
	if code, out, stderr := runCLI(ctx, []string{"changes", "--since", next, "--wait", "1m"}, env); code != 130 || out != "" || !strings.Contains(stderr, "INTERRUPTED") {
		t.Fatalf("cancelled = %d, %q, %q", code, out, stderr)
	}
	for _, entry := range mustReadDir(t, filepath.Join(root, ".store", "tmp")) {
		if entry.Name() != "git-version" {
			t.Fatalf("tmp has %s", entry.Name())
		}
	}
}

func TestVerifyBadSnapshotCommand(t *testing.T) {
	root, run, _, _ := feedCLI(t)
	bad := strings.Repeat("e", 64) + ".snap"
	cliFile(t, root, ".store/changes/"+bad, "garbage")
	code, out, stderr := run("verify")
	if code != 0 || stderr != "" || !strings.Contains(out, "warning  bad_snapshot") || !strings.Contains(out, ".store/changes/"+bad) || !strings.HasSuffix(out, "0 errors, 1 warning, 0 info\n") {
		t.Fatalf("verify = %d, %q, %q", code, out, stderr)
	}
}
