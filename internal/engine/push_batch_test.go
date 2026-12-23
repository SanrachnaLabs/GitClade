package engine

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// pushAll sends one push of several refs, through the local helper's path or
// the server's, and returns what became of each.
func (f *refusedPush) pushAll(t *testing.T, ctx context.Context, server bool, updates []PushUpdate, pack []byte) []PushOutcome {
	t.Helper()
	if server {
		if pack == nil {
			pack = f.pack(t, updates)
		}
		outcomes, err := f.s.ServePush(ctx, f.opts, f.p.Project, updates, bytes.NewReader(pack), false)
		if err != nil {
			t.Fatal(err)
		}
		return outcomes
	}
	var tips []string
	for _, u := range updates {
		tips = append(tips, u.New)
	}
	push := f.s.NewPush(tips)
	var outcomes []PushOutcome
	for _, u := range updates {
		result, err := push.Receive(ctx, f.opts, f.c.request(f.p.Project, u.Ref, u.New, u.Old))
		outcomes = append(outcomes, PushOutcome{Update: u, Result: result, Err: err})
	}
	return outcomes
}

// pack is what a client sends for updates: everything main doesn't have.
func (f *refusedPush) pack(t *testing.T, updates []PushUpdate) []byte {
	t.Helper()
	var revs strings.Builder
	for _, u := range updates {
		revs.WriteString(u.New + "\n")
	}
	revs.WriteString("^" + f.p.Head + "\n")
	return f.packObjects(t, revs.String(), "--revs")
}

func (f *refusedPush) packObjects(t *testing.T, input string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.c.dir, "pack-objects", "--stdout", "-q"}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	pack, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

// commitAfter makes a commit in the clone on top of parent.
func (f *refusedPush) commitAfter(parent, file, message string) string {
	f.c.git("checkout", "-q", "--detach", parent)
	return f.c.commit(file, file+"\n", message)
}

func newBranches(tips map[string]string, names ...string) []PushUpdate {
	var updates []PushUpdate
	for _, name := range names {
		updates = append(updates, PushUpdate{Ref: "refs/heads/" + name, New: tips[name]})
	}
	return updates
}

func eachWay(t *testing.T, run func(t *testing.T, server bool)) {
	for _, server := range []bool{false, true} {
		server := server // go.mod is 1.21
		name := "local"
		if server {
			name = "server"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, server)
		})
	}
}

// A push of many new branches runs the same few git processes for each one,
// however many there are.
func TestPushOfManyBranchesCostsTheSameForEach(t *testing.T) {
	for _, test := range []struct {
		name string
		// per is the most git processes one more branch may take.
		per int
		own bool
	}{
		{"at an existing commit", 3, false},
		{"with a commit of its own", 6, true},
	} {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			eachWay(t, func(t *testing.T, server bool) {
				calls := func(n int) map[string]int {
					f := refusedPushFixture(t)
					var updates []PushUpdate
					for i := 0; i < n; i++ {
						tip := f.p.Head
						if test.own {
							tip = f.commitAfter(f.p.Head, fmt.Sprintf("f%d.txt", i), "Add one")
						}
						updates = append(updates, PushUpdate{Ref: fmt.Sprintf("refs/heads/agent/run-%d", i), New: tip})
					}
					var pack []byte
					if server {
						pack = f.pack(t, updates)
					}
					counts := map[string]int{}
					ctx := git.WithInvocationObserver(context.Background(), func(args []string) { counts[args[0]]++ })
					for _, o := range f.pushAll(t, ctx, server, updates, pack) {
						if o.Err != nil || o.Result.Outcome != ReceiveCreated {
							t.Fatalf("%s: %+v, %v", o.Update.Ref, o.Result, o.Err)
						}
					}
					return counts
				}
				few, many := calls(10), calls(40)
				total := 0
				for name, count := range many {
					more := count - few[name]
					if more%30 != 0 {
						t.Errorf("git %s: %d for 10 branches, %d for 40", name, few[name], count)
					}
					total += more
				}
				if total > 30*test.per {
					t.Errorf("%d git processes per branch, want at most %d: %v for 10, %v for 40", total/30, test.per, few, many)
				}
			})
		})
	}
}

