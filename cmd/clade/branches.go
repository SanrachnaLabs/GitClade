package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func runBranchCreate(ctx context.Context, inv invocation) error {
	metadata, err := validate.ParseMetadata(inv.flags.metadata)
	if err != nil {
		return err
	}
	result, err := inv.store.CreateBranch(ctx, inv.options, inv.args[0], inv.args[1], engine.BranchCreateOptions{From: inv.flags.from, Metadata: metadata})
	if err != nil {
		return err
	}
	inv.output.Result("created branch %s of %s at %s\nhead: %s\nworkspace: %s\n", result.Branch, result.Project, shortSHA(result.Head), result.Head, result.Workspace)
	return nil
}

func countLabel(n int) string {
	if n > 1000 {
		return "1000+"
	}
	return strconv.Itoa(n)
}

// printBranchTable prints one row per branch. "-" marks an empty cell
// (main's counts and creator, no merge in progress). Only WORKSPACE, the last
// column, may contain spaces.
func printBranchTable(out output, branches []engine.BranchInfo, indent string) {
	nameWidth, mergingWidth, creatorWidth := len("BRANCH"), len("MERGING"), len("CREATED_BY")
	for _, b := range branches {
		nameWidth = max(nameWidth, len(b.Name))
		mergingWidth = max(mergingWidth, len(b.Merging))
		creatorWidth = max(creatorWidth, len(branchCreator(b)))
	}
	row := "%s%-*s  %-12s  %-20s  %-5s  %-6s  %-*s  %-*s  %s\n"
	out.Result(row, indent, nameWidth, "BRANCH", "HEAD", "UPDATED", "AHEAD", "BEHIND", mergingWidth, "MERGING", creatorWidth, "CREATED_BY", "WORKSPACE")
	for _, b := range branches {
		ahead, behind, merging := "-", "-", "-"
		if b.Name != engine.MainBranch {
			ahead, behind = countLabel(b.Ahead), countLabel(b.Behind)
		}
		if b.Merging != "" {
			merging = b.Merging
		}
		out.Result(row, indent, nameWidth, b.Name, shortSHA(b.Head), b.Updated.UTC().Format(time.RFC3339), ahead, behind,
			mergingWidth, merging, creatorWidth, branchCreator(b), b.Workspace)
	}
}

func branchCreator(b engine.BranchInfo) string {
	if b.Created == nil || b.Created.Actor == "" {
		return "-"
	}
	return b.Created.Actor
}

// printBranchBlocks is branch list --full: everything known about each
// branch, one "key: value" line each, blocks separated by a blank line.
func printBranchBlocks(out output, branches []engine.BranchInfo) {
	for i, b := range branches {
		if i > 0 {
			out.Result("\n")
		}
		out.Result("branch: %s\nhead: %s\nworkspace: %s\nupdated: %s\n", b.Name, b.Head, b.Workspace, b.Updated.UTC().Format(time.RFC3339))
		if b.Name != engine.MainBranch {
			out.Result("ahead: %s   behind: %s\n", countLabel(b.Ahead), countLabel(b.Behind))
		}
		if b.Merging != "" {
			out.Result("merging: %s\n", b.Merging)
		}
		if c := b.Created; c != nil {
			out.Result("created: %s by %s", c.CreatedAt.UTC().Format(time.RFC3339), c.Actor)
			if c.Session != "" {
				out.Result("   session: %s", c.Session)
			}
			out.Result("\nfrom: %s (%s)\n", c.From, shortSHA(c.FromCommit))
			for _, m := range c.Meta {
				out.Result("meta: %s=%s\n", m.Key, m.Value)
			}
		}
	}
}

func runBranchList(ctx context.Context, inv invocation) error {
	branches, err := inv.store.Branches(ctx, inv.args[0])
	if err != nil {
		return err
	}
	if inv.flags.full {
		printBranchBlocks(inv.output, branches)
	} else {
		printBranchTable(inv.output, branches, "")
	}
	return nil
}

