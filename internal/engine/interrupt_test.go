package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// A write is interrupted (04 §6): afterwards either all of it happened or none
// of it did.

// interruptWorld is a store with one write ready to run.
type interruptWorld struct {
	s   *Store
	run func(ctx context.Context) error
	// names replaces values that differ between two fixtures of one case.
	names []string
}

type interruptCase struct {
	name  string
	setup func(t *testing.T) interruptWorld
}

func siteWithEnv(t *testing.T) (*Store, ProjectResult) {
	t.Helper()
	s := projectStore(t)
	p := createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n", "old.txt": "old\n"})
	putFile(t, filepath.Join(p.Workspace, ".env"), "SECRET=1\n")
	return s, p
}

// divergedBranch adds branch agent/fix with one commit of its own, which
// removes a file and adds two.
func divergedBranch(t *testing.T, s *Store, project string) BranchResult {
	t.Helper()
	b := createBranch(t, s, project, "agent/fix", "")
	putFile(t, filepath.Join(b.Workspace, "new/b.txt"), "b\n")
	putFile(t, filepath.Join(b.Workspace, "a.txt"), "a changed\n")
	if err := os.Remove(filepath.Join(b.Workspace, "old.txt")); err != nil {
		t.Fatal(err)
	}
	commitOn(t, s, project, "agent/fix", "Branch work")
	return b
}

func ignoreErr[T any](f func(context.Context) (T, error)) func(context.Context) error {
	return func(ctx context.Context) error { _, err := f(ctx); return err }
}

func pushWorld(t *testing.T, dst string) interruptWorld {
	t.Helper()
	s, p := siteWithEnv(t)
	c := newCloneFixture(t, s, p.Project)
	tip := c.commit("new/b.txt", "b\n", "Add b")
	old := p.Head
	if dst != "refs/heads/main" {
		old = ""
	}
	return interruptWorld{s: s, names: []string{tip, "TIP"}, run: ignoreErr(func(ctx context.Context) (ReceiveResult, error) {
		return s.Receive(ctx, projectOptions(), c.request(p.Project, dst, tip, old))
	})}
}

func mergeWorld(t *testing.T, diverge, noFF bool) interruptWorld {
	t.Helper()
	s, p := siteWithEnv(t)
	divergedBranch(t, s, p.Project)
	if diverge {
		putFile(t, filepath.Join(p.Workspace, "main.txt"), "main\n")
		commitOn(t, s, p.Project, "", "Main work")
	}
	return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (MergeResult, error) {
		return s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{NoFF: noFF})
	})}
}

func updateWorld(t *testing.T, skip bool) interruptWorld {
	t.Helper()
	s, tpl, fork := templateAndFork(t, map[string]string{"a.txt": "a\n"})
	putFile(t, filepath.Join(tpl.Workspace, "new/b.txt"), "b\n")
	commitOn(t, s, tpl.Project, "", "Template work")
	putFile(t, filepath.Join(fork.Workspace, ".env"), "SECRET=1\n")
	return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (MergeResult, error) {
		input := UpdateOptions{Skip: skip}
		if skip {
			input.Message = "Not needed"
		}
		return s.Update(ctx, projectOptions(), fork.Project, input)
	})}
}

func deletedWorld(t *testing.T) (*Store, ProjectResult) {
	t.Helper()
	s, p := siteWithEnv(t)
	b := divergedBranch(t, s, p.Project)
	putFile(t, filepath.Join(b.Workspace, ".env"), "SECRET=2\n")
	putFile(t, filepath.Join(p.Workspace, "a.txt"), "uncommitted\n")
	return s, p
}

