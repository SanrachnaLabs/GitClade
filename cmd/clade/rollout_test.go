package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// holdBranchLock holds main's branch lock of a project until release is called.
func holdBranchLock(t *testing.T, root, project string) (release func()) {
	t.Helper()
	held, err := lock.Acquire(context.Background(), lock.BranchPath(root, project, "main"), lock.Exclusive, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	return func() {
		if !released {
			released = true
			held.Release()
		}
	}
}

// rolloutFixture is templates/react with five forks, one in each state the
// report distinguishes: apps/sales-dash updates cleanly, apps/churn-board is
// already up to date, apps/hr-portal conflicts, apps/old-crm has uncommitted
// work, and apps/tiny-tool is emancipated.
func rolloutFixture(t *testing.T) (root string, run func(...string) (int, string, string)) {
	t.Helper()
	root, run = projectCLI(t)
	ok := func(args ...string) {
		t.Helper()
		if code, out, stderr := run(args...); code != 0 {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
	}
	cliFile(t, root, "templates/react/vite.config.ts", "a\nb\nc\n")
	cliFile(t, root, "templates/react/readme.txt", "r\n")
	ok("create", "templates/react", "--adopt", "-m", "Template")
	for _, name := range []string{"sales-dash", "churn-board", "hr-portal", "old-crm", "tiny-tool"} {
		ok("fork", "templates/react", "apps/"+name)
	}
	cliFile(t, root, "apps/hr-portal/vite.config.ts", "a\nMINE\nc\n")
	ok("commit", "apps/hr-portal", "-m", "Our vite config")
	cliFile(t, root, "apps/sales-dash/own.txt", "own\n")
	ok("commit", "apps/sales-dash", "-m", "Own file")
	rawCommit(t, root, "apps/tiny-tool", "emancipate", "Emancipate from templates/react", "full redesign", "", time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC), "Clade-Emancipated-From: templates/react@main")
	cliFile(t, root, "templates/react/vite.config.ts", "a\nTHEIRS\nc\n")
	ok("commit", "templates/react", "-m", "Fix build output path for Vite 6")
	// churn-board is brought up to date on its own, before the rollout.
	ok("update", "apps/churn-board")
	cliFile(t, root, "apps/old-crm/wip1.txt", "1\n")
	cliFile(t, root, "apps/old-crm/wip2.txt", "2\n")
	cliFile(t, root, "apps/old-crm/readme.txt", "changed\n")
	return root, run
}

var shaPattern = regexp.MustCompile(`\b[0-9a-f]{8}([0-9a-f]{4})?\b`)

// maskSHAs hides the commit ids, which depend on the clock of the machine.
func maskSHAs(text string) string { return shaPattern.ReplaceAllString(text, "<SHA>") }

func TestRolloutOutputAndExitCodes(t *testing.T) {
	t.Parallel()
	root, run := rolloutFixture(t)
	mask := func(text string) string { return maskSHAs(strings.ReplaceAll(text, root, "<ROOT>")) }
	step := func(name string, wantCode int, args ...string) (string, string) {
		t.Helper()
		code, out, stderr := run(args...)
		if code != wantCode {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
		golden(t, name, mask(out))
		golden(t, name+"-stderr", mask(stderr))
		return out, stderr
	}
	// The report comes out in the order projects finish, which the number of
	// jobs decides; one job makes it the planned order.
	dry, _ := step("rollout-dry-run", 1, "update", "--all-forks-of", "templates/react", "--dry-run", "--jobs", "1")
	if !strings.Contains(dry, "would update") || !strings.Contains(dry, "would conflict") || !strings.Contains(dry, "would skip") {
		t.Fatalf("dry run = %s", dry)
	}
	if _, err := os.Stat(filepath.Join(root, ".store", "rollouts")); err == nil {
		t.Fatal("dry run wrote a record")
	}
	out, stderr := step("rollout-default", 1, "update", "--all-forks-of", "templates/react", "--jobs", "1")
	// The shape of the spec's example.
	for _, want := range []string{
		"rolling out templates/react@main ", " to 4 forks (1 emancipated, left out)\n",
		"updated            apps/sales-dash   new head ",
		"up-to-date         apps/churn-board\n",
		"conflict           apps/hr-portal    (1 file, left unchanged)\n",
		"skipped            apps/old-crm      DIRTY_WORKSPACE (3 files)\n",
		"4 forks: 1 updated, 1 up to date, 1 conflict, 1 skipped\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(stderr, "error: ROLLOUT_INCOMPLETE: 1 of 4 forks skipped (1 DIRTY_WORKSPACE)\n  apps/old-crm: DIRTY_WORKSPACE\n") ||
		!strings.Contains(stderr, "hint: Fix the skipped projects (listed above), then run the same command again; finished projects are left alone.\n") ||
		!strings.Contains(stderr, "hint: see who still lacks it:  clade forks templates/react --missing ") {
		t.Fatalf("stderr = %s", stderr)
	}
	// The conflicting project is exactly as it was.
	if got := readCLIFile(t, root, "apps/hr-portal/vite.config.ts"); got != "a\nMINE\nc\n" {
		t.Fatalf("hr-portal = %q", got)
	}
	if _, out, _ := run("status", "apps/hr-portal"); !strings.Contains(out, "state: clean") {
		t.Fatalf("status = %s", out)
	}
	// forks --missing: the record explains the rows.
	_, missing, _ := run("forks", "templates/react", "--missing", "HEAD")
	for _, want := range []string{"apps/hr-portal  not updated (conflict in rollout ", "apps/old-crm    not updated (DIRTY_WORKSPACE in rollout ", "apps/tiny-tool  emancipated "} {
		if !strings.Contains(missing, want) {
			t.Errorf("--missing lacks %q:\n%s", want, missing)
		}
	}

	// Commit the dirty fork's work and run again: only it changes.
	if code, _, stderr := run("commit", "apps/old-crm", "-m", "Work"); code != 0 {
		t.Fatal(stderr)
	}
	out, _ = step("rollout-rerun", 4, "update", "--all-forks-of", "templates/react", "--jobs", "1")
	if !strings.Contains(out, "updated            apps/old-crm") || !strings.Contains(out, "4 forks: 1 updated, 2 up to date, 1 conflict, 0 skipped\n") {
		t.Fatalf("rerun = %s", out)
	}

	// Conflicts to a branch, then again: (already).
	out, stderr = step("rollout-conflicts-to-branch", 4, "update", "--all-forks-of", "templates/react", "--conflicts-to-branch", "react-fix", "--jobs", "1")
	if !strings.Contains(out, "conflict → branch  apps/hr-portal    react-fix (1 file)\n") || !strings.Contains(stderr, "hint: resolve a conflict branch, then merge it:  clade merge '<project>' react-fix") &&
		!strings.Contains(stderr, "clade merge <project> react-fix") {
		t.Fatalf("branch run:\n%s\n%s", out, stderr)
	}
	if got := readCLIFile(t, root, "apps/hr-portal/vite.config.ts"); got != "a\nMINE\nc\n" {
		t.Fatalf("main changed: %q", got)
	}
	if got := readCLIFile(t, root, ".store/branches/apps/hr-portal/_b/react-fix/vite.config.ts"); !strings.Contains(got, "<<<<<<< react-fix") {
		t.Fatalf("branch = %q", got)
	}
	out, _ = step("rollout-already", 4, "update", "--all-forks-of", "templates/react", "--conflicts-to-branch", "react-fix", "--jobs", "1")
	if !strings.Contains(out, "conflict → branch  apps/hr-portal    react-fix (already)\n") {
		t.Fatalf("already = %s", out)
	}
	if _, missing, _ := run("forks", "templates/react", "--missing", "HEAD"); !strings.Contains(missing, "apps/hr-portal  on branch react-fix") {
		t.Fatalf("--missing = %s", missing)
	}
}

func TestRolloutLeaveConflictsAndNothingToDo(t *testing.T) {
	t.Parallel()
	root, run := rolloutFixture(t)
	if code, _, stderr := run("commit", "apps/old-crm", "-m", "Work"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr := run("update", "--all-forks-of", "templates/react", "--leave-conflicts", "--jobs", "1")
	if code != 4 || !strings.Contains(out, "conflict           apps/hr-portal    markers left (1 file)\n") || !strings.Contains(stderr, "hint: resolve the markers of a project, then:") {
		t.Fatalf("leave = %d\n%s\n%s", code, out, stderr)
	}
	if got := readCLIFile(t, root, "apps/hr-portal/vite.config.ts"); !strings.Contains(got, "<<<<<<< main\nMINE\n") {
		t.Fatalf("markers = %q", got)
	}
	// Resolve and commit it, and the rollout has nothing left: exit 0 and the hint.
	cliFile(t, root, "apps/hr-portal/vite.config.ts", "a\nBOTH\nc\n")
	if code, _, stderr := run("commit", "apps/hr-portal", "-m", "Update from templates/react"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr = run("update", "--all-forks-of", "templates/react")
	if code != 0 || !strings.Contains(out, "4 forks: 0 updated, 4 up to date, 0 conflicts, 0 skipped\n") ||
		!strings.Contains(stderr, "hint: see who still lacks it:  clade forks templates/react --missing ") {
		t.Fatalf("done = %d\n%s\n%s", code, out, stderr)
	}
}

func TestRolloutLockedOnlyExitsThree(t *testing.T) {
	root, run := rolloutFixture(t)
	if code, _, stderr := run("commit", "apps/old-crm", "-m", "Work"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := run("update", "--all-forks-of", "templates/react"); code != 4 {
		t.Fatal(stderr)
	}
	// Everything is up to date or conflicting; hold one project's lock.
	cliFile(t, root, "templates/react/readme.txt", "r2\n")
	if code, _, stderr := run("commit", "templates/react", "-m", "Readme"); code != 0 {
		t.Fatal(stderr)
	}
	release := holdBranchLock(t, root, "apps/sales-dash")
	defer release()
	code, out, stderr := run("--lock-timeout", "0", "update", "--all-forks-of", "templates/react", "--only", "apps/sales-dash", "--only", "apps/churn-board")
	if code != 3 || !strings.Contains(out, "skipped            apps/sales-dash   LOCKED\n") || !strings.Contains(out, "2 forks: 1 updated, 0 up to date, 0 conflicts, 1 skipped\n") ||
		!strings.Contains(stderr, "error: ROLLOUT_INCOMPLETE: 1 of 2 forks skipped (1 LOCKED)") {
		t.Fatalf("locked = %d\n%s\n%s", code, out, stderr)
	}
	release()
	code, out, _ = run("update", "--all-forks-of", "templates/react", "--only", "apps/sales-dash")
	if code != 0 || !strings.Contains(out, "1 fork: 1 updated, 0 up to date, 0 conflicts, 0 skipped\n") {
		t.Fatalf("retry = %d %s", code, out)
	}
}

func TestRolloutLimitPutsProblemsFirst(t *testing.T) {
	t.Parallel()
	_, run := rolloutFixture(t)
	code, out, stderr := run("update", "--all-forks-of", "templates/react", "--limit", "2", "--jobs", "1")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// header, two project lines, the summary.
	if code != 1 || len(lines) != 4 || !strings.HasPrefix(lines[1], "conflict ") || !strings.HasPrefix(lines[2], "skipped ") || !strings.HasPrefix(lines[3], "4 forks: ") {
		t.Fatalf("limit = %d\n%s", code, out)
	}
	if !strings.Contains(stderr, "note: showing 2 of 4 lines (problems first); the summary counts every project\n") {
		t.Fatalf("stderr = %s", stderr)
	}
	// -q hides the note, as for every note.
	if _, _, stderr := run("-q", "update", "--all-forks-of", "templates/react", "--limit", "2", "--dry-run"); strings.Contains(stderr, "note:") {
		t.Fatalf("quiet stderr = %s", stderr)
	}
}

var (
	fullSHAPattern = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	recordPattern  = regexp.MustCompile(`/[0-9]{16,}\.json`)
)

func TestRolloutJSON(t *testing.T) {
	t.Parallel()
	root, run := rolloutFixture(t)
	mask := func(text string) string {
		return recordPattern.ReplaceAllString(fullSHAPattern.ReplaceAllString(strings.ReplaceAll(text, root, "<ROOT>"), "<SHA>"), "/<TIME>.json")
	}
	// A dry run first: it classifies, writes no record, and has would_* counts.
	code, out, _ := run("--json", "update", "--all-forks-of", "templates/react", "--dry-run", "--jobs", "1")
	dry := jsonLines(t, out)
	last := dry[len(dry)-1]
	counts, _ := last["summary"].(map[string]any)
	if code != 1 || last["record"] != nil || counts["would_update"] != float64(1) || counts["would_conflict"] != float64(1) || counts["would_skip"] != float64(1) || counts["updated"] != nil {
		t.Fatalf("dry run = %d, %s", code, out)
	}
	golden(t, "json/rollout-dry-run", mask(sortedJSONLines(out)))

	code, out, stderr := run("--json", "update", "--all-forks-of", "templates/react", "--jobs", "1")
	if code != 1 {
		t.Fatalf("exit = %d, %s", code, stderr)
	}
	objects := jsonLines(t, out)
	if len(objects) != 5 {
		t.Fatalf("lines = %d\n%s", len(objects), out)
	}
	byProject := map[string]map[string]any{}
	for _, o := range objects[:4] {
		byProject[o["project"].(string)] = o
	}
	if byProject["apps/sales-dash"]["result"] != "updated" || byProject["apps/sales-dash"]["head"] == nil || byProject["apps/sales-dash"]["previous"] == nil || byProject["apps/sales-dash"]["depth"] != float64(1) ||
		byProject["apps/churn-board"]["result"] != "up_to_date" ||
		byProject["apps/hr-portal"]["result"] != "conflict" || len(byProject["apps/hr-portal"]["conflicts"].([]any)) != 1 ||
		byProject["apps/old-crm"]["result"] != "skipped" || byProject["apps/old-crm"]["code"] != "DIRTY_WORKSPACE" {
		t.Fatalf("objects = %v", byProject)
	}
	summary := objects[4]
	counts, _ = summary["summary"].(map[string]any)
	if counts["total"] != float64(4) || counts["updated"] != float64(1) || counts["up_to_date"] != float64(1) || counts["conflicts"] != float64(1) || counts["skipped"] != float64(1) || counts["emancipated"] != float64(1) ||
		len(summary["commit"].(string)) != 40 || !strings.HasPrefix(summary["record"].(string), root+"/.store/rollouts/templates/react/") {
		t.Fatalf("summary = %v", summary)
	}
	if errs := jsonLines(t, stderr); len(errs) != 1 || errs[0]["error"].(map[string]any)["code"] != "ROLLOUT_INCOMPLETE" {
		t.Fatalf("stderr = %s", stderr)
	}
	golden(t, "json/rollout", mask(sortedJSONLines(out)))
	// With a conflict branch: the branch is in the object.
	if code, _, stderr := run("commit", "apps/old-crm", "-m", "Work"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, _ = run("--json", "update", "--all-forks-of", "templates/react", "--conflicts-to-branch", "react-fix", "--only", "apps/hr-portal")
	branch := jsonLines(t, out)
	if code != 4 || len(branch) != 2 || branch[0]["branch"] != "react-fix" || branch[0]["result"] != "conflict" {
		t.Fatalf("branch = %d, %s", code, out)
	}
	_, out, _ = run("--json", "update", "--all-forks-of", "templates/react", "--conflicts-to-branch", "react-fix", "--only", "apps/hr-portal")
	if again := jsonLines(t, out); again[0]["already"] != true {
		t.Fatalf("already = %s", out)
	}
}

// A dry run of --recursive says a fork of a fork depends on its parent instead
// of comparing it with the parent's head as it is now.
func TestRolloutDryRunRecursiveShowsDependencies(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	ok := func(args ...string) {
		t.Helper()
		if code, out, stderr := run(args...); code != 0 {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
	}
	cliFile(t, root, "templates/react/vite.config.ts", "a\nb\nc\n")
	ok("create", "templates/react", "--adopt", "-m", "Template")
	for _, pair := range [][2]string{{"templates/react", "apps/a"}, {"templates/react", "apps/b"}, {"apps/a", "apps/a2"}, {"apps/b", "apps/b2"}} {
		ok("fork", pair[0], pair[1])
	}
	cliFile(t, root, "apps/b/vite.config.ts", "a\nMINE\nc\n")
	ok("commit", "apps/b", "-m", "Our vite config")
	cliFile(t, root, "templates/react/vite.config.ts", "a\nTHEIRS\nc\n")
	ok("commit", "templates/react", "-m", "Fix")
	mask := func(text string) string {
		return recordPattern.ReplaceAllString(fullSHAPattern.ReplaceAllString(maskSHAs(strings.ReplaceAll(text, root, "<ROOT>")), "<SHA>"), "/<TIME>.json")
	}
	code, out, stderr := run("update", "--all-forks-of", "templates/react", "--recursive", "--dry-run", "--jobs", "1")
	if code != 4 {
		t.Fatalf("exit = %d, %s %s", code, out, stderr)
	}
	for _, want := range []string{"would update       apps/a2", "(after apps/a; not checked for conflicts)", "would wait         apps/b2", "(apps/b would conflict)",
		"4 forks: 2 would update, 0 up to date, 1 would conflict, 0 would skip, 1 would wait\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	golden(t, "rollout-dry-run-recursive", mask(out))
	golden(t, "rollout-dry-run-recursive-stderr", mask(stderr))
	code, out, _ = run("--json", "update", "--all-forks-of", "templates/react", "--recursive", "--dry-run", "--jobs", "1")
	objects := jsonLines(t, out)
	byProject := map[string]map[string]any{}
	for _, o := range objects[:len(objects)-1] {
		byProject[o["project"].(string)] = o
	}
	counts, _ := objects[len(objects)-1]["summary"].(map[string]any)
	if code != 4 || byProject["apps/a2"]["result"] != "would_update" || byProject["apps/a2"]["after"] != "apps/a" ||
		byProject["apps/b2"]["result"] != "would_wait" || byProject["apps/b2"]["after"] != "apps/b" || byProject["apps/b2"]["message"] != "apps/b would conflict" ||
		counts["would_update"] != float64(2) || counts["would_wait"] != float64(1) || counts["would_conflict"] != float64(1) || counts["would_skip"] != float64(0) || counts["up_to_date"] != float64(0) {
		t.Fatalf("json = %d, %s", code, out)
	}
	golden(t, "json/rollout-dry-run-recursive", mask(sortedJSONLines(out)))
}

// sortedJSONLines sorts the project lines (the last line is the summary) so a
// golden file doesn't depend on which project finished first.
func sortedJSONLines(out string) string {
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) > 1 {
		body := lines[:len(lines)-1]
		for i := 1; i < len(body); i++ {
			for j := i; j > 0 && body[j] < body[j-1]; j-- {
				body[j], body[j-1] = body[j-1], body[j]
			}
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestRolloutUsageErrors(t *testing.T) {
	t.Parallel()
	_, run := rolloutFixture(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"update", "--all-forks-of", "templates/react", "--conflicts-to-branch", "x", "--leave-conflicts"}, "--conflicts-to-branch and --leave-conflicts can't be combined"},
		{[]string{"update", "--all-forks-of", "templates/react", "apps/hr-portal"}, "takes a template, not a project"},
		{[]string{"update", "--all-forks-of", "templates/react", "--skip", "-m", "x"}, "--skip can't be combined with --all-forks-of"},
		{[]string{"update", "--all-forks-of", "templates/react", "--take-upstream", "a"}, "--take-upstream can't be combined"},
		{[]string{"update", "--all-forks-of", "templates/react", "--expected-head", "abcdef0"}, "--expected-head can't be combined"},
		{[]string{"update", "apps/hr-portal", "--recursive"}, "--recursive goes with --all-forks-of"},
		{[]string{"update", "apps/hr-portal", "--leave-conflicts"}, "--leave-conflicts goes with --all-forks-of"},
		{[]string{"update", "--jobs", "2"}, "--jobs goes with --all-forks-of"},
		{[]string{"update"}, "update needs a project, or --all-forks-of <template>"},
		{[]string{"update", "--all-forks-of"}, "flag needs an argument"},
	} {
		code, _, stderr := run(tc.args...)
		if code != 2 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v = %d, %s", tc.args, code, stderr)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"update", "--all-forks-of", "templates/react", "--jobs", "33"}, "--jobs must be in 1..32"},
		{[]string{"update", "--all-forks-of", "templates/react", "--limit", "0"}, "--limit must be in 1..10000"},
		{[]string{"update", "--all-forks-of", "templates/react", "--only", ""}, "invalid --only pattern"},
		{[]string{"update", "--all-forks-of", "templates/react", "-m", "x\n\nClade-Op: y"}, "reserved Clade-* trailer"},
		{[]string{"update", "--all-forks-of", "templates/react", "--conflicts-to-branch", "main"}, "can't be main"},
		{[]string{"update", "--all-forks-of", "templates/missing"}, "PROJECT_NOT_FOUND"},
		{[]string{"update", "--all-forks-of", "templates/react", "--rev", "deadbeef"}, "REVISION_NOT_FOUND"},
		{[]string{"update", "--all-forks-of", "templates/react", "-b", "nope"}, "BRANCH_NOT_FOUND"},
	} {
		code, _, stderr := run(tc.args...)
		if tc.want == "" {
			if code != 2 {
				t.Errorf("%v = %d, %s", tc.args, code, stderr)
			}
			continue
		}
		if code != 1 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v = %d, %s", tc.args, code, stderr)
		}
	}
	// An actor is required, also for a dry run.
	if code, _, stderr := run("--actor", "", "update", "--all-forks-of", "templates/react", "--dry-run"); code != 1 || !strings.Contains(stderr, "ACTOR_REQUIRED") {
		t.Errorf("no actor = %d, %s", code, stderr)
	}
}

func TestRolloutHelp(t *testing.T) {
	_, run := projectCLI(t)
	code, out, _ := run("help", "update")
	for _, want := range []string{"clade update --all-forks-of <template>", "--conflicts-to-branch <name>", "--leave-conflicts", "--jobs <n>", "--only <pattern>", "(default 4)", "(default 1000)", "ROLLOUT"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("help lacks %q", want)
		}
	}
}

func TestRolloutManyForksSummaryPlural(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	cliFile(t, root, "templates/react/a.txt", "1\n")
	if code, _, stderr := run("create", "templates/react", "--adopt", "-m", "T"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr := run("update", "--all-forks-of", "templates/react")
	if code != 0 || !strings.HasPrefix(out, "rolling out templates/react@main ") || !strings.HasSuffix(out, " to 0 forks\n0 forks: 0 updated, 0 up to date, 0 conflicts, 0 skipped\n") {
		t.Fatalf("empty = %d\n%s\n%s", code, out, stderr)
	}
	for i := 0; i < 3; i++ {
		if code, _, stderr := run("fork", "templates/react", fmt.Sprintf("apps/f%d", i)); code != 0 {
			t.Fatal(stderr)
		}
	}
}
