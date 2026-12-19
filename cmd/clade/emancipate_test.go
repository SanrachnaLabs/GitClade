package main

import (
	"reflect"
	"strings"
	"testing"
)

// emancipateFixture is updateFixture (templates/react with 2 commits ahead of
// its fork apps/hr-portal, whose .clade-own lists src/theme.css) plus a fork
// of the fork.
func emancipateFixture(t *testing.T) (root string, run func(...string) (int, string, string)) {
	t.Helper()
	root, run = updateFixture(t)
	if code, _, stderr := run("fork", "apps/hr-portal", "apps/hr-kid"); code != 0 {
		t.Fatal(stderr)
	}
	return root, run
}

func TestEmancipateAndRejoinOutput(t *testing.T) {
	t.Parallel()
	root, run := emancipateFixture(t)
	step := func(name string, wantCode int, args ...string) (string, string) {
		t.Helper()
		code, out, stderr := run(args...)
		if code != wantCode {
			t.Fatalf("%s: %v = %d, %q, %q", name, args, code, out, stderr)
		}
		golden(t, name, strings.ReplaceAll(out, root, "<ROOT>"))
		if stderr != "" {
			golden(t, name+"-stderr", strings.ReplaceAll(stderr, root, "<ROOT>"))
		}
		return out, stderr
	}
	before := headOf(t, root, "apps/hr-portal")
	// The workspace may be dirty: files are untouched.
	cliFile(t, root, "apps/hr-portal/notes.txt", "uncommitted\n")

	// The reason is required; nothing moves without it.
	if code, _, stderr := run("emancipate", "apps/hr-portal"); code != 1 || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: emancipate needs a reason (-m)\n") || headOf(t, root, "apps/hr-portal") != before {
		t.Fatalf("no reason = %d, %q", code, stderr)
	}
	if code, _, stderr := run("emancipate", "apps/hr-portal", "-m", "x\nClade-Op: merge"); code != 1 || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: ") {
		t.Fatalf("reserved trailer = %d, %q", code, stderr)
	}
	step("emancipate", 0, "emancipate", "apps/hr-portal", "-m", "full redesign")
	emancipated := headOf(t, root, "apps/hr-portal")
	if emancipated == before {
		t.Fatal("main did not move")
	}
	step("emancipate-already", 0, "emancipate", "apps/hr-portal", "-m", "another reason")
	if headOf(t, root, "apps/hr-portal") != emancipated {
		t.Fatal("a repeat wrote a commit")
	}
	if code, out, _ := run("status", "apps/hr-portal"); code != 0 || !strings.Contains(out, "state: dirty") || !strings.Contains(out, "notes.txt") {
		t.Fatalf("status = %d, %q", code, out)
	}

	step("emancipate-info", 0, "info", "apps/hr-portal")
	step("emancipate-forks-hidden", 0, "forks", "templates/react")
	step("emancipate-forks-missing", 0, "forks", "templates/react", "--missing", "HEAD")
	_, stderr := step("emancipate-update-refused", 1, "update", "apps/hr-portal")
	if !strings.HasPrefix(stderr, "error: EMANCIPATED: apps/hr-portal doesn't follow templates/react any more\n") ||
		!strings.Contains(stderr, "hint: apps/hr-portal stopped following templates/react on 2026-12-10: \"full redesign\". To follow it again: clade rejoin apps/hr-portal\n") {
		t.Fatalf("update = %q", stderr)
	}
	// Still a parent: its own fork updates from it, and receives the emancipation commit.
	if code, out, _ := run("update", "apps/hr-kid"); code != 0 || !strings.HasPrefix(out, "updated apps/hr-kid from apps/hr-portal (") || !strings.Contains(out, "Emancipate from templates/react") {
		t.Fatalf("kid update = %d, %q", code, out)
	}

	// Rejoin: forks shows the project 2 behind straight away; a second rejoin does nothing.
	step("rejoin", 0, "rejoin", "apps/hr-portal", "-m", "the redesign shipped")
	rejoined := headOf(t, root, "apps/hr-portal")
	step("rejoin-already", 0, "rejoin", "apps/hr-portal")
	if headOf(t, root, "apps/hr-portal") != rejoined {
		t.Fatal("a repeat wrote a commit")
	}
	out, _ := step("rejoin-forks", 0, "forks", "templates/react")
	if !strings.Contains(out, "apps/hr-portal") || !strings.Contains(out, "2 behind") && !strings.Contains(out, "1 behind") {
		t.Fatalf("forks after rejoin:\n%s", out)
	}
	step("rejoin-info", 0, "info", "apps/hr-portal")
	// log shows the whole story, the template's history included.
	out, _ = step("emancipate-log", 0, "log", "apps/hr-portal", "--limit", "10")
	for _, want := range []string{"emancipate", "rejoin", "fork", "Template"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q:\n%s", want, out)
		}
	}
	mustRun(t, run, "commit", "apps/hr-portal", "-m", "Notes")
	if code, _, _ := run("update", "apps/hr-portal", "--dry-run"); code != 4 {
		t.Fatalf("update after rejoin = %d, want the template's conflicts (4)", code)
	}
}

