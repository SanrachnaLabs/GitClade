package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

// rolloutLimitMax is the largest --limit of a rollout.
const rolloutLimitMax = 10000

// clade update --all-forks-of (roadmap spec 22). The report is on stdout in
// every case, one line per project, then a summary; the exit status comes
// from the engine's report.
func runRollout(ctx context.Context, inv invocation) error {
	v := inv.flags
	if len(inv.args) != 0 {
		return clierr.Usage("update --all-forks-of takes a template, not a project")
	}
	if v.allForksOf == "" {
		return clierr.Usage("--all-forks-of needs a template")
	}
	for _, name := range []string{"skip", "take-upstream", "keep-own", "expected-head"} {
		if v.set[name] {
			return clierr.Usage("--" + name + " can't be combined with --all-forks-of")
		}
	}
	if v.conflictsToBranch != "" && v.leaveConflicts {
		return clierr.Usage("--conflicts-to-branch and --leave-conflicts can't be combined")
	}
	if v.set["conflicts-to-branch"] && v.conflictsToBranch == "" {
		return clierr.Usage("--conflicts-to-branch needs a branch name")
	}
	if v.limit < 1 || v.limit > rolloutLimitMax {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("--limit must be in 1..%d", rolloutLimitMax)}
	}
	printer := &rolloutPrinter{inv: inv, limit: v.limit}
	report, err := inv.store.Rollout(ctx, inv.options, v.allForksOf, engine.RolloutOptions{
		Branch: v.branch, Revision: v.rev, Recursive: v.recursive, Only: v.only, Jobs: v.jobs, DryRun: v.dryRun,
		ConflictsToBranch: v.conflictsToBranch, LeaveConflicts: v.leaveConflicts, Message: v.message,
		OnStart: printer.start, OnProject: printer.project,
	})
	if err != nil {
		return err
	}
	printer.flush()
	if report.RecordError != "" {
		inv.output.Note("the rollout record could not be written: %s", report.RecordError)
	}
	if inv.output.json {
		if err := inv.output.JSON(newRolloutSummaryJSON(report, printer.omitted)); err != nil {
			return err
		}
		return report.Err()
	}
	printRolloutSummary(inv.output, report)
	outcome := report.Err()
	if outcome == nil {
		if report.DryRun {
			inv.output.Hint("run it again without --dry-run to apply it")
		} else {
			inv.output.Hint("%s", report.MissingHint().Text)
		}
	}
	return outcome
}

// rolloutPrinter writes the lines of a rollout as projects finish. When more
// projects are planned than --limit allows, it holds them back and prints at
// the end the ones that need a look first, so the cut never hides a problem
// behind a screenful of updates.
type rolloutPrinter struct {
	inv      invocation
	limit    int
	stream   bool
	width    int
	pending  []engine.RolloutProject
	omitted  int
	printed  int
	finished bool
}

func (p *rolloutPrinter) start(s engine.RolloutStart) {
	p.stream = len(s.Projects) <= p.limit
	for _, project := range s.Projects {
		p.width = max(p.width, len(project))
	}
	if p.inv.output.json {
		return
	}
	prefix := ""
	if s.DryRun {
		prefix = "dry run: "
	}
	text := fmt.Sprintf("%srolling out %s %s to %d %s", prefix, branchLabelOf(s.Template, s.Branch), s.Commit[:12], len(s.Projects), plural(len(s.Projects), "fork", "forks"))
	var left []string
	if s.Emancipated > 0 {
		left = append(left, fmt.Sprintf("%d emancipated", s.Emancipated))
	}
	if s.Deleted > 0 {
		left = append(left, fmt.Sprintf("%d deleted", s.Deleted))
	}
	if len(left) > 0 {
		text += " (" + strings.Join(left, ", ") + ", left out)"
	}
	p.inv.output.Result("%s\n", text)
}

func branchLabelOf(project, branch string) string { return project + "@" + branch }

func (p *rolloutPrinter) project(r engine.RolloutProject) {
	if p.stream {
		p.print(r)
		return
	}
	p.pending = append(p.pending, r)
}

