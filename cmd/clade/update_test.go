package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// updateFixture is templates/react and its fork apps/hr-portal. The fork edited
// vite.config.ts, the lockfile and its own theme (owned); the template
// changed all three, in two commits.
func updateFixture(t *testing.T) (root string, run func(...string) (int, string, string)) {
	t.Helper()
	root, run = projectCLI(t)
	ok := func(args ...string) {
		t.Helper()
		if code, out, stderr := run(args...); code != 0 {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
	}
	react := "templates/react"
	cliFile(t, root, react+"/vite.config.ts", "a\nb\nc\n")
	cliFile(t, root, react+"/package-lock.json", "1\n2\n3\n")
	cliFile(t, root, react+"/src/theme.css", "t1\nt2\nt3\n")
	ok("create", react, "--adopt", "-m", "Template")
	ok("fork", react, "apps/hr-portal")
	cliFile(t, root, "apps/hr-portal/vite.config.ts", "a\nMINE\nc\n")
	cliFile(t, root, "apps/hr-portal/package-lock.json", "1\nMINE\n3\n")
	cliFile(t, root, "apps/hr-portal/src/theme.css", "t1\nMINE\nt3\n")
	cliFile(t, root, "apps/hr-portal/.clade-own", "src/theme.css\n")
	ok("commit", "apps/hr-portal", "-m", "Our edits")
	cliFile(t, root, react+"/vite.config.ts", "a\nTHEIRS\nc\n")
	cliFile(t, root, react+"/src/theme.css", "t1\nTHEIRS\nt3\n")
	ok("commit", react, "-m", "Fix build output path for Vite 6")
	cliFile(t, root, react+"/package-lock.json", "1\nTHEIRS\n3\n")
	ok("commit", react, "-m", "Bump vite to 6.0.3")
	return root, run
}

func TestUpdateConflictOutput(t *testing.T) {
	t.Parallel()
	root, run := updateFixture(t)
	mask := func(text string) string { return strings.ReplaceAll(text, root, "<ROOT>") }
	step := func(name string, wantCode int, args ...string) (string, string) {
		t.Helper()
		code, out, stderr := run(args...)
		if code != wantCode {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
		golden(t, name, mask(out))
		if stderr != "" || strings.Contains(name, "stderr") {
			golden(t, name+"-stderr", mask(stderr))
		}
		return out, stderr
	}
	step("update-dry-run", 4, "update", "apps/hr-portal", "--dry-run")
	if _, out, _ := run("status", "apps/hr-portal"); !strings.Contains(out, "state: clean") {
		t.Fatalf("dry run changed the workspace: %s", out)
	}
	out, stderr := step("update-conflict", 4, "update", "apps/hr-portal")
	// The shape the spec shows.
	for _, want := range []string{
		"CONFLICT updating apps/hr-portal from templates/react (",
		"\n  content  package-lock.json\n  content  vite.config.ts\n",
		"kept (owned): src/theme.css\n",
		"template changes (2):\n",
		"  Bump vite to 6.0.3\n", "  Fix build output path for Vite 6\n",
		"workspace: " + root + "/apps/hr-portal\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "Bump vite") > strings.Index(out, "Fix build output") {
		t.Errorf("template changes are not newest first:\n%s", out)
	}
	hints := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(hints) != 4 || strings.Contains(stderr, "error:") ||
		!strings.HasPrefix(hints[0], "hint: see what the template changed:  clade diff templates/react --from ") || !strings.HasSuffix(hints[0], " --path vite.config.ts --patch") ||
		hints[1] != "hint: lockfile conflict: take one side, then regenerate it:  clade update apps/hr-portal --take-upstream package-lock.json" ||
		hints[2] != "hint: resolve the markers, then:      clade commit apps/hr-portal -m 'Update from templates/react'" ||
		hints[3] != "hint: to abort:                       clade restore apps/hr-portal --rev HEAD --discard" {
		t.Errorf("stderr =\n%s", stderr)
	}
	// Each lockfile gets that advice, in any folder, and is not the one to diff.
	for _, lock := range []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb", "Cargo.lock", "poetry.lock", "uv.lock", "go.sum"} {
		conflicts := []git.Conflict{{Path: "web/" + lock}, {Path: "z.ts"}}
		result := engine.MergeResult{Conflicts: conflicts, Into: "main", Update: &engine.UpdateDetails{}}
		advice := fmt.Sprint(clierr.From(updateConflictError("apps/x", &commandFlags{}, result)).HintTexts())
		if !strings.Contains(advice, "--take-upstream web/"+lock) || diffPath(conflicts) != "z.ts" {
			t.Errorf("%s: diff %s, hints %s", lock, diffPath(conflicts), advice)
		}
	}
	// The diff hint works as printed.
	fields := strings.Fields(hints[0])
	diff := fields[7:] // diff templates/react --from … --to … --path … --patch
	if code, out, errText := run(diff...); code != 0 || !strings.Contains(out, "THEIRS") {
		t.Fatalf("%v = %d, %q, %q", diff, code, out, errText)
	}

	_, out, _ = run("status", "apps/hr-portal")
	if !strings.Contains(out, "updating from templates/react (") || strings.Contains(out, "merging:") || !strings.Contains(out, "unresolved:\n  package-lock.json\n  vite.config.ts\n") {
		t.Fatalf("status = %s", out)
	}
	step("status-updating", 0, "status", "apps/hr-portal")
	step("update-in-progress", 1, "update", "apps/hr-portal")
	if _, out, stderr := run("forks", "templates/react"); !strings.Contains(out, "updating") || stderr != "" {
		t.Fatalf("forks = %s%s", out, stderr)
	}
	if _, out, _ := run("forks", "templates/react", "--missing", "HEAD"); !strings.Contains(out, "updating (conflict, 2 files) since 2026-12-10 by agent:builder-7") {
		t.Fatalf("missing = %s", out)
	}
	if _, out, _ := run("branch", "list", "apps/hr-portal"); !strings.Contains(out, "update from templates/react") {
		t.Fatalf("branch list = %s", out)
	}
	if code, _, stderr := run("commit", "apps/hr-portal", "-m", "Update from templates/react"); code != 1 || !strings.Contains(stderr, "UNRESOLVED_CONFLICTS") {
		t.Fatalf("commit with markers = %d %s", code, stderr)
	}
	// The lockfile hint works as printed: it settles that file and nothing else.
	cliFile(t, root, "apps/hr-portal/notes.txt", "my uncommitted note\n")
	lockHint := strings.Fields(strings.TrimPrefix(hints[1], "hint: lockfile conflict: take one side, then regenerate it:  "))
	if lockHint[0] != "clade" {
		t.Fatalf("hint = %v", lockHint)
	}
	dry, _, _ := run(append(lockHint[1:], "--dry-run")...)
	if dry != 4 || !strings.Contains(readCLIFile(t, root, "apps/hr-portal/package-lock.json"), "<<<<<<<") {
		t.Fatalf("dry run = %d", dry)
	}
	step("update-settle", 4, lockHint[1:]...)
	if got := readCLIFile(t, root, "apps/hr-portal/package-lock.json"); got != "1\nTHEIRS\n3\n" {
		t.Fatalf("lockfile = %q", got)
	}
	if !strings.Contains(readCLIFile(t, root, "apps/hr-portal/vite.config.ts"), "<<<<<<< main") || readCLIFile(t, root, "apps/hr-portal/notes.txt") != "my uncommitted note\n" {
		t.Fatal("settling the lockfile touched other files")
	}
	if _, out, _ := run("status", "apps/hr-portal"); !strings.Contains(out, "unresolved:\n  vite.config.ts\n") || strings.Contains(out, "package-lock.json\n  vite") {
		t.Fatalf("status after settling = %s", out)
	}
	step("update-settle-last", 0, "update", "apps/hr-portal", "--keep-own", "vite.config.ts")
	if got := readCLIFile(t, root, "apps/hr-portal/vite.config.ts"); got != "a\nMINE\nc\n" {
		t.Fatalf("vite = %q", got)
	}
	cliFile(t, root, "apps/hr-portal/vite.config.ts", "a\nBOTH\nc\n")
	if _, out, stderr := run("status", "apps/hr-portal"); !strings.Contains(stderr, "all conflicts resolved; finish with: clade commit apps/hr-portal -m 'Update from templates/react'") || strings.Contains(out, "unresolved") {
		t.Fatalf("status = %s%s", out, stderr)
	}
	out, _ = step("commit-update", 0, "commit", "apps/hr-portal", "-m", "Update from templates/react")
	if !strings.Contains(out, "updated from: templates/react (") || strings.Contains(out, "merged:") {
		t.Fatalf("commit = %s", out)
	}
	if _, out, _ := run("log", "apps/hr-portal", "--limit", "1", "--full"); !strings.Contains(out, "op: update   updated from: templates/react@") {
		t.Fatalf("log = %s", out)
	}
	if code, out, _ := run("update", "apps/hr-portal"); code != 0 || !strings.HasPrefix(out, "already up to date: templates/react (") || !strings.HasSuffix(out, ") is in apps/hr-portal\n") {
		t.Fatalf("second update = %d %s", code, out)
	}
	if _, out, _ := run("forks", "templates/react", "--missing", "HEAD", "--all"); !strings.Contains(out, "has it") {
		t.Fatalf("missing = %s", out)
	}
}

func TestUpdateTakeUpstreamAndCleanOutput(t *testing.T) {
	t.Parallel()
	root, run := updateFixture(t)
	cliFile(t, root, "templates/react/extra.txt", "extra\n")
	if code, _, stderr := run("commit", "templates/react", "-m", "More"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr := run("update", "apps/hr-portal", "--take-upstream", "package-lock.json", "--keep-own", "vite.config.ts")
	if code != 0 || stderr != "" {
		t.Fatalf("update = %d %q %q", code, out, stderr)
	}
	for _, want := range []string{"updated apps/hr-portal from templates/react (", "): new head ", "kept (owned): src/theme.css\n", "taken (upstream): package-lock.json\n",
		"kept (own): vite.config.ts\n", "template changes (3):\n", "  More\n", "files changed (", "  A extra.txt (+1 -0)"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	golden(t, "update-clean", strings.ReplaceAll(out, root, "<ROOT>"))
	if got := readCLIFile(t, root, "apps/hr-portal/package-lock.json"); got != "1\nTHEIRS\n3\n" {
		t.Fatalf("lock = %q", got)
	}
	if got := readCLIFile(t, root, "apps/hr-portal/vite.config.ts"); got != "a\nMINE\nc\n" {
		t.Fatalf("vite = %q", got)
	}
}

func readCLIFile(t *testing.T, root, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestUpdateSkipAndForks(t *testing.T) {
	t.Parallel()
	root, run := updateFixture(t)
	cliFile(t, root, "apps/hr-portal/wip.txt", "wip\n") // a skip doesn't need a clean workspace
	if code, _, stderr := run("update", "apps/hr-portal", "--skip"); code != 1 || !strings.Contains(stderr, "error: INVALID_ARGUMENT: --skip needs a reason (-m)") {
		t.Fatalf("skip without reason = %d %s", code, stderr)
	}
	if code, out, _ := run("update", "apps/hr-portal", "--skip", "-m", "uses webpack, not Vite", "--dry-run"); code != 0 || !strings.HasPrefix(out, "dry run: would skip the update of apps/hr-portal from templates/react (") {
		t.Fatalf("dry skip = %d %s", code, out)
	}
	code, out, stderr := run("update", "apps/hr-portal", "--skip", "-m", "uses webpack, not Vite")
	if code != 0 || stderr != "" || !strings.HasPrefix(out, "skipped the update of apps/hr-portal from templates/react (") || !strings.Contains(out, "reason: uses webpack, not Vite\n") ||
		!strings.Contains(out, "template changes (2):") {
		t.Fatalf("skip = %d %q %q", code, out, stderr)
	}
	if got := readCLIFile(t, root, "apps/hr-portal/vite.config.ts"); got != "a\nMINE\nc\n" {
		t.Fatalf("a skip changed a file: %q", got)
	}
	_, out, _ = run("log", "apps/hr-portal", "--limit", "1", "--full")
	if !strings.Contains(out, "op: update-skip   updated from: templates/react@") || !strings.Contains(out, "    uses webpack, not Vite\n") {
		t.Fatalf("log = %s", out)
	}
	if code, out, _ := run("update", "apps/hr-portal"); code != 4 && code != 1 {
		// The workspace is still dirty (wip.txt), which refuses before it says up to date.
		t.Fatalf("update with dirty workspace = %d %s", code, out)
	}
	if code, _, stderr := run("commit", "apps/hr-portal", "-m", "wip"); code != 0 {
		t.Fatal(stderr)
	}
	if code, out, _ := run("update", "apps/hr-portal"); code != 0 || !strings.HasPrefix(out, "already up to date:") {
		t.Fatalf("update after skip = %d %s", code, out)
	}
	_, out, _ = run("forks", "templates/react", "--missing", "HEAD")
	if !strings.Contains(out, `skipped 2026-12-10 by agent:builder-7: "uses webpack, not Vite"`) || !strings.HasSuffix(out, "1 of 1 fork doesn't have ") && !strings.Contains(out, "1 of 1 fork doesn't have") {
		t.Fatalf("missing = %s", out)
	}
	if _, out, _ := run("forks", "templates/react", "--behind"); !strings.HasPrefix(out, "PROJECT") || !strings.HasSuffix(out, "0 forks\n") {
		t.Fatalf("behind = %s", out)
	}
}

func TestUpdateErrors(t *testing.T) {
	t.Parallel()
	root, run := updateFixture(t)
	if code, out, stderr := run("update", "templates/react"); code != 1 || out != "" ||
		stderr != "error: NO_UPSTREAM: templates/react has no upstream\nhint: templates/react wasn't forked from anything, so it has nothing to update from. To merge a branch, use `clade merge`.\n" {
		t.Fatalf("no upstream = %d %q %q", code, out, stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal", "--rev", "deadbeefdeadbeef"); code != 1 || !strings.HasPrefix(stderr, "error: REVISION_NOT_FOUND: revision deadbeefdeadbeef is not on templates/react\n") {
		t.Fatalf("--rev = %d %s", code, stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal", "--take-upstream", "vite.config.ts", "--keep-own", "vite.config.ts"); code != 1 || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT: vite.config.ts is given to both") {
		t.Fatalf("both = %d %s", code, stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal", "--keep-own", "nothing.txt"); code != 1 || !strings.HasPrefix(stderr, "error: PATH_NOT_FOUND: nothing.txt is in neither apps/hr-portal nor templates/react\n") {
		t.Fatalf("path = %d %s", code, stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal", "--expected-head", strings.Repeat("a", 40)); code != 3 || !strings.Contains(stderr, "HEAD_MOVED") {
		t.Fatalf("expected head = %d %s", code, stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal", "-m", "x\n\nClade-Op: merge"); code != 1 || !strings.Contains(stderr, "INVALID_ARGUMENT") {
		t.Fatalf("trailer = %d %s", code, stderr)
	}
	cliFile(t, root, "apps/hr-portal/.clade-own", "src/theme.css\nbad[\n")
	if code, _, stderr := run("commit", "apps/hr-portal", "-m", "Break the own file"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal"); code != 1 || !strings.HasPrefix(stderr, "error: INVALID_OWN_FILE: apps/hr-portal/.clade-own line 2: unterminated [ in the pattern\n") ||
		!strings.Contains(stderr, "hint: Fix line 2 of apps/hr-portal/.clade-own, commit it, then run the update again.\n") {
		t.Fatalf("own file = %d %s", code, stderr)
	}
	if code, _, stderr := run("update", "apps/hr-portal", "--json", "--take-upstream", "../x"); code != 1 || !strings.Contains(stderr, `"code":"INVALID_PATH"`) {
		t.Fatalf("json error = %d %s", code, stderr)
	}
	if code, _, stderr := run("update"); code != 2 || !strings.Contains(stderr, "usage:") {
		t.Fatalf("usage = %d %s", code, stderr)
	}
	if code, _, stderr := runCLI(context.Background(), []string{"update", "apps/hr-portal"}, map[string]string{"CLADE_ROOT": root}); code != 1 || !strings.Contains(stderr, "ACTOR_REQUIRED") {
		t.Fatalf("actor = %d %s", code, stderr)
	}
}

func TestUpdateManyChangesAndLockfileOnBranch(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	ok := func(args ...string) {
		t.Helper()
		if code, out, stderr := run(args...); code != 0 {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
	}
	cliFile(t, root, "templates/react/go.sum", "1\n2\n3\n")
	ok("create", "templates/react", "--adopt", "-m", "Template")
	ok("fork", "templates/react", "apps/a")
	ok("branch", "create", "apps/a", "feat")
	cliFile(t, root, ".store/branches/apps/a/_b/feat/go.sum", "1\nMINE\n3\n")
	ok("commit", "apps/a", "-b", "feat", "-m", "Mine")
	for i := 1; i <= 12; i++ {
		cliFile(t, root, "templates/react/go.sum", fmt.Sprintf("1\nTHEIRS %d\n3\n", i))
		ok("commit", "templates/react", "-m", fmt.Sprintf("Change %d", i))
	}
	code, out, stderr := run("update", "apps/a", "-b", "feat", "--rev", "HEAD~1")
	if code != 4 {
		t.Fatalf("update = %d %s %s", code, out, stderr)
	}
	if !strings.Contains(out, "CONFLICT updating apps/a@feat from templates/react (") || !strings.Contains(out, "template changes (11):\n") || !strings.Contains(out, "  … and 1 more\n") ||
		strings.Count(out, "\n  ") < 12 {
		t.Fatalf("stdout = %s", out)
	}
	for _, want := range []string{
		"hint: lockfile conflict: take one side, then regenerate it:  clade update apps/a -b feat --rev HEAD~1 --take-upstream go.sum\n",
		"hint: resolve the markers, then:      clade commit apps/a -b feat -m 'Update from templates/react'\n",
		"hint: to abort:                       clade restore apps/a -b feat --rev HEAD --discard\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if _, out, _ := run("forks", "templates/react"); !strings.Contains(out, "follows") {
		t.Fatalf("a branch conflict is not main updating: %s", out)
	}
	// The hint, with its -b and --rev, works as printed.
	code, out, stderr = run("update", "apps/a", "-b", "feat", "--rev", "HEAD~1", "--take-upstream", "go.sum")
	if code != 0 || !strings.Contains(out, "taken (upstream): go.sum\n") || !strings.Contains(out, "all conflicts resolved\n") ||
		!strings.Contains(stderr, "hint: finish with: clade commit apps/a -b feat -m 'Update from templates/react'\n") {
		t.Fatalf("hint = %d %s %s", code, out, stderr)
	}
	if code, _, stderr := run("restore", "apps/a", "-b", "feat", "--rev", "HEAD", "--discard"); code != 0 {
		t.Fatal(stderr)
	}
	// With the path named, the same update goes through without markers.
	code, out, stderr = run("update", "apps/a", "-b", "feat", "--take-upstream", "go.sum")
	if code != 0 || !strings.Contains(out, "taken (upstream): go.sum\n") || !strings.Contains(out, "template changes (12):\n") || !strings.Contains(out, "  … and 2 more\n") {
		t.Fatalf("take-upstream = %d %s %s", code, out, stderr)
	}
}

func TestUpdateJSON(t *testing.T) {
	t.Parallel()
	root, run := updateFixture(t)
	code, out, stderr := run("--json", "update", "apps/hr-portal")
	if code != 4 {
		t.Fatalf("update = %d %s %s", code, out, stderr)
	}
	golden(t, "json/update-conflict", strings.ReplaceAll(out, root, "<ROOT>"))
	golden(t, "json/update-conflict-stderr", stderr)
	obj := jsonLines(t, out)[0]
	source := obj["source"].(map[string]any)
	if obj["outcome"] != "conflict" || obj["from"] != "templates/react" || obj["into"] != "main" || source["project"] != "templates/react" || source["branch"] != "main" ||
		source["commit"] != obj["from_commit"] || len(obj["merge_base"].(string)) != 40 || !reflect.DeepEqual(obj["kept_owned"], []any{"src/theme.css"}) ||
		!reflect.DeepEqual(obj["taken_upstream"], []any{}) || !reflect.DeepEqual(obj["kept_own"], []any{}) || obj["workspace"] == nil || len(obj["conflicts"].([]any)) != 2 {
		t.Fatalf("update json = %v", obj)
	}
	changes := obj["upstream_changes"].([]any)
	if len(changes) != 2 || changes[0].(map[string]any)["subject"] != "Bump vite to 6.0.3" || len(changes[0].(map[string]any)["sha"].(string)) != 40 || obj["upstream_changes_omitted"] != nil {
		t.Fatalf("upstream_changes = %v", changes)
	}
	errObj := jsonLines(t, stderr)[0]["error"].(map[string]any)
	if errObj["code"] != "MERGE_CONFLICT" || errObj["exit_code"] != float64(4) {
		t.Fatalf("error = %v", errObj)
	}
	hints := errObj["hints"].([]any)
	if last := hints[len(hints)-1].(map[string]any); !reflect.DeepEqual(last["argv"], []any{"clade", "restore", "apps/hr-portal", "--rev", "HEAD", "--discard"}) {
		t.Fatalf("hints = %v", hints)
	}
	status := jsonLines(t, mustRun(t, run, "--json", "status", "apps/hr-portal"))[0]
	merging := status["merging"].(map[string]any)
	if merging["op"] != "update" || !reflect.DeepEqual(merging["source"], map[string]any{"project": "templates/react", "branch": "main"}) || merging["from"] != "templates/react" {
		t.Fatalf("status = %v", status)
	}
	if code, out, _ := run("--json", "update", "apps/hr-portal"); code != 1 || out != "" {
		t.Fatalf("second update = %d %q", code, out)
	}
	if _, _, stderr := run("--json", "update", "apps/hr-portal"); !strings.Contains(stderr, `"code":"MERGE_IN_PROGRESS"`) || !strings.Contains(stderr, `"op":"update"`) || !strings.Contains(stderr, "an update from templates/react is in progress since 2026-12-10T16:02:11Z, started by agent:builder-7") {
		t.Fatalf("in progress = %s", stderr)
	}
	// Settling paths of the update in progress.
	code, out, stderr = run("--json", "update", "apps/hr-portal", "--take-upstream", "package-lock.json")
	if code != 4 {
		t.Fatalf("settle = %d %s %s", code, out, stderr)
	}
	golden(t, "json/update-settle", strings.ReplaceAll(out, root, "<ROOT>"))
	golden(t, "json/update-settle-stderr", stderr)
	settle := jsonLines(t, out)[0]
	if settle["outcome"] != "conflict" || !reflect.DeepEqual(settle["taken_upstream"], []any{"package-lock.json"}) || len(settle["conflicts"].([]any)) != 1 ||
		settle["conflicts"].([]any)[0].(map[string]any)["path"] != "vite.config.ts" || settle["head"] != settle["previous"] || settle["from"] != "templates/react" {
		t.Fatalf("settle json = %v", settle)
	}
	code, out, stderr = run("--json", "update", "apps/hr-portal", "--take-upstream", "vite.config.ts")
	if code != 0 || stderr != "" {
		t.Fatalf("settle last = %d %s %s", code, out, stderr)
	}
	golden(t, "json/update-settled", strings.ReplaceAll(out, root, "<ROOT>"))
	if settled := jsonLines(t, out)[0]; settled["outcome"] != "resolved" || settled["conflicts"] != nil || !reflect.DeepEqual(settled["taken_upstream"], []any{"vite.config.ts"}) {
		t.Fatalf("settled json = %v", settled)
	}
	if code, _, stderr := run("restore", "apps/hr-portal", "--rev", "HEAD", "--discard"); code != 0 {
		t.Fatal(stderr)
	}
	skip := jsonLines(t, mustRun(t, run, "--json", "update", "apps/hr-portal", "--skip", "-m", "not for us"))[0]
	if skip["outcome"] != "skipped" || skip["head"] == skip["previous"] || skip["source"] == nil {
		t.Fatalf("skip = %v", skip)
	}
	upToDate := jsonLines(t, mustRun(t, run, "--json", "update", "apps/hr-portal"))[0]
	if upToDate["outcome"] != "up_to_date" || upToDate["head"] != skip["head"] {
		t.Fatalf("up to date = %v", upToDate)
	}
}