func interruptCases() []interruptCase {
	return []interruptCase{
		{"commit", func(t *testing.T) interruptWorld {
			s, p := siteWithEnv(t)
			putFile(t, filepath.Join(p.Workspace, "a.txt"), "second\n")
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (CommitResult, error) {
				return s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Second"})
			})}
		}},
		{"push", func(t *testing.T) interruptWorld { return pushWorld(t, "refs/heads/main") }},
		{"push new branch", func(t *testing.T) interruptWorld { return pushWorld(t, "refs/heads/agent/new") }},
		{"merge fast-forward", func(t *testing.T) interruptWorld { return mergeWorld(t, false, false) }},
		{"merge", func(t *testing.T) interruptWorld { return mergeWorld(t, true, false) }},
		{"merge conflict", func(t *testing.T) interruptWorld {
			s := projectStore(t)
			p, _, _, _ := setupConflict(t, s)
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (MergeResult, error) {
				return s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{})
			})}
		}},
		{"update", func(t *testing.T) interruptWorld { return updateWorld(t, false) }},
		{"update skip", func(t *testing.T) interruptWorld { return updateWorld(t, true) }},
		{"create", func(t *testing.T) interruptWorld {
			s := projectStore(t)
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (ProjectResult, error) {
				return s.Create(ctx, projectOptions(), "apps/new", CreateOptions{Message: "Create"})
			})}
		}},
		{"create adopt", func(t *testing.T) interruptWorld {
			s := projectStore(t)
			putFile(t, filepath.Join(s.WorkspacePath("apps/new"), "keep.txt"), "keep\n")
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (ProjectResult, error) {
				return s.Create(ctx, projectOptions(), "apps/new", CreateOptions{Message: "Create", Adopt: true})
			})}
		}},
		{"fork", func(t *testing.T) interruptWorld {
			s, p := siteWithEnv(t)
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (ProjectResult, error) {
				return s.Fork(ctx, projectOptions(), p.Project, "apps/forked", ForkOptions{})
			})}
		}},
		{"branch create", func(t *testing.T) interruptWorld {
			s, p := siteWithEnv(t)
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (BranchResult, error) {
				return s.CreateBranch(ctx, projectOptions(), p.Project, "agent/new", BranchCreateOptions{})
			})}
		}},
		{"branch delete", func(t *testing.T) interruptWorld {
			s, p := siteWithEnv(t)
			b := divergedBranch(t, s, p.Project)
			putFile(t, filepath.Join(b.Workspace, ".env"), "SECRET=2\n")
			putFile(t, filepath.Join(b.Workspace, "a.txt"), "uncommitted\n")
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (BranchDeleteResult, error) {
				return s.DeleteBranch(ctx, projectOptions(), p.Project, "agent/fix", BranchDeleteOptions{Confirm: "agent/fix"})
			})}
		}},
		{"delete", func(t *testing.T) interruptWorld {
			s, p := deletedWorld(t)
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (DeleteResult, error) {
				return s.Delete(ctx, projectOptions(), p.Project, DeleteOptions{Confirm: p.Project})
			})}
		}},
		{"undelete", func(t *testing.T) interruptWorld {
			s, p := deletedWorld(t)
			if _, err := s.Delete(context.Background(), projectOptions(), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
				t.Fatal(err)
			}
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (UndeleteResult, error) {
				return s.Undelete(ctx, projectOptions(), p.Project, UndeleteOptions{})
			})}
		}},
		{"restore", func(t *testing.T) interruptWorld {
			s, p := siteWithEnv(t)
			putFile(t, filepath.Join(p.Workspace, "a.txt"), "second\n")
			commitOn(t, s, p.Project, "", "Second")
			putFile(t, filepath.Join(p.Workspace, "old.txt"), "uncommitted\n")
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (RestoreResult, error) {
				return s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD~1", Discard: true})
			})}
		}},
		{"emancipate", func(t *testing.T) interruptWorld {
			s, _, fork := templateAndFork(t, map[string]string{"a.txt": "a\n"})
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (EmancipateResult, error) {
				return s.Emancipate(ctx, projectOptions(), fork.Project, EmancipateOptions{Reason: "redesign"})
			})}
		}},
		{"rejoin", func(t *testing.T) interruptWorld {
			s, _, fork := templateAndFork(t, map[string]string{"a.txt": "a\n"})
			if _, err := s.Emancipate(context.Background(), projectOptions(), fork.Project, EmancipateOptions{Reason: "redesign"}); err != nil {
				t.Fatal(err)
			}
			return interruptWorld{s: s, run: ignoreErr(func(ctx context.Context) (RejoinResult, error) {
				return s.Rejoin(ctx, projectOptions(), fork.Project, RejoinOptions{})
			})}
		}},
	}
}