// One push of good and refused refs, names that clash and refs that share new
// commits: each gets its own answer, and a refused ref leaves nothing behind.
func TestPushOfSeveralBranchesAnswersEach(t *testing.T) {
	eachWay(t, func(t *testing.T, server bool) {
		f := refusedPushFixture(t)
		taken := createBranch(t, f.s, f.p.Project, "taken", "")
		putFile(t, taken.Workspace+"/theirs.txt", "theirs\n")
		commitOn(t, f.s, f.p.Project, "taken", "Theirs")
		shared := f.commitAfter(f.p.Head, "shared.txt", "Shared")
		bad := f.commitAfter(shared, "bad.txt", "Bad\n\nClade-Op: commit")
		tips := map[string]string{
			"one": shared, "again": shared,
			"on-shared": f.commitAfter(shared, "on.txt", "On shared"),
			"bad":       bad, "on-bad": f.commitAfter(bad, "over.txt", "Over bad"),
			"taken": f.commitAfter(shared, "taken.txt", "Taken"),
			"Fix":   f.commitAfter(shared, "fix1.txt", "Fix"),
			"fix":   f.commitAfter(shared, "fix2.txt", "fix"),
			"a":     f.commitAfter(shared, "a1.txt", "a"),
			"a/b":   f.commitAfter(shared, "a2.txt", "a b"),
			"last":  f.commitAfter(f.p.Head, "last.txt", "Last"),
		}
		names := []string{"one", "again", "on-shared", "bad", "on-bad", "taken", "Fix", "fix", "a", "a/b", "last"}
		want := map[string]clierr.Code{"bad": clierr.TrailerNotAllowed, "on-bad": clierr.TrailerNotAllowed,
			"taken": clierr.NonFastForward, "fix": clierr.BranchNameConflict, "a/b": clierr.BranchNameConflict}
		commits := map[string]int{"one": 1, "again": 0, "on-shared": 1, "Fix": 1, "a": 1, "last": 1}
		outcomes := f.pushAll(t, context.Background(), server, newBranches(tips, names...), nil)
		for i, o := range outcomes {
			name := names[i]
			if o.Update.Ref != "refs/heads/"+name {
				t.Fatalf("answer %d is for %s", i, o.Update.Ref)
			}
			if code := want[name]; code != "" {
				if o.Err == nil || clierr.From(o.Err).Code != code {
					t.Errorf("%s: %v, want %s", name, o.Err, code)
				}
				continue
			}
			if o.Err != nil || o.Result.Commits != commits[name] {
				t.Errorf("%s: %+v, %v, want %d commits", name, o.Result, o.Err, commits[name])
			}
			if got := branchHead(t, f.s, f.p.Project, name); got != tips[name] {
				t.Errorf("%s is at %s", name, got)
			}
		}
		// The refusals of bad and on-bad name the bad commit.
		for _, i := range []int{3, 4} {
			if err := outcomes[i].Err; err != nil && !strings.Contains(strings.Join(clierr.From(err).Details, "\n"), shortSHA(bad)) {
				t.Errorf("%s: %v", names[i], clierr.From(err).Details)
			}
		}
		for _, name := range []string{"bad", "on-bad", "taken", "fix", "a/b"} {
			present, err := f.s.Executor().ExistingObjects(context.Background(), []string{tips[name]})
			if err != nil || present[tips[name]] {
				t.Errorf("the store has the commit of %s: %v", name, err)
			}
		}
	})
}

