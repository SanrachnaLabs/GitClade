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
	if inv.output.json {
		return inv.output.JSON(newStatusJSON(result, inv.flags.limit))
	}
	inv.output.Result("project: %s\nbranch: %s\nhead: %s\n", result.Project, result.Branch, result.Head)
	if len(result.Summary.Changes) == 0 {
		inv.output.Result("state: clean\n")
	} else {
		inv.output.Result("state: dirty, %s\n", formatTotals(result.Summary))
		printChanges(inv.output, result.Summary, inv.flags.limit, "use --limit to see more")
	}
	if merge := result.Merge; merge != nil {
		if merge.IsUpdate() {
			inv.output.Result("updating from %s (%s)\n", merge.From, shortSHA(merge.FromCommit))
		} else {
			inv.output.Result("merging: %s (%s)\n", merge.From, shortSHA(merge.FromCommit))
		}
		if len(result.Unresolved) > 0 {
			inv.output.Result("unresolved:\n")
			for _, path := range result.Unresolved {
				inv.output.Result("  %s\n", path)
			}
		}
		for _, hint := range mergeHints(result) {
			inv.output.Hint("%s", hint.Text)
		}
	}
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}

// mergeHints are status's next steps while a merge is in progress.
func mergeHints(result engine.StatusResult) []clierr.Hint {
	label := "all conflicts resolved; finish with: "
	if len(result.Unresolved) > 0 {
		label = "resolve the markers, then: "
	}
	target := append([]string{result.Project}, branchArgv(result.Branch)...)
	abort := clierr.Command("to abort: ", append(append([]string{"restore"}, target...), "--rev", "HEAD", "--discard")...)
	if result.Merge.FilesPending {
		return []clierr.Hint{abort}
	}
	return []clierr.Hint{
		clierr.Command(label, append(append([]string{"commit"}, target...), "-m", result.Merge.CommitSubject(result.Branch))...),
		abort,
	}
}

func newStatusJSON(result engine.StatusResult, limit int) statusJSON {
	out := statusJSON{Schema: schemaVersion, Project: result.Project, Branch: result.Branch, Head: result.Head, State: "clean", summaryJSON: newSummaryJSON(result.Summary, limit), Notes: result.Notes}
	if len(result.Summary.Changes) > 0 {
		out.State = "dirty"
	}
	if merge := result.Merge; merge != nil {
		state := &mergeStateJSON{From: merge.From, FromCommit: merge.FromCommit, Base: merge.Base, StartedAt: merge.StartedAt,
			StartedBy: merge.Actor.Kind + ":" + merge.Actor.ID, Conflicts: []conflictJSON{}, Unresolved: append([]string{}, result.Unresolved...)}
		if merge.IsUpdate() {
			state.Op, state.Source = "update", &forkParentJSON{Project: merge.Source.Project, Branch: merge.Source.Branch}
		}
		for _, c := range merge.Conflicts {
			state.Conflicts = append(state.Conflicts, conflictJSON{Path: c.Path, Kind: c.Kind})
		}
		out.Merging = state
		out.Hints = hintsJSON(mergeHints(result)...)
	}
	return out
}

// branchArgs renders " -b <branch>" for commands shown to the user, or
// nothing for main.
func branchArgs(branch string) string {
	if branch == "" || branch == engine.MainBranch {
		return ""
	}
	return " -b " + branch
}

// branchArgv is branchArgs as arguments: nil for main.
func branchArgv(branch string) []string {
	if branch == "" || branch == engine.MainBranch {
		return nil
	}
	return []string{"-b", branch}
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
	if inv.output.json {
		out := commitJSON{Schema: schemaVersion, Project: result.Project, Branch: result.Branch, Committed: !result.NothingToCommit, Head: result.Head,
			Previous: result.Previous, summaryJSON: newSummaryJSON(result.Summary, 1000), Notes: result.Notes}
		if result.Updated {
			out.Updated = &originJSON{Project: result.UpdateSource.Project, Branch: result.UpdateSource.Branch, Commit: result.MergedCommit}
		} else if result.MergedFrom != "" {
			out.Merged = &originJSON{Branch: result.MergedFrom, Commit: result.MergedCommit}
		}
		return inv.output.JSON(out)
	}
	if result.NothingToCommit {
		inv.output.Result("nothing to commit\nhead: %s\n", result.Head)
		return nil
	}
	inv.output.Result("committed %s on %s\nprevious: %s\n", result.Head, onTarget(result.Project, result.Branch), result.Previous)
	if result.Updated {
		inv.output.Result("updated from: %s (%s)\n", result.MergedFrom, shortSHA(result.MergedCommit))
	} else if result.MergedFrom != "" {
		inv.output.Result("merged: %s (%s)\n", result.MergedFrom, shortSHA(result.MergedCommit))
	}
	inv.output.Result("%s\n", formatTotals(result.Summary))
	printChanges(inv.output, result.Summary, 1000, "clade diff "+result.Project+branchArgs(result.Branch)+" --from "+result.Previous+" --to "+result.Head)
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}
