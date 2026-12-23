package engine

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// Plain git can make two branches whose folders are one on macOS. A command on
// either would then read or change the other's files.
func TestWritesRefusedForBranchesThatDifferInCapitals(t *testing.T) {
	t.Parallel()
	s, template, fork := templateAndFork(t, map[string]string{"file.txt": "one\n"})
	ctx := context.Background()
	opts := projectOptions()
	project := fork.Project
	work := createBranch(t, s, project, "fix", "").Workspace
	createBranch(t, s, project, "other", "")
	commitOn(t, s, project, "other", "Other")
	head := branchHead(t, s, project, "fix")
	runGit(t, s.Executor(), "update-ref", s.BranchRef(project, "Fix"), head)
	edit(t, s, template.Project, "Newer", map[string]string{"new.txt": "new\n"})
	clone := newCloneFixture(t, s, project)
	tip := clone.commit("pushed.txt", "pushed\n", "Pushed")
	putFile(t, filepath.Join(work, "file.txt"), "unsaved\n")
	refs := func() string { return runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)") }
	before := refs()

	refused := func(command, name string, err error) {
		t.Helper()
		if err == nil || clierr.From(err).Code != clierr.BranchNameConflict {
			t.Errorf("%s %s: %v, want %s", command, name, err, clierr.BranchNameConflict)
		}
	}
	for _, name := range []string{"Fix", "fix"} {
		_, err := s.StatusBranch(ctx, opts, project, name)
		refused("status", name, err)
		_, err = s.Diff(ctx, opts, project, DiffOptions{Branch: name, From: "HEAD", To: "WORKSPACE", MaxBytes: 65536})
		refused("diff", name, err)
		_, err = s.Merge(ctx, opts, project, "other", MergeOptions{Into: name})
		refused("merge", name, err)
		_, err = s.Update(ctx, opts, project, UpdateOptions{Branch: name})
		refused("update", name, err)
		_, err = s.Update(ctx, opts, project, UpdateOptions{Branch: name, Skip: true, Message: "no"})
		refused("update --skip", name, err)
		_, err = s.Receive(ctx, opts, clone.request(project, "refs/heads/"+name, tip, head))
		refused("push", name, err)
		_, err = s.Restore(ctx, opts, project, RestoreOptions{Branch: name, Revision: "HEAD", Discard: true})
		refused("restore", name, err)
		_, err = s.Commit(ctx, opts, project, CommitOptions{Branch: name, Message: "Mine"})
		refused("commit", name, err)
		// History is safe to read.
		if _, err := s.Diff(ctx, opts, project, DiffOptions{Branch: name, From: "HEAD", To: "HEAD", MaxBytes: 65536}); err != nil {
			t.Errorf("diff of commits on %s: %v", name, err)
		}
	}
	for _, name := range []string{"Fix", "fix"} {
		_, err := s.DeleteBranch(ctx, opts, project, name, BranchDeleteOptions{Confirm: name})
		refused("branch delete", name, err)
	}
	if got := refs(); got != before {
		t.Errorf("refs changed:\n%s\nwas:\n%s", got, before)
	}
	if got := readFile(t, filepath.Join(work, "file.txt")); got != "unsaved\n" {
		t.Errorf("fix's file is %q", got)
	}

	// What verify advises: another name for one of them.
	runGit(t, s.Executor(), "update-ref", s.BranchRef(project, "renamed"), head)
	runGit(t, s.Executor(), "update-ref", "-d", s.BranchRef(project, "Fix"))
	if _, err := s.Commit(ctx, opts, project, CommitOptions{Branch: "fix", Message: "Mine"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(ctx, opts, project, RestoreOptions{Branch: "renamed", Revision: "HEAD", Discard: true}); err != nil {
		t.Fatal(err)
	}
	if status, err := s.StatusBranch(ctx, opts, project, "renamed"); err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("status of the renamed branch = %+v, %v", status, err)
	}
}

// The same when only a part of the names differs in capitals: agent/x and
// Agent/y share the folder agent. And main's index is Main's.
func TestWritesRefusedForGroupsAndMainThatDifferInCapitals(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"file.txt": "one\n"})
	ctx := context.Background()
	opts := projectOptions()
	createBranch(t, s, fork.Project, "agent/x", "")
	createBranch(t, s, fork.Project, "agent/z", "")
	for _, name := range []string{"Agent/y", "Main"} {
		runGit(t, s.Executor(), "update-ref", s.BranchRef(fork.Project, name), fork.Head)
	}
	for _, name := range []string{"agent/x", "agent/z", "Agent/y", "main", "Main"} {
		_, err := s.StatusBranch(ctx, opts, fork.Project, name)
		if err == nil || clierr.From(err).Code != clierr.BranchNameConflict {
			t.Errorf("status %s: %v", name, err)
		}
	}
	_, err := s.Emancipate(ctx, opts, fork.Project, EmancipateOptions{Reason: "own way"})
	wantCode(t, err, clierr.BranchNameConflict)
	// A branch that shares nothing with them is as usual.
	createBranch(t, s, fork.Project, "apart", "")
	if _, err := s.StatusBranch(ctx, opts, fork.Project, "apart"); err != nil {
		t.Fatal(err)
	}
}
