package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type RestoreOptions struct {
	Branch, Revision, Message, ExpectedHead string
	Discard, DryRun                         bool
}

type RestoreResult struct {
	Project, Branch, Target, Head, DiscardedTree string
	NewCommit, DryRun, AlreadyAt                 bool
	// MergeAborted names the branch whose merge was in progress and dropped (for
	// an update, "update from <upstream>").
	MergeAborted string
	Summary      ChangeSummary
}

func (s *Store) Restore(ctx context.Context, opts Options, project string, input RestoreOptions) (RestoreResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return RestoreResult{}, err
	}
	branch, err := selectBranch(input.Branch)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := opts.RequireActor(); err != nil {
		return RestoreResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return RestoreResult{}, err
	}
	if _, err := git.ParseRevision(input.Revision, false); err != nil {
		return RestoreResult{}, err
	}
	if input.ExpectedHead != "" {
		if err := validate.ExpectedHead(input.ExpectedHead); err != nil {
			return RestoreResult{}, err
		}
	}
	message := input.Message
	if message != "" {
		var err error
		message, err = validate.CommitMessage(message)
		if err != nil {
			return RestoreResult{}, err
		}
	}
	locks, err := s.workspaceLocks(ctx, opts, project, branch)
	if err != nil {
		return RestoreResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return RestoreResult{}, err
	}
	if input.ExpectedHead != "" && !strings.EqualFold(input.ExpectedHead, head) {
		return RestoreResult{}, headMoved(project, branch, strings.ToLower(input.ExpectedHead), head)
	}
	merge, err := s.loadMergeState(ctx, project, branch, head, true)
	if err != nil {
		return RestoreResult{}, err
	}
	target, err := s.resolve(ctx, project, head, input.Revision)
	if err != nil {
		return RestoreResult{}, err
	}
	headTree, err := s.Executor().CommitTree(ctx, head)
	if err != nil {
		return RestoreResult{}, err
	}
	targetTree, err := s.Executor().CommitTree(ctx, target)
	if err != nil {
		return RestoreResult{}, err
	}
	missing, err := s.workspaceMissing(project, branch)
	if err != nil {
		return RestoreResult{}, err
	}
	var tree string
	if missing {
		// Delay mkdir until after validation, the discard check and dry-run.
		// An absent workspace is an empty snapshot, never the stale index cache.
		tree, err = s.Executor().EmptyTree(ctx)
	} else if input.DryRun {
		var scratch string
		scratch, err = os.MkdirTemp(filepath.Join(s.Root, ".store", "tmp"), "restore-")
		if err != nil {
			return RestoreResult{}, storeIOError("create preview index directory", s.Root, err)
		}
		defer os.RemoveAll(scratch)
		tree, err = s.stageIndex(ctx, project, branch, head, filepath.Join(scratch, "index"))
	} else {
		tree, err = s.stage(ctx, project, branch, head)
	}
	if err != nil {
		return RestoreResult{}, err
	}
	dirty := tree != headTree
	if (dirty || missing || merge != nil) && !input.Discard {
		summary, err := s.CompareTrees(ctx, headTree, tree)
		if err != nil {
			return RestoreResult{}, err
		}
		failure := dirtyWorkspace(project, branch, input.Revision, summary)
		if merge != nil {
			failure.Message = "a merge of " + merge.From + " is in progress on " + branchLabel(project, branch)
			failure.Hints = []clierr.Hint{branchCommand("finish it:  ", "commit", project, branch, "-m", MergeSubject(merge.From, branch)),
				branchCommand("abort it:   ", "restore", project, branch, "--rev", input.Revision, "--discard")}
		}
		return RestoreResult{}, failure
	}
	result := RestoreResult{Project: project, Branch: branch, Target: target, Head: head, NewCommit: targetTree != headTree, DryRun: input.DryRun}
	if merge != nil {
		result.MergeAborted = merge.Display()
	}
	result.Summary, err = s.CompareTrees(ctx, tree, targetTree)
	if err != nil {
		return RestoreResult{}, err
	}
	if dirty {
		result.DiscardedTree = tree
	}
	result.AlreadyAt = !missing && !result.NewCommit && len(result.Summary.Changes) == 0 && merge == nil
	if !missing && !result.AlreadyAt {
		if err := s.checkIgnoredObstructions(ctx, s.Executor(), project, branch, tree, targetTree, "restore"); err != nil {
			return RestoreResult{}, err
		}
	}
	if input.DryRun || result.AlreadyAt {
		return result, nil
	}
	if message == "" {
		message = "Restore to " + target[:12]
	}
	// Written first: it changes nothing anyone sees until the ref points at it.
	var newHead string
	if result.NewCommit {
		if newHead, err = s.writeCommit(ctx, opts, commitInput{Tree: targetTree, Parent: head, Message: message, Op: "restore", Branch: branch, RestoredFrom: target}); err != nil {
			return RestoreResult{}, err
		}
	}
	if ctx, err = noReturn(ctx); err != nil {
		return RestoreResult{}, err
	}
	// Delete the merge state before touching files: an interrupted restore
	// then leaves a plain dirty workspace, never a half-aborted merge.
	if merge != nil {
		if err := s.removeMergeState(project, branch); err != nil {
			return RestoreResult{}, err
		}
	}
	workspace, index := s.BranchWorkspace(project, branch), s.BranchIndexPath(project, branch)
	if missing {
		if err := os.MkdirAll(workspace, 0755); err != nil {
			return RestoreResult{}, restoreRecovery(project, branch, storeIOError("recreate workspace", workspace, err))
		}
		// Rebuild from the empty W, so read-tree writes every target file.
		if err := os.MkdirAll(filepath.Dir(index), 0755); err != nil {
			return RestoreResult{}, restoreRecovery(project, branch, storeIOError("create index directory", index, err))
		}
		if err := os.Remove(index + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return RestoreResult{}, restoreRecovery(project, branch, storeIOError("remove abandoned index lock", index, err))
		}
		if err := rebuildIndex(ctx, s.BranchExecutor(project, branch), index, tree); err != nil {
			return RestoreResult{}, restoreRecovery(project, branch, err)
		}
	}
	if s.beforeRestoreWorkspace != nil {
		s.beforeRestoreWorkspace()
	}
	if _, err := s.BranchExecutor(project, branch).Run(ctx, []string{"read-tree", "--reset", "-u", targetTree}, git.RunOptions{}); err != nil {
		return RestoreResult{}, restoreRecovery(project, branch, git.Failure(err))
	}
	if result.NewCommit {
		if err := s.Executor().UpdateRef(ctx, s.BranchRef(project, branch), newHead, head, "restore", opts.Actor.String()); err != nil {
			return RestoreResult{}, restoreRecovery(project, branch, err)
		}
		result.Head = newHead
	}
	return result, nil
}

