package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type DeleteOptions struct{ Confirm, Message string }

// DeleteResult keeps main's ref, tombstone and trash at the top level;
// Branches lists every deleted branch, main first.
type DeleteResult struct {
	Project, Ref, Tombstone, Trash string
	Branches                       []DeletedBranch
	Notes                          []string
}

type DeletedBranch struct {
	Branch, Ref, Tombstone, Trash string
}

func (s *Store) Delete(ctx context.Context, opts Options, project string, input DeleteOptions) (DeleteResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return DeleteResult{}, err
	}
	if input.Confirm != project {
		return DeleteResult{}, &clierr.Error{Code: clierr.ConfirmationRequired, Message: "deleting " + project + " requires exact confirmation",
			Hints: []clierr.Hint{clierr.Command("", "delete", project, "--confirm", project)}}
	}
	if err := opts.RequireActor(); err != nil {
		return DeleteResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return DeleteResult{}, err
	}
	message := input.Message
	if message == "" {
		message = "Delete project"
	}
	message, err := validate.CommitMessage(message)
	if err != nil {
		return DeleteResult{}, err
	}
	locks, err := s.creationLocks(ctx, opts, project)
	if err != nil {
		return DeleteResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	if _, err := s.Executor().ProjectHead(ctx, project); err != nil {
		return DeleteResult{}, err
	}
	// The exclusive project lock stops every branch command, so the branch
	// set can't change now. Take the other branch locks in sorted order too.
	branches, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return DeleteResult{}, err
	}
	var names []string
	listed := map[string]bool{}
	for _, branch := range branches {
		names, listed[branch.Name] = append(names, branch.Name), true
	}
	// Plain git can make two branches whose folders are one on macOS; moving
	// them to trash one by one would go wrong.
	if pairs := capitalClashes(names); len(pairs) > 0 {
		return DeleteResult{}, &clierr.Error{Code: clierr.BranchNameConflict,
			Message: fmt.Sprintf("branches %s and %s of project %s differ only in capitals", pairs[0][0], pairs[0][1], project),
			Hints:   []clierr.Hint{clierr.Command("It says how to rename one: ", "verify")}}
	}
	// A ref clade can't read is not a branch it can delete. It stays, and the
	// result says so.
	all, err := s.Executor().BranchRefNames(ctx, project)
	if err != nil {
		return DeleteResult{}, err
	}
	var unread []string
	for _, name := range all {
		if !listed[name] {
			unread = append(unread, s.BranchRef(project, name))
		}
	}
	var requests []lock.Request
	for _, branch := range branches {
		if branch.Name != MainBranch {
			requests = append(requests, lock.Request{Path: s.branchLockPath(project, branch.Name), Mode: lock.Exclusive})
		}
	}
	branchLocks, err := lock.AcquireAll(ctx, opts.LockTimeout, requests...)
	if err != nil {
		return DeleteResult{}, err
	}
	defer branchLocks.Release()
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	stamp := strconv.FormatInt(now.UnixNano(), 10)
	result := DeleteResult{Project: project}
	var deletions []git.RefDeletion
	var missing []bool
	for _, branch := range branches {
		isMissing, err := s.workspaceMissing(project, branch.Name)
		if err != nil {
			return DeleteResult{}, err
		}
		var tree string
		if isMissing {
			tree, err = s.Executor().CommitTree(ctx, branch.Head)
		} else {
			tree, err = s.stage(ctx, project, branch.Name, branch.Head)
		}
		if err != nil {
			return DeleteResult{}, err
		}
		// Uncommitted work and merges in progress are captured, so nothing is lost.
		tombstone, err := s.writeCommit(ctx, opts, commitInput{Tree: tree, Parent: branch.Head, Message: message, Op: "delete", Branch: branch.Name})
		if err != nil {
			return DeleteResult{}, err
		}
		deleted := DeletedBranch{Branch: branch.Name, Tombstone: tombstone, Ref: "refs/clade/deleted/" + project + "/_b/" + branch.Name + "/" + stamp}
		result.Branches = append(result.Branches, deleted)
		deletions = append(deletions, git.RefDeletion{Ref: s.BranchRef(project, branch.Name), Deleted: deleted.Ref, Tombstone: tombstone, Head: branch.Head})
		missing = append(missing, isMissing)
	}
	if ctx, err = noReturn(ctx); err != nil {
		return DeleteResult{}, err
	}
	container := s.deletionContainer(project, stamp)
	// Mkdir is exclusive: never replace an earlier deletion's workspace.
	if err := os.Mkdir(container, 0755); err != nil {
		return DeleteResult{}, storeIOError("create trash directory", container, err)
	}
	defer os.Remove(container) // Only removes an empty container after rollback.
	defer holdTrash(container)()
	var moved []int
	rollback := func(failure error) error {
		for i := len(moved) - 1; i >= 0; i-- {
			b := result.Branches[moved[i]]
			if rollbackErr := os.Rename(b.Trash, s.BranchWorkspace(project, b.Branch)); rollbackErr != nil {
				failure = leftBehind(failure, clierr.Say("Move "+b.Trash+" back to "+s.BranchWorkspace(project, b.Branch)+" to recover the workspace."))
			}
		}
		return failure
	}
	for i := range result.Branches {
		if missing[i] {
			continue
		}
		b := &result.Branches[i]
		b.Trash = filepath.Join(container, trashName(b.Branch, maxName))
		if err := os.Rename(s.BranchWorkspace(project, b.Branch), b.Trash); err != nil {
			b.Trash = ""
			return DeleteResult{}, rollback(storeIOError("move workspace to trash", s.BranchWorkspace(project, b.Branch), err))
		}
		moved = append(moved, i)
	}
	if s.beforeDeleteRefs != nil {
		s.beforeDeleteRefs()
	}
	if err := s.Executor().DeleteRefs(ctx, deletions, opts.Actor.String()); err != nil {
		if errors.Is(err, git.ErrRefStateUnknown) {
			for _, i := range moved {
				b := result.Branches[i]
				err = leftBehind(err, clierr.Say("If clade list still shows "+project+", move "+b.Trash+" back to "+s.BranchWorkspace(project, b.Branch)+"."))
			}
			return DeleteResult{}, err
		}
		return DeleteResult{}, rollback(err)
	}
	main := result.Branches[0]
	result.Ref, result.Tombstone, result.Trash = main.Ref, main.Tombstone, main.Trash
	// The ref transaction has committed; cleanup cannot turn success into an
	// error that would falsely promise unchanged refs.
	if err := os.Remove(s.IndexPath(project)); err != nil && !errors.Is(err, os.ErrNotExist) {
		result.Notes = append(result.Notes, "project deleted; could not remove index cache "+s.IndexPath(project))
	}
	// Merge states and branch creation records go to trash with the
	// workspaces, so undelete can bring them back. Branch names can't start
	// with a dot, so these names never clash with a branch's workspace.
	for _, kept := range []string{"merges", "branch-created"} {
		dir := filepath.Join(s.Root, ".store", kept, filepath.FromSlash(project), "_b")
		if err := os.Rename(dir, filepath.Join(container, "."+kept)); err != nil && !errors.Is(err, os.ErrNotExist) {
			// Not kept is only a lesser undelete; removal still follows.
			result.Notes = append(result.Notes, "project deleted; could not keep "+dir+" in trash")
		}
	}
	for _, dir := range []string{
		filepath.Join(s.Root, ".store", "indexes", filepath.FromSlash(project), "_b"),
		filepath.Join(s.Root, ".store", "merges", filepath.FromSlash(project), "_b"),
		filepath.Join(s.Root, ".store", "branch-created", filepath.FromSlash(project), "_b"),
	} {
		if err := os.RemoveAll(dir); err != nil {
			result.Notes = append(result.Notes, "project deleted; could not remove "+dir)
		}
	}
	// A folder still under branches/ has no branch that clade can read: a
	// leftover, or the workspace of a ref renamed with plain git. It may hold
	// someone's only copy of a file, so it goes to trash.
	left := filepath.Join(s.Root, ".store", "branches", filepath.FromSlash(project), "_b")
	removeEmptyTree(left)
	kept := filepath.Join(container, ".branches")
	if err := os.Rename(left, kept); err == nil {
		result.Notes = append(result.Notes, "folders with files but no branch were under the project; moved to trash, where maintain removes them in time: "+kept)
	} else if !errors.Is(err, os.ErrNotExist) {
		result.Notes = append(result.Notes, "project deleted; could not move "+left+" to trash, so it was left")
	}
	if len(unread) > 0 {
		result.Notes = append(result.Notes, "not deleted, as clade can't read their names: "+strings.Join(unread, ", ")+"; see clade verify")
	}
	return result, nil
}
