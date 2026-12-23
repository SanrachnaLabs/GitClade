package integration

// A clone never deletes or overwrites a file it didn't create in that run,
// whether it succeeds, fails or is cancelled (roadmap spec 30). The tests put
// files in the target while git-remote-clade is running.

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hookedClade is a folder with clade and a git-remote-clade that runs the shell
// lines of hook before the real helper. It returns the path of that clade.
func hookedClade(t *testing.T, hook string) string {
	t.Helper()
	dir := t.TempDir()
	clade := filepath.Join(dir, "clade")
	// Not a symlink: on Linux a program sees the folder of what the link points
	// to as its own, so clade would find the real helper.
	if err := os.Link(binary, clade); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(filepath.Dir(binary), "git-remote-clade")
	script := "#!/bin/sh\n" + hook + "\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git-remote-clade"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return clade
}

// cloneStore has a project with a file, a folder and an executable.
func cloneStore(t *testing.T) string {
	t.Helper()
	root := seeded(t)
	site := filepath.Join(root, "apps", "site")
	for name, mode := range map[string]os.FileMode{"src/a.txt": 0644, "run.sh": 0755} {
		path := filepath.Join(site, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name+"\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(t, root, "commit", "apps/site", "-m", "More files")
	return root
}

// tree lists what is under dir, with the content of files, leaving out .git.
func tree(t *testing.T, dir string) string {
	t.Helper()
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return ""
	}
	var lines []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		switch {
		case rel == ".git" && entry.IsDir():
			lines = append(lines, ".git/")
			return filepath.SkipDir
		case entry.IsDir():
			lines = append(lines, rel+"/")
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines = append(lines, rel+"="+strings.TrimSpace(string(data)))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, " ")
}

const wholeSite = ".git/ index.html=<h1>hi</h1> run.sh=run.sh src/ src/a.txt=src/a.txt"

// wantWholeClone checks a finished clone: every file, nothing left of the
// private folder or any path to it, and a clean status, also for plumbing that
// trusts the index's file details.
func wantWholeClone(t *testing.T, dir string) {
	t.Helper()
	if got := tree(t, dir); got != wholeSite {
		t.Errorf("clone = %s", got)
	}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(".clade-tmp-")) {
			t.Errorf("%s names the private folder", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &clone{t: t, dir: dir, env: gitEnv(t)}
	c.mustGit("diff-files", "--quiet")
	if got := c.mustGit("status", "--porcelain"); got != "" {
		t.Errorf("status = %q", got)
	}
	c.mustGit("log", "--format=%H")
	if info, err := os.Stat(filepath.Join(dir, "run.sh")); err != nil || info.Mode()&0111 == 0 {
		t.Errorf("run.sh is not executable: %v", err)
	}
}

func TestCloneIntoFolderShapes(t *testing.T) {
	t.Parallel()
	root := cloneStore(t)

	missing := filepath.Join(t.TempDir(), "a", "b")
	mustRun(t, root, "clone", "apps/site", missing)
	wantWholeClone(t, missing)

	empty := t.TempDir()
	if err := os.Chmod(empty, 0750); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(empty)
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "clone", "apps/site", empty)
	wantWholeClone(t, empty)
	// The folder stays the same one, with its own permissions.
	if after, err := os.Stat(empty); err != nil || !os.SameFile(before, after) || after.Mode() != before.Mode() {
		t.Errorf("the target folder was replaced: %v", err)
	}

	here := t.TempDir()
	cmd := command(root, "clone", "apps/site", ".")
	cmd.Dir = here
	if r := collect(cmd); r.code != 0 {
		t.Fatalf("clone into .: %d\n%s", r.code, r.stderr)
	}
	wantWholeClone(t, here)

	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "clone", "apps/site", link)
	wantWholeClone(t, real)
	if got, err := os.Readlink(link); err != nil || got != real {
		t.Errorf("link = %q, %v", got, err)
	}

	dangling := filepath.Join(t.TempDir(), "dangling")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), dangling); err != nil {
		t.Fatal(err)
	}
	if r := run(root, "clone", "apps/site", dangling); r.code == 0 {
		t.Errorf("clone onto a dangling link: %d %s", r.code, r.stdout)
	}
	if _, err := os.Readlink(dangling); err != nil {
		t.Errorf("the dangling link is gone: %v", err)
	}
}

