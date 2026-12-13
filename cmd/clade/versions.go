package main

import (
	"context"
	"fmt"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func formatChange(change git.FileChange) string {
	if change.Binary {
		return fmt.Sprintf("  %s %s (binary)", change.Status, change.Path)
	}
	return fmt.Sprintf("  %s %s (+%d -%d)", change.Status, change.Path, change.Additions, change.Deletions)
}

func formatTotals(summary engine.ChangeSummary) string {
	noun := "files"
	if len(summary.Changes) == 1 {
		noun = "file"
	}
	return fmt.Sprintf("%d %s changed (+%d -%d)", len(summary.Changes), noun, summary.Additions, summary.Deletions)
}

// printChanges bounds only the displayed paths; summary totals stay complete.
func printChanges(out output, summary engine.ChangeSummary, limit int, continuation string) {
	for i, change := range summary.Changes {
		if i == limit {
			break
		}
		out.Result("%s\n", formatChange(change))
	}
	if len(summary.Changes) > limit {
		out.Note("showing %d of %d changed files; %s", limit, len(summary.Changes), continuation)
	}
}

func runStatus(ctx context.Context, inv invocation) error {
	if inv.flags.limit < 1 || inv.flags.limit > 10000 {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "status limit must be in 1..10000"}
	}
	result, err := inv.store.StatusBranch(ctx, inv.options, inv.args[0], inv.flags.branch)
	if err != nil {
		return err
	}
	inv.output.Result("project: %s\nbranch: %s\nhead: %s\n", result.Project, result.Branch, result.Head)
	if len(result.Summary.Changes) == 0 {
		inv.output.Result("state: clean\n")
	} else {
		inv.output.Result("state: dirty, %s\n", formatTotals(result.Summary))
		printChanges(inv.output, result.Summary, inv.flags.limit, "use --limit to see more")
	}
	if merge := result.Merge; merge != nil {
		inv.output.Result("merging: %s (%s)\n", merge.From, shortSHA(merge.FromCommit))
		if len(result.Unresolved) > 0 {
			inv.output.Result("unresolved:\n")
			for _, path := range result.Unresolved {
				inv.output.Result("  %s\n", path)
			}
			inv.output.Hint("resolve the markers, then: clade commit %s%s -m %s", result.Project, branchArgs(result.Branch), shellArgument(engine.MergeSubject(merge.From, result.Branch)))
		} else {
			inv.output.Hint("all conflicts resolved; finish with: clade commit %s%s -m %s", result.Project, branchArgs(result.Branch), shellArgument(engine.MergeSubject(merge.From, result.Branch)))
		}
		inv.output.Hint("to abort: clade restore %s%s --rev HEAD --discard", result.Project, branchArgs(result.Branch))
	}
	return nil
}

// branchArgs renders " -b <branch>" for commands shown to the user, or
// nothing for main.
func branchArgs(branch string) string {
	if branch == "" || branch == engine.MainBranch {
		return ""
	}
	return " -b " + branch
}

// onTarget names project@branch, or only the project for main.
func onTarget(project, branch string) string {
	if branch == "" || branch == engine.MainBranch {
		return project
	}
	return project + "@" + branch
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func runCommit(ctx context.Context, inv invocation) error {
	metadata, err := validate.ParseMetadata(inv.flags.metadata)
	if err != nil {
		return err
	}
	if inv.flags.expectedHeadSet {
		if err := validate.ExpectedHead(inv.flags.expectedHead); err != nil {
			return err
		}
	}
	result, err := inv.store.Commit(ctx, inv.options, inv.args[0], engine.CommitOptions{
		Branch: inv.flags.branch, Message: inv.flags.message, Metadata: metadata, ExpectedHead: inv.flags.expectedHead,
		AllowEmpty: inv.flags.allowEmpty, AllowConflictMarkers: inv.flags.allowConflictMarkers,
	})
	if err != nil {
		return err
	}
	if result.NothingToCommit {
		inv.output.Result("nothing to commit\nhead: %s\n", result.Head)
		return nil
	}
	inv.output.Result("committed %s on %s\nprevious: %s\n", result.Head, onTarget(result.Project, result.Branch), result.Previous)
	if result.MergedFrom != "" {
		inv.output.Result("merged: %s (%s)\n", result.MergedFrom, shortSHA(result.MergedCommit))
	}
	inv.output.Result("%s\n", formatTotals(result.Summary))
	printChanges(inv.output, result.Summary, 1000, "clade diff "+result.Project+branchArgs(result.Branch)+" --from "+result.Previous+" --to "+result.Head)
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}