// flush prints the held-back lines: problems first, then the rest, in the
// order they finished, up to --limit.
func (p *rolloutPrinter) flush() {
	if p.stream {
		return
	}
	sort.SliceStable(p.pending, func(i, j int) bool { return rolloutNeedsLook(p.pending[i]) && !rolloutNeedsLook(p.pending[j]) })
	for _, r := range p.pending {
		if p.printed >= p.limit {
			p.omitted++
			continue
		}
		p.print(r)
	}
	if p.omitted > 0 {
		p.inv.output.Note("showing %d of %d lines (problems first); the summary counts every project", p.printed, p.printed+p.omitted)
	}
}

func rolloutNeedsLook(r engine.RolloutProject) bool {
	switch r.Result {
	case engine.RolloutUpdated, engine.RolloutUpToDate, engine.RolloutWouldUpdate:
		return false
	}
	return true
}

func (p *rolloutPrinter) print(r engine.RolloutProject) {
	p.printed++
	if p.inv.output.json {
		_ = p.inv.output.JSON(newRolloutProjectJSON(r))
		return
	}
	label, detail := rolloutLine(r)
	if detail == "" {
		p.inv.output.Result("%-19s%s\n", label, r.Project)
		return
	}
	p.inv.output.Result("%-19s%-*s  %s\n", label, p.width, r.Project, detail)
}

// rolloutLine is a project's label and the text after its name.
func rolloutLine(r engine.RolloutProject) (label, detail string) {
	files := func(n int) string { return fmt.Sprintf("%d %s", n, plural(n, "file", "files")) }
	switch r.Result {
	case engine.RolloutUpdated:
		return "updated", "new head " + r.Head[:12]
	case engine.RolloutUpToDate:
		return "up-to-date", ""
	case engine.RolloutWouldUpdate:
		if r.After != "" {
			return "would update", "(after " + r.After + "; not checked for conflicts)"
		}
		return "would update", ""
	case engine.RolloutWouldWait:
		return "would wait", "(" + r.Message + ")"
	case engine.RolloutConflict, engine.RolloutWouldConflict:
		would := r.Result == engine.RolloutWouldConflict
		label = "conflict"
		if would {
			label = "would conflict"
		}
		switch {
		case r.Branch != "" && !would:
			label = "conflict → branch"
			detail = r.Branch + " (" + files(len(r.Conflicts)) + ")"
			if r.Already {
				detail = r.Branch + " (already)"
			}
		case r.Branch != "":
			detail = "(" + files(len(r.Conflicts)) + ", on branch " + r.Branch + ")"
			if r.Already {
				detail = "(already on branch " + r.Branch + ")"
			}
		case would:
			detail = "(" + files(len(r.Conflicts)) + ")"
		case r.MarkersLeft:
			detail = "markers left (" + files(len(r.Conflicts)) + ")"
		default:
			detail = "(" + files(len(r.Conflicts)) + ", left unchanged)"
		}
		return label, detail
	case engine.RolloutSkipped, engine.RolloutWouldSkip:
		reason := r.Code
		if r.Code == string(clierr.DirtyWorkspace) && r.Files > 0 {
			reason += " (" + files(r.Files) + ")"
		} else if !knownSkipReason(r.Code) && r.Message != "" {
			reason += ": " + oneLine(r.Message)
		}
		if r.Result == engine.RolloutWouldSkip {
			return "would skip", "(" + r.Code + ")"
		}
		return "skipped", reason
	}
	return r.Result, ""
}

func knownSkipReason(code string) bool {
	switch clierr.Code(code) {
	case clierr.DirtyWorkspace, clierr.MergeInProgress, clierr.Locked, clierr.WorkspaceMissing,
		clierr.IgnoredFilesInTheWay, clierr.BranchExists, clierr.InvalidOwnFile:
		return true
	}
	return false
}