func TestEmancipateAndRejoinErrors(t *testing.T) {
	t.Parallel()
	root, run := emancipateFixture(t)
	// A template with no parent.
	if code, out, stderr := run("emancipate", "templates/react", "-m", "x"); code != 1 || out != "" ||
		!strings.HasPrefix(stderr, "error: NO_UPSTREAM: templates/react has no upstream\n") || !strings.Contains(stderr, "hint: templates/react wasn't forked from anything") {
		t.Fatalf("emancipate template = %d, %q, %q", code, out, stderr)
	}
	if code, _, stderr := run("rejoin", "templates/react"); code != 1 || !strings.HasPrefix(stderr, "error: NO_UPSTREAM: ") {
		t.Fatalf("rejoin template = %d, %q", code, stderr)
	}
	if code, _, stderr := run("emancipate", "apps/missing", "-m", "x"); code != 1 || !strings.HasPrefix(stderr, "error: PROJECT_NOT_FOUND: ") {
		t.Fatalf("missing = %d, %q", code, stderr)
	}
	// Usage: a project argument is needed.
	if code, _, stderr := run("emancipate"); code != 2 || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: ") {
		t.Fatalf("no project = %d, %q", code, stderr)
	}
	// --expected-head: wrong head is exit 3 and writes nothing.
	head := headOf(t, root, "apps/hr-portal")
	if code, _, stderr := run("emancipate", "apps/hr-portal", "-m", "x", "--expected-head", strings.Repeat("a", 40)); code != 3 || !strings.Contains(stderr, "HEAD_MOVED") || headOf(t, root, "apps/hr-portal") != head {
		t.Fatalf("expected-head = %d, %q", code, stderr)
	}
	if code, _, stderr := run("emancipate", "apps/hr-portal", "-m", "x", "--expected-head", head); code != 0 {
		t.Fatalf("right head = %d, %q", code, stderr)
	}
	if code, _, stderr := run("rejoin", "apps/hr-portal", "--expected-head", head); code != 3 || !strings.Contains(stderr, "HEAD_MOVED") {
		t.Fatalf("rejoin old head = %d, %q", code, stderr)
	}
	if code, _, stderr := run("rejoin", "apps/hr-portal", "--expected-head", headOf(t, root, "apps/hr-portal")); code != 0 {
		t.Fatalf("rejoin right head = %d, %q", code, stderr)
	}
	// An update in progress on main.
	if code, _, _ := run("update", "apps/hr-portal"); code != 4 {
		t.Fatalf("update = %d", code)
	}
	code, _, stderr := run("emancipate", "apps/hr-portal", "-m", "x")
	if code != 1 || !strings.HasPrefix(stderr, "error: MERGE_IN_PROGRESS: an update from templates/react is in progress since ") || !strings.Contains(stderr, "hint: ") {
		t.Fatalf("in progress = %d, %q", code, stderr)
	}
	if code, _, stderr := run("rejoin", "apps/hr-portal"); code != 0 || stderr != "" {
		// Following already: a no-op, whatever main is doing.
		t.Fatalf("rejoin of a follower = %d, %q", code, stderr)
	}
}

