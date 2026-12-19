package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// rawGit runs plain git against the store, the way an operator would.
func rawGit(t *testing.T, root, stdin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", filepath.Join(root, ".store", "repo.git")}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, errOut.String())
	}
	return strings.TrimSpace(out.String())
}

// rawCommit adds a commit with Clade trailers on a project's main by plain
// git, as the commands of roadmap specs 21 and 23 will write theirs: parents
// [main, second], main's tree, then a compare-and-swap of main.
func rawCommit(t *testing.T, root, project, op, subject, body, second string, at time.Time, trailers ...string) string {
	t.Helper()
	ref := "refs/heads/projects/" + project + "/_b/main"
	head := rawGit(t, root, "", nil, "rev-parse", ref)
	tree := rawGit(t, root, "", nil, "rev-parse", head+"^{tree}")
	message := subject + "\n\n"
	if body != "" {
		message += body + "\n\n"
	}
	message += strings.Join(append([]string{"Clade-Actor: user:sahil", "Clade-Op: " + op, "Clade-Branch: main"}, trailers...), "\n") + "\n"
	date := at.Format(time.RFC3339)
	env := []string{"GIT_AUTHOR_NAME=user:sahil", "GIT_AUTHOR_EMAIL=sahil@user.clade.invalid", "GIT_COMMITTER_NAME=clade", "GIT_COMMITTER_EMAIL=clade@system.clade.invalid",
		"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
	args := []string{"commit-tree", tree, "-p", head}
	if second != "" {
		args = append(args, "-p", second)
	}
	sha := rawGit(t, root, message, env, args...)
	rawGit(t, root, "", nil, "update-ref", "-m", "clade "+op+" user:sahil", ref, sha, head)
	return sha
}

func headOf(t *testing.T, root, project string) string {
	t.Helper()
	return rawGit(t, root, "", nil, "rev-parse", "refs/heads/projects/"+project+"/_b/main")
}

// forksFixture is a template with five forks in different states, and a fork of a fork:
//
//	apps/sales-dash   took the template's head by an update       (follows, 0 behind)
//	apps/hr-portal    skipped the template's head on the record   (follows, 0 behind)
//	apps/old-crm      untouched                                   (follows, 2 behind)
//	apps/tiny-tool    emancipated                                 (never behind)
//	apps/churn-board  forked after the template's changes         (follows, 0 behind)
//	apps/sales-kid    fork of sales-dash, forked before the update (1 behind its parent)
func forksFixture(t *testing.T) (root string, run func(...string) (int, string, string), fix string) {
	t.Helper()
	clock := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	root, run = projectCLI(t)
	react := "templates/react"
	cliFile(t, root, react+"/index.txt", "hello\n")
	for _, args := range [][]string{{"create", react, "--adopt", "-m", "Template"}} {
		if code, _, stderr := run(args...); code != 0 {
			t.Fatal(stderr)
		}
	}
	for _, name := range []string{"sales-dash", "hr-portal", "old-crm", "tiny-tool"} {
		if code, _, stderr := run("fork", react, "apps/"+name); code != 0 {
			t.Fatal(stderr)
		}
	}
	if code, _, stderr := run("fork", "apps/sales-dash", "apps/sales-kid"); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, react+"/index.txt", "hello\nfix one\n")
	if code, _, stderr := run("commit", react, "-m", "Fix build output path"); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, react+"/index.txt", "hello\nfix one\nfix two\n")
	if code, _, stderr := run("commit", react, "-m", "Bump vite"); code != 0 {
		t.Fatal(stderr)
	}
	fix = headOf(t, root, react)
	rawCommit(t, root, "apps/sales-dash", "update", "Update from templates/react (e5f6a7b8c9d0)", "", fix, clock.Add(time.Minute), "Clade-Updated-From: templates/react@main@"+fix)
	rawCommit(t, root, "apps/hr-portal", "update-skip", "Skip update from templates/react", "uses webpack, not Vite", fix, clock.Add(2*time.Minute), "Clade-Updated-From: templates/react@main@"+fix)
	rawCommit(t, root, "apps/tiny-tool", "emancipate", "Emancipate from templates/react", "full redesign", "", clock.Add(3*time.Minute), "Clade-Emancipated-From: templates/react@main")
	if code, _, stderr := run("fork", react, "apps/churn-board"); code != 0 {
		t.Fatal(stderr)
	}
	return root, run, fix
}