func runBranchDelete(ctx context.Context, inv invocation) error {
	if inv.flags.messageSet {
		if _, err := validate.CommitMessage(inv.flags.message); err != nil {
			return err
		}
	}
	result, err := inv.store.DeleteBranch(ctx, inv.options, inv.args[0], inv.args[1], engine.BranchDeleteOptions{Confirm: inv.flags.confirm, Message: inv.flags.message})
	if err != nil {
		return err
	}
	merged := "NOT merged into main"
	if result.Merged {
		merged = "merged into main"
	}
	inv.output.Result("deleted branch %s of %s (%s)\nref: %s\n", result.Branch, result.Project, merged, result.Ref)
	if result.Tombstone != "" {
		inv.output.Result("tombstone: %s\n", result.Tombstone)
	}
	if result.Trash != "" {
		inv.output.Result("trash: %s\n", result.Trash)
	}
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}

// conflictDetail adds git's own message where the kind alone says too little.
func conflictDetail(c git.Conflict) string {
	switch c.Kind {
	case git.ConflictContent, git.ConflictAddAdd, git.ConflictBinary:
		return ""
	}
	return c.Message
}

func runMerge(ctx context.Context, inv invocation) error {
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
	project, from := inv.args[0], inv.args[1]
	result, err := inv.store.Merge(ctx, inv.options, project, from, engine.MergeOptions{
		Into: v.into, Message: v.message, ExpectedHead: v.expectedHead, NoFF: v.noFF, DryRun: v.dryRun,
	})
	if err != nil {
		return err
	}
	fromLabel := fmt.Sprintf("%s (%s)", result.From, shortSHA(result.FromCommit))
	prefix := ""
	if result.DryRun {
		prefix = "dry run: "
	}
	switch result.Outcome {
	case engine.MergeUpToDate:
		inv.output.Result("already up to date: %s is in %s\n", fromLabel, result.Into)
		return nil
	case engine.MergeFastForward:
		if result.DryRun {
			inv.output.Result("dry run: would fast-forward %s %s..%s (merging %s)\n", result.Into, shortSHA(result.Previous), shortSHA(result.FromCommit), result.From)
		} else {
			inv.output.Result("fast-forward %s %s..%s (merged %s)\n", result.Into, shortSHA(result.Previous), shortSHA(result.Head), result.From)
		}
	case engine.MergeMerged:
		if result.DryRun {
			inv.output.Result("dry run: would merge %s into %s cleanly\n", fromLabel, result.Into)
		} else {
			inv.output.Result("merged %s into %s: new head %s\n", fromLabel, result.Into, result.Head)
		}
	case engine.MergeConflicted:
		inv.output.Result("%sCONFLICT merging %s into %s\n", prefix, fromLabel, result.Into)
		width := 0
		for _, c := range result.Conflicts {
			if len(c.Kind) > width {
				width = len(c.Kind)
			}
		}
		for _, c := range result.Conflicts {
			if detail := conflictDetail(c); detail != "" {
				inv.output.Result("  %-*s  %s   %s\n", width, c.Kind, c.Path, detail)
			} else {
				inv.output.Result("  %-*s  %s\n", width, c.Kind, c.Path)
			}
		}
		if result.DryRun {
			inv.output.Result("%d conflicted files; nothing was changed\n", len(result.Conflicts))
			return &clierr.Error{Code: clierr.MergeConflict, Hints: []string{
				"merging would stop with conflicts. Run it without --dry-run to resolve them in " + onTarget(project, result.Into) + "'s workspace,",
				"or update " + from + " from " + result.Into + " first: clade merge " + project + " " + result.Into + " --into " + from}}
		}
		inv.output.Result("workspace: %s\n", result.Workspace)
		message := engine.MergeSubject(result.From, result.Into)
		if v.messageSet {
			message = v.message
		}
		return &clierr.Error{Code: clierr.MergeConflict, Hints: []string{
			"edit the files above to resolve the <<<<<<< ||||||| ======= >>>>>>> markers, then run:",
			"  clade commit " + project + branchArgs(result.Into) + " -m " + shellArgument(message),
			"to abort: clade restore " + project + branchArgs(result.Into) + " --rev HEAD --discard"}}
	}
	if len(result.Summary.Changes) > 0 {
		inv.output.Result("%s\n", formatTotals(result.Summary))
		printChanges(inv.output, result.Summary, 1000, "clade diff "+project+branchArgs(result.Into)+" --from "+result.Previous+" --to "+result.Head)
	}
	return nil
}
