package main

import (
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

func TestReadGoldenOutputs(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	cliFile(t, root, "templates/react/src/App.tsx", "old\nkeep\n")
	cliFile(t, root, "templates/react/doc", "documentation\n")
	cliFile(t, root, "templates/react/bin/run", "#!/bin/sh\necho ok\n")
	cliFile(t, root, "templates/react/binary", "\x00data")
	if err := os.Chmod(filepath.Join(root, "templates/react/bin/run"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"create", "templates/react", "--adopt", "-m", "Template root"}, {"fork", "templates/react", "apps/read"}} {
		if code, _, stderr := run(args...); code != 0 || stderr != "" {
			t.Fatalf("fixture %v: %d, %s", args, code, stderr)
		}
	}
	cliFile(t, root, "apps/read/src/App.tsx", "new\nkeep\nextra\n")
	cliFile(t, root, "apps/read/src/new.ts", "added\n")
	check := func(name string, args ...string) {
		t.Helper()
		code, out, stderr := run(args...)
		if code != 0 {
			t.Fatalf("%v: %d, %s", args, code, stderr)
		}
		golden(t, name, out)
		if name == "log-page" || name == "ls-page" || name == "cat-window" {
			golden(t, name+"-stderr", stderr)
		} else if stderr != "" {
			t.Fatalf("unexpected note for %v: %s", args, stderr)
		}
	}
	check("diff-workspace", "diff", "apps/read", "--actor=")
	check("diff-patch", "diff", "apps/read", "--patch")
	check("diff-context-zero", "diff", "apps/read", "--patch", "--context", "0", "--path", "src/App.tsx")
	if code, _, stderr := run("commit", "apps/read", "-m", "Tabs\tand 日本語\n\nA body line\nAnother body line", "--meta", "z=last", "--meta", "A=first", "--session="); code != 0 || stderr != "" {
		t.Fatalf("fixture commit: %d, %s", code, stderr)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"log", []string{"log", "apps/read", "--actor="}},
		{"log-full", []string{"log", "apps/read", "--full"}},
		{"log-stat", []string{"log", "apps/read", "--stat"}},
		{"log-full-stat", []string{"log", "apps/read", "--full", "--stat"}},
		{"log-path", []string{"log", "apps/read", "--path", "src", "--rev", "HEAD"}},
		{"log-page", []string{"log", "apps/read", "--rev", "HEAD", "--limit", "1", "--full", "--stat"}},
		{"diff-commits", []string{"diff", "apps/read", "--from", "HEAD~1", "--to", "HEAD"}},
		{"diff-clean", []string{"diff", "apps/read"}},
		{"cat", []string{"cat", "apps/read", "src/App.tsx"}},
		{"cat-window", []string{"cat", "apps/read", "src/App.tsx", "--offset", "4", "--max-bytes", "5"}},
		{"cat-binary", []string{"cat", "apps/read", "binary"}},
		{"ls-root", []string{"ls", "apps/read"}},
		{"ls-subdir", []string{"ls", "apps/read", "src"}},
		{"ls-long", []string{"ls", "apps/read", "-l"}},
		{"ls-recursive-long", []string{"ls", "apps/read", "-r", "-l"}},
		{"ls-file", []string{"ls", "apps/read", "src/App.tsx", "-l"}},
		{"ls-page", []string{"ls", "apps/read", "src", "--limit", "1", "--rev", "HEAD", "-l", "-r"}},
	} {
		check(tc.name, tc.args...)
	}
	code, out, stderr := run("cat", "apps/read", "binary", "--binary")
	if code != 0 || out != "\x00data" || stderr != "" {
		t.Fatalf("raw binary: %d, %q, %s", code, out, stderr)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"cat-directory", []string{"cat", "apps/read", "src"}},
		{"cat-missing", []string{"cat", "apps/read", "missing", "--rev", "HEAD~1"}},
		{"ls-missing", []string{"ls", "apps/read", "missing"}},
		{"diff-workspace-from", []string{"diff", "apps/read", "--from", "WORKSPACE"}},
	} {
		code, out, stderr := run(tc.args...)
		if code != 1 || out != "" {
			t.Fatalf("error %v: %d, %q, %s", tc.args, code, out, stderr)
		}
		golden(t, tc.name+"-stderr", stderr)
		if strings.Contains(stderr, "hint: clade ls ") {
			hint := strings.TrimSuffix(strings.Split(stderr, "hint: clade ")[1], "\n")
			if code, _, stderr := run(strings.Fields(hint)...); code != 0 {
				t.Fatalf("hint %q: %d, %s", hint, code, stderr)
			}
		}
	}
}

