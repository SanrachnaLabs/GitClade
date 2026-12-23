package main

import (
	"context"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// lockfiles are the files whose conflicts are best resolved by taking one side
// and regenerating the file (spec 21).
var lockfiles = map[string]bool{
	"package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true, "bun.lock": true, "bun.lockb": true,
	"Cargo.lock": true, "poetry.lock": true, "uv.lock": true, "go.sum": true,
}

type updateSourceJSON struct {
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
}

type upstreamChangeJSON struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// updateJSON is mergeJSON plus what an update adds (spec 21). Outcome is
// up_to_date, merged, conflict or skipped.
type updateJSON struct {
	mergeJSON
	Source                 updateSourceJSON     `json:"source"`
	MergeBase              string               `json:"merge_base,omitempty"`
	UpstreamChanges        []upstreamChangeJSON `json:"upstream_changes"`
	UpstreamChangesOmitted int                  `json:"upstream_changes_omitted,omitempty"`
	KeptOwned              []string             `json:"kept_owned"`
	TakenUpstream          []string             `json:"taken_upstream"`
	KeptOwn                []string             `json:"kept_own"`
}

func newUpdateJSON(result engine.MergeResult) updateJSON {
	d := result.Update
	out := updateJSON{mergeJSON: newMergeJSON(result), Source: updateSourceJSON{Project: d.Source.Project, Branch: d.Source.Branch, Commit: d.Source.Commit},
		MergeBase: d.MergeBase, UpstreamChanges: []upstreamChangeJSON{}, UpstreamChangesOmitted: d.ChangesOmitted,
		KeptOwned: append([]string{}, d.KeptOwned...), TakenUpstream: append([]string{}, d.TakenUpstream...), KeptOwn: append([]string{}, d.KeptOwn...)}
	for _, c := range d.Changes {
		out.UpstreamChanges = append(out.UpstreamChanges, upstreamChangeJSON{SHA: c.SHA, Subject: c.Subject})
	}
	if result.Outcome == engine.MergeSkipped {
		summary := newSummaryJSON(engine.ChangeSummary{}, 1000)
		out.summaryJSON = &summary
	}
	return out
}

func runUpdate(ctx context.Context, inv invocation) error {
	v := inv.flags
	if v.allForksOf != "" || v.set["all-forks-of"] {
		return runRollout(ctx, inv)
	}
	for _, name := range []string{"recursive", "only", "jobs", "conflicts-to-branch", "leave-conflicts", "limit"} {
		if v.set[name] {
			return clierr.Usage("--" + name + " goes with --all-forks-of")
		}
	}
	if len(inv.args) != 1 {
		return clierr.Usage("update needs a project, or --all-forks-of <template>")
	}
	project := inv.args[0]
	result, err := inv.store.Update(ctx, inv.options, project, engine.UpdateOptions{
		Branch: v.branch, Revision: v.rev, Message: v.message, ExpectedHead: v.expectedHead, DryRun: v.dryRun, Skip: v.skip,
		TakeUpstream: v.takeUpstream, KeepOwn: v.keepOwn,
	})
	if err != nil {
		return err
	}
	if inv.output.json {
		if err := inv.output.JSON(newUpdateJSON(result)); err != nil {
			return err
		}
		if result.Outcome == engine.MergeConflicted {
			return updateConflictError(project, v, result)
		}
		return nil
	}
	d := result.Update
	target := onTarget(project, result.Into)
	if d.InProgress {
		return printSettled(inv, project, v, result)
	}
	from := fmt.Sprintf("%s (%s)", result.From, shortSHA(result.FromCommit))
	prefix := ""
	if result.DryRun {
		prefix = "dry run: "
	}
	switch result.Outcome {
	case engine.MergeUpToDate:
		inv.output.Result("already up to date: %s is in %s\n", from, target)
		return nil
	case engine.MergeSkipped:
		if result.DryRun {
			inv.output.Result("dry run: would skip the update of %s from %s; no files change\n", target, from)
		} else {
			inv.output.Result("skipped the update of %s from %s: new head %s\nreason: %s\n", target, from, result.Head, v.message)
		}
		printUpstreamChanges(inv.output, d)
		return nil
	case engine.MergeMerged:
		if result.DryRun {
			inv.output.Result("dry run: would update %s from %s cleanly\n", target, from)
		} else {
			inv.output.Result("updated %s from %s: new head %s\n", target, from, result.Head)
		}
	case engine.MergeConflicted:
		inv.output.Result("%sCONFLICT updating %s from %s (%s..%s)\n", prefix, target, result.From, short8(d.MergeBase), short8(result.FromCommit))
		width := 0
		for _, c := range result.Conflicts {
			width = max(width, len(c.Kind))
		}
		for _, c := range result.Conflicts {
			if detail := conflictDetail(c); detail != "" {
				inv.output.Result("  %-*s  %s   %s\n", width, c.Kind, c.Path, detail)
			} else {
				inv.output.Result("  %-*s  %s\n", width, c.Kind, c.Path)
			}
		}
		printUpdatePaths(inv.output, d)
		printUpstreamChanges(inv.output, d)
		if result.DryRun {
			inv.output.Result("%d conflicted %s; nothing was changed\n", len(result.Conflicts), plural(len(result.Conflicts), "file", "files"))
		} else {
			inv.output.Result("workspace: %s\n", result.Workspace)
		}
		return updateConflictError(project, v, result)
	}
	printUpdatePaths(inv.output, d)
	printUpstreamChanges(inv.output, d)
	if len(result.Summary.Changes) > 0 {
		inv.output.Result("%s\n", formatTotals(result.Summary))
		printChanges(inv.output, result.Summary, 1000, "clade diff "+project+branchArgs(result.Into)+" --from "+result.Previous+" --to "+result.Head)
	}
	return nil
}

func short8(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// printSettled reports --take-upstream and --keep-own applied to an update
// that was already in progress: what was taken or kept, which conflicts are
// still unresolved, and how to finish.
func printSettled(inv invocation, project string, v *commandFlags, result engine.MergeResult) error {
	d := result.Update
	out := inv.output
	target := onTarget(project, result.Into)
	prefix := ""
	if result.DryRun {
		prefix = "dry run: would settle "
	} else {
		prefix = "settled "
	}
	out.Result("%spaths of the update of %s from %s (%s)\n", prefix, target, result.From, short8(result.FromCommit))
	printUpdatePaths(out, d)
	if len(d.TakenUpstream)+len(d.KeptOwn) == 0 {
		out.Result("nothing to change: the named paths already are as asked\n")
	}
	if len(result.Conflicts) == 0 {
		out.Result("all conflicts resolved\n")
		if result.DryRun {
			return nil
		}
		argv := append([]string{project}, branchArgv(result.Into)...)
		out.Hint("%s", clierr.Command("finish with: ", append(append([]string{"commit"}, argv...), "-m", settledSubject(v, result))...).Text)
		return nil
	}
	out.Result("%d unresolved %s:\n", len(result.Conflicts), plural(len(result.Conflicts), "conflict", "conflicts"))
	width := 0
	for _, c := range result.Conflicts {
		width = max(width, len(c.Kind))
	}
	for _, c := range result.Conflicts {
		out.Result("  %-*s  %s\n", width, c.Kind, c.Path)
	}
	return updateConflictError(project, v, result)
}

func settledSubject(v *commandFlags, result engine.MergeResult) string {
	if v.messageSet {
		return v.message
	}
	return engine.UpdateSubject(result.From)
}

// printUpdatePaths lists what owned paths and --take-upstream/--keep-own did.
func printUpdatePaths(out output, d *engine.UpdateDetails) {
	if len(d.KeptOwned) > 0 {
		out.Result("kept (owned): %s\n", strings.Join(d.KeptOwned, ", "))
	}
	if len(d.TakenUpstream) > 0 {
		out.Result("taken (upstream): %s\n", strings.Join(d.TakenUpstream, ", "))
	}
	if len(d.KeptOwn) > 0 {
		out.Result("kept (own): %s\n", strings.Join(d.KeptOwn, ", "))
	}
}

// printUpstreamChanges lists the upstream commits an update brings, newest
// first, so an agent sees why the template changed.
func printUpstreamChanges(out output, d *engine.UpdateDetails) {
	total := len(d.Changes) + d.ChangesOmitted
	if total == 0 {
		return
	}
	out.Result("template changes (%d):\n", total)
	for _, c := range d.Changes {
		out.Result("  %s  %s\n", shortSHA(c.SHA), shownMessage(truncateSubject(c.Subject)))
	}
	if d.ChangesOmitted > 0 {
		out.Result("  … and %d more\n", d.ChangesOmitted)
	}
}

func truncateSubject(subject string) string {
	if utf8.RuneCountInString(subject) <= 100 {
		return subject
	}
	return string([]rune(subject)[:99]) + "…"
}

// diffPath is the conflicted path worth a diff: the first that is not a
// lockfile (a lockfile's diff says little), else the first.
func diffPath(conflicts []git.Conflict) string {
	for _, c := range conflicts {
		if !lockfiles[path.Base(c.Path)] {
			return c.Path
		}
	}
	return conflicts[0].Path
}

// updateConflictError is update's exit-4 result: how to see what the template
// changed, take a lockfile's side, resolve and finish, or abort. A dry run says
// how to run it for real.
func updateConflictError(project string, v *commandFlags, result engine.MergeResult) error {
	d := result.Update
	upstream := result.From
	message := fmt.Sprintf("updating %s from %s %s with %d conflicted %s", onTarget(project, result.Into), upstream,
		map[bool]string{false: "stopped", true: "would stop"}[result.DryRun], len(result.Conflicts), plural(len(result.Conflicts), "file", "files"))
	if d.InProgress {
		message = fmt.Sprintf("the update of %s from %s still has %d unresolved %s", onTarget(project, result.Into), upstream,
			len(result.Conflicts), plural(len(result.Conflicts), "file", "files"))
	}
	var hints []clierr.Hint
	if d.MergeBase != "" && len(result.Conflicts) > 0 {
		diff := append([]string{"diff", d.Source.Project}, branchArgv(d.Source.Branch)...)
		hints = append(hints, clierr.Command("see what the template changed:  ", append(diff,
			"--from", short8(d.MergeBase), "--to", short8(result.FromCommit), "--path", diffPath(result.Conflicts), "--patch")...))
	}
	target := append([]string{project}, branchArgv(result.Into)...)
	for _, c := range result.Conflicts {
		if lockfiles[path.Base(c.Path)] {
			args := append([]string{"update"}, target...)
			if v.revSet {
				args = append(args, "--rev", v.rev)
			}
			hints = append(hints, clierr.Command("lockfile conflict: take one side, then regenerate it:  ", append(args, "--take-upstream", c.Path)...))
			break
		}
	}
	if result.DryRun && d.InProgress {
		hints = append(hints, clierr.Say("this would leave "+fmt.Sprint(len(result.Conflicts))+" unresolved. Run it without --dry-run to apply it."))
		return &clierr.Error{Code: clierr.MergeConflict, Message: message, Hints: hints}
	}
	if result.DryRun {
		hints = append(hints, clierr.Say("updating would stop with conflicts. Run it without --dry-run to resolve them in "+onTarget(project, result.Into)+"'s workspace."))
		return &clierr.Error{Code: clierr.MergeConflict, Message: message, Hints: hints}
	}
	subject := engine.UpdateSubject(result.From)
	if v.messageSet {
		subject = v.message
	}
	hints = append(hints,
		clierr.Command("resolve the markers, then:      ", append(append([]string{"commit"}, target...), "-m", subject)...),
		clierr.Command("to abort:                       ", append(append([]string{"restore"}, target...), "--rev", "HEAD", "--discard")...))
	return &clierr.Error{Code: clierr.MergeConflict, Message: message, Hints: hints}
}
