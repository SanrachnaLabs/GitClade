package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func exportCLI(t *testing.T) (string, func(...string) (int, string, string), string) {
	t.Helper()
	root, run := projectCLI(t)
	p := "apps/sales-dash"
	cliFile(t, root, p+"/src/App.tsx", "one\ntwo\n")
	cliFile(t, root, p+"/empty", "")
	cliFile(t, root, p+"/.gitattributes", "src export-ignore\n")
	cliFile(t, root, p+"/bin/run", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(root, p, "bin/run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := run("create", p, "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	return root, run, p
}

func TestExportCommand(t *testing.T) {
	root, run, p := exportCLI(t)
	_, info, _ := run("--json", "info", p)
	var head struct{ Head string }
	if err := json.Unmarshal([]byte(info), &head); err != nil || len(head.Head) != 40 {
		t.Fatalf("head: %q, %v", info, err)
	}
	// The workspace changes after the commit; the export must not see it.
	cliFile(t, root, p+"/src/App.tsx", "dirty\n")
	to := filepath.Join(t.TempDir(), "deploy", "sales-dash")

	code, stdout, stderr := run("export", p, "--to", to)
	want := "exported apps/sales-dash@main (" + head.Head + ") to " + to + "\n4 files, 36 B\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("export = %d, %q, %q; want %q", code, stdout, stderr, want)
	}
	if data, _ := os.ReadFile(filepath.Join(to, "src/App.tsx")); string(data) != "one\ntwo\n" {
		t.Fatalf("exported %q", data)
	}
	if info, err := os.Stat(filepath.Join(to, "bin/run")); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("executable bit: %v, %v", info, err)
	}

	// Existing target: an error, with a runnable-looking hint, and no change.
	code, stdout, stderr = run("export", p, "--to", to)
	if code != 1 || stdout != "" || stderr != "error: EXPORT_TARGET_EXISTS: "+to+" already exists and is not an empty directory\nhint: Choose a new path, or remove "+to+" first.\n" {
		t.Fatalf("existing target = %d, %q, %q", code, stdout, stderr)
	}
	code, _, stderr = run("--json", "export", p, "--to", to)
	if code != 1 || !strings.Contains(stderr, `"code":"EXPORT_TARGET_EXISTS"`) || !strings.Contains(stderr, `"path":`) {
		t.Fatalf("json existing target = %d, %q", code, stderr)
	}

	// Revisions and branches.
	if code, _, stderr := run("commit", p, "-m", "Dirty change"); code != 0 {
		t.Fatal(stderr)
	}
	code, stdout, stderr = run("export", p, "--rev", "HEAD~1", "--to", filepath.Join(filepath.Dir(to), "old"))
	if code != 0 || !strings.HasPrefix(stdout, "exported apps/sales-dash@main ("+head.Head+")") || stderr != "" {
		t.Fatalf("export --rev = %d, %q, %q", code, stdout, stderr)
	}
	code, _, stderr = run("export", p, "-b", "nope", "--to", filepath.Join(filepath.Dir(to), "nope"))
	if code != 1 || !strings.HasPrefix(stderr, "error: BRANCH_NOT_FOUND:") {
		t.Fatalf("missing branch = %d, %q", code, stderr)
	}
	code, _, stderr = run("export", "apps/none", "--to", filepath.Join(filepath.Dir(to), "none"))
	if code != 1 || !strings.HasPrefix(stderr, "error: PROJECT_NOT_FOUND:") {
		t.Fatalf("missing project = %d, %q", code, stderr)
	}
	code, _, stderr = run("export", p, "--rev", strings.Repeat("0", 40), "--to", filepath.Join(filepath.Dir(to), "zero"))
	if code != 1 || !strings.HasPrefix(stderr, "error: REVISION_NOT_FOUND:") {
		t.Fatalf("unknown revision = %d, %q", code, stderr)
	}
	if names, _ := os.ReadDir(filepath.Dir(to)); len(names) != 2 {
		t.Fatalf("failed exports wrote %v", names)
	}
}

