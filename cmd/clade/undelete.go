package main

import (
	"context"
	"strconv"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

func runDeleted(ctx context.Context, inv invocation) error {
	page, err := inv.store.Deleted(ctx, engine.DeletedOptions{Prefix: inv.flags.prefix, Limit: inv.flags.limit, Cursor: inv.flags.cursor})
	if err != nil {
		return err
	}
	width, actorWidth := 26, 16
	for _, d := range page.Deletions {
		width, actorWidth = max(width, len(d.Project)), max(actorWidth, len(d.Actor))
	}
	inv.output.Result("%-*s  %-20s  %-*s  %s\n", width, "PROJECT", "DELETED AT", actorWidth, "BY", "BRANCHES")
	for _, d := range page.Deletions {
		actor := d.Actor
		if actor == "" {
			actor = "-"
		}
		inv.output.Result("%-*s  %-20s  %-*s  %d\n", width, d.Project, d.At.Format(time.RFC3339), actorWidth, actor, len(d.Branches))
	}
	if page.NextCursor != "" {
		next := "clade deleted --cursor " + page.NextCursor
		if inv.flags.prefixSet {
			next += " --prefix " + shellArgument(inv.flags.prefix)
		}
		if inv.flags.limitSet {
			next += " --limit " + strconv.Itoa(inv.flags.limit)
		}
		inv.output.Note("more deletions; next page: %s", next)
	}
	return nil
}

func runUndelete(ctx context.Context, inv invocation) error {
	result, err := inv.store.Undelete(ctx, inv.options, inv.args[0], engine.UndeleteOptions{At: inv.flags.at, As: inv.flags.as})
	if err != nil {
		return err
	}
	line := "undeleted " + result.Source
	if result.Project != result.Source {
		line += " as " + result.Project
	}
	if len(result.Branches) > 1 {
		line += " (" + strconv.Itoa(len(result.Branches)) + " branches)"
	}
	inv.output.Result("%s\n", line)
	actor := result.Deletion.Actor
	if actor == "" {
		actor = "unknown actor"
	}
	inv.output.Result("deleted: %s by %s\nhead: %s\nworkspace: %s\n", result.Deletion.At.Format(time.RFC3339), actor, result.Head, result.Workspace)
	if len(result.Branches) > 1 {
		width := len("BRANCH")
		for _, b := range result.Branches {
			width = max(width, len(b.Branch))
		}
		inv.output.Result("branches:\n  %-*s  %-12s  %s\n", width, "BRANCH", "HEAD", "WORKSPACE")
		for _, b := range result.Branches {
			inv.output.Result("  %-*s  %-12s  %s\n", width, b.Branch, b.Head[:12], b.Workspace)
		}
	}
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}
