package engine

import (
	"context"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type StatusResult struct {
	Project, Branch, Head string
	Summary               ChangeSummary
	// Merge is set while a merge is in progress on the branch.
	Merge      *MergeState
	Unresolved []string
	// Notes are warnings that are not errors, such as a .clade-own that
	// doesn't parse (roadmap spec 23).
	Notes []string
}

type CommitOptions struct {
	Branch, Message, ExpectedHead string
	Metadata                      []validate.MetadataEntry
	AllowEmpty                    bool
	AllowConflictMarkers          bool
}

type CommitResult struct {
	Project, Branch, Head, Previous string
	NothingToCommit                 bool
	// MergedFrom is set when this commit finished a merge; for an update it is
	// the upstream (project, with @branch unless main), and Updated is true.
	MergedFrom, MergedCommit string
	Updated                  bool
	UpdateSource             *MergeSource
	Summary                  ChangeSummary
	Notes                    []string
}

func (s *Store) Status(ctx context.Context, opts Options, project string) (StatusResult, error) {
	return s.StatusBranch(ctx, opts, project, "")
}

func (s *Store) StatusBranch(ctx context.Context, opts Options, project, branch string) (StatusResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return StatusResult{}, err
	}
	branch, err := selectBranch(branch)
	if err != nil {
		return StatusResult{}, err
	}
	locks, err := s.workspaceLocks(ctx, opts, project, branch)
	if err != nil {
		return StatusResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return StatusResult{}, err
	}
	state, err := s.loadMergeState(ctx, project, branch, head, false)
	if err != nil {
		return StatusResult{}, err
	}
	if err := s.requireWorkspace(project, branch); err != nil {
		return StatusResult{}, err
	}
	tree, err := s.stage(ctx, project, branch, head)
	if err != nil {
		return StatusResult{}, err
	}
	summary, err := s.CompareTrees(ctx, head, tree)
	if err != nil {
		return StatusResult{}, err
	}
	result := StatusResult{Project: project, Branch: branch, Head: head, Summary: summary, Merge: state}
	if result.Notes, err = s.ownFileNotes(ctx, project, branch, head, tree, summary.Changes); err != nil {
		return StatusResult{}, err
	}
	if state != nil {
		result.Unresolved, err = s.unresolvedFiles(project, branch, state)
		if err != nil {
			return StatusResult{}, err
		}
		if state.FilesPending {
			result.Notes = append(result.Notes, state.Display()+": "+filesPendingNote)
		}
	}
	return result, nil
}

func (s *Store) Commit(ctx context.Context, opts Options, project string, input CommitOptions) (CommitResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return CommitResult{}, err
	}
	branch, err := selectBranch(input.Branch)
	if err != nil {
		return CommitResult{}, err
	}
	if err := opts.RequireActor(); err != nil {
		return CommitResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return CommitResult{}, err
	}
	message, err := validate.CommitMessage(input.Message)
	if err != nil {
		return CommitResult{}, err
	}
	if err := validate.Metadata(input.Metadata); err != nil {
		return CommitResult{}, err
	}
	if input.ExpectedHead != "" {
		if err := validate.ExpectedHead(input.ExpectedHead); err != nil {
			return CommitResult{}, err
		}
	}
	locks, err := s.workspaceLocks(ctx, opts, project, branch)
	if err != nil {
		return CommitResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return CommitResult{}, err
	}
	if input.ExpectedHead != "" && !strings.EqualFold(input.ExpectedHead, head) {
		return CommitResult{}, headMoved(project, branch, strings.ToLower(input.ExpectedHead), head)
	}
	state, err := s.loadMergeState(ctx, project, branch, head, false)
	if err != nil {
		return CommitResult{}, err
	}
	if err := s.requireWorkspace(project, branch); err != nil {
		return CommitResult{}, err
	}
	if state != nil && state.FilesPending {
		return CommitResult{}, mergeInProgress(project, branch, state)
	}
	if state != nil && !input.AllowConflictMarkers {
		unresolved, err := s.unresolvedFiles(project, branch, state)
		if err != nil {
			return CommitResult{}, err
		}
		if len(unresolved) > 0 {
			return CommitResult{}, &clierr.Error{Code: clierr.UnresolvedConflicts,
				Message: "conflicted files of " + branchLabel(project, branch) + " still contain conflict markers", Details: unresolved,
				Data: map[string]any{"paths": unresolved},
				Hints: []clierr.Hint{clierr.Say("Remove the <<<<<<< ||||||| ======= >>>>>>> markers, then commit again."),
					clierr.Say("If such a line is real content, commit with --allow-conflict-markers."),
					branchCommand("To abort the merge: ", "restore", project, branch, "--rev", "HEAD", "--discard")}}
		}
	}
	tree, err := s.stage(ctx, project, branch, head)
	if err != nil {
		return CommitResult{}, err
	}
	result := CommitResult{Project: project, Branch: branch, Head: head, Previous: head}
	// Calculate the complete result before the CAS: a failed summary must not
	// report an error after a commit has already advanced the ref.
	result.Summary, err = s.CompareTrees(ctx, head, tree)
	if err != nil {
		return CommitResult{}, err
	}
	commit := commitInput{Tree: tree, Parent: head, Message: message, Op: "commit", Branch: branch, Metadata: input.Metadata}
	if state != nil {
		// A merge commit is written even when the tree is unchanged: the
		// merge itself is what must be recorded.
		commit.Op, commit.SecondParent, commit.MergedFrom = "merge", state.FromCommit, state.From+"@"+state.FromCommit
		if state.IsUpdate() {
			// An update is finished as an update: its trailer says where it came from.
			commit.Op, commit.MergedFrom = opUpdate, ""
			commit.UpdatedFrom = state.Source.Project + "@" + state.Source.Branch + "@" + state.FromCommit
			result.Updated, result.UpdateSource = true, state.Source
		}
		result.MergedFrom, result.MergedCommit = state.From, state.FromCommit
	} else if len(result.Summary.Changes) == 0 && !input.AllowEmpty {
		result.NothingToCommit = true
		return result, nil
	}
	newHead, err := s.writeCommit(ctx, opts, commit)
	if err != nil {
		return CommitResult{}, err
	}
	if err := s.Executor().UpdateRef(ctx, s.BranchRef(project, branch), newHead, head, commit.Op, opts.Actor.String()); err != nil {
		return CommitResult{}, err
	}
	result.Head = newHead
	if state != nil {
		// The ref has moved; a leftover file is cleaned up by the next command's
		// stale-state check, so report it only as a note.
		if err := s.removeMergeState(project, branch); err != nil {
			result.Notes = append(result.Notes, "merge committed; could not remove merge state file "+s.MergeStatePath(project, branch))
		}
	}
	return result, nil
}

func headMoved(project, branch, expected, head string) error {
	subject := "project head moved for " + project
	if branch != MainBranch {
		subject = "branch head moved for " + branchLabel(project, branch)
	}
	return &clierr.Error{Code: clierr.HeadMoved, Message: subject, Retryable: true,
		Details: []string{"expected: " + expected, "head: " + head},
		Data:    map[string]any{"expected": expected, "head": head},
		Hints: []clierr.Hint{branchCommand("", "diff", project, branch, "--from", expected, "--to", head),
			clierr.Say("Retry with --expected-head " + head + ".")}}
}
