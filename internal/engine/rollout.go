package engine

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/patterns"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// clade update --all-forks-of (roadmap spec 22): one template commit F brought
// into every fork, each as an ordinary spec 21 update of that project. A
// project's update takes that project's locks only, so one project's conflict,
// dirty workspace or lock never stops another, and a kill leaves every
// finished project updated and every other one untouched.

// Rollout limits on --jobs.
const (
	DefaultRolloutJobs = 4
	MaxRolloutJobs     = 32
)

// Rollout results. A dry run reports the Would* forms of updated, conflict
// and skipped.
const (
	RolloutUpdated       = "updated"
	RolloutUpToDate      = "up_to_date"
	RolloutConflict      = "conflict"
	RolloutSkipped       = "skipped"
	RolloutWouldUpdate   = "would_update"
	RolloutWouldConflict = "would_conflict"
	RolloutWouldSkip     = "would_skip"
	// RolloutWouldWait is a dry-run result for a project whose parent would
	// not update (it would conflict, be skipped or itself wait), so the
	// project's own update can't be predicted from the parent's current head.
	RolloutWouldWait = "would_wait"
)

// Rollout conflict policies, as recorded.
const (
	RolloutPolicyDefault           = "default"
	RolloutPolicyConflictsToBranch = "conflicts-to-branch"
	RolloutPolicyLeaveConflicts    = "leave-conflicts"
)

type RolloutOptions struct {
	// Branch is the template branch whose forks are updated; "" means main.
	// Revision picks F on it instead of its head.
	Branch, Revision string
	Recursive        bool
	// Only keeps the projects matching one of these gitignore-style patterns.
	Only []string
	// Jobs is how many projects run at once: DefaultRolloutJobs when 0.
	Jobs   int
	DryRun bool
	// ConflictsToBranch and LeaveConflicts are the two conflict policies;
	// neither is the default, which leaves a conflicting project untouched.
	ConflictsToBranch string
	LeaveConflicts    bool
	// Message is the commit message of every update.
	Message string
	// OnStart runs once, before any project, and OnProject as each project
	// finishes, one call at a time.
	OnStart   func(RolloutStart)
	OnProject func(RolloutProject)
}

// RolloutStart says what is about to happen: F and the projects chosen.
type RolloutStart struct {
	Template, Branch, Commit string
	DryRun                   bool
	// Projects are the forks the run will update, in the order they are
	// planned. Emancipated and Deleted count the ones left out.
	Projects             []string
	Emancipated, Deleted int
}

// RolloutProject is one project's result.
type RolloutProject struct {
	Project string
	// Depth is 1 for a fork of the template, 2 for a fork of a fork.
	Depth int
	// Result is one of the Rollout* constants.
	Result string
	// Head is the project's main after an update (before it, otherwise);
	// Previous is main before.
	Head, Previous string
	// Conflicts are the conflicted files; Branch the branch that holds the
	// update when --conflicts-to-branch put it there, Already when that
	// branch had this update already.
	Conflicts []git.Conflict
	Branch    string
	Already   bool
	// MarkersLeft is a --leave-conflicts conflict: markers are in main.
	MarkersLeft bool
	// Code is the reason of a skip; Message its text, and Files the number of
	// uncommitted files for DIRTY_WORKSPACE.
	Code, Message string
	Files         int
	// After is set in a dry run for a project that depends on its parent in
	// the same run: the parent's name. A would_update with After would update
	// once the parent has (its conflicts are not checked); a would_wait
	// can't be told because the parent would not update, and Message says why.
	After string
}

// RolloutCounts counts the results; in a dry run they count the would-be ones.
type RolloutCounts struct {
	Total, Updated, UpToDate, Conflicts, Skipped int
	// Waiting counts the dry-run projects that would wait for their parent.
	Waiting int
	// Locked counts the skips that were LOCKED, the only retryable reason.
	Locked int
}

