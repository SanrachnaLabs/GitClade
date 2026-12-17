package main

import (
	"context"
	"fmt"
	"sort"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

func runStats(ctx context.Context, inv invocation) error {
	s, err := inv.store.Stats(ctx)
	if err != nil {
		return err
	}
	o := s.Objects
	if inv.output.json {
		return inv.output.JSON(newStatsJSON(s))
	}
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
	if inv.output.json {
		if err := inv.output.JSON(newVerifyJSON(result)); err != nil {
			return err
		}
		return verifyError(result)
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
	return verifyError(result)
}

// verifyError is the failure for a store with errors, after the findings are out.
func verifyError(result engine.VerifyResult) error {
	if result.Errors > 0 {
		return &clierr.Error{Code: clierr.StoreUnhealthy, Message: fmt.Sprintf("verify found %d %s", result.Errors, plural(result.Errors, "error", "errors")),
			Hints: []clierr.Hint{clierr.Say("Each error line names what is wrong; see clade help verify for the kinds.")}}
	}
	return nil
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

type objectCountsJSON struct {
	Loose      int64 `json:"loose"`
	InPack     int64 `json:"in_pack"`
	Packs      int64 `json:"packs"`
	LooseBytes int64 `json:"loose_bytes"`
	PackBytes  int64 `json:"pack_bytes"`
}

type statsJSON struct {
	Schema           int              `json:"schema"`
	Projects         int              `json:"projects"`
	Branches         int              `json:"branches"`
	DeletedProjects  int              `json:"deleted_projects"`
	DeletedBranches  int              `json:"deleted_branches"`
	MergesInProgress int              `json:"merges_in_progress"`
	Objects          objectCountsJSON `json:"objects"`
	WorkspaceFiles   int64            `json:"workspace_files"`
	WorkspaceBytes   int64            `json:"workspace_bytes"`
	TrashEntries     int              `json:"trash_entries"`
	TrashBytes       int64            `json:"trash_bytes"`
	Notes            []string         `json:"notes,omitempty"`
}

func newStatsJSON(s engine.StoreStats) statsJSON {
	o := s.Objects
	return statsJSON{
		Schema: schemaVersion, Projects: s.Projects, Branches: s.Branches,
		DeletedProjects: s.DeletedProjects, DeletedBranches: s.DeletedBranches, MergesInProgress: s.MergesInProgress,
		Objects:        objectCountsJSON{Loose: o.Loose, InPack: o.InPack, Packs: o.Packs, LooseBytes: o.LooseBytes, PackBytes: o.PackBytes},
		WorkspaceFiles: s.WorkspaceFiles, WorkspaceBytes: s.WorkspaceBytes,
		TrashEntries: s.TrashEntries, TrashBytes: s.TrashBytes, Notes: s.Notes,
	}
}

type issueJSON struct {
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Subject  string `json:"subject"`
	Detail   string `json:"detail"`
}

type verifyJSON struct {
	Schema   int            `json:"schema"`
	Errors   int            `json:"errors"`
	Warnings int            `json:"warnings"`
	Infos    int            `json:"infos"`
	Issues   []issueJSON    `json:"issues"`
	Omitted  map[string]int `json:"omitted"`
}

func newVerifyJSON(r engine.VerifyResult) verifyJSON {
	out := verifyJSON{Schema: schemaVersion, Errors: r.Errors, Warnings: r.Warnings, Infos: r.Infos, Issues: []issueJSON{}, Omitted: map[string]int{}}
	for _, issue := range r.Issues {
		out.Issues = append(out.Issues, issueJSON{Severity: issue.Severity, Kind: issue.Kind, Subject: issue.Subject, Detail: issue.Detail})
	}
	for kind, n := range r.Omitted {
		out.Omitted[kind] = n
	}
	return out
}