func TestReadCLIPagingAndQuiet(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	p := "apps/pages"
	cliFile(t, root, p+"/src/a", "one\n")
	if code, _, stderr := run("create", p, "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	for i := 0; i < 4; i++ {
		cliFile(t, root, p+"/src/"+fmt.Sprint(i), "entry\n")
		if code, _, stderr := run("commit", p, "-m", fmt.Sprint(i)); code != 0 {
			t.Fatal(stderr)
		}
	}
	for _, command := range []string{"log", "ls"} {
		args := []string{command, p, "--rev", "HEAD", "--limit", "2"}
		if command == "log" {
			args = append(args, "--path", "src", "--full", "--stat")
		} else {
			args = append(args, "src", "-r", "-l")
		}
		pages, records := 0, 0
		for {
			code, out, stderr := run(args...)
			if code != 0 {
				t.Fatalf("page %v: %d, %s", args, code, stderr)
			}
			if command == "log" {
				records += strings.Count(out, "commit ")
			} else {
				records += strings.Count(out, "\n")
			}
			pages++
			if stderr == "" {
				break
			}
			if !strings.Contains(stderr, "--rev HEAD") || !strings.Contains(stderr, "--limit 2") || (command == "log" && !strings.Contains(stderr, "--path src --limit 2 --full --stat")) {
				t.Fatalf("lost flags: %q", stderr)
			}
			next := strings.TrimSuffix(strings.Split(stderr, "next page: clade ")[1], "\n")
			args = strings.Fields(next)
			if pages > 3 {
				t.Fatal("paging did not end")
			}
		}
		if pages != 3 || records != 5 {
			t.Fatalf("%s: pages=%d records=%d", command, pages, records)
		}
		if code, _, stderr := run(command, p, "--limit", "1", "-q"); code != 0 || stderr != "" {
			t.Fatalf("quiet %s: %d, %q", command, code, stderr)
		}
	}
	if code, _, stderr := run("cat", p, "src/a", "--max-bytes", "1", "-q"); code != 0 || stderr != "" {
		t.Fatalf("quiet cat: %d, %q", code, stderr)
	}
	if code, _, stderr := run("create", "apps/empty-read"); code != 0 {
		t.Fatal(stderr)
	}
	if code, out, stderr := run("ls", "apps/empty-read"); code != 0 || out != "" || stderr != "" {
		t.Fatalf("empty ls: %d, %q, %q", code, out, stderr)
	}
}

func TestDiffTruncationCLI(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	p := "apps/budget-cli"
	if code, _, stderr := run("create", p); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, p+"/a-big", strings.Repeat("large\n", 300))
	cliFile(t, root, p+"/b-small", "small\n")
	code, out, stderr := run("diff", p, "--patch", "--max-bytes", "1024")
	if code != 0 {
		t.Fatal(stderr)
	}
	golden(t, "diff-truncated", out)
	golden(t, "diff-truncated-stderr", stderr)
	if code, _, stderr := run("diff", p, "--patch", "--max-bytes", "1024", "-q"); code != 0 || stderr != "" {
		t.Fatalf("quiet diff: %d, %q", code, stderr)
	}
	for i := 0; i < 22; i++ {
		cliFile(t, root, fmt.Sprintf("%s/large-%02d", p, i), strings.Repeat("large\n", 300))
	}
	code, _, stderr = run("diff", p, "--patch", "--max-bytes", "1024")
	if code != 0 || !strings.Contains(stderr, "and 3 more;") || strings.Contains(stderr, "large-19") {
		t.Fatalf("omission bound: %d, %q", code, stderr)
	}
}

