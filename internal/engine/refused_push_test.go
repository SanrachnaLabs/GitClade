package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

type refusedPush struct {
	s    *Store
	c    *cloneFixture
	p    ProjectResult
	opts Options
}

// refusedPushFixture is a project whose main ignores local.txt, and a clone.
func refusedPushFixture(t *testing.T) *refusedPush {
	t.Helper()
	s := projectStore(t)
	p := createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n", ".gitignore": "local.txt\n"})
	return &refusedPush{s: s, c: newCloneFixture(t, s, p.Project), p: p, opts: projectOptions()}
}

// push sends tip to branch, through the local helper's path or the server's.
func (f *refusedPush) push(t *testing.T, ctx context.Context, server bool, branch, tip, old string) error {
	t.Helper()
	if !server {
		_, err := f.s.Receive(ctx, f.opts, f.c.request(f.p.Project, "refs/heads/"+branch, tip, old))
		return err
	}
	revs := tip + "\n^" + f.p.Head + "\n"
	cmd := exec.Command("git", "-C", f.c.dir, "pack-objects", "--stdout", "--revs", "-q")
	cmd.Stdin = strings.NewReader(revs)
	pack, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	outcomes, err := f.s.ServePush(ctx, f.opts, f.p.Project, []PushUpdate{{Ref: "refs/heads/" + branch, Old: old, New: tip}}, bytes.NewReader(pack), false)
	if err != nil {
		return err
	}
	return outcomes[0].Err
}

// stored returns which of the pushed commit, its tree and its new file the
// store has.
func (f *refusedPush) stored(t *testing.T, tip, file string) []string {
	t.Helper()
	ids := []string{tip, f.c.git("rev-parse", tip+"^{tree}"), f.c.git("rev-parse", tip+":"+file)}
	present, err := f.s.Executor().ExistingObjects(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for i, id := range ids {
		if present[id] {
			found = append(found, []string{"commit", "tree", "blob"}[i])
		}
	}
	return found
}

// move moves a branch ref behind the push's back.
func (f *refusedPush) move(t *testing.T, branch, old string) {
	t.Helper()
	tree := runGit(t, f.s.Executor(), "rev-parse", f.p.Head+"^{tree}")
	theirs, err := f.s.writeCommit(context.Background(), projectOptions(), commitInput{Tree: tree, Parent: f.p.Head, Message: "Theirs", Op: "commit", Branch: branch})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"update-ref", f.s.BranchRef(f.p.Project, branch), theirs}
	if old != "" {
		args = append(args, old)
	}
	runGit(t, f.s.Executor(), args...)
}

// atGit runs f just before the first git command of that name.
func atGit(name string, f func()) context.Context {
	done := false
	return git.WithInvocationObserver(context.Background(), func(args []string) {
		for _, arg := range args {
			if arg == name && !done {
				done = true
				f()
			}
		}
	})
}