func TestForksOutput(t *testing.T) {
	t.Parallel()
	root, run, fix := forksFixture(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"forks", []string{"forks", "templates/react"}},
		{"forks-behind", []string{"forks", "templates/react", "--behind"}},
		{"forks-all-states", []string{"forks", "templates/react", "--include-emancipated", "--recursive"}},
		{"forks-missing", []string{"forks", "templates/react", "--missing", fix[:12]}},
		{"forks-missing-all", []string{"forks", "templates/react", "--missing", "HEAD", "--all", "--recursive"}},
		{"forks-templates", []string{"forks", "--templates"}},
		{"info-template", []string{"info", "templates/react"}},
		{"info-emancipated", []string{"info", "apps/tiny-tool"}},
	} {
		code, out, stderr := run(tc.args...)
		if code != 0 {
			t.Fatalf("%v = %d, %q, %q", tc.args, code, out, stderr)
		}
		golden(t, tc.name, strings.ReplaceAll(out, root, "<ROOT>"))
		if stderr != "" {
			golden(t, tc.name+"-stderr", stderr)
		}
	}
	// What the table says, in the terms of the spec.
	_, out, stderr := run("forks", "templates/react")
	if !strings.HasSuffix(out, "4 forks: 3 up to date, 1 behind\n") || !strings.Contains(stderr, "1 emancipated fork not shown; add --include-emancipated") {
		t.Fatalf("forks =\n%s%s", out, stderr)
	}
	if _, out, _ = run("forks", "templates/react", "--missing", fix[:12]); !strings.HasSuffix(out, "3 of 5 forks don't have "+fix[:12]+"\n") {
		t.Fatalf("missing =\n%s", out)
	}
}

func TestForksJSON(t *testing.T) {
	t.Parallel()
	root, run, fix := forksFixture(t)
	check := func(name string, args ...string) []map[string]any {
		t.Helper()
		code, out, stderr := run(append([]string{"--json"}, args...)...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v = %d, %q", args, code, stderr)
		}
		golden(t, "json/"+name, strings.ReplaceAll(out, root, "<ROOT>"))
		return jsonLines(t, out)
	}
	rows := check("forks-list", "forks", "templates/react", "--include-emancipated", "--recursive")
	if len(rows) != 6 || rows[0]["project"] != "apps/churn-board" || rows[0]["behind"] != float64(0) || rows[0]["depth"] != float64(1) {
		t.Fatalf("rows = %v", rows)
	}
	var tiny map[string]any
	for _, r := range rows {
		if r["project"] == "apps/tiny-tool" {
			tiny = r
		}
	}
	if tiny["state"] != "emancipated" || tiny["behind"] != nil || tiny["emancipated"].(map[string]any)["reason"] != "full redesign" ||
		tiny["parent"].(map[string]any)["project"] != "templates/react" || len(tiny["forked_at"].(string)) != 40 {
		t.Fatalf("emancipated row = %v", tiny)
	}
	missing := check("forks-missing", "forks", "templates/react", "--missing", fix)
	last := missing[len(missing)-1]
	if got := last["summary"]; !reflect.DeepEqual(got, map[string]any{"missing": float64(3), "total": float64(5)}) || last["commit"] != fix {
		t.Fatalf("missing summary = %v", last)
	}
	states := map[any]any{}
	for _, r := range missing[:len(missing)-1] {
		states[r["project"]] = r["state"]
	}
	if !reflect.DeepEqual(states, map[any]any{"apps/old-crm": "not_updated", "apps/hr-portal": "skipped", "apps/tiny-tool": "emancipated"}) {
		t.Fatalf("states = %v", states)
	}
	for _, r := range missing {
		if r["project"] == "apps/hr-portal" && (r["reason"] != "uses webpack, not Vite" || r["actor"] != "user:sahil" || r["since"] == nil) {
			t.Fatalf("skipped row = %v", r)
		}
	}
	tpl := check("forks-templates", "forks", "--templates")
	if len(tpl) != 2 || tpl[0]["project"] != "apps/sales-dash" || tpl[1]["project"] != "templates/react" || tpl[1]["forks"] != float64(5) || tpl[1]["up_to_date"] != float64(3) ||
		tpl[1]["behind"] != float64(1) || tpl[1]["emancipated"] != float64(1) || tpl[1]["updating"] != float64(0) {
		t.Fatalf("templates = %v", tpl)
	}
	// A page ends with the cursor, like list.
	code, out, _ := run("--json", "forks", "templates/react", "--limit", "2")
	page := jsonLines(t, out)
	if code != 0 || len(page) != 3 || page[2]["next_cursor"] == nil {
		t.Fatalf("page = %v", page)
	}
	code, out, _ = run("--json", "forks", "templates/react", "--limit", "2", "--cursor", page[2]["next_cursor"].(string))
	if rest := jsonLines(t, out); code != 0 || len(rest) != 2 || rest[0]["project"] != "apps/old-crm" {
		t.Fatalf("second page = %q", out)
	}
	info := jsonLines(t, mustRun(t, run, "--json", "info", "apps/tiny-tool"))[0]
	if info["parent"].(map[string]any)["project"] != "templates/react" || info["upstream"] != nil || info["emancipated"].(map[string]any)["reason"] != "full redesign" {
		t.Fatalf("info = %v", info)
	}
	info = jsonLines(t, mustRun(t, run, "--json", "info", "apps/sales-dash"))[0]
	if info["upstream"].(map[string]any)["branch"] != "main" || info["forks"] != float64(1) {
		t.Fatalf("info = %v", info)
	}
	if info = jsonLines(t, mustRun(t, run, "--json", "info", "templates/react"))[0]; info["parent"] != nil || info["forks"] != float64(5) {
		t.Fatalf("template info = %v", info)
	}
}