func TestEmancipateAndRejoinJSON(t *testing.T) {
	t.Parallel()
	_, run := emancipateFixture(t)
	one := func(args ...string) map[string]any {
		t.Helper()
		code, out, stderr := run(append([]string{"--json"}, args...)...)
		if code != 0 {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
		lines := jsonLines(t, out)
		if len(lines) != 1 {
			t.Fatalf("%v: %d objects", args, len(lines))
		}
		return lines[0]
	}
	parent := map[string]any{"project": "templates/react", "branch": "main"}
	e := one("emancipate", "apps/hr-portal", "-m", "full redesign")
	if e["outcome"] != "emancipated" || e["project"] != "apps/hr-portal" || e["reason"] != "full redesign" || e["actor"] != "agent:builder-7" ||
		e["since"] != "2026-12-10T16:02:11Z" || !reflect.DeepEqual(e["parent"], parent) || len(e["head"].(string)) != 40 {
		t.Fatalf("emancipate = %v", e)
	}
	again := one("emancipate", "apps/hr-portal", "-m", "x")
	if again["outcome"] != "already" || again["head"] != e["head"] || again["reason"] != "full redesign" || again["since"] != e["since"] {
		t.Fatalf("again = %v", again)
	}
	info := one("info", "apps/hr-portal")
	if !reflect.DeepEqual(info["owned"], []any{"src/theme.css"}) || info["upstream"] != nil || info["emancipated"].(map[string]any)["reason"] != "full redesign" {
		t.Fatalf("info = %v", info)
	}
	r := one("rejoin", "apps/hr-portal")
	if r["outcome"] != "rejoined" || r["behind"] != float64(2) || !reflect.DeepEqual(r["parent"], parent) || r["head"] == e["head"] {
		t.Fatalf("rejoin = %v", r)
	}
	if r = one("rejoin", "apps/hr-portal"); r["outcome"] != "already" || r["behind"] != float64(2) {
		t.Fatalf("rejoin again = %v", r)
	}
	// A project without owned paths has an empty list, not null.
	if info = one("info", "templates/react"); !reflect.DeepEqual(info["owned"], []any{}) {
		t.Fatalf("template info = %v", info)
	}
	// Errors are JSON objects on stderr.
	code, _, stderr := run("--json", "emancipate", "templates/react", "-m", "x")
	if lines := jsonLines(t, stderr); code != 1 || lines[0]["error"].(map[string]any)["code"] != "NO_UPSTREAM" {
		t.Fatalf("error = %d, %q", code, stderr)
	}
}

func TestInfoShowsOwnedPatterns(t *testing.T) {
	t.Parallel()
	root, run := emancipateFixture(t)
	out := mustRun(t, run, "info", "apps/hr-portal")
	if !strings.Contains(out, "owned (.clade-own):\n  src/theme.css\n") {
		t.Fatalf("info =\n%s", out)
	}
	cliFile(t, root, "apps/hr-portal/.clade-own", "# comment\nsrc/\n!src/shared.json\n")
	mustRun(t, run, "commit", "apps/hr-portal", "-m", "More owned paths")
	if out = mustRun(t, run, "info", "apps/hr-portal"); !strings.Contains(out, "owned (.clade-own):\n  src/\n  !src/shared.json\n") || strings.Contains(out, "comment") {
		t.Fatalf("info =\n%s", out)
	}
	cliFile(t, root, "apps/hr-portal/.clade-own", "src/\n[bad\n")
	mustRun(t, run, "commit", "apps/hr-portal", "-m", "Break it")
	if out = mustRun(t, run, "info", "apps/hr-portal"); !strings.Contains(out, "owned: invalid (.clade-own line 2:") {
		t.Fatalf("info =\n%s", out)
	}
	if out = mustRun(t, run, "--json", "info", "apps/hr-portal"); !strings.Contains(out, `"owned_error":".clade-own line 2:`) || !strings.Contains(out, `"owned":[]`) {
		t.Fatalf("info json = %s", out)
	}
	if out = mustRun(t, run, "info", "templates/react"); strings.Contains(out, "owned") {
		t.Fatalf("template info =\n%s", out)
	}
}

func TestStatusWarnsAboutABadOwnFile(t *testing.T) {
	t.Parallel()
	root, run := emancipateFixture(t)
	code, out, stderr := run("status", "apps/hr-portal")
	if code != 0 || stderr != "" || !strings.Contains(out, "state: clean") {
		t.Fatalf("status = %d, %q, %q", code, out, stderr)
	}
	cliFile(t, root, "apps/hr-portal/.clade-own", "src/theme.css\n\n[broken\n")
	code, out, stderr = run("status", "apps/hr-portal")
	if code != 0 || !strings.Contains(out, "state: dirty") ||
		!strings.HasPrefix(stderr, "note: .clade-own in the workspace doesn't parse: line 3: ") || !strings.Contains(stderr, "[broken") || strings.Contains(stderr, "error") {
		t.Fatalf("status = %d, %q, %q", code, out, stderr)
	}
	// -q hides notes, as for every note.
	if code, _, stderr = run("-q", "status", "apps/hr-portal"); code != 0 || stderr != "" {
		t.Fatalf("quiet status = %d, %q", code, stderr)
	}
	code, out, stderr = run("--json", "status", "apps/hr-portal")
	line := jsonLines(t, out)[0]
	if code != 0 || stderr != "" || len(line["notes"].([]any)) != 1 || !strings.Contains(line["notes"].([]any)[0].(string), "line 3") {
		t.Fatalf("json status = %d, %q, %q", code, out, stderr)
	}
	mustRun(t, run, "commit", "apps/hr-portal", "-m", "Commit the bad file anyway")
	if _, _, stderr = run("status", "apps/hr-portal"); !strings.Contains(stderr, "in the head and the workspace doesn't parse: line 3") {
		t.Fatalf("stderr = %q", stderr)
	}
	// The update that needs the file fails with INVALID_OWN_FILE, naming the line.
	if code, _, stderr = run("update", "apps/hr-portal"); code != 1 || !strings.HasPrefix(stderr, "error: INVALID_OWN_FILE: apps/hr-portal/.clade-own line 3: ") {
		t.Fatalf("update = %d, %q", code, stderr)
	}
	cliFile(t, root, "apps/hr-portal/.clade-own", "src/theme.css\n")
	mustRun(t, run, "commit", "apps/hr-portal", "-m", "Fix it")
	if code, _, stderr = run("status", "apps/hr-portal"); code != 0 || stderr != "" {
		t.Fatalf("status after the fix = %d, %q", code, stderr)
	}
}