// A ref whose pack leans on an object it didn't carry is refused alone.
func TestServePushRefusesOnlyTheRefThatSentTooLittle(t *testing.T) {
	f := refusedPushFixture(t)
	other := createProject(t, f.s, "apps/other", map[string]string{"secret.txt": "theirs\n"})
	secret := runGit(t, f.s.Executor(), "rev-parse", other.Head+":secret.txt")
	tips := map[string]string{}
	var names []string
	var revs strings.Builder
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("good%d", i)
		tips[name] = f.commitAfter(f.p.Head, name+".txt", "Add "+name)
		names = append(names, name)
		revs.WriteString(tips[name] + "\n")
	}
	f.c.git("checkout", "-q", "--detach", f.p.Head)
	f.c.git("update-index", "--add", "--cacheinfo", "100644,"+secret+",stolen.txt")
	tree := f.c.git("write-tree")
	tips["stray"] = f.c.git("commit-tree", tree, "-p", f.p.Head, "-m", "Take")
	names = append(names[:2], append([]string{"stray"}, names[2:]...)...)
	// Everything but the foreign blob.
	revs.WriteString("^" + f.p.Head + "\n")
	cmd := exec.Command("git", "-C", f.c.dir, "rev-list", "--objects", "--no-object-names", "--stdin")
	cmd.Stdin = strings.NewReader(revs.String())
	listed, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	pack := f.packObjects(t, string(listed)+tips["stray"]+"\n"+tree+"\n")
	outcomes := f.pushAll(t, context.Background(), true, newBranches(tips, names...), pack)
	for i, o := range outcomes {
		if names[i] == "stray" {
			wantCode(t, o.Err, clierr.CrossProjectHistory)
		} else if o.Err != nil || o.Result.Commits != 1 {
			t.Errorf("%s: %+v, %v", names[i], o.Result, o.Err)
		}
	}
	present, err := f.s.Executor().ExistingObjects(context.Background(), []string{tips["stray"], tree})
	if err != nil || len(present) != 0 {
		t.Errorf("the store has %v, %v", present, err)
	}
}

// Others create, move and delete branches while a push runs: the locks look
// again, and what a push counted as the project's history is given up when a
// branch that held it goes.
func TestPushSeesBranchesChangedWhileItRuns(t *testing.T) {
	eachWay(t, func(t *testing.T, server bool) {
		f := refusedPushFixture(t)
		ctx := context.Background()
		// A commit by clade, with its trailers, that only the branch gone has.
		gone := createBranch(t, f.s, f.p.Project, "gone", "")
		putFile(t, gone.Workspace+"/theirs.txt", "theirs\n")
		commitOn(t, f.s, f.p.Project, "gone", "Theirs")
		theirs := branchHead(t, f.s, f.p.Project, "gone")
		moving := createBranch(t, f.s, f.p.Project, "moving", "").Head
		own := func(name string) string { return f.commitAfter(f.p.Head, name+".txt", "Add "+name) }
		tips := map[string]string{"first": own("first"), "made": own("made"), "Named": own("named"),
			"moving": own("moving"), "second": own("second"),
			"on-gone": f.commitAfter(theirs, "on-gone.txt", "On gone")}
		names := []string{"first", "made", "Named", "moving", "second", "on-gone"}
		updates := newBranches(tips, names...)
		updates[3].Old = moving
		var pack []byte
		if server {
			pack = f.pack(t, updates)
		}
		// While the first ref is under its locks, after the push read the
		// project's branches.
		observed := atGit("unpack-objects", func() {
			createBranch(t, f.s, f.p.Project, "made", "")
			createBranch(t, f.s, f.p.Project, "named", "")
			putFile(t, f.s.BranchWorkspace(f.p.Project, "moving")+"/moved.txt", "moved\n")
			commitOn(t, f.s, f.p.Project, "moving", "Moved")
			putFile(t, f.p.Workspace+"/main.txt", "main\n")
			commitOn(t, f.s, f.p.Project, "", "Main moves on")
			if _, err := f.s.DeleteBranch(ctx, projectOptions(), f.p.Project, "gone", BranchDeleteOptions{Confirm: "gone"}); err != nil {
				t.Error(err)
			}
		})
		want := []clierr.Code{"", clierr.HeadMoved, clierr.BranchNameConflict, clierr.HeadMoved, "", clierr.TrailerNotAllowed}
		for i, o := range f.pushAll(t, observed, server, updates, pack) {
			switch {
			case want[i] == "" && (o.Err != nil || branchHead(t, f.s, f.p.Project, names[i]) != tips[names[i]]):
				t.Errorf("%s: %+v, %v", names[i], o.Result, o.Err)
			case want[i] != "" && (o.Err == nil || clierr.From(o.Err).Code != want[i]):
				t.Errorf("%s: %v, want %s", names[i], o.Err, want[i])
			}
		}
	})
}