func printRolloutSummary(out output, r engine.RolloutReport) {
	c := r.Counts
	updated, conflicts, skipped := "updated", plural(c.Conflicts, "conflict", "conflicts"), "skipped"
	if r.DryRun {
		updated, conflicts, skipped = "would update", plural(c.Conflicts, "would conflict", "would conflict"), "would skip"
	}
	line := fmt.Sprintf("%d %s: %d %s, %d up to date, %d %s, %d %s", c.Total, plural(c.Total, "fork", "forks"), c.Updated, updated, c.UpToDate, c.Conflicts, conflicts, c.Skipped, skipped)
	if c.Waiting > 0 {
		line += fmt.Sprintf(", %d would wait", c.Waiting)
	}
	out.Result("%s\n", line)
}

type rolloutProjectJSON struct {
	Schema    int            `json:"schema"`
	Project   string         `json:"project"`
	Depth     int            `json:"depth"`
	Result    string         `json:"result"`
	Head      string         `json:"head,omitempty"`
	Previous  string         `json:"previous,omitempty"`
	Conflicts []conflictJSON `json:"conflicts,omitempty"`
	Branch    string         `json:"branch,omitempty"`
	After     string         `json:"after,omitempty"`
	Already   bool           `json:"already,omitempty"`
	Code      string         `json:"code,omitempty"`
	Message   string         `json:"message,omitempty"`
}

func newRolloutProjectJSON(r engine.RolloutProject) rolloutProjectJSON {
	out := rolloutProjectJSON{Schema: schemaVersion, Project: r.Project, Depth: r.Depth, Result: r.Result, Previous: r.Previous,
		Branch: r.Branch, After: r.After, Already: r.Already, Code: r.Code, Message: r.Message}
	if r.Result == engine.RolloutUpdated {
		out.Head = r.Head
	}
	for _, c := range r.Conflicts {
		out.Conflicts = append(out.Conflicts, conflictJSON{Path: c.Path, Kind: c.Kind, Message: conflictDetail(c)})
	}
	return out
}

// The summary's counts: every key of the run kind is always present, zero or
// not, so a reader never has to tell a missing key from a zero.
type rolloutCountsJSON struct {
	Total       int `json:"total"`
	Updated     int `json:"updated"`
	UpToDate    int `json:"up_to_date"`
	Conflicts   int `json:"conflicts"`
	Skipped     int `json:"skipped"`
	Emancipated int `json:"emancipated"`
	Deleted     int `json:"deleted"`
	// LinesOmitted is only there when --limit cut lines.
	LinesOmitted int `json:"lines_omitted,omitempty"`
}

type rolloutDryCountsJSON struct {
	Total        int `json:"total"`
	WouldUpdate  int `json:"would_update"`
	UpToDate     int `json:"up_to_date"`
	WouldConf    int `json:"would_conflict"`
	WouldSkip    int `json:"would_skip"`
	WouldWait    int `json:"would_wait"`
	Emancipated  int `json:"emancipated"`
	Deleted      int `json:"deleted"`
	LinesOmitted int `json:"lines_omitted,omitempty"`
}

type rolloutSummaryJSON struct {
	Schema  int    `json:"schema"`
	Summary any    `json:"summary"`
	Commit  string `json:"commit"`
	Record  string `json:"record,omitempty"`
}

func newRolloutSummaryJSON(r engine.RolloutReport, omitted int) rolloutSummaryJSON {
	c := r.Counts
	var counts any = rolloutCountsJSON{Total: c.Total, Updated: c.Updated, UpToDate: c.UpToDate, Conflicts: c.Conflicts, Skipped: c.Skipped,
		Emancipated: r.Emancipated, Deleted: r.Deleted, LinesOmitted: omitted}
	if r.DryRun {
		counts = rolloutDryCountsJSON{Total: c.Total, WouldUpdate: c.Updated, UpToDate: c.UpToDate, WouldConf: c.Conflicts, WouldSkip: c.Skipped,
			WouldWait: c.Waiting, Emancipated: r.Emancipated, Deleted: r.Deleted, LinesOmitted: omitted}
	}
	return rolloutSummaryJSON{Schema: schemaVersion, Summary: counts, Commit: r.Commit, Record: r.Record}
}
