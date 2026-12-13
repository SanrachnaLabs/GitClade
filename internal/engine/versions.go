package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type StatusResult struct {
	Project, Head string
	Summary       ChangeSummary
}

type CommitOptions struct {
	Message, ExpectedHead string
	Metadata              []validate.MetadataEntry
	AllowEmpty            bool
}

type CommitResult struct {
	Project, Head, Previous string
	NothingToCommit         bool
	Summary                 ChangeSummary
}

func (s *Store) workspaceLocks(ctx context.Context, opts Options, project string) (*lock.Group, error) {
	return lock.AcquireAll(ctx, opts.LockTimeout,
		lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Shared},
		lock.Request{Path: s.BranchLockPath(project), Mode: lock.Exclusive})
}

// requireWorkspace checks the path without following workspace or ancestor
// symlinks, as create does. Never stage content outside the project's folder.
func (s *Store) requireWorkspace(project string) error {
	path := s.Root
	for _, part := range strings.Split(project, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || (err == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0) {
			return &clierr.Error{Code: clierr.WorkspaceMissing, Message: "workspace is missing for " + project,
				Hints: []string{"clade restore " + project + " --rev HEAD --discard"}}
		}
		if err != nil {
			return storeIOError("inspect workspace", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return contentError(clierr.SymlinkNotAllowed, "workspace path contains a symlink", []string{path}, "Replace the symlink with a directory.")
		}
	}
	return nil
}

func (s *Store) Status(ctx context.Context, opts Options, project string) (StatusResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return StatusResult{}, err
	}
	locks, err := s.workspaceLocks(ctx, opts, project)
	if err != nil {
		return StatusResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return StatusResult{}, err
	}
	if err := s.requireWorkspace(project); err != nil {
		return StatusResult{}, err
	}
	tree, err := s.stage(ctx, project, head)
	if err != nil {
		return StatusResult{}, err
	}
	summary, err := s.CompareTrees(ctx, head, tree)
	if err != nil {
		return StatusResult{}, err
	}
	return StatusResult{Project: project, Head: head, Summary: summary}, nil
}

func (s *Store) Commit(ctx context.Context, opts Options, project string, input CommitOptions) (CommitResult, error) {
	if err := validate.ProjectID(project); err != nil {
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
	locks, err := s.workspaceLocks(ctx, opts, project)
	if err != nil {
		return CommitResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return CommitResult{}, err
	}
	if input.ExpectedHead != "" && !strings.EqualFold(input.ExpectedHead, head) {
		return CommitResult{}, headMoved(project, strings.ToLower(input.ExpectedHead), head)
	}
	if err := s.requireWorkspace(project); err != nil {
		return CommitResult{}, err
	}
	tree, err := s.stage(ctx, project, head)
	if err != nil {
		return CommitResult{}, err
	}
	result := CommitResult{Project: project, Head: head, Previous: head}
	// Calculate the complete result before the CAS: a failed summary must not
	// report an error after a commit has already advanced the ref.
	result.Summary, err = s.CompareTrees(ctx, head, tree)
	if err != nil {
		return CommitResult{}, err
	}
	if len(result.Summary.Changes) == 0 && !input.AllowEmpty {
		result.NothingToCommit = true
		return result, nil
	}
	newHead, err := s.writeCommit(ctx, opts, commitInput{Tree: tree, Parent: head, Message: message, Op: "commit", Metadata: input.Metadata})
	if err != nil {
		return CommitResult{}, err
	}
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), newHead, head, "commit", opts.Actor.String()); err != nil {
		return CommitResult{}, err
	}
	result.Head = newHead
	return result, nil
}

func headMoved(project, expected, head string) error {
	return &clierr.Error{Code: clierr.HeadMoved, Message: "project head moved for " + project, Retryable: true,
		Details: []string{"expected: " + expected, "head: " + head},
		Hints: []string{"clade diff " + project + " --from " + expected + " --to " + head,
			"Retry with --expected-head " + head + "."}}
}