func TestExportRefusesTargetInsideStore(t *testing.T) {
	root, run, p := exportCLI(t)
	for _, to := range []string{filepath.Join(root, p, "copy"), filepath.Join(root, ".store", "x"), root} {
		code, stdout, stderr := run("export", p, "--to", to)
		want := "error: INVALID_ARGUMENT: --to " + to + " is inside the store " + root + "\nhint: Export outside the store root, for example /tmp/sales-dash.\n"
		if code != 1 || stdout != "" || stderr != want {
			t.Fatalf("export --to %s = %d, %q, %q; want %q", to, code, stdout, stderr, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, p, "copy")); err == nil {
		t.Fatal("export wrote into the workspace")
	}
	code, _, stderr := run("--json", "export", p, "--to", filepath.Join(root, p, "copy"))
	if code != 1 || !strings.Contains(stderr, `"code":"INVALID_ARGUMENT"`) || !strings.Contains(stderr, "is inside the store") {
		t.Fatalf("json = %d, %q", code, stderr)
	}
}

func TestExportNeedsNoActorAndFlags(t *testing.T) {
	root, run, p := exportCLI(t)
	_ = run
	dir := t.TempDir()
	env := map[string]string{"CLADE_ROOT": root}
	code, stdout, stderr := runCLI(context.Background(), []string{"export", p, "--to", filepath.Join(dir, "a")}, env)
	if code != 0 || !strings.HasPrefix(stdout, "exported apps/sales-dash@main (") || stderr != "" {
		t.Fatalf("export without actor = %d, %q, %q", code, stdout, stderr)
	}
	for _, args := range [][]string{{"export", p}, {"export", "--to", "x"}, {"export", p, "--to", "x", "extra"}} {
		code, stdout, stderr := runCLI(context.Background(), args, env)
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT:") || !strings.Contains(stderr, "usage: clade export <project>") {
			t.Fatalf("%v = %d, %q, %q", args, code, stdout, stderr)
		}
	}
	for _, args := range [][]string{{"export", p, "--to", filepath.Join(dir, "z"), "--format", "zip"}, {"export", p, "--to", "-"}} {
		code, stdout, stderr := runCLI(context.Background(), args, env)
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT:") {
			t.Fatalf("%v = %d, %q, %q", args, code, stdout, stderr)
		}
	}
}

func TestExportArchivesAndStdout(t *testing.T) {
	_, run, p := exportCLI(t)
	dir := t.TempDir()
	read := func(archive string) map[string]string {
		files := map[string]string{}
		tr := tar.NewReader(strings.NewReader(archive))
		for {
			header, err := tr.Next()
			if err != nil {
				return files
			}
			var data bytes.Buffer
			if _, err := data.ReadFrom(tr); err != nil {
				t.Fatal(err)
			}
			if header.Typeflag == tar.TypeReg {
				files[header.Name] = data.String()
			}
		}
	}

	// stdout carries only the archive; the summary goes to stderr.
	code, stdout, stderr := run("export", p, "--format", "tar", "--to", "-")
	archive := stdout
	files := read(stdout)
	if code != 0 || files["src/App.tsx"] != "one\ntwo\n" || files["empty"] != "" || len(files) != 4 {
		t.Fatalf("stdout export = %d, %v", code, files)
	}
	if !strings.HasPrefix(stderr, "exported apps/sales-dash@main (") || !strings.HasSuffix(stderr, ") to stdout\n4 files, 36 B\n") {
		t.Fatalf("stderr summary = %q", stderr)
	}
	// -q hides notes only; the summary is the result.
	if code, _, stderr := run("-q", "export", p, "--format", "tgz", "--to", "-"); code != 0 || !strings.HasPrefix(stderr, "exported ") {
		t.Fatalf("quiet stdout export = %d, %q", code, stderr)
	}

	// --json cannot share stdout with an archive.
	code, stdout, stderr = run("--json", "export", p, "--format", "tar", "--to", "-")
	if code != 1 || stdout != "" || !strings.Contains(stderr, `"code":"INVALID_ARGUMENT"`) {
		t.Fatalf("--json --to - = %d, %q, %q", code, stdout, stderr)
	}
	code, stdout, stderr = run("export", p, "--format", "tar", "--to", "-", "--json")
	if code != 1 || stdout != "" || !strings.Contains(stderr, `"code":"INVALID_ARGUMENT"`) {
		t.Fatalf("--to - --json = %d, %q, %q", code, stdout, stderr)
	}

	// An archive file matches the stdout bytes and never overwrites.
	file := filepath.Join(dir, "a.tar")
	if code, _, stderr := run("export", p, "--format", "tar", "--to", file); code != 0 {
		t.Fatal(stderr)
	}
	if data, _ := os.ReadFile(file); string(data) != archive {
		t.Fatal("file archive differs from stdout archive")
	}
	code, _, stderr = run("export", p, "--format", "tar", "--to", file)
	if code != 1 || !strings.HasPrefix(stderr, "error: EXPORT_TARGET_EXISTS:") {
		t.Fatalf("overwrite = %d, %q", code, stderr)
	}
	if names, _ := os.ReadDir(dir); len(names) != 1 {
		t.Fatalf("directory has %v", names)
	}
}