// storeState is everything a write may change: the refs, every file of the
// workspaces, trash and clade's records, each branch's status and, where it is
// clean, its index; and what verify says.
func storeState(t *testing.T, w interruptWorld) []string {
	t.Helper()
	s, ctx := w.s, context.Background()
	var lines []string
	trash := filepath.Join(s.Root, ".store", "trash")
	err := filepath.WalkDir(s.Root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(s.Root, path)
		if err != nil {
			return err
		}
		switch filepath.ToSlash(rel) {
		case ".store/repo.git", ".store/locks", ".store/tmp", ".store/indexes", ".store/lineage", ".store/snapshots":
			return filepath.SkipDir
		}
		if entry.IsDir() {
			// An empty folder matters in the project area and in trash.
			if !strings.HasPrefix(rel, ".store") && rel != "." || strings.HasPrefix(path, trash+string(filepath.Separator)) {
				lines = append(lines, "dir "+filepath.ToSlash(rel))
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("file %s %q", filepath.ToSlash(rel), data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	refs := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)")
	for _, line := range strings.Split(refs, "\n") {
		if line == "" {
			continue
		}
		lines = append(lines, "ref "+line)
		name, _, _ := strings.Cut(line, " ")
		rest, ok := strings.CutPrefix(name, "refs/heads/projects/")
		if !ok {
			continue
		}
		project, branch, _ := strings.Cut(rest, "/_b/")
		index := "none" // rebuilt by the next command
		if _, err := os.Stat(s.BranchIndexPath(project, branch)); err == nil {
			index = indexAgainstHead(ctx, s.BranchExecutor(project, branch), name)
		}
		status, err := s.StatusBranch(ctx, projectOptions(), project, branch)
		if err != nil {
			lines = append(lines, "status "+rest+" "+string(clierr.From(err).Code))
			continue
		}
		merging := ""
		if status.Merge != nil {
			merging = status.Merge.From
		}
		var changes []string
		for _, change := range status.Summary.Changes {
			changes = append(changes, change.Status+" "+change.Path)
		}
		lines = append(lines, fmt.Sprintf("status %s merging=%q changes=%q", rest, merging, changes))
		if len(changes) == 0 && status.Merge == nil {
			lines = append(lines, "index "+rest+" "+index)
		}
	}
	for _, issue := range issues(verifyStore(t, s, false)) {
		// A folder waiting to be adopted is not a finding.
		if !strings.HasPrefix(issue, IssueUntrackedCandidate) {
			lines = append(lines, "issue "+issue)
		}
	}
	replacer := strings.NewReplacer(w.names...)
	for i := range lines {
		lines[i] = replacer.Replace(lines[i])
	}
	slices.Sort(lines)
	return lines
}

func indexAgainstHead(ctx context.Context, executor *git.Executor, ref string) string {
	index, err := executor.Run(ctx, []string{"ls-files", "-s", "-z"}, git.RunOptions{ReadOnly: true})
	if err != nil {
		return "unreadable"
	}
	tree, err := executor.Run(ctx, []string{"ls-tree", "-r", "-z", ref}, git.RunOptions{ReadOnly: true})
	if err != nil {
		return "unreadable"
	}
	// "mode sha stage\tpath" against "mode type sha\tpath".
	entries := func(out []byte, sha int) string {
		var list []string
		for _, record := range strings.Split(string(out), "\x00") {
			meta, path, ok := strings.Cut(record, "\t")
			if fields := strings.Fields(meta); ok && len(fields) == 3 {
				list = append(list, fields[0]+" "+fields[sha]+" "+path)
			}
		}
		slices.Sort(list)
		return strings.Join(list, "\n")
	}
	if entries(index, 1) == entries(tree, 2) {
		return "head"
	}
	return "differs from head"
}

func stateDiff(got, want []string) string {
	var b strings.Builder
	for _, line := range got {
		if !slices.Contains(want, line) {
			b.WriteString("\n  + " + line)
		}
	}
	for _, line := range want {
		if !slices.Contains(got, line) {
			b.WriteString("\n  - " + line)
		}
	}
	return b.String()
}

// Every git command of every write is a point to interrupt at: just before the
// files change, between the files and the ref, and at the ref update itself.
func TestInterruptedWritesHappenOrNot(t *testing.T) {
	for _, test := range interruptCases() {
		test := test // go.mod is 1.21: the variable is shared by the loop
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := test.setup(t)
			before := storeState(t, w)
			if err := w.run(context.Background()); err != nil {
				t.Fatalf("uninterrupted: %v", err)
			}
			after := storeState(t, w)
			if slices.Equal(before, after) {
				t.Fatal("the write changed nothing")
			}
			for _, state := range [][]string{before, after} {
				for _, line := range state {
					if strings.HasPrefix(line, "issue ") || strings.HasSuffix(line, "differs from head") {
						t.Fatalf("uninterrupted write left %q", line)
					}
				}
			}
			fresh := false
			for n := 1; ; n++ {
				if !fresh {
					w, fresh = test.setup(t), true
				}
				ctx, cancel := context.WithCancel(context.Background())
				calls, at := 0, ""
				err := w.run(git.WithInvocationObserver(ctx, func(args []string) {
					if calls++; calls == n {
						at = strings.Join(args, " ")
						cancel()
					}
				}))
				cancel()
				switch got := storeState(t, w); {
				case slices.Equal(got, before):
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("interrupted at git %d (%s): nothing happened, error = %v", n, at, err)
					}
				case slices.Equal(got, after):
					if err != nil {
						t.Errorf("interrupted at git %d (%s): everything happened, but it failed: %v", n, at, err)
					}
					fresh = false
				default:
					t.Fatalf("interrupted at git %d (%s): half done (%v); against the finished write:%s\nagainst the start:%s",
						n, at, err, stateDiff(got, after), stateDiff(got, before))
				}
				if calls < n {
					break
				}
				// An attempt that changed nothing may still leave the pushed
				// objects, and commits the store already had are nobody's in a
				// new branch's record.
				fresh = fresh && test.name != "push new branch"
			}
		})
	}
}

