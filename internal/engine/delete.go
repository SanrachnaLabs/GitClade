package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type DeleteOptions struct{ Confirm, Message string }

type DeleteResult struct {
	Project, Ref, Tombstone, Trash string
	Notes                          []string
}

func (s *Store) Delete(ctx context.Context, opts Options, project string, input DeleteOptions) (DeleteResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return DeleteResult{}, err
	}
	if input.Confirm != project {
		return DeleteResult{}, &clierr.Error{Code: clierr.ConfirmationRequired, Message: "deleting " + project + " requires exact confirmation",
			Hints: []string{"clade delete " + project + " --confirm " + project}}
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
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return DeleteResult{}, err
	}
	missing, err := s.workspaceMissing(project)
	if err != nil {
		return DeleteResult{}, err
	}
	var tree string
	if missing {
		tree, err = s.Executor().CommitTree(ctx, head)
	} else {
		tree, err = s.stage(ctx, project, head)
	}
	if err != nil {
		return DeleteResult{}, err
	}
	tombstone, err := s.writeCommit(ctx, opts, commitInput{Tree: tree, Parent: head, Message: message, Op: "delete"})
	if err != nil {
		return DeleteResult{}, err
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	stamp := strconv.FormatInt(now.UnixNano(), 10)
	result := DeleteResult{Project: project, Tombstone: tombstone, Ref: "refs/clade/deleted/" + project + "/_b/main/" + stamp}
	if !missing {
		container := filepath.Join(s.Root, ".store", "trash", strings.ReplaceAll(project, "/", "%2F")+"-"+stamp)
		// Mkdir is exclusive: never replace an earlier deletion's workspace.
		if err := os.Mkdir(container, 0755); err != nil {
			return DeleteResult{}, storeIOError("create trash directory", container, err)
		}
		defer os.Remove(container) // Only removes an empty container after rollback.
		result.Trash = filepath.Join(container, "main")
		if err := os.Rename(s.WorkspacePath(project), result.Trash); err != nil {
			return DeleteResult{}, storeIOError("move workspace to trash", result.Trash, err)
		}
	}
	if s.beforeDeleteRefs != nil {
		s.beforeDeleteRefs()
	}
	if err := s.Executor().DeleteProjectRefs(ctx, s.MainRef(project), result.Ref, tombstone, head, opts.Actor.String()); err != nil {
		if result.Trash != "" {
			if rollbackErr := os.Rename(result.Trash, s.WorkspacePath(project)); rollbackErr != nil {
				failure := *clierr.From(err)
				failure.Hints = append(append([]string(nil), failure.Hints...), "Move "+result.Trash+" back to "+s.WorkspacePath(project)+" to recover the workspace.")
				return DeleteResult{}, &failure
			}
		}
		return DeleteResult{}, err
	}
	if err := os.Remove(s.IndexPath(project)); err != nil && !errors.Is(err, os.ErrNotExist) {
		// The ref transaction has committed; cleanup cannot turn success into
		// an error that would falsely promise unchanged refs.
		result.Notes = append(result.Notes, "project deleted; could not remove index cache "+s.IndexPath(project))
	}
	return result, nil
}