type RolloutReport struct {
	RolloutStart
	Policy, BranchName string
	// Projects of the start are the plan; Results are what finished, in the
	// order they finished.
	Results []RolloutProject
	Counts  RolloutCounts
	// Record is the path of the rollout record; empty for a dry run.
	Record string
	// RecordError is set when the record could not be rewritten after the
	// rollout had started; the rollout itself is unaffected.
	RecordError string
}

// Err is the exit status of a finished rollout, in the order of spec 22:
// skips that are not retryable, skips that are only LOCKED, then conflicts.
// A conflict is MERGE_CONFLICT (exit 4), like a single update's.
func (r RolloutReport) Err() error {
	hints := []clierr.Hint{}
	if r.Counts.Skipped > 0 {
		var details []string
		reasons := map[string]int{}
		for _, p := range r.Results {
			if p.Result == RolloutSkipped || p.Result == RolloutWouldSkip {
				line := p.Project + ": " + p.Code
				if !knownSkip[p.Code] && p.Message != "" {
					line += ": " + p.Message
				}
				details = append(details, line)
				reasons[p.Code]++
			}
		}
		sort.Strings(details)
		var codes []string
		for code, n := range reasons {
			codes = append(codes, fmt.Sprintf("%d %s", n, code))
		}
		sort.Strings(codes)
		verb := "skipped"
		if r.DryRun {
			verb = "would be skipped"
		}
		hints = append(hints, clierr.Say("Fix the skipped projects (listed above), then run the same command again; finished projects are left alone."),
			r.MissingHint())
		return &clierr.Error{Code: clierr.RolloutIncomplete,
			Message: fmt.Sprintf("%d of %d %s %s (%s)", r.Counts.Skipped, r.Counts.Total, plural(r.Counts.Total, "fork", "forks"), verb, strings.Join(codes, ", ")),
			Details: details, Hints: hints, Retryable: r.Counts.Locked == r.Counts.Skipped,
			Data: map[string]any{"skipped": r.Counts.Skipped, "locked": r.Counts.Locked, "conflicts": r.Counts.Conflicts, "total": r.Counts.Total}}
	}
	if r.Counts.Conflicts > 0 {
		verb := "have"
		if r.DryRun {
			verb = "would have"
		}
		message := fmt.Sprintf("%d of %d %s %s conflicts", r.Counts.Conflicts, r.Counts.Total, plural(r.Counts.Total, "fork", "forks"), verb)
		switch {
		case r.DryRun:
			hints = append(hints, clierr.Say("Run it without --dry-run to apply the clean updates."))
		case r.Policy == RolloutPolicyConflictsToBranch:
			hints = append(hints, clierr.Command("resolve a conflict branch, then merge it:  ", "merge", "<project>", r.BranchName))
		case r.Policy == RolloutPolicyLeaveConflicts:
			hints = append(hints, clierr.Command("resolve the markers of a project, then:  ", "commit", "<project>", "-m", UpdateSubject(branchLabel(r.Template, r.Branch))))
		default:
			hints = append(hints, clierr.Command("to put each conflict on a branch of its project:  ", "update", "--all-forks-of", r.Template, "--conflicts-to-branch", "<name>"))
		}
		hints = append(hints, r.MissingHint())
		return &clierr.Error{Code: clierr.MergeConflict, Message: message, Hints: hints}
	}
	return nil
}

// MissingHint points at forks --missing for F.
func (r RolloutReport) MissingHint() clierr.Hint {
	return branchCommand("see who still lacks it:  ", "forks", r.Template, r.Branch, "--missing", shortSHA8(r.Commit))
}