func dirtyWorkspace(project, branch, revision string, summary ChangeSummary) *clierr.Error {
	noun := "changes"
	if len(summary.Changes) == 1 {
		noun = "change"
	}
	subject := "project " + project
	if branch != MainBranch {
		subject = "branch " + branch + " of " + project
	}
	result := &clierr.Error{Code: clierr.DirtyWorkspace,
		Message: fmt.Sprintf("%s has %d uncommitted %s", subject, len(summary.Changes), noun),
		Hints: []clierr.Hint{branchCommand("keep them:  ", "commit", project, branch, "-m", "<message>"),
			branchCommand("drop them:  ", "restore", project, branch, "--rev", revision, "--discard")}}
	files := make([]map[string]any, 0, min(len(summary.Changes), clierr.MaxJSONDetails))
	for i, change := range summary.Changes {
		if i < clierr.MaxJSONDetails {
			files = append(files, map[string]any{"status": change.Status, "path": change.Path, "added": change.Additions, "removed": change.Deletions, "binary": change.Binary})
		}
		line := fmt.Sprintf("%s %s (+%d -%d)", change.Status, change.Path, change.Additions, change.Deletions)
		if change.Binary {
			line = fmt.Sprintf("%s %s (binary)", change.Status, change.Path)
		}
		result.Details = append(result.Details, line)
	}
	result.Data = map[string]any{"files": files}
	if len(summary.Changes) > len(files) {
		result.Data["files_omitted"] = len(summary.Changes) - len(files)
	}
	return result
}

func restoreRecovery(project, branch string, err error) error {
	result := *clierr.From(err)
	result.Hints = append(append([]clierr.Hint(nil), result.Hints...), branchCommand("", "restore", project, branch, "--rev", "HEAD", "--discard"))
	result.Final = true
	return &result
}
