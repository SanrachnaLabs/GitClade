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
	result, err := inv.store.Status(ctx, inv.options, inv.args[0])
	if err != nil {
		return err
	}
	inv.output.Result("project: %s\nhead: %s\n", result.Project, result.Head)
	if len(result.Summary.Changes) == 0 {
		inv.output.Result("state: clean\n")
		return nil
	}
	inv.output.Result("state: dirty, %s\n", formatTotals(result.Summary))
	printChanges(inv.output, result.Summary, inv.flags.limit, "use --limit to see more")
	return nil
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
		Message: inv.flags.message, Metadata: metadata, ExpectedHead: inv.flags.expectedHead, AllowEmpty: inv.flags.allowEmpty,
	})
	if err != nil {
		return err
	}
	if result.NothingToCommit {
		inv.output.Result("nothing to commit\nhead: %s\n", result.Head)
		return nil
	}
	inv.output.Result("committed %s on %s\nprevious: %s\n%s\n", result.Head, result.Project, result.Previous, formatTotals(result.Summary))
	printChanges(inv.output, result.Summary, 1000, "clade diff "+result.Project+" --from "+result.Previous+" --to "+result.Head)
	return nil
}