// refGit puts a git in front of the real one that does something else with
// the ref update. $DIR is its own folder, for flag files.
func refGit(t *testing.T, onUpdateRef, onRevParse string) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nREAL='" + real + "'\nDIR='" + dir + "'\n" +
		"for a in \"$@\"; do\n case \"$a\" in\n" +
		"  update-ref) " + onUpdateRef + " ;;\n"
	if onRevParse != "" {
		script += "  --verify) " + onRevParse + " ;;\n"
	}
	script += " esac\ndone\nexec \"$REAL\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// runFaked runs a case's write against a fake git and returns the state it
// left, seen through the real git, with the states of the same case without
// and with the write.
func runFaked(t *testing.T, test interruptCase, onUpdateRef, onRevParse string, run func(w interruptWorld, dir string) error) (got, before, after []string, err error) {
	t.Helper()
	reference := test.setup(t)
	before = storeState(t, reference)
	if err := reference.run(context.Background()); err != nil {
		t.Fatalf("uninterrupted: %v", err)
	}
	after = storeState(t, reference)
	w := test.setup(t)
	path := os.Getenv("PATH")
	dir := refGit(t, onUpdateRef, onRevParse)
	err = run(w, dir)
	t.Setenv("PATH", path)
	return storeState(t, w), before, after, err
}

