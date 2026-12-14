package main

import (
	"context"
	"fmt"
	"sort"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func runStats(ctx context.Context, inv invocation) error {
	s, err := inv.store.Stats(ctx)
	if err != nil {
		return err
	}
	o := s.Objects
	inv.output.Result("projects:           %d\nbranches:           %d\ndeleted projects:   %d\ndeleted branches:   %d\nmerges in progress: %d\n",
		s.Projects, s.Branches, s.DeletedProjects, s.DeletedBranches, s.MergesInProgress)
	inv.output.Result("objects:            %d (loose %d)\npacks:              %d, %s\nloose:              %s\n",
		o.Loose+o.InPack, o.Loose, o.Packs, formatBytes(o.PackBytes), formatBytes(o.LooseBytes))
	inv.output.Result("workspaces:         %s in %d files (tracked files at heads)\ntrash:              %d %s, %s\n",
		formatBytes(s.WorkspaceBytes), s.WorkspaceFiles, s.TrashEntries, plural(s.TrashEntries, "entry", "entries"), formatBytes(s.TrashBytes))
	for _, note := range s.Notes {
		inv.output.Note("%s", note)
	}
	return nil
}

func runVerify(ctx context.Context, inv invocation) error {
	result, err := inv.store.Verify(ctx, inv.flags.full)
	if err != nil {
		return err
	}
	width := 24
	for _, issue := range result.Issues {
		width = max(width, len(issue.Subject))
	}
	for _, issue := range result.Issues {
		inv.output.Result("%-8s %-21s %-*s  %s\n", issue.Severity, issue.Kind, width, issue.Subject, issue.Detail)
	}
	kinds := make([]string, 0, len(result.Omitted))
	for kind := range result.Omitted {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		inv.output.Result("%-8s %-21s %-*s  and %d more not listed\n", "", kind, width, "…", result.Omitted[kind])
	}
	inv.output.Result("%d %s, %d %s, %d info\n", result.Errors, plural(result.Errors, "error", "errors"),
		result.Warnings, plural(result.Warnings, "warning", "warnings"), result.Infos)
	if result.Errors > 0 {
		return &clierr.Error{Code: clierr.StoreUnhealthy, Message: fmt.Sprintf("verify found %d %s", result.Errors, plural(result.Errors, "error", "errors")),
			Hints: []string{"Each error line names what is wrong; see clade help verify for the kinds."}}
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func formatBytes(n int64) string {
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	value := float64(n) / 1024
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %s", value, units[unit])
}