func TestReadCLIValidationAndLocks(t *testing.T) {
	root, run := projectCLI(t)
	cliFile(t, root, "apps/errors/file", "content\n")
	if code, _, stderr := run("create", "apps/errors", "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	for _, tc := range []struct {
		args []string
		code int
		kind string
	}{
		{[]string{"log", "apps/errors", "--limit", "0"}, 1, "INVALID_ARGUMENT"},
		{[]string{"log", "apps/errors", "--limit", "201"}, 1, "INVALID_ARGUMENT"},
		{[]string{"log", "apps/errors", "--cursor", "bad!"}, 1, "INVALID_ARGUMENT"},
		{[]string{"log", "apps/errors", "--rev", "WORKSPACE"}, 1, "INVALID_REVISION"},
		{[]string{"diff", "apps/errors", "--context", "21"}, 1, "INVALID_ARGUMENT"},
		{[]string{"diff", "apps/errors", "--context", "-1"}, 1, "INVALID_ARGUMENT"},
		{[]string{"diff", "apps/errors", "--max-bytes", "1023"}, 1, "INVALID_ARGUMENT"},
		{[]string{"diff", "apps/errors", "--max-bytes", "1048577"}, 1, "INVALID_ARGUMENT"},
		{[]string{"cat", "apps/errors", "file", "--offset", "9"}, 1, "INVALID_ARGUMENT"},
		{[]string{"cat", "apps/errors", "file", "--offset", "-1"}, 1, "INVALID_ARGUMENT"},
		{[]string{"cat", "apps/errors", "file", "--max-bytes", "0"}, 1, "INVALID_ARGUMENT"},
		{[]string{"cat", "apps/errors", "file", "--max-bytes", "10485761"}, 1, "INVALID_ARGUMENT"},
		{[]string{"cat", "apps/errors", "../x"}, 1, "INVALID_PATH"},
		{[]string{"cat", "apps/errors", ".git/config"}, 1, "INVALID_PATH"},
		{[]string{"cat", "apps/errors", "/etc/passwd"}, 1, "INVALID_PATH"},
		{[]string{"ls", "apps/errors", "--limit", "0"}, 1, "INVALID_ARGUMENT"},
		{[]string{"ls", "apps/errors", "--limit", "10001"}, 1, "INVALID_ARGUMENT"},
		{[]string{"ls", "apps/errors", "--cursor", "bad!"}, 1, "INVALID_ARGUMENT"},
		{[]string{"ls", "apps/errors", "--rev", ""}, 1, "INVALID_REVISION"},
		{[]string{"log", "apps/errors", "--limit", "bad"}, 1, "INVALID_ARGUMENT"},
		{[]string{"cat", "apps/errors", "file", "--offset", "bad"}, 1, "INVALID_ARGUMENT"},
		{[]string{"ls", "apps/errors", "--branch", "no-such"}, 1, "BRANCH_NOT_FOUND"},
		{[]string{"ls", "apps/errors", "-b", "a+b"}, 1, "INVALID_BRANCH_NAME"},
		{[]string{"ls", "apps/errors", "--rev", "@no-such"}, 1, "BRANCH_NOT_FOUND"},
	} {
		code, out, stderr := run(tc.args...)
		if code != tc.code || out != "" || !strings.HasPrefix(stderr, "error: "+tc.kind+":") {
			t.Errorf("%v: %d, %q, %s", tc.args, code, out, stderr)
		}
	}
	locks, err := lock.AcquireAll(context.Background(), time.Second,
		lock.Request{Path: lock.ProjectPath(root, "apps/errors"), Mode: lock.Shared},
		lock.Request{Path: lock.BranchPath(root, "apps/errors", "main"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Release()
	code, out, stderr := run("diff", "apps/errors", "--lock-timeout", "0")
	if code != 3 || out != "" || !strings.HasPrefix(stderr, "error: LOCKED:") {
		t.Fatalf("workspace lock: %d, %q, %s", code, out, stderr)
	}
	for _, args := range [][]string{{"log", "apps/errors"}, {"cat", "apps/errors", "file"}, {"ls", "apps/errors"}, {"diff", "apps/errors", "--to", "HEAD"}} {
		args = append(args, "--lock-timeout", "0", "--actor=")
		if code, _, stderr := run(args...); code != 0 || stderr != "" {
			t.Fatalf("committed read took lock: %v: %d, %s", args, code, stderr)
		}
	}
}

func TestLogOrdinaryAndRestoreFull(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	if code, _, stderr := run("create", "apps/ordinary"); code != 0 {
		t.Fatal(stderr)
	}
	ctx := context.Background()
	s, err := engine.OpenStore(ctx, engine.Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	head, err := s.Executor().ProjectHead(ctx, "apps/ordinary")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := s.Executor().CommitTree(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{"Ordinary\t日本語\n\nUnrelated: ordinary body", "Restore snapshot\n\nClade-Actor: user:sahil\nClade-Op: restore\nClade-Branch: main\nClade-Restored-From: " + head} {
		sha, err := s.Executor().Run(ctx, []string{"commit-tree", tree, "-p", head}, git.RunOptions{
			Stdin: strings.NewReader(message + "\n"), Identity: &git.CommitIdentity{AuthorName: "Git Author", AuthorEmail: "git@example.invalid", CommitterName: "Test", CommitterEmail: "test@example.invalid", Time: time.Unix(100, 0)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Executor().UpdateRef(ctx, s.MainRef("apps/ordinary"), strings.TrimSpace(string(sha)), head, "fixture", "user:test"); err != nil {
			t.Fatal(err)
		}
		head = strings.TrimSpace(string(sha))
	}
	for _, mode := range []string{"full", "short"} {
		args := []string{"log", "apps/ordinary"}
		if mode == "full" {
			args = append(args, "--full")
		}
		code, out, stderr := run(args...)
		if code != 0 || stderr != "" || strings.Contains(out, "Clade-") {
			t.Fatalf("ordinary %s: %d, %q, %s", mode, code, out, stderr)
		}
		golden(t, "log-ordinary-"+mode, out)
	}
}

func TestCatUTF8CLINote(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	cliFile(t, root, "apps/utf8/text", "a€日z")
	if code, _, stderr := run("create", "apps/utf8", "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	code, out, stderr := run("cat", "apps/utf8", "text", "--max-bytes", "3")
	if code != 0 || out != "a" || stderr != "note: truncated at 1 of 8 bytes; continue with --offset 1\n" {
		t.Fatalf("utf8: %d, %q, %q", code, out, stderr)
	}
	// A character longer than the window is printed whole, so paging goes on.
	code, out, stderr = run("cat", "apps/utf8", "text", "--offset", "1", "--max-bytes", "1")
	if code != 0 || out != "€" || stderr != "note: truncated at 4 of 8 bytes; continue with --offset 4\n" {
		t.Fatalf("over the window: %d, %q, %q", code, out, stderr)
	}
	code, out, stderr = run("cat", "apps/utf8", "text", "--offset", "1")
	if code != 0 || out != "€日z" || stderr != "" {
		t.Fatalf("continuation: %d, %q, %q", code, out, stderr)
	}
}

// A commit message may come from anyone who can push, so it must not be able to
// drive the terminal of whoever reads the log.
func TestLogEscapesControlCharactersInMessages(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	if code, _, stderr := run("create", "apps/esc"); code != 0 {
		t.Fatal(stderr)
	}
	cliFile(t, root, "apps/esc/a", "a")
	message := "Red \x1b[31msubject\n\nbody\ttab \x1b]0;title\x07 \u202eend\r\nlast"
	if code, _, stderr := run("commit", "apps/esc", "-m", message); code != 0 {
		t.Fatal(stderr)
	}
	for _, args := range [][]string{{"log", "apps/esc"}, {"log", "apps/esc", "--full"}} {
		code, out, stderr := run(args...)
		if code != 0 || strings.ContainsAny(out, "\x1b\x07\r\u202e") || !strings.Contains(out, `Red \x1b[31msubject`) {
			t.Errorf("%v: %d, %q, %q", args, code, out, stderr)
		}
		if len(args) == 3 && !strings.Contains(out, "    body\ttab \\x1b]0;title\\a \\u202eend\n    last\n") {
			t.Errorf("full message: %q", out)
		}
	}
	if code, out, stderr := run("log", "apps/esc", "--json"); code != 0 || !strings.Contains(out, `"subject":"Red \u001b[31msubject"`) {
		t.Errorf("json: %d, %q, %q", code, out, stderr)
	}
}

func TestLeadingDashDirectoryHintsAndPaging(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	cliFile(t, root, "apps/dash/-dir/a", "a")
	cliFile(t, root, "apps/dash/-dir/b", "b")
	if code, _, stderr := run("create", "apps/dash", "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	code, _, stderr := run("cat", "apps/dash", "--", "-dir")
	if code != 1 || !strings.Contains(stderr, "hint: clade ls apps/dash --rev HEAD -- -dir\n") {
		t.Fatalf("directory hint: %d, %q", code, stderr)
	}
	hint := strings.TrimSuffix(strings.Split(stderr, "hint: clade ")[1], "\n")
	code, out, stderr := run(strings.Fields(hint)...)
	if code != 0 || out != "-dir/a\n-dir/b\n" || stderr != "" {
		t.Fatalf("run hint: %d, %q, %q", code, out, stderr)
	}
	code, _, stderr = run("ls", "apps/dash", "--limit", "1", "--", "-dir")
	if code != 0 || !strings.HasSuffix(stderr, "--limit 1 -- -dir\n") {
		t.Fatalf("page hint: %d, %q", code, stderr)
	}
	next := strings.TrimSuffix(strings.Split(stderr, "next page: clade ")[1], "\n")
	code, out, stderr = run(strings.Fields(next)...)
	if code != 0 || out != "-dir/b\n" || stderr != "" {
		t.Fatalf("next page: %d, %q, %q", code, out, stderr)
	}
}

func TestLogShortensOnlyTheOneLineSubject(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	p := "apps/long-subject"
	cliFile(t, root, p+"/a.txt", "a\n")
	if code, _, stderr := run("create", p, "--adopt"); code != 0 {
		t.Fatal(stderr)
	}
	subject := strings.Repeat("word ", 60) + "end"
	cliFile(t, root, p+"/a.txt", "b\n")
	if code, _, stderr := run("commit", p, "-m", subject); code != 0 {
		t.Fatalf("long subject rejected: %s", stderr)
	}
	_, out, _ := run("log", p, "--limit", "1")
	line := strings.TrimSuffix(out, "\n")
	if !strings.HasSuffix(line, strings.Repeat("word ", 19)+"word…") || strings.Contains(line, "end") {
		t.Fatalf("one-line log = %q", line)
	}
	_, out, _ = run("log", p, "--limit", "1", "--full")
	if !strings.Contains(out, "    "+subject+"\n") {
		t.Fatalf("log --full lost the subject: %q", out)
	}
}
