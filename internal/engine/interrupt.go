package engine

import (
	"context"
	"errors"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// The end of a write (04 §6). The ref update is the commit point. A command
// that has started to change files others can see finishes rather than stops:
// a killed git leaves half-written files, and undoing those isn't reliable.

// noReturn is the point of no return, called right before the first such
// change. It fails if the command was already interrupted. The context it
// returns is never cancelled, and keeps ctx's values, so git children still
// inherit the locks.
func noReturn(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return ctx, err
	}
	return context.WithoutCancel(ctx), nil
}

// leftBehind adds to a failure what was left as it is and how to fix it. The
// result is shown even if the command was interrupted too.
func leftBehind(err error, hints ...clierr.Hint) error {
	result := *clierr.From(err)
	result.Hints = append(append([]clierr.Hint(nil), result.Hints...), hints...)
	result.Final = true
	return &result
}

// switchAndMove brings a branch's clean workspace from commit head to target
// with the git command forward, then moves the ref with move. A ref that did
// not move takes the workspace back, which loses nothing: it was just checked
// to be clean, and the branch lock is still held. If nobody can tell whether
// the ref moved, the workspace is left as it is.
func (s *Store) switchAndMove(ctx context.Context, project, branch, head, target string, forward []string, move func() error) error {
	executor := s.BranchExecutor(project, branch)
	if _, err := executor.Run(ctx, forward, git.RunOptions{}); err != nil {
		return restoreRecovery(project, branch, git.Failure(err))
	}
	moveErr := move()
	if moveErr == nil {
		return nil
	}
	if errors.Is(moveErr, git.ErrRefStateUnknown) {
		return leftBehind(moveErr,
			clierr.Say("The workspace of "+branchLabel(project, branch)+" was left with the new files."),
			branchCommand("Then look at it: ", "status", project, branch),
			branchCommand("If it shows them as uncommitted changes, the branch didn't move; put the old files back: ", "restore", project, branch, "--rev", "HEAD", "--discard"))
	}
	if _, err := executor.Run(ctx, []string{"read-tree", "-m", "-u", target, head}, git.RunOptions{}); err != nil {
		return restoreRecovery(project, branch, moveErr)
	}
	return moveErr
}