// A push refused under clade's locks leaves none of its objects in the store.
func TestRefusedPushLeavesNoObjects(t *testing.T) {
	cases := []struct {
		name, branch string
		code         clierr.Code
		// arrange returns the context the push runs under.
		arrange func(t *testing.T, f *refusedPush) context.Context
	}{
		{"head moved", "main", clierr.HeadMoved, func(t *testing.T, f *refusedPush) context.Context {
			// merge-base is after the first look at the head, before the locks.
			return atGit("merge-base", func() { f.move(t, "main", f.p.Head) })
		}},
		{"locked", "main", clierr.Locked, func(t *testing.T, f *refusedPush) context.Context {
			held, err := lock.Acquire(context.Background(), f.s.branchLockPath(f.p.Project, "main"), lock.Exclusive, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = held.Release() })
			f.opts.LockTimeout = 10 * time.Millisecond
			return context.Background()
		}},
		{"merge in progress", "main", clierr.MergeInProgress, func(t *testing.T, f *refusedPush) context.Context {
			b := createBranch(t, f.s, f.p.Project, "other", "")
			putFile(t, filepath.Join(b.Workspace, "a.txt"), "theirs\n")
			commitOn(t, f.s, f.p.Project, "other", "Theirs")
			putFile(t, filepath.Join(f.p.Workspace, "a.txt"), "ours\n")
			commitOn(t, f.s, f.p.Project, "", "Ours")
			result, err := f.s.Merge(context.Background(), projectOptions(), f.p.Project, "other", MergeOptions{})
			if err != nil || result.Outcome != MergeConflicted {
				t.Fatalf("merge = %v, %v", result.Outcome, err)
			}
			// The clone is up to date, so only the merge refuses the push.
			head := branchHead(t, f.s, f.p.Project, MainBranch)
			f.c.git("checkout", "-q", "-B", "main", head)
			f.p.Head = head
			return context.Background()
		}},
		{"missing workspace", "main", clierr.WorkspaceMissing, func(t *testing.T, f *refusedPush) context.Context {
			if err := os.RemoveAll(f.p.Workspace); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		}},
		{"dirty workspace", "main", clierr.DirtyWorkspace, func(t *testing.T, f *refusedPush) context.Context {
			putFile(t, filepath.Join(f.p.Workspace, "a.txt"), "unsaved\n")
			return context.Background()
		}},
		{"ignored file in the way", "main", clierr.IgnoredFilesInTheWay, func(t *testing.T, f *refusedPush) context.Context {
			putFile(t, filepath.Join(f.p.Workspace, "local.txt"), "mine\n")
			putFile(t, filepath.Join(f.c.dir, ".gitignore"), "")
			putFile(t, filepath.Join(f.c.dir, "local.txt"), "theirs\n")
			return context.Background()
		}},
		{"branch exists", "agent/new", clierr.HeadMoved, func(t *testing.T, f *refusedPush) context.Context {
			// log lists the pushed commits, before the locks.
			return atGit("log", func() { f.move(t, "agent/new", "") })
		}},
		{"name conflict", "agent", clierr.BranchNameConflict, func(t *testing.T, f *refusedPush) context.Context {
			createBranch(t, f.s, f.p.Project, "agent/fix", "")
			return context.Background()
		}},
	}
	for _, server := range []bool{false, true} {
		for _, test := range cases {
			test, server := test, server // go.mod is 1.21
			name := "local " + test.name
			if server {
				name = "server " + test.name
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := refusedPushFixture(t)
				ctx := test.arrange(t, f)
				old := f.p.Head
				if test.branch != MainBranch {
					old = ""
				}
				tip := f.c.commit("new.txt", "new in "+name+"\n", "Add new")
				err := f.push(t, ctx, server, test.branch, tip, old)
				wantCode(t, err, test.code)
				if got := f.stored(t, tip, "new.txt"); len(got) != 0 {
					t.Errorf("the store has the pushed %s", strings.Join(got, ", "))
				}
			})
		}
	}
}

// The copy now runs under the branch's locks, and still stops at once.
func TestCancelledPushCopyStops(t *testing.T) {
	for _, server := range []bool{false, true} {
		for _, at := range []string{"pack-objects", "unpack-objects"} {
			for _, branch := range []string{"main", "agent/new"} {
				f := refusedPushFixture(t)
				old := f.p.Head
				if branch != MainBranch {
					old = ""
				}
				tip := f.c.commit("new.txt", "new\n", "Add new")
				refs := runGit(t, f.s.Executor(), "for-each-ref")
				ctx, cancel := context.WithCancel(context.Background())
				seen := false
				ctx = git.WithInvocationObserver(ctx, func(args []string) {
					for _, arg := range args {
						if arg == at {
							seen = true
							cancel()
						}
					}
				})
				err := f.push(t, ctx, server, branch, tip, old)
				cancel()
				if !seen || !errors.Is(err, context.Canceled) {
					t.Errorf("server %v, %s, %s: seen %v, error %v", server, at, branch, seen, err)
				}
				if got := runGit(t, f.s.Executor(), "for-each-ref"); got != refs {
					t.Errorf("server %v, %s, %s: refs changed", server, at, branch)
				}
				if _, err := os.Lstat(filepath.Join(f.p.Workspace, "new.txt")); !os.IsNotExist(err) {
					t.Errorf("server %v, %s, %s: workspace changed: %v", server, at, branch, err)
				}
				if got := f.stored(t, tip, "new.txt"); len(got) != 0 {
					t.Errorf("server %v, %s, %s: the store has the pushed %s", server, at, branch, strings.Join(got, ", "))
				}
			}
		}
	}
}

// A clone's replace refs must not hide from the checks what will be copied.
func TestPushIsCheckedWithoutTheClonesReplaceRefs(t *testing.T) {
	f := refusedPushFixture(t)
	putFile(t, filepath.Join(f.p.Workspace, "local.txt"), "mine\n")
	harmless := f.c.commit("other.txt", "other\n", "Harmless")
	f.c.git("reset", "-q", "--hard", f.p.Head)
	putFile(t, filepath.Join(f.c.dir, ".gitignore"), "")
	tip := f.c.commit("local.txt", "theirs\n", "Add local")
	f.c.git("replace", tip, harmless)
	err := f.push(t, context.Background(), false, MainBranch, tip, f.p.Head)
	wantCode(t, err, clierr.IgnoredFilesInTheWay)
	if data, err := os.ReadFile(filepath.Join(f.p.Workspace, "local.txt")); err != nil || string(data) != "mine\n" {
		t.Errorf("local.txt = %q, %v", data, err)
	}
}