func mustRun(t *testing.T, run func(...string) (int, string, string), args ...string) string {
	t.Helper()
	code, out, stderr := run(args...)
	if code != 0 {
		t.Fatalf("%v = %d, %q", args, code, stderr)
	}
	return out
}

func TestForksPagingNote(t *testing.T) {
	t.Parallel()
	_, run, _ := forksFixture(t)
	code, out, stderr := run("forks", "templates/react", "--limit", "2", "--behind=false", "--recursive")
	if code != 0 || strings.Count(out, "\n") != 4 || !strings.Contains(stderr, "note: more forks; next page: clade forks templates/react --cursor ") ||
		!strings.Contains(stderr, " --recursive --limit 2\n") {
		t.Fatalf("page = %d, %q, %q", code, out, stderr)
	}
	for _, args := range [][]string{{"forks", "templates/react", "--limit", "0"}, {"forks", "templates/react", "--limit", "1001"}, {"forks", "templates/react", "--cursor", "?"}} {
		if code, _, stderr := run(args...); code != 1 || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: ") {
			t.Fatalf("%v = %d, %q", args, code, stderr)
		}
	}
}

func TestForksDeletedAndErrorsCLI(t *testing.T) {
	t.Parallel()
	_, run, _ := forksFixture(t)
	if code, _, stderr := run("delete", "apps/old-crm", "--confirm", "apps/old-crm"); code != 0 {
		t.Fatal(stderr)
	}
	_, out, _ := run("forks", "templates/react")
	if strings.Contains(out, "old-crm") || !strings.Contains(out, "3 forks: 3 up to date, 0 behind") {
		t.Fatalf("deleted child shown:\n%s", out)
	}
	_, out, _ = run("forks", "templates/react", "--include-deleted")
	if !strings.Contains(out, "apps/old-crm") || !strings.Contains(out, "deleted") || !strings.HasSuffix(out, "4 forks: 3 up to date, 0 behind, 1 deleted\n") {
		t.Fatalf("--include-deleted:\n%s", out)
	}
	for _, tc := range []struct {
		args []string
		code string
		exit int
	}{
		{[]string{"forks", "apps/none"}, "PROJECT_NOT_FOUND", 1},
		{[]string{"forks", "templates/react", "-b", "gone"}, "BRANCH_NOT_FOUND", 1},
		{[]string{"forks", "templates/react", "--missing", "0123456789ab"}, "REVISION_NOT_FOUND", 1},
		{[]string{"forks", "templates/react", "--missing", "HEAD~x"}, "INVALID_REVISION", 1},
		{[]string{"forks"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "--templates", "templates/react"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "--templates", "-b", "main"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "--templates", "--recursive"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "templates/react", "--all"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "templates/react", "--missing", ""}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "templates/react", "--missing", "HEAD", "--behind"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "templates/react", "--missing", "HEAD", "--include-deleted"}, "INVALID_ARGUMENT", 2},
		{[]string{"forks", "a", "b"}, "INVALID_ARGUMENT", 2},
	} {
		code, out, stderr := run(tc.args...)
		if code != tc.exit || out != "" || !strings.HasPrefix(stderr, "error: "+tc.code+": ") {
			t.Fatalf("%v = %d, %q, %q", tc.args, code, out, stderr)
		}
	}
}

