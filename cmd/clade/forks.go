package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

// forksPageDefault is `forks --limit`'s default (spec 20).
const forksPageDefault = 200

func runForks(ctx context.Context, inv invocation) error {
	v := inv.flags
	if v.templates {
		if len(inv.args) != 0 || v.branchSet || v.recursive || v.behind || v.includeEmancipated || v.includeDeleted || v.missingSet || v.all {
			return clierr.Usage("forks --templates takes no project and only --limit and --cursor")
		}
		return runForksTemplates(ctx, inv)
	}
	if len(inv.args) != 1 {
		return clierr.Usage("forks needs a project, or --templates")
	}
	if v.all && !v.missingSet {
		return clierr.Usage("forks --all goes with --missing")
	}
	if v.missingSet {
		if v.missing == "" {
			return clierr.Usage("forks --missing needs a revision")
		}
		if v.behind || v.includeEmancipated || v.includeDeleted {
			return clierr.Usage("forks --missing can't be combined with --behind, --include-emancipated or --include-deleted")
		}
		return runForksMissing(ctx, inv)
	}
	page, err := inv.store.Forks(ctx, inv.args[0], engine.ForksOptions{
		Branch: v.branch, Recursive: v.recursive, BehindOnly: v.behind, IncludeEmancipated: v.includeEmancipated,
		IncludeDeleted: v.includeDeleted, Limit: v.limit, Cursor: v.cursor,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, row := range page.Rows {
			if err := inv.output.JSON(newForkJSON(row)); err != nil {
				return err
			}
		}
		return nextPageJSON(inv.output, page.NextCursor)
	}
	printForks(inv, page)
	if page.HiddenEmancipated > 0 {
		inv.output.Note("%d emancipated %s not shown; add --include-emancipated to list %s",
			page.HiddenEmancipated, plural(page.HiddenEmancipated, "fork", "forks"), plural(page.HiddenEmancipated, "it", "them"))
	}
	if page.NextCursor != "" {
		next := "clade forks " + inv.args[0] + branchArgs(v.branch) + " --cursor " + page.NextCursor
		for _, flag := range []struct {
			on   bool
			text string
		}{{v.recursive, " --recursive"}, {v.behind, " --behind"}, {v.includeEmancipated, " --include-emancipated"}, {v.includeDeleted, " --include-deleted"}} {
			if flag.on {
				next += flag.text
			}
		}
		if v.limitSet {
			next += " --limit " + strconv.Itoa(v.limit)
		}
		inv.output.Note("more forks; next page: %s", next)
	}
	return nil
}

func behindText(behind int) string {
	switch {
	case behind < 0:
		return "-"
	case behind > 1000:
		return "1000+"
	}
	return strconv.Itoa(behind)
}

func printForks(inv invocation, page engine.ForksPage) {
	width := len("PROJECT")
	for _, row := range page.Rows {
		width = max(width, len(row.Project))
	}
	depth := ""
	if inv.flags.recursive {
		depth = "DEPTH  "
	}
	inv.output.Result("%-*s  %sFORKED AT     BEHIND  %-12s  UPDATED\n", width, "PROJECT", depth, "STATE")
	for _, row := range page.Rows {
		depth := ""
		if inv.flags.recursive {
			depth = fmt.Sprintf("%-5d  ", row.Depth)
		}
		inv.output.Result("%-*s  %s%-12s  %-6s  %-12s  %s\n", width, row.Project, depth, row.Parent.Commit[:12], behindText(row.Behind), row.State, timeJSON(row.Updated))
	}
	c := page.Counts
	line := fmt.Sprintf("%d %s: %d up to date, %d behind", c.Total, plural(c.Total, "fork", "forks"), c.UpToDate, c.Behind)
	if c.Emancipated > 0 {
		line += fmt.Sprintf(", %d emancipated", c.Emancipated)
	}
	if c.Deleted > 0 {
		line += fmt.Sprintf(", %d deleted", c.Deleted)
	}
	if c.Total == 0 {
		line = "0 forks"
	}
	inv.output.Result("%s\n", line)
}

type forkParentJSON struct {
	Project string `json:"project"`
	Branch  string `json:"branch"`
}

type emancipatedJSON struct {
	Commit string `json:"commit"`
	At     string `json:"at"`
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
}

func newEmancipatedJSON(e *engine.Emancipation) *emancipatedJSON {
	if e == nil {
		return nil
	}
	return &emancipatedJSON{Commit: e.Commit, At: timeJSON(e.At), Actor: e.Actor, Reason: e.Reason}
}

type forkJSON struct {
	Schema       int              `json:"schema"`
	Project      string           `json:"project"`
	Depth        int              `json:"depth"`
	Parent       forkParentJSON   `json:"parent"`
	ForkedAt     string           `json:"forked_at"`
	Behind       *int             `json:"behind,omitempty"`
	BehindCapped bool             `json:"behind_capped,omitempty"`
	State        string           `json:"state"`
	Updated      string           `json:"updated"`
	Emancipated  *emancipatedJSON `json:"emancipated,omitempty"`
}

func newForkJSON(row engine.ForkRow) forkJSON {
	out := forkJSON{Schema: schemaVersion, Project: row.Project, Depth: row.Depth, Parent: forkParentJSON{Project: row.Parent.Project, Branch: row.Parent.Branch},
		ForkedAt: row.Parent.Commit, State: row.State, Updated: timeJSON(row.Updated), Emancipated: newEmancipatedJSON(row.Emancipated)}
	if row.Behind >= 0 {
		out.Behind, out.BehindCapped = cappedCount(row.Behind)
	}
	return out
}

func runForksMissing(ctx context.Context, inv invocation) error {
	v := inv.flags
	page, err := inv.store.ForksMissing(ctx, inv.args[0], engine.MissingOptions{
		Branch: v.branch, Revision: v.missing, Recursive: v.recursive, All: v.all, Limit: v.limit, Cursor: v.cursor,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, row := range page.Rows {
			if err := inv.output.JSON(newMissingJSON(row)); err != nil {
				return err
			}
		}
		if err := inv.output.JSON(missingSummaryJSON{Schema: schemaVersion, Summary: missingCountsJSON{Missing: page.Missing, Total: page.Total}, Commit: page.Commit}); err != nil {
			return err
		}
		return nextPageJSON(inv.output, page.NextCursor)
	}
	width := len("PROJECT")
	for _, row := range page.Rows {
		width = max(width, len(row.Project))
	}
	depth := ""
	if v.recursive {
		depth = "DEPTH  "
	}
	inv.output.Result("%-*s  %sSTATE\n", width, "PROJECT", depth)
	for _, row := range page.Rows {
		depth := ""
		if v.recursive {
			depth = fmt.Sprintf("%-5d  ", row.Depth)
		}
		inv.output.Result("%-*s  %s%s\n", width, row.Project, depth, missingStateText(row))
	}
	verb := "don't have"
	if page.Missing == 1 {
		verb = "doesn't have"
	}
	inv.output.Result("%d of %d %s %s %s\n", page.Missing, page.Total, plural(page.Total, "fork", "forks"), verb, page.Commit[:12])
	if page.NextCursor != "" {
		next := "clade forks " + inv.args[0] + branchArgs(v.branch) + " --missing " + shellArgument(v.missing) + " --cursor " + page.NextCursor
		if v.recursive {
			next += " --recursive"
		}
		if v.all {
			next += " --all"
		}
		if v.limitSet {
			next += " --limit " + strconv.Itoa(v.limit)
		}
		inv.output.Note("more forks; next page: %s", next)
	}
	return nil
}

// oneLine puts a reason on one line, at most 100 characters, for a table.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > 100 {
		return string(runes[:99]) + "…"
	}
	return text
}