func TestExportAndRefJSON(t *testing.T) {
	root, run, p := exportCLI(t)
	to := filepath.Join(t.TempDir(), "out.tgz")
	code, stdout, stderr := run("--json", "export", p, "--format", "tgz", "--to", to)
	objects := jsonLines(t, stdout)
	if code != 0 || stderr != "" || len(objects) != 1 {
		t.Fatalf("json export = %d, %q, %q", code, stdout, stderr)
	}
	o := objects[0]
	if o["project"] != p || o["branch"] != "main" || o["format"] != "tgz" || o["to"] != to || o["files"] != float64(4) || o["bytes"] != float64(36) || len(o["commit"].(string)) != 40 {
		t.Fatalf("export json = %v", o)
	}
	_, info, _ := run("--json", "info", p)
	var head struct{ Head string }
	_ = json.Unmarshal([]byte(info), &head)
	if o["commit"] != head.Head {
		t.Fatalf("commit %v, want %s", o["commit"], head.Head)
	}

	ref := "refs/heads/projects/apps/sales-dash/_b/main"
	code, stdout, stderr = run("ref", p)
	if code != 0 || stdout != ref+"\n" || stderr != "" {
		t.Fatalf("ref = %d, %q, %q", code, stdout, stderr)
	}
	code, stdout, _ = run("--json", "ref", p)
	r := jsonLines(t, stdout)[0]
	if code != 0 || r["project"] != p || r["branch"] != "main" || r["ref"] != ref || r["head"] != head.Head || len(r) != 5 {
		t.Fatalf("ref json = %v", r)
	}
	gitDir := filepath.Join(root, ".store", "repo.git")
	code, stdout, stderr = run("ref", "--git-dir")
	if code != 0 || stdout != gitDir+"\n" || stderr != "" {
		t.Fatalf("ref --git-dir = %d, %q, %q", code, stdout, stderr)
	}
	code, stdout, _ = run("--json", "ref", "--git-dir")
	g := jsonLines(t, stdout)[0]
	if code != 0 || g["git_dir"] != gitDir || len(g) != 2 {
		t.Fatalf("ref --git-dir json = %v", g)
	}
}

func TestRefCommand(t *testing.T) {
	root, run, p := exportCLI(t)
	if code, _, stderr := run("branch", "create", p, "agent/run-12"); code != 0 {
		t.Fatal(stderr)
	}
	code, stdout, stderr := run("ref", p, "-b", "agent/run-12")
	if code != 0 || stdout != "refs/heads/projects/apps/sales-dash/_b/agent/run-12\n" || stderr != "" {
		t.Fatalf("branch ref = %d, %q, %q", code, stdout, stderr)
	}
	for _, test := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"ref", "apps/none"}, 1, "error: PROJECT_NOT_FOUND:"},
		{[]string{"ref", p, "-b", "nope"}, 1, "error: BRANCH_NOT_FOUND:"},
		{[]string{"ref"}, 2, "error: INVALID_ARGUMENT: wrong number of arguments for ref\nusage: clade ref <project> [-b <branch>]\n          clade ref --git-dir\n"},
		{[]string{"ref", p, "extra"}, 2, "error: INVALID_ARGUMENT: wrong number of arguments for ref"},
		{[]string{"ref", "--git-dir", p}, 2, "error: INVALID_ARGUMENT: ref --git-dir takes no project or branch"},
		{[]string{"ref", "--git-dir", "-b", "main"}, 2, "error: INVALID_ARGUMENT: ref --git-dir takes no project or branch"},
	} {
		code, stdout, stderr := run(test.args...)
		if code != test.code || stdout != "" || !strings.HasPrefix(stderr, test.want) {
			t.Fatalf("%v = %d, %q, %q", test.args, code, stdout, stderr)
		}
	}
	// ref and --git-dir need no actor, only a store.
	env := map[string]string{"CLADE_ROOT": root}
	if code, _, stderr := runCLI(context.Background(), []string{"ref", p}, env); code != 0 || stderr != "" {
		t.Fatalf("ref without actor = %d, %q", code, stderr)
	}

	// The printed names work with plain git, as the help promises.
	_, gitDir, _ := run("ref", "--git-dir")
	_, ref, _ := run("ref", p)
	out, err := exec.Command("git", "--git-dir="+strings.TrimSpace(gitDir), "archive", strings.TrimSpace(ref)).Output()
	if err != nil {
		t.Fatal(err)
	}
	// git archive applies .gitattributes, so src/ is export-ignored here;
	// clade export is what keeps every tracked file.
	if !bytes.Contains(out, []byte("#!/bin/sh\n")) {
		t.Fatal("git archive of the ref lacks the project files")
	}
}
