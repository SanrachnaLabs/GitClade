package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func runCreate(ctx context.Context, inv invocation) error {
	result, err := inv.store.Create(ctx, inv.options, inv.args[0], engine.CreateOptions{Message: inv.flags.message, Adopt: inv.flags.adopt})
	if err != nil {
		return err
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
	result, err := inv.store.Fork(ctx, inv.options, inv.args[0], inv.args[1], engine.ForkOptions{Revision: inv.flags.rev, Message: inv.flags.message})
	if err != nil {
		return err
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
	width := 26
	for _, project := range page.Projects {
		if len(project.Project) > width {
			width = len(project.Project)
		}
	}
	inv.output.Result("%-*s  %-12s  %s\n", width, "PROJECT", "HEAD", "UPDATED")
	for _, project := range page.Projects {
		inv.output.Result("%-*s  %-12s  %s\n", width, project.Project, project.Head[:12], project.Updated.UTC().Format(time.RFC3339))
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

func shellArgument(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/-", r))
	}) < 0 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func runInfo(ctx context.Context, inv invocation) error {
	info, err := inv.store.Info(ctx, inv.args[0])
	if err != nil {
		return err
	}
	inv.output.Result("project: %s\nworkspace: %s\nhead: %s\nupdated: %s\n", info.Project, info.Workspace, info.Head, info.Updated.UTC().Format(time.RFC3339))
	if info.ForkedFrom != "" {
		inv.output.Result("forked from: %s\n", info.ForkedFrom)
	}
	if info.WorkspaceMissing {
		inv.output.Result("workspace state: missing\n")
		inv.output.Note("%s", fmt.Sprintf("clade restore %s --rev HEAD --discard", info.Project))
	}
	return nil
}
