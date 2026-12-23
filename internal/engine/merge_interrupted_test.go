package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// gitThatStops puts a git in front of PATH that stops instead of updating a
// workspace while the returned file exists: what is left is what a kill at
// that point leaves.
func gitThatStops(t *testing.T) (while string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	while = filepath.Join(dir, "stop")
	script := `#!/bin/sh
case " $* " in *" read-tree --reset -u "*)
	if [ -e '` + while + `' ]; then echo 'fatal: stopped' >&2; exit 128; fi ;;
esac
exec '` + real + `' "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return while
}

// A merge that stopped before its files were in the workspace left no conflict
// markers. Committing then would record the merge without what it brings, and
// no later merge would bring it again.
func TestCommitRefusesAMergeWhoseFilesNeverArrived(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p, _, _, main := setupConflict(t, s)
	while := gitThatStops(t)
	putFile(t, while, "")
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err == nil {
		t.Fatal("the merge was not stopped")
	}
	if err := os.Remove(while); err != nil {
		t.Fatal(err)
	}

	for _, input := range []CommitOptions{{Message: "Merge"}, {Message: "Merge", AllowConflictMarkers: true}} {
		_, err := s.Commit(ctx, projectOptions(), p.Project, input)
		wantCode(t, err, clierr.MergeInProgress)
	}
	if head := branchHead(t, s, p.Project, MainBranch); head != main.Head {
		t.Fatalf("main moved to %s", head)
	}
	status, err := s.Status(ctx, projectOptions(), p.Project)
	if err != nil || status.Merge == nil || !strings.Contains(strings.Join(status.Notes, "\n"), "stopped before") {
		t.Fatalf("status = %+v, %v", status, err)
	}

	// Aborting and merging again brings everything.
	if _, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true}); err != nil {
		t.Fatal(err)
	}
	if again, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil || again.Outcome != MergeConflicted {
		t.Fatalf("merge again = %+v, %v", again, err)
	}
	_, err = s.Commit(ctx, projectOptions(), p.Project, CommitOptions{Message: "Merge"})
	wantCode(t, err, clierr.UnresolvedConflicts)
}

// The same for an update, also when paths of it are settled, and for a
// rollout's conflict branch, which must not count as holding the update.
func TestUpdateWhoseFilesNeverArrived(t *testing.T) {
	s, names := conflictingFixture(t, 1, 1)
	ctx := context.Background()
	project := names[0]
	while := gitThatStops(t)
	putFile(t, while, "")
	if _, err := s.Update(ctx, projectOptions(), project, UpdateOptions{}); err == nil {
		t.Fatal("the update was not stopped")
	}
	if err := os.Remove(while); err != nil {
		t.Fatal(err)
	}
	state, err := s.readMergeState(project, MainBranch)
	if err != nil || state == nil || len(state.Conflicts) == 0 {
		t.Fatalf("state = %+v, %v", state, err)
	}
	_, err = s.Commit(ctx, projectOptions(), project, CommitOptions{Message: "Update"})
	wantCode(t, err, clierr.MergeInProgress)
	_, err = s.Update(ctx, projectOptions(), project, UpdateOptions{TakeUpstream: []string{state.Conflicts[0].Path}})
	wantCode(t, err, clierr.MergeInProgress)
}

// The store's folder may have any name, also one git's lists of folders split.
func TestStoreInAFolderWithAColon(t *testing.T) {
	for _, name := range []string{"a:b", `"quoted"`, `back\slash:"x"`} {
		root := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(root, 0755); err != nil {
			t.Fatal(err)
		}
		opts := projectOptions()
		opts.Root = root
		s, err := Init(context.Background(), opts, nil)
		if err != nil {
			t.Fatalf("%s: init: %v", name, err)
		}
		p := createProject(t, s, "apps/site", map[string]string{"a.txt": "one\n"})
		putFile(t, filepath.Join(p.Workspace, "b.txt"), "two\n")
		if _, err := s.Commit(context.Background(), opts, p.Project, CommitOptions{Message: "Second"}); err != nil {
			t.Errorf("%s: commit: %v", name, err)
		}
	}
}