func shortSHA8(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

var knownSkip = map[string]bool{
	string(clierr.DirtyWorkspace): true, string(clierr.MergeInProgress): true, string(clierr.Locked): true,
	string(clierr.WorkspaceMissing): true, string(clierr.IgnoredFilesInTheWay): true, string(clierr.BranchExists): true,
	string(clierr.InvalidOwnFile): true,
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// rolloutPlan is what every project of one rollout shares.
type rolloutPlan struct {
	template, branch, commit string
	dryRun                   bool
	policy, branchName       string
	message                  string
	meta                     []validate.MetadataEntry
}

type rolloutNode struct {
	item   forkItem
	parent int // index of the parent project in this run, or -1
	kids   []int
}

// Rollout brings the template commit F into every fork of template@branch.
// Conflicts and skips are results, not errors; the returned report says what
// happened, and its Err the exit status. An error is returned only when the
// run could not start or was interrupted.
func (s *Store) Rollout(ctx context.Context, opts Options, template string, input RolloutOptions) (RolloutReport, error) {
	if err := validate.ProjectID(template); err != nil {
		return RolloutReport{}, err
	}
	branch, err := selectBranch(input.Branch)
	if err != nil {
		return RolloutReport{}, err
	}
	if err := opts.RequireActor(); err != nil {
		return RolloutReport{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return RolloutReport{}, err
	}
	jobs := input.Jobs
	if jobs == 0 {
		jobs = DefaultRolloutJobs
	}
	if jobs < 1 || jobs > MaxRolloutJobs {
		return RolloutReport{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("--jobs must be in 1..%d", MaxRolloutJobs)}
	}
	plan := &rolloutPlan{template: template, branch: branch, dryRun: input.DryRun, policy: RolloutPolicyDefault}
	if input.ConflictsToBranch != "" && input.LeaveConflicts {
		return RolloutReport{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "--conflicts-to-branch and --leave-conflicts can't be combined",
			Hints: []clierr.Hint{clierr.Say("Choose one: markers on a branch of each project, or markers in main.")}}
	}
	switch {
	case input.ConflictsToBranch != "":
		if err := validate.BranchName(input.ConflictsToBranch); err != nil {
			return RolloutReport{}, err
		}
		if input.ConflictsToBranch == MainBranch {
			return RolloutReport{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "--conflicts-to-branch can't be main",
				Hints: []clierr.Hint{clierr.Say("Name a new branch, for example --conflicts-to-branch react-fix; to leave markers in main use --leave-conflicts.")}}
		}
		plan.policy, plan.branchName = RolloutPolicyConflictsToBranch, input.ConflictsToBranch
	case input.LeaveConflicts:
		plan.policy = RolloutPolicyLeaveConflicts
	}
	if input.Message != "" {
		if plan.message, err = validate.CommitMessage(input.Message); err != nil {
			return RolloutReport{}, err
		}
	}
	if err := validateProjectPatterns("--only", input.Only); err != nil {
		return RolloutReport{}, err
	}

	// F: resolved once, here, and the same for every project.
	head, err := s.Executor().BranchHead(ctx, template, branch)
	if err != nil {
		return RolloutReport{}, err
	}
	plan.commit = head
	if input.Revision != "" {
		resolved, err := s.resolve(ctx, template, head, input.Revision)
		if err == nil {
			var onBranch bool
			if onBranch, err = s.Executor().IsAncestor(ctx, resolved, head); err == nil && !onBranch {
				err = notOnUpstream(input.Revision, &LineageParent{Project: template, Branch: branch})
			}
		}
		if err != nil {
			if clierr.From(err).Code == clierr.RevisionNotFound {
				return RolloutReport{}, notOnUpstream(input.Revision, &LineageParent{Project: template, Branch: branch})
			}
			return RolloutReport{}, err
		}
		plan.commit = resolved
	}
	plan.meta = []validate.MetadataEntry{{Key: "rollout", Value: template + "@" + branch + "@" + plan.commit}}

	// The projects: children of the template, then --only, then split into
	// those that follow it and those that are left out.
	f, err := s.loadFamily(ctx)
	if err != nil {
		return RolloutReport{}, err
	}
	items := collectChildren(f, template, branch, input.Recursive)
	if len(input.Only) > 0 && len(items) > 0 {
		names := make([]string, len(items))
		for i, item := range items {
			names[i] = item.m.Project
		}
		matches, err := patterns.Select(ctx, s, input.Only, names)
		if err != nil {
			return RolloutReport{}, err
		}
		kept := items[:0:0]
		for i, item := range items {
			if matches[i] {
				kept = append(kept, item)
			}
		}
		items = kept
	}
	report := RolloutReport{Policy: plan.policy, BranchName: plan.branchName}
	report.Template, report.Branch, report.Commit, report.DryRun = template, branch, plan.commit, input.DryRun
	var nodes []rolloutNode
	index := map[string]int{}
	var selected []forkItem
	for _, item := range items {
		if item.m.Lineage.Emancipated != nil {
			report.Emancipated++
			continue
		}
		selected = append(selected, item)
	}
	for _, item := range selected {
		index[item.m.Project] = len(nodes)
		report.Projects = append(report.Projects, item.m.Project)
		nodes = append(nodes, rolloutNode{item: item, parent: -1})
	}
	for i := range nodes {
		if item := nodes[i].item; item.depth > 1 {
			if p, ok := index[item.m.Lineage.Parent.Project]; ok && p != i {
				nodes[i].parent = p
				nodes[p].kids = append(nodes[p].kids, i)
			}
		}
	}
	deleted, err := s.deletedForks(ctx, template, branch, items)
	if err != nil {
		return RolloutReport{}, err
	}
	if len(input.Only) > 0 && len(deleted) > 0 {
		names := make([]string, len(deleted))
		for i, row := range deleted {
			names[i] = row.Project
		}
		matches, err := patterns.Select(ctx, s, input.Only, names)
		if err != nil {
			return RolloutReport{}, err
		}
		for i := range deleted {
			if matches[i] {
				report.Deleted++
			}
		}
	} else {
		report.Deleted = len(deleted)
	}
	report.Counts.Total = len(nodes)

	record := newRolloutRecorder(s, opts, plan, input.DryRun)
	if err := record.start(); err != nil {
		return RolloutReport{}, err
	}
	report.Record = record.path
	if input.OnStart != nil {
		input.OnStart(report.RolloutStart)
	}

	var (
		mu        sync.Mutex
		wg        sync.WaitGroup
		remaining = len(nodes)
		ready     = make(chan int, len(nodes)+1)
		// finished[i] is node i's result, written before its children are
		// handed out, so a child reads its parent's without a lock.
		finished = make([]*RolloutProject, len(nodes))
	)
	finish := func(i int, result RolloutProject, done bool) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			finished[i] = &result
			report.Results = append(report.Results, result)
			report.Counts.add(result)
			record.add(result)
			if input.OnProject != nil {
				input.OnProject(result)
			}
		}
		for _, kid := range nodes[i].kids {
			ready <- kid
		}
		if remaining--; remaining == 0 {
			close(ready)
		}
	}
	for i := range nodes {
		if nodes[i].parent < 0 {
			ready <- i
		}
	}
	if len(nodes) == 0 {
		close(ready)
	}
	for w := 0; w < min(jobs, len(nodes)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ready {
				var parent *RolloutProject
				if p := nodes[i].parent; p >= 0 {
					parent = finished[p]
				}
				result, done := s.rolloutProject(ctx, opts, plan, nodes[i], parent)
				finish(i, result, done)
			}
		}()
	}
	wg.Wait()
	// An interrupt that came after every project was done changes nothing.
	if err := ctx.Err(); err != nil && len(report.Results) < len(nodes) {
		return report, err
	}
	record.finish()
	report.RecordError = record.failure()
	return report, nil
}