func TestCloneTwiceAtOnce(t *testing.T) {
	t.Parallel()
	root := cloneStore(t)
	for round := 0; round < 40; round++ {
		target := filepath.Join(t.TempDir(), "work")
		if round%2 == 1 {
			if err := os.Mkdir(target, 0755); err != nil {
				t.Fatal(err)
			}
		}
		results := make(chan result, 2)
		for i := 0; i < 2; i++ {
			go func() { results <- run(root, "clone", "apps/site", target) }()
		}
		won := 0
		for i := 0; i < 2; i++ {
			switch r := <-results; {
			case r.code == 0:
				won++
			case !strings.Contains(r.stderr, "CLONE_TARGET_EXISTS"):
				t.Errorf("round %d: the loser got %d %s", round, r.code, r.stderr)
			}
		}
		if won != 1 {
			t.Errorf("round %d: %d clones succeeded", round, won)
		}
		if !t.Failed() {
			wantWholeClone(t, target)
		}
		if t.Failed() {
			t.Fatalf("round %d left %s", round, tree(t, target))
		}
	}
}

func caseInsensitive(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(dir, "A"))
	return err == nil
}

// A file put in the target while the clone runs survives, whether the clone
// then fails or not.
func TestCloneKeepsFilesPutInItsTarget(t *testing.T) {
	t.Parallel()
	root := cloneStore(t)
	// put is the path of the file, under the target.
	for _, c := range []struct {
		put       string
		collides  bool
		fail      bool
		preExists bool
	}{
		{put: "notes.txt", fail: true},
		{put: "notes.txt", fail: true, preExists: true},
		{put: "index.html", fail: true},
		{put: "src/a.txt", fail: true, preExists: true},
		{put: "notes.txt"},
		{put: "notes.txt", preExists: true},
		{put: "index.html", collides: true},
		{put: "index.html", collides: true, preExists: true},
		// The same name to the file system of a Mac.
		{put: "INDEX.HTML", collides: true},
		{put: "run.sh", collides: true},
		{put: "src/a.txt", collides: true},
		{put: "src/mine", collides: true},
		{put: "src", collides: true, preExists: true},
		{put: ".git", collides: true},
		{put: ".git/mine", collides: true, preExists: true},
	} {
		if c.put == "INDEX.HTML" && !caseInsensitive(t) {
			continue
		}
		name := fmt.Sprintf("%s fail=%v existing=%v", c.put, c.fail, c.preExists)
		target := filepath.Join(t.TempDir(), "work")
		if c.preExists {
			if err := os.Mkdir(target, 0755); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(target, c.put)
		hook := "mkdir -p '" + filepath.Dir(path) + "' && printf mine > '" + path + "'"
		if c.fail {
			hook += "\nexit 1"
		}
		cmd := command(root, "clone", "apps/site", target)
		cmd.Path = hookedClade(t, hook)
		cmd.Args[0] = cmd.Path
		r := collect(cmd)

		if data, err := os.ReadFile(path); err != nil || string(data) != "mine" {
			t.Errorf("%s: the file is now %q, %v", name, data, err)
		}
		// What the test put there, and nothing else.
		mine := c.put + "=mine"
		for dir := filepath.Dir(c.put); dir != "."; dir = filepath.Dir(dir) {
			mine = dir + "/ " + mine
		}
		if strings.HasPrefix(c.put, ".git/") {
			mine = ".git/"
		}
		switch {
		case c.fail:
			if r.code == 0 {
				t.Errorf("%s: succeeded", name)
			}
			if got := tree(t, target); got != mine {
				t.Errorf("%s: target = %s", name, got)
			}
		case c.collides:
			if r.code == 0 || !strings.Contains(r.stderr, "CLONE_TARGET_EXISTS") {
				t.Errorf("%s: %d %s", name, r.code, r.stderr)
			}
			if got := tree(t, target); got != mine {
				t.Errorf("%s: target = %s", name, got)
			}
		default:
			if r.code != 0 {
				t.Errorf("%s: %d %s", name, r.code, r.stderr)
			}
			if got, want := tree(t, target), strings.Replace(wholeSite, "run.sh=", mine+" run.sh=", 1); got != want {
				t.Errorf("%s: target = %s", name, got)
			}
		}
	}
}

// interrupted starts a clone, waits until git-remote-clade runs, and sends
// clade SIGINT.
func interrupted(t *testing.T, cmd *exec.Cmd, started string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("the helper never ran: %s", stderr.String())
		}
	}
	_ = cmd.Process.Signal(syscall.SIGINT)
	_ = cmd.Wait()
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// failedAndCancelledClones runs a clone that fails and one that is cancelled
// against a missing and an empty target. Each must be left as it was.
func failedAndCancelledClones(t *testing.T, newCommand func(clade, target string) *exec.Cmd) {
	t.Helper()
	for _, cancel := range []bool{false, true} {
		for _, preExists := range []bool{false, true} {
			parent := t.TempDir()
			target := filepath.Join(parent, "work")
			if preExists {
				if err := os.Mkdir(target, 0755); err != nil {
					t.Fatal(err)
				}
			}
			started := filepath.Join(t.TempDir(), "started")
			hook := "exit 1"
			if cancel {
				hook = "touch '" + started + "'; sleep 30"
			}
			cmd := newCommand(hookedClade(t, hook), target)
			var r result
			if cancel {
				r = interrupted(t, cmd, started)
			} else {
				r = collect(cmd)
			}
			if r.code == 0 {
				t.Errorf("cancel=%v existing=%v: succeeded", cancel, preExists)
			}
			want := ""
			if preExists {
				want = "work/"
			}
			if got := tree(t, parent); got != want {
				t.Errorf("cancel=%v existing=%v: left %q", cancel, preExists, got)
			}
		}
	}
}

