package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// jsonLines parses every line of out as a JSON object carrying schema 1.
func jsonLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var objects []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" && out == "" {
			break
		}
		var object map[string]any
		if err := json.Unmarshal([]byte(line), &object); err != nil {
			t.Fatalf("not a JSON object: %q: %v", line, err)
		}
		if object["schema"] != float64(1) {
			t.Fatalf("schema missing: %q", line)
		}
		objects = append(objects, object)
	}
	return objects
}

// TestJSONEveryCommand runs each command with --json and keeps its output as
// a golden file. It fails when a command in the table is not covered, so a
// new command can't ship without JSON output.
func TestJSONEveryCommand(t *testing.T) {
	root, run := projectCLIWith(t, &engine.RemoteTestHooks{RemoteHooks: git.RemoteHooks{AllowFile: true}}, nil)
	covered := map[string]bool{"help": true}
	check := func(name string, wantCode int, args ...string) []map[string]any {
		t.Helper()
		code, out, stderr := run(append([]string{"--json"}, args...)...)
		if code != wantCode {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
		for _, cmd := range commandTable() {
			if args[0] == cmd.name || len(args) > 1 && args[0]+" "+args[1] == cmd.name || len(args) > 2 && args[0]+" "+args[1]+" "+args[2] == cmd.name {
				covered[cmd.name] = true
			}
		}
		objects := jsonLines(t, out)
		golden(t, "json/"+name, strings.ReplaceAll(out, root, "<ROOT>"))
		if stderr != "" {
			jsonLines(t, stderr)
			golden(t, "json/"+name+"-stderr", strings.ReplaceAll(stderr, root, "<ROOT>"))
		}
		return objects
	}
	p := "apps/sales-dash"
	cliFile(t, root, p+"/src/App.tsx", "one\ntwo\nthree\n")
	cliFile(t, root, p+"/assets/logo.bin", "\x89PNG\x00\x01\x02")
	check("create", 0, "create", p, "--adopt", "-m", "Track sales dashboard")
	check("fork", 0, "fork", p, "templates/sales")
	check("list-page", 0, "list", "--limit", "1")
	check("list", 0, "list")
	cliFile(t, root, p+"/src/App.tsx", "one\nTWO\nthree\n")
	check("status-dirty", 0, "status", p)
	check("restore-dirty", 1, "restore", p, "--rev", "HEAD")
	check("commit", 0, "commit", p, "-m", "Shout two", "--meta", "ticket=WB-12")
	check("commit-nothing", 0, "commit", p, "-m", "Again")
	check("log", 0, "log", p, "--stat")
	check("log-page", 0, "log", p, "--limit", "1")
	check("diff", 0, "diff", p, "--from", "HEAD~1", "--to", "HEAD", "--patch")
	check("cat", 0, "cat", p, "src/App.tsx", "--max-bytes", "4")
	check("cat-binary-notice", 0, "cat", p, "assets/logo.bin")
	binary := check("cat-binary", 0, "cat", p, "assets/logo.bin", "--binary")
	if content, _ := base64.StdEncoding.DecodeString(binary[0]["content"].(string)); string(content) != "\x89PNG\x00\x01\x02" {
		t.Fatalf("binary content = %q", content)
	}
	check("ls", 0, "ls", p, "-r")
	check("ls-page", 0, "ls", p, "--limit", "1")
	check("restore-dry-run", 0, "restore", p, "--rev", "HEAD~1", "--dry-run")
	check("restore", 0, "restore", p, "--rev", "HEAD~1", "-m", "Undo shout")
	check("branch-create", 0, "branch", "create", p, "region-filter", "--meta", "reason=filter")
	cliFile(t, root, filepath.Join(".store", "branches", p, "_b", "region-filter", "src/App.tsx"), "one\nREGION\nthree\n")
	if code, _, stderr := run("commit", p, "-b", "region-filter", "-m", "Region"); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, p+"/src/App.tsx", "one\nHUMAN\nthree\n")
	if code, _, stderr := run("commit", p, "-m", "Human"); code != 0 {
		t.Fatal(stderr)
	}
	check("branch-list", 0, "branch", "list", p)
	check("merge-dry-run", 4, "merge", p, "region-filter", "--dry-run")
	conflict := check("merge-conflict", 4, "merge", p, "region-filter")
	if conflict[0]["outcome"] != "conflict" {
		t.Fatalf("merge outcome = %v", conflict[0]["outcome"])
	}
	status := check("status-merging", 0, "status", p)
	hints, _ := status[0]["hints"].([]any)
	if len(hints) != 2 || !reflect.DeepEqual(hints[1].(map[string]any)["argv"], []any{"clade", "restore", p, "--rev", "HEAD", "--discard"}) {
		t.Fatalf("status hints = %v", status[0]["hints"])
	}
	check("info", 0, "info", p)
	cliFile(t, root, p+"/src/App.tsx", "one\nHUMAN+REGION\nthree\n")
	check("commit-merge", 0, "commit", p, "-m", "Merge region-filter into main")
	check("merge-up-to-date", 0, "merge", p, "region-filter")
	check("branch-delete", 0, "branch", "delete", p, "region-filter", "--confirm", "region-filter")
	check("delete", 0, "delete", "templates/sales", "--confirm", "templates/sales")
	check("deleted", 0, "deleted")
	check("undelete", 0, "undelete", "templates/sales")
	check("version", 0, "version")
	check("verify", 0, "verify")
	// templates/sales is a fork of p, taken before p's later commits.
	forks := check("forks", 0, "forks", p)
	if len(forks) != 1 || forks[0]["project"] != "templates/sales" || forks[0]["state"] != "follows" || forks[0]["behind"].(float64) < 1 {
		t.Fatalf("forks = %v", forks)
	}
	check("forks-missing-head", 0, "forks", p, "--missing", "HEAD")
	check("forks-templates-store", 0, "forks", "--templates")
	// update: templates/sales takes p's later commits; a second run has nothing to do.
	check("update-dry-run", 0, "update", "templates/sales", "--dry-run")
	updated := check("update", 0, "update", "templates/sales")
	if updated[0]["outcome"] != "merged" || updated[0]["source"].(map[string]any)["project"] != p {
		t.Fatalf("update = %v", updated[0])
	}
	check("update-up-to-date", 0, "update", "templates/sales")
	check("update-skip-up-to-date", 0, "update", "templates/sales", "--skip", "-m", "nothing to skip")
	// emancipate and rejoin (spec 23): each a no-op the second time.
	emancipated := check("emancipate", 0, "emancipate", "templates/sales", "-m", "full redesign")
	if emancipated[0]["outcome"] != "emancipated" || emancipated[0]["reason"] != "full redesign" || emancipated[0]["parent"].(map[string]any)["project"] != p {
		t.Fatalf("emancipate = %v", emancipated[0])
	}
	check("emancipate-already", 0, "emancipate", "templates/sales", "-m", "another reason")
	check("rejoin", 0, "rejoin", "templates/sales")
	check("rejoin-already", 0, "rejoin", "templates/sales")

	// Sizes and durations of maintenance vary, so check its shape only.
	code, out, stderr := run("--json", "maintain")
	maintain := jsonLines(t, out)
	if code != 0 || stderr != "" || len(maintain) != 1 || maintain[0]["mode"] != "default" || maintain[0]["after"] == nil {
		t.Fatalf("maintain = %d, %q, %q", code, out, stderr)
	}
	if maintain[0]["lineage_refreshed"] == nil {
		t.Fatalf("maintain lineage_refreshed missing: %q", out)
	}
	if maintain[0]["snapshots_removed"] != float64(0) {
		t.Fatalf("maintain snapshots_removed = %v", maintain[0]["snapshots_removed"])
	}
	if maintain[0]["snapshot_bytes_removed"] != float64(0) {
		t.Fatalf("maintain snapshot_bytes_removed = %v", maintain[0]["snapshot_bytes_removed"])
	}
	if maintain[0]["rollouts_removed"] != float64(0) {
		t.Fatalf("maintain rollouts_removed = %v", maintain[0]["rollouts_removed"])
	}
	covered["maintain"] = true
	// Object and byte counts depend on the git version, so check stats' shape only.
	code, out, stderr = run("--json", "stats")
	stats := jsonLines(t, out)
	if code != 0 || stderr != "" || len(stats) != 1 || stats[0]["projects"] != float64(2) || stats[0]["deleted_branches"] != float64(1) || stats[0]["objects"].(map[string]any)["loose"] == nil || stats[0]["workspace_files"] == nil {
		t.Fatalf("stats = %d, %q, %q", code, out, stderr)
	}
	covered["stats"] = true
	code, out, stderr = runCLI(context.Background(), []string{"--json", "--root", filepath.Join(t.TempDir(), "s"), "init"}, nil)
	if init := jsonLines(t, out); code != 0 || stderr != "" || !reflect.DeepEqual(init[0]["patterns"], []any{"apps/*/"}) {
		t.Fatalf("init = %d, %q, %q", code, out, stderr)
	}
	covered["init"] = true
	// The export target is outside the store, so check the shape only.
	code, out, stderr = run("--json", "export", p, "--to", filepath.Join(t.TempDir(), "out"))
	if export := jsonLines(t, out); code != 0 || stderr != "" || len(export) != 1 || export[0]["project"] != p || export[0]["files"] != float64(2) || export[0]["format"] != "dir" {
		t.Fatalf("export = %d, %q, %q", code, out, stderr)
	}
	covered["export"] = true
	// The clone folder is outside the store, and clone needs git-remote-clade:
	// build the binary and link it, then check the shape only.
	testHelperDir = builtHelperDir(t)
	defer func() { testHelperDir = "" }()
	cloneDir := filepath.Join(t.TempDir(), "work")
	code, out, stderr = run("--json", "clone", p, cloneDir)
	if clone := jsonLines(t, out); code != 0 || stderr != "" || len(clone) != 1 || clone[0]["project"] != p || clone[0]["dir"] != cloneDir ||
		clone[0]["branch"] != "main" || clone[0]["origin"] != "clade::"+p || clone[0]["actor"] != "agent:builder-7" || clone[0]["upstream"] != nil {
		t.Fatalf("clone = %d, %q, %q", code, out, stderr)
	}
	code, out, stderr = run("--json", "clone", "templates/sales", filepath.Join(t.TempDir(), "up"), "-b", "main")
	if clone := jsonLines(t, out); code != 0 || stderr != "" || clone[0]["upstream"] != "clade::"+p {
		t.Fatalf("clone of the fork = %d, %q, %q", code, out, stderr)
	}
	code, out, stderr = run("--json", "clone", p, cloneDir)
	if code != 1 || out != "" || !strings.Contains(stderr, `"code":"CLONE_TARGET_EXISTS"`) {
		t.Fatalf("clone onto a used folder = %d, %q, %q", code, out, stderr)
	}
	covered["clone"] = true
	// The remote is a temporary folder outside the store, so check the shape only.
	remote := t.TempDir()
	plainGit(t, remote, "init", "--bare", "-q")
	code, out, stderr = run("--json", "push", p, "--remote", "file://"+remote)
	if push := jsonLines(t, out); code != 0 || stderr != "" || len(push) != 1 || push[0]["project"] != p || push[0]["outcome"] != "pushed" || push[0]["remote"] != "file://"+remote ||
		push[0]["previous_remote_head"] != nil || push[0]["commits_sent"] == nil || push[0]["actor"] != "agent:builder-7" {
		t.Fatalf("push = %d, %q, %q", code, out, stderr)
	}
	covered["push"] = true
	check("ref", 0, "ref", p)
	check("ref-git-dir", 0, "ref", "--git-dir")

	// The feed's times are the clock of git's reflog, so they are masked.
	code, out, stderr = run("--json", "changes")
	fresh := jsonLines(t, out)
	if code != 0 || stderr != "" || len(fresh) != 1 || len(fresh[0]["cursor"].(string)) != 64 || fresh[0]["omitted"] != nil {
		t.Fatalf("changes = %d, %q, %q", code, out, stderr)
	}
	cliFile(t, root, p+"/src/App.tsx", "one\nFEED\nthree\n")
	if code, _, stderr := run("commit", p, "-m", "Feed"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := run("create", "apps/feed-new"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr = run("--json", "changes", "--since", fresh[0]["cursor"].(string), "--all-branches")
	feed := jsonLines(t, out)
	if code != 0 || stderr != "" || len(feed) != 3 || len(feed[0]["updates"].([]any)) != 1 || len(feed[1]["updates"].([]any)) != 1 {
		t.Fatalf("changes --since = %d, %q, %q", code, out, stderr)
	}
	ops := map[any]bool{feed[0]["op"]: true, feed[1]["op"]: true}
	if !ops["commit"] || !ops["create"] {
		t.Fatalf("ops = %v", ops)
	}
	golden(t, "json/changes", sortedFeed(strings.ReplaceAll(timeField.ReplaceAllString(out, `"time":"<TIME>"`), root, "<ROOT>")))
	covered["changes"] = true

	// update --all-forks-of is a form of update with its own output. templates/sales
	// lacks p's Feed commit; the record's file name is the clock's, so it is masked.
	for _, step := range []struct {
		name string
		args []string
	}{{"rollout-form-dry-run", []string{"--dry-run"}}, {"rollout-form", nil}} {
		args := append([]string{"--json", "update", "--all-forks-of", p, "--jobs", "1"}, step.args...)
		code, out, stderr := run(args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v = %d, %q, %q", args, code, out, stderr)
		}
		objects := jsonLines(t, out)
		if len(objects) != 2 || objects[0]["project"] != "templates/sales" || objects[1]["summary"] == nil {
			t.Fatalf("%v = %q", args, out)
		}
		golden(t, "json/"+step.name, recordPattern.ReplaceAllString(strings.ReplaceAll(out, root, "<ROOT>"), "/<TIME>.json"))
	}

	// serve token: the secret is random and the times are the clock's, so the
	// output is masked. serve itself is long-running, so its JSON is its
	// events on stderr; the part that ends is its startup refusal.
	code, out, stderr = run("--json", "serve", "token", "add", "ci", "--actor", "system:ci", "--project", "apps/*", "--read-only", "--expires", "2999-01-01")
	add := jsonLines(t, out)
	secret, _ := add[0]["token"].(string)
	if code != 0 || stderr != "" || len(add) != 1 || !strings.HasPrefix(secret, "clade_") || add[0]["id"] != "ci" || add[0]["actor"] != "system:ci" || add[0]["write"] != false {
		t.Fatalf("serve token add = %d, %q, %q", code, out, stderr)
	}
	golden(t, "json/serve-token-add", timeField.ReplaceAllString(strings.ReplaceAll(out, secret, "<TOKEN>"), `"time":"<TIME>"`))
	covered["serve token add"] = true
	code, out, stderr = run("--json", "serve", "token", "list")
	if list := jsonLines(t, out); code != 0 || stderr != "" || len(list) != 1 || list[0]["id"] != "ci" || strings.Contains(out, secret) || strings.Contains(out, "sha256") {
		t.Fatalf("serve token list = %d, %q, %q", code, out, stderr)
	}
	golden(t, "json/serve-token-list", timeField.ReplaceAllString(out, `"time":"<TIME>"`))
	covered["serve token list"] = true
	code, out, stderr = run("--json", "serve", "token", "remove", "ci")
	if removed := jsonLines(t, out); code != 0 || stderr != "" || removed[0]["id"] != "ci" || removed[0]["removed"] != true {
		t.Fatalf("serve token remove = %d, %q, %q", code, out, stderr)
	}
	golden(t, "json/serve-token-remove", out)
	covered["serve token remove"] = true
	code, out, stderr = run("--json", "serve", "--listen", "0.0.0.0:0")
	if code != 1 || out != "" || !strings.Contains(stderr, `"code":"INVALID_ARGUMENT"`) {
		t.Fatalf("serve on the network without TLS = %d, %q, %q", code, out, stderr)
	}
	covered["serve"] = true

	for _, cmd := range commandTable() {
		if !covered[cmd.name] {
			t.Errorf("no --json coverage for %s", cmd.name)
		}
	}
}

func TestJSONErrors(t *testing.T) {
	root, run := projectCLI(t)
	p := "apps/sales-dash"
	if code, _, stderr := run("create", p); code != 0 {
		t.Fatal(stderr)
	}
	errorObject := func(stderr string) map[string]any {
		t.Helper()
		lines := jsonLines(t, stderr)
		if len(lines) != 1 {
			t.Fatalf("stderr has %d objects: %q", len(lines), stderr)
		}
		object, _ := lines[0]["error"].(map[string]any)
		if object == nil {
			t.Fatalf("no error object: %q", stderr)
		}
		return object
	}

	// Usage errors, whether --json comes before or after the bad flag.
	for _, args := range [][]string{{"--json", "--bogus"}, {"--bogus", "--json"}, {"commit", p, "--json"}, {"--json", "nope"}} {
		code, out, stderr := run(args...)
		e := errorObject(stderr)
		if code != 2 || out != "" || e["code"] != "INVALID_ARGUMENT" || e["exit_code"] != float64(2) || e["usage"] == nil {
			t.Fatalf("%v = %d, %q, %v", args, code, out, e)
		}
	}
	code, _, stderr := run("commit", p, "--json")
	if hints := errorObject(stderr)["hints"].([]any); !reflect.DeepEqual(hints[len(hints)-1].(map[string]any)["argv"], []any{"clade", "help", "commit"}) {
		t.Fatalf("usage hint = %v (%d)", hints, code)
	}

	// --json=false and a later --json=false turn it off again.
	if code, _, stderr := run("--json", "info", "apps/none", "--json=false"); code != 1 || !strings.HasPrefix(stderr, "error: PROJECT_NOT_FOUND: ") {
		t.Fatalf("--json=false = %d, %q", code, stderr)
	}

	// Retryable errors carry their facts as fields, beside the detail lines.
	head := strings.Repeat("0", 40)
	code, out, stderr := run("--json", "commit", p, "-m", "x", "--allow-empty", "--expected-head", head)
	e := errorObject(stderr)
	if code != 3 || out != "" || e["code"] != "HEAD_MOVED" || e["retryable"] != true || e["expected"] != head || e["head"] == nil || len(e["details"].([]any)) != 2 {
		t.Fatalf("head moved = %d, %v", code, e)
	}
	if argv := e["hints"].([]any)[0].(map[string]any)["argv"].([]any); argv[1] != "diff" || argv[len(argv)-1] != e["head"] {
		t.Fatalf("head moved hint = %v", argv)
	}

	// The DIRTY_WORKSPACE example from the requirements: files and argv hints.
	cliFile(t, root, p+"/src/App.tsx", "one\n")
	code, _, stderr = run("--json", "restore", p, "--rev", "HEAD")
	e = errorObject(stderr)
	files := e["files"].([]any)
	if code != 1 || len(files) != 1 || files[0].(map[string]any)["path"] != "src/App.tsx" || files[0].(map[string]any)["added"] != float64(1) {
		t.Fatalf("dirty = %d, %v", code, e)
	}
	keep := e["hints"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(keep["argv"], []any{"clade", "commit", p, "-m", "<message>"}) || keep["text"] != "keep them:  clade commit "+p+" -m <message>" {
		t.Fatalf("keep hint = %v", keep)
	}

	// Help stays text; it documents the JSON format.
	if code, out, _ := run("--json", "help"); code != 0 || !strings.Contains(out, "--json") || strings.HasPrefix(out, "{") {
		t.Fatalf("help = %d, %q", code, out)
	}
}

func TestJSONNotes(t *testing.T) {
	var stderr bytes.Buffer
	out := output{stderr: &stderr, json: true}
	out.Note("automatic maintenance ran (%s)", "default")
	if stderr.String() != `{"schema":1,"note":"automatic maintenance ran (default)"}`+"\n" {
		t.Fatalf("note = %q", stderr.String())
	}
	stderr.Reset()
	out.quiet = true
	out.Note("hidden")
	if stderr.String() != "" {
		t.Fatalf("quiet note = %q", stderr.String())
	}
}

// builtHelperDir builds clade and puts a git-remote-clade link next to it.
func builtHelperDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "clade")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build clade: %v\n%s", err, output)
	}
	if err := os.Symlink(binary, filepath.Join(dir, engine.HelperName)); err != nil {
		t.Fatal(err)
	}
	return dir
}