func (c *RolloutCounts) add(p RolloutProject) {
	switch p.Result {
	case RolloutUpdated, RolloutWouldUpdate:
		c.Updated++
	case RolloutUpToDate:
		c.UpToDate++
	case RolloutWouldWait:
		c.Waiting++
	case RolloutConflict, RolloutWouldConflict:
		c.Conflicts++
	case RolloutSkipped, RolloutWouldSkip:
		c.Skipped++
		if p.Code == string(clierr.Locked) {
			c.Locked++
		}
	}
}

// rolloutProject runs one project's update. done is false when the run was
// interrupted before the project was started, so it has no result. parent is
// the result of the project's parent in this run, if it has one there.
func (s *Store) rolloutProject(ctx context.Context, opts Options, plan *rolloutPlan, node rolloutNode, parent *RolloutProject) (RolloutProject, bool) {
	project := node.item.m.Project
	out := RolloutProject{Project: project, Depth: node.item.depth}
	if s.rolloutHook != nil {
		s.rolloutHook(project)
	}
	if ctx.Err() != nil {
		return out, false
	}
	// A dry run changes nothing, so a project that follows a parent in this
	// run would be compared against a head the real run is about to move.
	// It is classified by what its parent would do instead.
	if plan.dryRun && parent != nil {
		switch parent.Result {
		case RolloutWouldUpdate:
			out.Result, out.After = RolloutWouldUpdate, parent.Project
			return out, true
		case RolloutWouldConflict, RolloutWouldSkip, RolloutWouldWait:
			what := map[string]string{RolloutWouldConflict: "would conflict", RolloutWouldSkip: "would be skipped", RolloutWouldWait: "would wait"}[parent.Result]
			out.Result, out.After = RolloutWouldWait, parent.Project
			out.Message = parent.Project + " " + what
			return out, true
		}
	}
	// A fork of the template is brought to F; a fork of a fork updates from
	// its own parent, whose head the parent's own update has just moved.
	extras := updateExtras{ReadOnlyOnConflict: plan.policy != RolloutPolicyLeaveConflicts}
	if node.item.depth == 1 {
		extras.Pinned = plan.commit
	}
	res, err := s.update(ctx, opts, project, UpdateOptions{Message: plan.message, DryRun: plan.dryRun}, extras)
	if err != nil {
		return s.rolloutFailure(ctx, plan, out, err)
	}
	out.Previous, out.Head = res.Previous, res.Head
	switch res.Outcome {
	case MergeUpToDate:
		out.Result = RolloutUpToDate
	case MergeMerged:
		out.Result = RolloutUpdated
		if plan.dryRun {
			out.Result = RolloutWouldUpdate
		}
	case MergeConflicted:
		out.Conflicts = res.Conflicts
		switch {
		case plan.branchName != "":
			return s.rolloutConflictBranch(ctx, opts, plan, extras, out, res)
		case plan.dryRun:
			out.Result = RolloutWouldConflict
		default:
			out.Result = RolloutConflict
			out.MarkersLeft = plan.policy == RolloutPolicyLeaveConflicts
		}
	default:
		out.Result, out.Code = RolloutSkipped, string(clierr.Internal)
		out.Message = "unexpected update outcome " + res.Outcome
	}
	return out, true
}