func TestCloneFailedOrCancelledLeavesTheTarget(t *testing.T) {
	t.Parallel()
	root := cloneStore(t)
	failedAndCancelledClones(t, func(clade, target string) *exec.Cmd {
		cmd := command(root, "clone", "apps/site", target)
		cmd.Path, cmd.Args[0] = clade, clade
		return cmd
	})
}

func TestCloneOfAServerKeepsFilesInItsTarget(t *testing.T) {
	t.Parallel()
	root := cloneStore(t)
	tok := token(t, root, "clone-target", "agent:remote", "--project", "apps/site")
	s := startServer(t, root)
	newCommand := func(clade, target string) *exec.Cmd {
		cmd := exec.Command(clade, "clone", s.url("apps/site"), target)
		cmd.Env = s.clientEnv(t, tok)
		return cmd
	}
	failedAndCancelledClones(t, newCommand)

	target := filepath.Join(t.TempDir(), "work")
	if r := collect(newCommand(binary, target)); r.code != 0 {
		t.Fatalf("clone: %d %s", r.code, r.stderr)
	}
	wantWholeClone(t, target)

	for _, c := range []struct {
		put  string
		fail bool
	}{{"index.html", true}, {"notes.txt", true}, {"index.html", false}} {
		target := filepath.Join(t.TempDir(), "work")
		path := filepath.Join(target, c.put)
		hook := "mkdir -p '" + target + "' && printf mine > '" + path + "'"
		if c.fail {
			hook += "\nexit 1"
		}
		r := collect(newCommand(hookedClade(t, hook), target))
		if r.code == 0 || (!c.fail && !strings.Contains(r.stderr, "CLONE_TARGET_EXISTS")) {
			t.Errorf("%s fail=%v: %d %s", c.put, c.fail, r.code, r.stderr)
		}
		if got := tree(t, target); got != c.put+"=mine" {
			t.Errorf("%s fail=%v: target = %s", c.put, c.fail, got)
		}
	}
}
