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
	Revision, Message, ExpectedHead string
	Discard, DryRun                 bool
}

type RestoreResult struct {
	Project, Target, Head, DiscardedTree string
	NewCommit, DryRun, AlreadyAt         bool
	Summary                              ChangeSummary
}

func (s *Store) Restore(ctx context.Context, opts Options, project string, input RestoreOptions) (RestoreResult, error) {
	if err := validate.ProjectID(project); err != nil {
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
	locks, err := s.workspaceLocks(ctx, opts, project)
	if err != nil {
		return RestoreResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return RestoreResult{}, err
	}
	if input.ExpectedHead != "" && !strings.EqualFold(input.ExpectedHead, head) {
		return RestoreResult{}, headMoved(project, strings.ToLower(input.ExpectedHead), head)
	}
	target, err := s.Executor().ResolveRevision(ctx, project, head, input.Revision)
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
	missing, err := s.workspaceMissing(project)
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
		tree, err = s.stageIndex(ctx, project, head, filepath.Join(scratch, "index"))
	} else {
		tree, err = s.stage(ctx, project, head)
	}
	if err != nil {
		return RestoreResult{}, err
	}
	dirty := tree != headTree
	if (dirty || missing) && !input.Discard {
		summary, err := s.CompareTrees(ctx, headTree, tree)
		if err != nil {
			return RestoreResult{}, err
		}
		return RestoreResult{}, dirtyWorkspace(project, input.Revision, summary)
	}
	result := RestoreResult{Project: project, Target: target, Head: head, NewCommit: targetTree != headTree, DryRun: input.DryRun}
	result.Summary, err = s.CompareTrees(ctx, tree, targetTree)
	if err != nil {
		return RestoreResult{}, err
	}
	if dirty {
		result.DiscardedTree = tree
	}
	result.AlreadyAt = !missing && !result.NewCommit && len(result.Summary.Changes) == 0
	if input.DryRun || result.AlreadyAt {
		return result, nil
	}
	if message == "" {
		message = "Restore to " + target[:12]
	}
	if missing {
		if err := os.MkdirAll(s.WorkspacePath(project), 0755); err != nil {
			return RestoreResult{}, restoreRecovery(project, storeIOError("recreate workspace", s.WorkspacePath(project), err))
		}
		// Rebuild from the empty W, so read-tree writes every target file.
		if err := os.MkdirAll(filepath.Dir(s.IndexPath(project)), 0755); err != nil {
			return RestoreResult{}, restoreRecovery(project, storeIOError("create index directory", s.IndexPath(project), err))
		}
		if err := os.Remove(s.IndexPath(project) + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return RestoreResult{}, restoreRecovery(project, storeIOError("remove abandoned index lock", s.IndexPath(project), err))
		}
		if err := rebuildIndex(ctx, s.WorkspaceExecutor(project), s.IndexPath(project), tree); err != nil {
			return RestoreResult{}, restoreRecovery(project, err)
		}
	}
	if s.beforeRestoreWorkspace != nil {
		s.beforeRestoreWorkspace()
	}
	if _, err := s.WorkspaceExecutor(project).Run(ctx, []string{"read-tree", "--reset", "-u", targetTree}, git.RunOptions{}); err != nil {
		return RestoreResult{}, restoreRecovery(project, git.Failure(err))
	}
	if result.NewCommit {
		newHead, err := s.writeCommit(ctx, opts, commitInput{Tree: targetTree, Parent: head, Message: message, Op: "restore", RestoredFrom: target})
		if err != nil {
			return RestoreResult{}, restoreRecovery(project, err)
		}
		if err := s.Executor().UpdateRef(ctx, s.MainRef(project), newHead, head, "restore", opts.Actor.String()); err != nil {
			return RestoreResult{}, restoreRecovery(project, err)
		}
		result.Head = newHead
	}
	return result, nil
}

// workspaceMissing only accepts absent directories. Existing non-directories
// and symlinks retain requireWorkspace's error rather than being overwritten.
func (s *Store) workspaceMissing(project string) (bool, error) {
	err := s.requireWorkspace(project)
	if err == nil {
		return false, nil
	}
	if clierr.From(err).Code == clierr.WorkspaceMissing {
		if _, statErr := os.Lstat(s.WorkspacePath(project)); errors.Is(statErr, os.ErrNotExist) {
			return true, nil
		}
	}
	return false, err
}

func dirtyWorkspace(project, revision string, summary ChangeSummary) error {
	noun := "changes"
	if len(summary.Changes) == 1 {
		noun = "change"
	}
	result := &clierr.Error{Code: clierr.DirtyWorkspace,
		Message: fmt.Sprintf("project %s has %d uncommitted %s", project, len(summary.Changes), noun),
		Hints: []string{"keep them:  clade commit " + project + " -m \"<message>\"",
			"drop them:  clade restore " + project + " --rev " + revision + " --discard"}}
	for _, change := range summary.Changes {
		line := fmt.Sprintf("%s %s (+%d -%d)", change.Status, change.Path, change.Additions, change.Deletions)
		if change.Binary {
			line = fmt.Sprintf("%s %s (binary)", change.Status, change.Path)
		}
		result.Details = append(result.Details, line)
	}
	return result
}

func restoreRecovery(project string, err error) error {
	result := *clierr.From(err)
	result.Hints = append(append([]string(nil), result.Hints...), "clade restore "+project+" --rev HEAD --discard")
	return &result
}