// rolloutFailure turns a project's error into a skip, or says the run was
// interrupted.
func (s *Store) rolloutFailure(ctx context.Context, plan *rolloutPlan, out RolloutProject, err error) (RolloutProject, bool) {
	if ctx.Err() != nil && !clierr.IsFinal(err) {
		return out, false
	}
	e := clierr.From(err)
	out.Result, out.Code, out.Message = RolloutSkipped, string(e.Code), e.Message
	if plan.dryRun {
		out.Result = RolloutWouldSkip
	}
	if e.Code == clierr.DirtyWorkspace {
		if files, ok := e.Data["files"].([]map[string]any); ok {
			out.Files = len(files)
		}
		if omitted, ok := e.Data["files_omitted"].(int); ok {
			out.Files += omitted
		}
	}
	return out, true
}

// rolloutConflictBranch is --conflicts-to-branch for a project whose update
// of main conflicts: the update is made again on a branch created from main's
// head, so the markers are in the branch's workspace and main is untouched.
func (s *Store) rolloutConflictBranch(ctx context.Context, opts Options, plan *rolloutPlan, extras updateExtras, out RolloutProject, main MergeResult) (RolloutProject, bool) {
	project, name := out.Project, plan.branchName
	out.Branch = name
	refs, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return s.rolloutFailure(ctx, plan, out, err)
	}
	made := false
	for _, ref := range refs {
		if ref.Name != name {
			continue
		}
		// An earlier run made the branch and was killed, or failed, before
		// updating it. It holds nothing, so it gets the update now.
		if made = s.emptyRolloutBranch(project, ref, out.Previous, plan.meta[0]); made {
			break
		}
		// The branch exists: it's fine only when it already holds this update.
		if conflicts, already := s.branchHasUpdate(ctx, project, ref, main.FromCommit); already {
			out.Already, out.Conflicts = true, conflicts
			out.Result = RolloutConflict
			if plan.dryRun {
				out.Result = RolloutWouldConflict
			}
			return out, true
		}
		out.Branch, out.Conflicts = "", nil
		return s.rolloutFailure(ctx, plan, out, &clierr.Error{Code: clierr.BranchExists,
			Message: "branch " + name + " of project " + project + " already exists and doesn't hold this update",
			Hints:   []clierr.Hint{clierr.Say("Use another --conflicts-to-branch name, or finish and delete that branch.")}})
	}
	if plan.dryRun {
		out.Result = RolloutWouldConflict
		return out, true
	}
	// From making the branch to updating it the run can't be interrupted: the
	// branch alone would be only half of this project's result.
	if ctx, err = noReturn(ctx); err != nil {
		return s.rolloutFailure(ctx, plan, out, err)
	}
	if !made {
		if _, err := s.CreateBranch(ctx, opts, project, name, BranchCreateOptions{From: "@main", Metadata: plan.meta}); err != nil {
			out.Branch, out.Conflicts = "", nil
			return s.rolloutFailure(ctx, plan, out, err)
		}
	}
	res, err := s.update(ctx, opts, project, UpdateOptions{Branch: name, Message: plan.message}, updateExtras{Pinned: extras.Pinned})
	if err != nil {
		out.Branch, out.Conflicts = "", nil
		return s.rolloutFailure(ctx, plan, out, err)
	}
	out.Result, out.Conflicts = RolloutConflict, res.Conflicts
	return out, true
}