func quotedReason(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + strconv.Quote(oneLine(reason))
}

func dateOnly(t time.Time) string { return t.UTC().Format("2006-01-02") }

func missingStateText(row engine.MissingRow) string {
	switch row.State {
	case engine.MissingHasIt:
		return "has it"
	case engine.MissingSkipped:
		return "skipped " + dateOnly(row.Since) + " by " + row.Actor + quotedReason(row.Reason)
	case engine.MissingUpdating:
		text := "updating"
		if row.Conflicts > 0 {
			text += fmt.Sprintf(" (conflict, %d %s)", row.Conflicts, plural(row.Conflicts, "file", "files"))
		}
		return text + " since " + dateOnly(row.Since) + " by " + row.Actor
	case engine.MissingOnBranch:
		return "on branch " + row.Branch
	case engine.MissingEmancipated:
		return "emancipated " + dateOnly(row.Since) + quotedReason(row.Reason)
	}
	text := "not updated"
	if row.Reason != "" {
		text += " (" + row.Reason + " in rollout " + row.Since.UTC().Format("2006-01-02T15:04Z") + ")"
	}
	return text
}

type missingJSON struct {
	Schema    int    `json:"schema"`
	Project   string `json:"project"`
	Depth     int    `json:"depth"`
	State     string `json:"state"`
	Since     string `json:"since,omitempty"`
	Actor     string `json:"actor,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Conflicts int    `json:"conflicts,omitempty"`
}

func newMissingJSON(row engine.MissingRow) missingJSON {
	out := missingJSON{Schema: schemaVersion, Project: row.Project, Depth: row.Depth, State: row.State, Actor: row.Actor,
		Reason: row.Reason, Branch: row.Branch, Conflicts: row.Conflicts}
	if !row.Since.IsZero() {
		out.Since = timeJSON(row.Since)
	}
	return out
}

type missingCountsJSON struct {
	Missing int `json:"missing"`
	Total   int `json:"total"`
}

type missingSummaryJSON struct {
	Schema  int               `json:"schema"`
	Summary missingCountsJSON `json:"summary"`
	Commit  string            `json:"commit"`
}

func runForksTemplates(ctx context.Context, inv invocation) error {
	v := inv.flags
	page, err := inv.store.Templates(ctx, v.limit, v.cursor)
	if err != nil {
		return err
	}
	if inv.output.json {
		for _, row := range page.Rows {
			if err := inv.output.JSON(templateJSON{Schema: schemaVersion, Project: row.Project, Forks: row.Forks, UpToDate: row.UpToDate,
				Behind: row.Behind, Updating: row.Updating, Emancipated: row.Emancipated}); err != nil {
				return err
			}
		}
		return nextPageJSON(inv.output, page.NextCursor)
	}
	width := len("TEMPLATE")
	for _, row := range page.Rows {
		width = max(width, len(row.Project))
	}
	inv.output.Result("%-*s  FORKS  UP TO DATE  BEHIND  UPDATING  EMANCIPATED\n", width, "TEMPLATE")
	for _, row := range page.Rows {
		inv.output.Result("%-*s  %-5d  %-10d  %-6d  %-8d  %d\n", width, row.Project, row.Forks, row.UpToDate, row.Behind, row.Updating, row.Emancipated)
	}
	if page.NextCursor != "" {
		next := "clade forks --templates --cursor " + page.NextCursor
		if v.limitSet {
			next += " --limit " + strconv.Itoa(v.limit)
		}
		inv.output.Note("more templates; next page: %s", next)
	}
	return nil
}

type templateJSON struct {
	Schema      int    `json:"schema"`
	Project     string `json:"project"`
	Forks       int    `json:"forks"`
	UpToDate    int    `json:"up_to_date"`
	Behind      int    `json:"behind"`
	Updating    int    `json:"updating"`
	Emancipated int    `json:"emancipated"`
}
