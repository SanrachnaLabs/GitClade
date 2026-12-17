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
	if inv.output.json {
		for _, d := range page.Deletions {
			if err := inv.output.JSON(newDeletionJSON(d)); err != nil {
				return err
			}
		}
		return nextPageJSON(inv.output, page.NextCursor)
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
	if inv.output.json {
		return inv.output.JSON(newUndeleteJSON(result))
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

type deletionJSON struct {
	Schema    int                 `json:"schema"`
	Project   string              `json:"project"`
	DeletedAt string              `json:"deleted_at"`
	Actor     string              `json:"actor,omitempty"`
	Branches  []deletedBranchJSON `json:"branches"`
}

func newDeletionJSON(d engine.Deletion) deletionJSON {
	out := deletionJSON{Schema: schemaVersion, Project: d.Project, DeletedAt: timeJSON(d.At), Actor: d.Actor, Branches: []deletedBranchJSON{}}
	for _, b := range d.Branches {
		out.Branches = append(out.Branches, deletedBranchJSON{Branch: b.Branch, Ref: b.Ref, Tombstone: b.Tombstone})
	}
	return out
}

type undeletedBranchJSON struct {
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Workspace   string `json:"workspace"`
	Uncommitted bool   `json:"uncommitted"`
	Rebuilt     bool   `json:"rebuilt"`
}

type undeleteJSON struct {
	Schema    int                   `json:"schema"`
	Project   string                `json:"project"`
	Source    string                `json:"source"`
	DeletedAt string                `json:"deleted_at"`
	Actor     string                `json:"actor,omitempty"`
	Head      string                `json:"head"`
	Workspace string                `json:"workspace"`
	Branches  []undeletedBranchJSON `json:"branches"`
	Notes     []string              `json:"notes,omitempty"`
}

func newUndeleteJSON(r engine.UndeleteResult) undeleteJSON {
	out := undeleteJSON{Schema: schemaVersion, Project: r.Project, Source: r.Source, DeletedAt: timeJSON(r.Deletion.At), Actor: r.Deletion.Actor, Head: r.Head, Workspace: r.Workspace, Branches: []undeletedBranchJSON{}, Notes: r.Notes}
	for _, b := range r.Branches {
		out.Branches = append(out.Branches, undeletedBranchJSON{Branch: b.Branch, Head: b.Head, Workspace: b.Workspace, Uncommitted: b.Uncommitted, Rebuilt: b.Rebuilt})
	}
	return out
}