// emptyRolloutBranch says whether the branch is as this rollout made it from
// main's head: nothing committed on it and no update or merge in progress.
// Changes in its workspace are for the update to refuse.
func (s *Store) emptyRolloutBranch(project string, ref git.BranchRef, mainHead string, why validate.MetadataEntry) bool {
	record, err := s.readBranchCreation(project, ref.Name)
	if err != nil || record == nil || ref.Head != mainHead || record.FromCommit != mainHead || !slices.Contains(record.Meta, BranchMeta{Key: why.Key, Value: why.Value}) {
		return false
	}
	state, err := s.readMergeState(project, ref.Name)
	return err == nil && state == nil
}

// branchHasUpdate says whether a branch of the project already holds the
// update: it is in progress there from a source containing commit, or its
// head contains commit. The conflicted files of an update in progress go with
// it.
func (s *Store) branchHasUpdate(ctx context.Context, project string, ref git.BranchRef, commit string) ([]git.Conflict, bool) {
	ex := s.Executor()
	if state, err := s.readMergeState(project, ref.Name); err == nil && state != nil && state.IsUpdate() && !state.FilesPending && state.Base == ref.Head {
		if ok, err := ex.IsAncestor(ctx, commit, state.FromCommit); err == nil && ok {
			var conflicts []git.Conflict
			for _, c := range state.Conflicts {
				conflicts = append(conflicts, git.Conflict{Path: c.Path, Kind: c.Kind})
			}
			return conflicts, true
		}
	}
	if ok, err := ex.IsAncestor(ctx, commit, ref.Head); err == nil && ok {
		return nil, true
	}
	return nil, false
}

// validateProjectPatterns checks gitignore-style project patterns the way
// changes --project does.
func validateProjectPatterns(flag string, values []string) error {
	if len(values) > maxChangesPatterns {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("at most %d %s patterns", maxChangesPatterns, flag)}
	}
	for _, pattern := range values {
		if strings.TrimSpace(pattern) == "" || len(pattern) > maxPatternBytes || strings.ContainsAny(pattern, "\x00\n\r") || strings.HasPrefix(pattern, "#") {
			return &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("invalid %s pattern %q", flag, pattern),
				Hints: []clierr.Hint{clierr.Say("Use a gitignore-style pattern such as apps/* (non-empty, one line, no leading #).")}}
		}
	}
	return nil
}