func TestLogRecognisesLineageOps(t *testing.T) {
	t.Parallel()
	root, run, fix := forksFixture(t)
	for _, project := range []string{"apps/sales-dash", "apps/hr-portal", "apps/tiny-tool"} {
		code, out, stderr := run("log", project, "--limit", "1", "--full", "-q")
		if code != 0 || stderr != "" {
			t.Fatalf("log %s = %d, %q", project, code, stderr)
		}
		golden(t, "log-"+strings.TrimPrefix(project, "apps/"), strings.ReplaceAll(out, root, "<ROOT>"))
	}
	_, out, _ := run("log", "apps/sales-dash", "--limit", "3")
	if !regexp.MustCompile(`user:sahil +update +Update from templates/react`).MatchString(out) {
		t.Fatalf("one-line log:\n%s", out)
	}
	rows := jsonLines(t, mustRun(t, run, "--json", "log", "apps/sales-dash", "--limit", "1"))
	if rows[0]["op"] != "update" || !reflect.DeepEqual(rows[0]["updated_from"], map[string]any{"project": "templates/react", "branch": "main", "commit": fix}) {
		t.Fatalf("update = %v", rows[0])
	}
	rows = jsonLines(t, mustRun(t, run, "--json", "log", "apps/hr-portal", "--limit", "1"))
	if rows[0]["op"] != "update-skip" || rows[0]["body"] != "uses webpack, not Vite" || rows[0]["updated_from"] == nil {
		t.Fatalf("skip = %v", rows[0])
	}
	rows = jsonLines(t, mustRun(t, run, "--json", "log", "apps/tiny-tool", "--limit", "1"))
	if rows[0]["op"] != "emancipate" || !reflect.DeepEqual(rows[0]["emancipated_from"], map[string]any{"project": "templates/react", "branch": "main"}) || rows[0]["body"] != "full redesign" {
		t.Fatalf("emancipate = %v", rows[0])
	}
}

func TestMaintainAndVerifyLineageCLI(t *testing.T) {
	t.Parallel()
	root, run, _ := forksFixture(t)
	if err := os.RemoveAll(filepath.Join(root, ".store", "lineage", "apps")); err != nil {
		t.Fatal(err)
	}
	// Reading lineage rebuilds what is missing; a forged file is an info finding.
	cache := filepath.Join(root, ".store", "lineage", "apps", "old-crm.json")
	cliFile(t, root, ".store/lineage/apps/old-crm.json", `{"fork_commit":"","parent":null,"emancipated":null,"checked_head":"`+headOf(t, root, "apps/old-crm")+`"}`)
	code, out, stderr := run("verify")
	if code != 0 || stderr != "" || !regexp.MustCompile(`info +stale_lineage +apps/old-crm +`).MatchString(out) || !strings.Contains(out, "says no parent, but history says parent templates/react@main@") {
		t.Fatalf("verify = %d\n%s%s", code, out, stderr)
	}
	code, out, stderr = run("--json", "maintain")
	maintain := jsonLines(t, out)
	if code != 0 || stderr != "" || len(maintain) != 1 || maintain[0]["lineage_refreshed"] != float64(7) {
		t.Fatalf("maintain = %d, %q, %q", code, out, stderr)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run("verify"); code != 0 || strings.Contains(out, "stale_lineage") {
		t.Fatalf("verify after maintain:\n%s", out)
	}
	if out := mustRun(t, run, "maintain"); !strings.Contains(out, "lineage refreshed: 0\n") {
		t.Fatalf("second maintain:\n%s", out)
	}
}

func TestBehindText(t *testing.T) {
	for behind, want := range map[int]string{-1: "-", 0: "0", 7: "7", 1000: "1000", 1001: "1000+"} {
		if got := behindText(behind); got != want {
			t.Errorf("behindText(%d) = %q, want %q", behind, got, want)
		}
	}
}
