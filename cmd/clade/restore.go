package main

import (
	"context"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func runRestore(ctx context.Context, inv invocation) error {
	v := inv.flags
	if v.expectedHeadSet {
		if err := validate.ExpectedHead(v.expectedHead); err != nil {
			return err
		}
	}
	if v.messageSet {
		if _, err := validate.CommitMessage(v.message); err != nil {
			return err
		}
	}
	result, err := inv.store.Restore(ctx, inv.options, inv.args[0], engine.RestoreOptions{
		Branch: v.branch, Revision: v.rev, Message: v.message, ExpectedHead: v.expectedHead, Discard: v.discard, DryRun: v.dryRun,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(newRestoreJSON(inv, result))
	}
	short := result.Target[:12]
	switch {
	case result.DryRun:
		would := "would not make a commit"
		if result.NewCommit {
			would = "would make a new commit"
		}
		inv.output.Result("dry run: restore %s to %s %s\n", onTarget(result.Project, result.Branch), short, would)
	case result.AlreadyAt:
		inv.output.Result("already at %s; nothing to restore\n", short)
	case result.NewCommit:
		inv.output.Result("restored %s to %s: new head %s\n", onTarget(result.Project, result.Branch), short, result.Head)
	default:
		inv.output.Result("workspace reset to %s (no new commit)\n", short)
	}
	if len(result.Summary.Changes) > 0 {
		inv.output.Result("%s\n", formatTotals(result.Summary))
		printChanges(inv.output, result.Summary, len(result.Summary.Changes), "")
	}
	if result.MergeAborted != "" {
		if result.DryRun {
			inv.output.Result("would abort merge: %s\n", result.MergeAborted)
		} else {
			inv.output.Result("merge aborted: %s\n", result.MergeAborted)
		}
	}
	if !result.DryRun && result.DiscardedTree != "" {
		inv.output.Result("discarded uncommitted changes: tree %s\n", result.DiscardedTree)
		inv.output.Result("recover with: %s\n", recoverCommand(inv, result.DiscardedTree))
	}
	return nil
}

func recoverCommand(inv invocation, tree string) string {
	return "git --git-dir=" + shellArgument(inv.store.GitDir) + " archive " + tree + " | tar -x -C <dir>"
}

func newRestoreJSON(inv invocation, result engine.RestoreResult) restoreJSON {
	out := restoreJSON{Schema: schemaVersion, Project: result.Project, Branch: result.Branch, Target: result.Target, DryRun: result.DryRun,
		NewCommit: result.NewCommit, Head: result.Head, summaryJSON: newSummaryJSON(result.Summary, len(result.Summary.Changes)), MergeAborted: result.MergeAborted}
	switch {
	case result.AlreadyAt:
		out.Outcome = "already_at"
	case result.NewCommit:
		out.Outcome = "restored"
	default:
		out.Outcome = "reset"
	}
	if !result.DryRun && result.DiscardedTree != "" {
		out.DiscardedTree, out.Recover = result.DiscardedTree, recoverCommand(inv, result.DiscardedTree)
	}
	return out
}

func runDelete(ctx context.Context, inv invocation) error {
	if inv.flags.messageSet {
		if _, err := validate.CommitMessage(inv.flags.message); err != nil {
			return err
		}
	}
	result, err := inv.store.Delete(ctx, inv.options, inv.args[0], engine.DeleteOptions{Confirm: inv.flags.confirm, Message: inv.flags.message})
	if err != nil {
		return err
	}
	if inv.output.json {
		out := deleteJSON{Schema: schemaVersion, Project: result.Project, Branches: []deletedBranchJSON{}, Notes: result.Notes}
		for _, b := range result.Branches {
			out.Branches = append(out.Branches, deletedBranchJSON{Branch: b.Branch, Ref: b.Ref, Tombstone: b.Tombstone, Trash: b.Trash})
		}
		return inv.output.JSON(out)
	}
	if len(result.Branches) > 1 {
		inv.output.Result("deleted %s (%d branches)\n", result.Project, len(result.Branches))
	} else {
		inv.output.Result("deleted %s\n", result.Project)
	}
	for _, branch := range result.Branches {
		inv.output.Result("ref: %s\ntombstone: %s\n", branch.Ref, branch.Tombstone)
		if branch.Trash != "" {
			inv.output.Result("trash: %s\n", branch.Trash)
		}
	}
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}