func casesWithRef(t *testing.T, without ...string) []interruptCase {
	t.Helper()
	var cases []interruptCase
	for _, test := range interruptCases() {
		// A conflicting merge moves no ref. The others left out end the same
		// way as a case that is kept.
		same := []string{"merge conflict", "update skip", "create adopt", "rejoin"}
		if !slices.Contains(same, test.name) && !slices.Contains(without, test.name) {
			cases = append(cases, test)
		}
	}
	return cases
}

// Ctrl-C arrives after git moved the ref but before it exited.
func TestInterruptedDuringTheRefUpdate(t *testing.T) {
	for _, test := range casesWithRef(t) {
		t.Run(test.name, func(t *testing.T) {
			got, _, after, err := runFaked(t, test, `"$REAL" "$@"; s=$?; : >"$DIR/moved"; sleep 1; exit $s`, "",
				func(w interruptWorld, dir string) error {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					done := make(chan struct{})
					defer close(done)
					go func() {
						for {
							if _, err := os.Stat(filepath.Join(dir, "moved")); err == nil {
								cancel()
								return
							}
							select {
							case <-done:
								return
							case <-time.After(5 * time.Millisecond):
							}
						}
					}()
					return w.run(ctx)
				})
			if err != nil {
				t.Errorf("error = %v", err)
			}
			if !slices.Equal(got, after) {
				t.Errorf("half done; against the finished write:%s", stateDiff(got, after))
			}
		})
	}
}

// git says the ref update failed, although the ref moved.
func TestRefMovedAlthoughGitFailed(t *testing.T) {
	for _, test := range casesWithRef(t) {
		t.Run(test.name, func(t *testing.T) {
			got, _, after, err := runFaked(t, test, `"$REAL" "$@"; exit 1`, "",
				func(w interruptWorld, _ string) error { return w.run(context.Background()) })
			if err != nil {
				t.Errorf("error = %v", err)
			}
			if !slices.Equal(got, after) {
				t.Errorf("half done; against the finished write:%s", stateDiff(got, after))
			}
		})
	}
}

// The ref really did not move: everything goes back. restore keeps its
// recovery hint instead, as it can be run again.
func TestRefRefusedPutsThingsBack(t *testing.T) {
	for _, test := range casesWithRef(t, "restore") {
		t.Run(test.name, func(t *testing.T) {
			got, before, _, err := runFaked(t, test, `cat >/dev/null; exit 1`, "",
				func(w interruptWorld, _ string) error { return w.run(context.Background()) })
			wantCode(t, err, clierr.GitFailed)
			if !slices.Equal(got, before) {
				t.Errorf("half done; against the start:%s", stateDiff(got, before))
			}
		})
	}
}

// Whether the ref moved can't be read: nothing may be undone or deleted.
func TestRefStateUnknownUndoesNothing(t *testing.T) {
	for _, test := range casesWithRef(t) {
		t.Run(test.name, func(t *testing.T) {
			got, _, after, err := runFaked(t, test, `"$REAL" "$@"; : >"$DIR/moved"; exit 1`,
				`[ -f "$DIR/moved" ] && exit 128`,
				func(w interruptWorld, _ string) error { return w.run(context.Background()) })
			if err == nil {
				t.Fatal("no error")
			}
			failure := clierr.From(err)
			if !strings.Contains(strings.Join(failure.HintTexts(), "\n"), "clade verify") {
				t.Errorf("error = %v, hints %q: want the advice to run clade verify", err, failure.HintTexts())
			}
			// The ref did move here, so the refs and every file of the finished
			// write must be there. What it would tidy up next may be left.
			for _, line := range after {
				tidied := strings.Contains(line, "branch-created/") || strings.Contains(line, ".branch-created") || strings.HasPrefix(line, "issue ")
				if (strings.HasPrefix(line, "ref ") || strings.HasPrefix(line, "file ")) && !tidied && !slices.Contains(got, line) {
					t.Errorf("lost or undone: %s", line)
				}
			}
		})
	}
}
