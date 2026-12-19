package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/ownfile"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func runCreate(ctx context.Context, inv invocation) error {
	result, err := inv.store.Create(ctx, inv.options, inv.args[0], engine.CreateOptions{Message: inv.flags.message, Adopt: inv.flags.adopt})
	if err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(projectJSON{Schema: schemaVersion, Project: result.Project, Branch: engine.MainBranch, Head: result.Head, Workspace: result.Workspace, Notes: result.Notes})
	}
	inv.output.Result("created %s\nhead: %s\nworkspace: %s\n", result.Project, result.Head, result.Workspace)
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}

func runFork(ctx context.Context, inv invocation) error {
	if inv.flags.messageSet {
		if _, err := validate.CommitMessage(inv.flags.message); err != nil {
			return err
		}
	}
	result, err := inv.store.Fork(ctx, inv.options, inv.args[0], inv.args[1], engine.ForkOptions{Branch: inv.flags.branch, Revision: inv.flags.rev, Message: inv.flags.message})
	if err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(projectJSON{Schema: schemaVersion, Project: result.Project, Branch: engine.MainBranch, Head: result.Head, Workspace: result.Workspace,
			ForkedFrom: &originJSON{Project: result.Source, Branch: inv.flags.branch, Commit: result.SourceSHA}, Notes: result.Notes})
	}
	inv.output.Result("forked %s (%s) to %s\nhead: %s\nworkspace: %s\n", result.Source, result.SourceSHA[:12], result.Project, result.Head, result.Workspace)
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}

func runList(ctx context.Context, inv invocation) error {
	page, err := inv.store.List(ctx, engine.ListOptions{Prefix: inv.flags.prefix, Limit: inv.flags.limit, Cursor: inv.flags.cursor})
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, project := range page.Projects {
			if err := inv.output.JSON(listItemJSON{Schema: schemaVersion, Project: project.Project, Head: project.Head, Branches: project.Branches, Updated: timeJSON(project.Updated)}); err != nil {
				return err
			}
		}
		return nextPageJSON(inv.output, page.NextCursor)
	}
	width := 26
	for _, project := range page.Projects {
		if len(project.Project) > width {
			width = len(project.Project)
		}
	}
	inv.output.Result("%-*s  %-12s  %-8s  %s\n", width, "PROJECT", "HEAD", "BRANCHES", "UPDATED")
	for _, project := range page.Projects {
		inv.output.Result("%-*s  %-12s  %-8d  %s\n", width, project.Project, project.Head[:12], project.Branches, project.Updated.UTC().Format(time.RFC3339))
	}
	if page.NextCursor != "" {
		next := "clade list --cursor " + page.NextCursor
		if inv.flags.prefixSet {
			next += " --prefix " + shellArgument(inv.flags.prefix)
		}
		if inv.flags.limitSet {
			next += " --limit " + strconv.Itoa(inv.flags.limit)
		}
		inv.output.Note("more projects; next page: %s", next)
	}
	return nil
}

func shellArgument(value string) string { return clierr.Quote(value) }

// nextPageJSON ends a --json list that has another page.
func nextPageJSON(out output, cursor string) error {
	if cursor == "" {
		return nil
	}
	return out.JSON(pageJSON{Schema: schemaVersion, NextCursor: cursor})
}

func runInfo(ctx context.Context, inv invocation) error {
	info, err := inv.store.InfoBranch(ctx, inv.args[0], inv.flags.branch)
	if err != nil {
		return err
	}
	if inv.output.json {
		out := infoJSON{Schema: schemaVersion, Project: info.Project, Branch: info.Branch, Workspace: info.Workspace, Head: info.Head,
			Updated: timeJSON(info.Updated), ForkedFrom: forkOrigin(info.Origin), WorkspaceMissing: info.WorkspaceMissing, Branches: []branchJSON{},
			Emancipated: newEmancipatedJSON(info.Emancipated), Forks: info.Forks, Owned: append([]string{}, info.Owned...)}
		if e := info.OwnedError; e != nil {
			out.OwnedError = fmt.Sprintf("%s line %d: %s", ownfile.FileName, e.Line, e.Reason)
		}
		if p := info.Parent; p != nil {
			out.Parent = &forkParentJSON{Project: p.Project, Branch: p.Branch}
			if info.Emancipated == nil {
				out.Upstream = out.Parent
			}
		}
		for _, b := range info.Branches {
			out.Branches = append(out.Branches, newBranchJSON(b))
		}
		if info.WorkspaceMissing {
			out.Hints = hintsJSON(clierr.Command("recreate it: ", append(append([]string{"restore", info.Project}, branchArgv(info.Branch)...), "--rev", "HEAD", "--discard")...))
		}
		return inv.output.JSON(out)
	}
	inv.output.Result("project: %s\n", info.Project)
	if info.Branch != engine.MainBranch {
		inv.output.Result("branch: %s\n", info.Branch)
	}
	inv.output.Result("workspace: %s\nhead: %s\nupdated: %s\n", info.Workspace, info.Head, info.Updated.UTC().Format(time.RFC3339))
	if info.ForkedFrom != "" {
		inv.output.Result("forked from: %s\n", info.ForkedFrom)
	}
	if p := info.Parent; p != nil {
		inv.output.Result("parent: %s@%s\n", p.Project, p.Branch)
		if e := info.Emancipated; e != nil {
			inv.output.Result("upstream: none (emancipated %s by %s%s)\n", dateOnly(e.At), e.Actor, quotedReason(e.Reason))
		} else {
			inv.output.Result("upstream: %s@%s\n", p.Project, p.Branch)
		}
	}
	if info.Forks > 0 {
		inv.output.Result("forks: %d\n", info.Forks)
	}
	if e := info.OwnedError; e != nil {
		inv.output.Result("owned: invalid (%s line %d: %s)\n", ownfile.FileName, e.Line, e.Reason)
	} else if len(info.Owned) > 0 {
		inv.output.Result("owned (%s):\n", ownfile.FileName)
		for _, pattern := range info.Owned {
			inv.output.Result("  %s\n", pattern)
		}
	}
	if info.WorkspaceMissing {
		inv.output.Result("workspace state: missing\n")
		inv.output.Note("%s", fmt.Sprintf("clade restore %s%s --rev HEAD --discard", info.Project, branchArgs(info.Branch)))
	}
	inv.output.Result("branches:\n")
	printBranchTable(inv.output, info.Branches, "  ")
	return nil
}
