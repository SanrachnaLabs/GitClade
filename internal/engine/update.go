package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/ownfile"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// clade update (roadmap spec 21): the project's upstream commit merged into a
// branch of the project. It is `merge` with I = the branch head and F = the
// upstream commit, so it shares mergeInto with Merge, and adds owned paths,
// --take-upstream and --keep-own, and --skip.

// UpdateSubject is the message the hints suggest for finishing an update.
func UpdateSubject(from string) string { return "Update from " + from }

// UpdateSource is the upstream commit an update brings in.
type UpdateSource struct{ Project, Branch, Commit string }

// Trailer is the Clade-Updated-From value.
func (u UpdateSource) Trailer() string { return u.Project + "@" + u.Branch + "@" + u.Commit }

// Label names the upstream: its project, with @branch unless main.
func (u UpdateSource) Label() string { return branchLabel(u.Project, u.Branch) }

// UpstreamChange is one upstream commit an update brings.
type UpstreamChange struct{ SHA, Subject string }

// maxUpstreamChanges bounds the commits listed as "template changes".
const maxUpstreamChanges = 10

// UpdateDetails is what an update adds to a MergeResult.
type UpdateDetails struct {
	Source UpdateSource
	// MergeBase is the newest commit the project and its upstream share.
	MergeBase string
	// Changes are the upstream commits the update brings, newest first, at
	// most maxUpstreamChanges; ChangesOmitted counts the rest.
	Changes        []UpstreamChange
	ChangesOmitted int
	// KeptOwned are owned paths the update would have changed, left as the
	// project has them. TakenUpstream and KeptOwn are the files whose result
	// --take-upstream and --keep-own set differently from the merge.
	KeptOwned, TakenUpstream, KeptOwn []string
	// InProgress is set when --take-upstream or --keep-own settled paths of
	// an update that was already in progress, in place.
	InProgress bool
}

type UpdateOptions struct {
	// Branch is the branch updated; "" means main. Revision picks an upstream
	// commit other than the head. Message is the commit message, or the
	// reason for Skip.
	Branch, Revision, Message, ExpectedHead string
	DryRun, Skip                            bool
	TakeUpstream, KeepOwn                   []string
}

// pathSpec is a --take-upstream or --keep-own argument: a file, or a folder
// when it ended in "/".
type pathSpec struct {
	path string
	dir  bool
	take bool
}

func (p pathSpec) matches(file string) bool {
	if p.dir {
		return strings.HasPrefix(file, p.path+"/")
	}
	return file == p.path
}

func (p pathSpec) text() string {
	if p.dir {
		return p.path + "/"
	}
	return p.path
}

func parsePathSpecs(take bool, values []string) ([]pathSpec, error) {
	var specs []pathSpec
	for _, value := range values {
		spec := pathSpec{take: take}
		spec.path, spec.dir = strings.CutSuffix(value, "/")
		if err := validate.WorkspacePath(spec.path, false); err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// Update merges the upstream's committed head into a branch of project.
// Conflicts are not an error, exactly as in Merge.
func (s *Store) Update(ctx context.Context, opts Options, project string, input UpdateOptions) (MergeResult, error) {
	return s.update(ctx, opts, project, input, updateExtras{})
}

// updateExtras is what a rollout (roadmap spec 22) changes about one update:
// every project is brought to the same upstream commit, and a conflict is
// reported before anything in the workspace is touched.
type updateExtras struct {
	// Pinned is the upstream commit F to bring in, instead of the upstream
	// branch's current head. The upstream is still the project's own.
	Pinned string
	// ReadOnlyOnConflict leaves a conflicting project exactly as it was.
	ReadOnlyOnConflict bool
}

func (s *Store) update(ctx context.Context, opts Options, project string, input UpdateOptions, extras updateExtras) (MergeResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return MergeResult{}, err
	}
	into, err := selectBranch(input.Branch)
	if err != nil {
		return MergeResult{}, err
	}
	if err := opts.RequireActor(); err != nil {
		return MergeResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return MergeResult{}, err
	}
	message := input.Message
	if input.Skip {
		if message == "" {
			return MergeResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "--skip needs a reason (-m)",
				Hints: []clierr.Hint{clierr.Say("Say why the change doesn't apply, for example: clade update " + project + " --skip -m 'uses webpack, not Vite'.")}}
		}
		if len(input.TakeUpstream) > 0 || len(input.KeepOwn) > 0 {
			return MergeResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "--skip changes no files, so it can't be combined with --take-upstream or --keep-own"}
		}
	}
	if message != "" {
		if message, err = validate.CommitMessage(message); err != nil {
			return MergeResult{}, err
		}
	}
	if input.ExpectedHead != "" {
		if err := validate.ExpectedHead(input.ExpectedHead); err != nil {
			return MergeResult{}, err
		}
	}
	taken, err := parsePathSpecs(true, input.TakeUpstream)
	if err != nil {
		return MergeResult{}, err
	}
	kept, err := parsePathSpecs(false, input.KeepOwn)
	if err != nil {
		return MergeResult{}, err
	}
	for _, a := range taken {
		for _, b := range kept {
			if a.path == b.path && a.dir == b.dir {
				return MergeResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: a.text() + " is given to both --take-upstream and --keep-own",
					Hints: []clierr.Hint{clierr.Say("Choose one side for each path.")}}
			}
		}
	}
	specs := append(taken, kept...)
	// Naming paths while an update is in progress settles them in place.
	var resume func(context.Context, string, mergeSource, *MergeState, MergeResult) (MergeResult, error)
	if len(specs) > 0 && !input.Skip {
		resume = func(ctx context.Context, intoHead string, src mergeSource, state *MergeState, base MergeResult) (MergeResult, error) {
			if input.Revision != "" && src.Commit != state.FromCommit {
				failure := *clierr.From(mergeInProgress(project, into, state))
				failure.Hints = append(append([]clierr.Hint(nil), failure.Hints...),
					clierr.Say("--rev "+input.Revision+" is not the upstream commit ("+shortSHA(state.FromCommit)+") of the update in progress. Leave --rev out, or abort and start again."))
				return MergeResult{}, &failure
			}
			return s.settleUpdate(ctx, project, specs, input.DryRun, intoHead, state, base)
		}
	}
	return s.mergeInto(ctx, opts, mergeRun{
		Project: project, Into: into, Message: message, ExpectedHead: input.ExpectedHead, DryRun: input.DryRun, Skip: input.Skip,
		Source: func(ctx context.Context, intoHead string) (mergeSource, error) {
			return s.updateSource(ctx, project, intoHead, into, input.Revision, extras.Pinned)
		},
		DefaultMessage: func(src mergeSource) string {
			if input.Skip {
				return "Skip update from " + src.Name + " (" + shortSHA(src.Commit) + ")"
			}
			return UpdateSubject(src.Name) + " (" + shortSHA(src.Commit) + ")"
		},
		Describe:           s.describeUpdate,
		Resume:             resume,
		ReadOnlyOnConflict: extras.ReadOnlyOnConflict,
		Adjust: func(ctx context.Context, intoHead string, src mergeSource, merged git.MergeTreeResult, details *UpdateDetails) (git.MergeTreeResult, error) {
			return s.adjustUpdate(ctx, project, specs, intoHead, src, merged, details)
		},
	})
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// updateSource finds F: the project's upstream branch head, or --rev on it.
// The upstream comes from the lineage of the project's main (spec 20), also
// when a branch other than main is updated. A pinned commit (a rollout's F)
// replaces the head and --rev.
func (s *Store) updateSource(ctx context.Context, project, intoHead, into, revision, pinned string) (mergeSource, error) {
	mainHead := intoHead
	if into != MainBranch {
		var err error
		if mainHead, err = s.Executor().ProjectHead(ctx, project); err != nil {
			return mergeSource{}, err
		}
	}
	lineage, _, err := s.lineageOf(ctx, project, mainHead, true)
	if err != nil {
		return mergeSource{}, err
	}
	if lineage.Parent == nil {
		return mergeSource{}, &clierr.Error{Code: clierr.NoUpstream, Message: project + " has no upstream",
			Hints: []clierr.Hint{clierr.Say(project + " wasn't forked from anything, so it has nothing to update from. To merge a branch, use `clade merge`.")}}
	}
	parent := lineage.Parent
	if e := lineage.Emancipated; e != nil {
		return mergeSource{}, &clierr.Error{Code: clierr.Emancipated, Message: project + " doesn't follow " + parent.Project + " any more",
			Data: map[string]any{"parent": map[string]any{"project": parent.Project, "branch": parent.Branch}, "since": e.At.UTC().Format("2006-01-02"), "reason": e.Reason},
			Hints: []clierr.Hint{clierr.Command(project+" stopped following "+parent.Project+" on "+e.At.UTC().Format("2006-01-02")+": \""+e.Reason+
				"\". To follow it again: ", "rejoin", project)}}
	}
	if pinned != "" {
		name := branchLabel(parent.Project, parent.Branch)
		return mergeSource{Name: name, Commit: pinned, Update: &UpdateSource{Project: parent.Project, Branch: parent.Branch, Commit: pinned}}, nil
	}
	upstream := branchLabel(parent.Project, parent.Branch)
	head, err := s.Executor().BranchHead(ctx, parent.Project, parent.Branch)
	if err != nil {
		code := clierr.From(err).Code
		if code == clierr.ProjectNotFound || code == clierr.BranchNotFound {
			return mergeSource{}, &clierr.Error{Code: code, Message: "the upstream " + upstream + " of " + project + " no longer exists",
				Hints: []clierr.Hint{clierr.Say("There is nothing to update from. " + project + " keeps its history.")}, Cause: err}
		}
		return mergeSource{}, err
	}
	commit := head
	if revision != "" {
		resolved, err := s.resolve(ctx, parent.Project, head, revision)
		if err == nil {
			// Reachable from the project's branches is not enough: it must be on
			// the upstream branch, or the update would bring in unrelated work.
			var onBranch bool
			if onBranch, err = s.Executor().IsAncestor(ctx, resolved, head); err == nil && !onBranch {
				err = notOnUpstream(revision, parent)
			}
		}
		if err != nil {
			if clierr.From(err).Code == clierr.RevisionNotFound {
				return mergeSource{}, notOnUpstream(revision, parent)
			}
			return mergeSource{}, err
		}
		commit = resolved
	}
	name := branchLabel(parent.Project, parent.Branch)
	return mergeSource{Name: name, Commit: commit, Update: &UpdateSource{Project: parent.Project, Branch: parent.Branch, Commit: commit}}, nil
}

func notOnUpstream(revision string, parent *LineageParent) error {
	return &clierr.Error{Code: clierr.RevisionNotFound, Message: "revision " + revision + " is not on " + branchLabel(parent.Project, parent.Branch),
		Hints: []clierr.Hint{branchCommand("The upstream's commits: ", "log", parent.Project, parent.Branch)}}
}

// describeUpdate fills in the merge base and the upstream commits the update
// brings: those reachable from F and not from I, newest first.
func (s *Store) describeUpdate(ctx context.Context, intoHead string, src mergeSource, details *UpdateDetails) error {
	ex := s.Executor()
	base, err := ex.MergeBase(ctx, intoHead, src.Commit)
	if err != nil {
		return err
	}
	details.MergeBase = base
	commits, err := ex.CommitsBetween(ctx, src.Commit, intoHead, maxUpstreamChanges+1)
	if err != nil {
		return err
	}
	if len(commits) > maxUpstreamChanges {
		total, err := ex.CountCommits(ctx, src.Commit, intoHead, 1_000_000)
		if err != nil {
			return err
		}
		details.ChangesOmitted = total - maxUpstreamChanges
		commits = commits[:maxUpstreamChanges]
	}
	for _, c := range commits {
		details.Changes = append(details.Changes, UpstreamChange{SHA: c.SHA, Subject: c.Subject})
	}
	return nil
}

// skipMerge is update --skip: a commit with I's tree and parents [I, F], so F
// counts as merged and the project's files don't change.
func (s *Store) skipMerge(ctx context.Context, opts Options, run mergeRun, src mergeSource, result MergeResult) (MergeResult, error) {
	into, intoHead := run.Into, result.Previous
	if upToDate, err := s.Executor().IsAncestor(ctx, src.Commit, intoHead); err != nil {
		return MergeResult{}, err
	} else if upToDate {
		result.Outcome = MergeUpToDate
		return result, nil
	}
	if err := run.Describe(ctx, intoHead, src, result.Update); err != nil {
		return MergeResult{}, err
	}
	result.Outcome = MergeSkipped
	if run.DryRun {
		return result, nil
	}
	tree, err := s.Executor().CommitTree(ctx, intoHead)
	if err != nil {
		return MergeResult{}, err
	}
	message := run.DefaultMessage(src) + "\n\n" + run.Message
	newHead, err := s.writeCommit(ctx, opts, commitInput{Tree: tree, Parent: intoHead, SecondParent: src.Commit, Message: message,
		Op: "update-skip", Branch: into, UpdatedFrom: src.Update.Trailer()})
	if err != nil {
		return MergeResult{}, err
	}
	if err := s.Executor().UpdateRef(ctx, s.BranchRef(run.Project, into), newHead, intoHead, "update-skip", opts.Actor.String()); err != nil {
		return MergeResult{}, err
	}
	result.Head = newHead
	return result, nil
}

// treeFiles indexes a tree's files by path.
func (s *Store) treeFiles(ctx context.Context, tree string) (map[string]git.TreeEntry, error) {
	entries, err := s.Executor().TreeEntries(ctx, tree, "", true)
	if err != nil {
		return nil, err
	}
	files := make(map[string]git.TreeEntry, len(entries))
	for _, entry := range entries {
		files[entry.Path] = entry
	}
	return files, nil
}

// ownedPaths reads .clade-own from I's tree (never from the workspace or the
// template). Without the file only .clade-own itself is owned.
func (s *Store) ownedPaths(ctx context.Context, project string, ours map[string]git.TreeEntry) (*ownfile.Matcher, error) {
	entry, ok := ours[ownfile.FileName]
	if !ok {
		return ownfile.Parse(nil)
	}
	data, err := s.Executor().Blob(ctx, entry.SHA)
	if err != nil {
		return nil, err
	}
	matcher, err := ownfile.Parse(data)
	if err != nil {
		return nil, invalidOwnFile(project, err)
	}
	return matcher, nil
}

func invalidOwnFile(project string, err error) error {
	parseErr, ok := err.(*ownfile.ParseError)
	if !ok {
		return err
	}
	return &clierr.Error{Code: clierr.InvalidOwnFile, Message: project + "/" + ownfile.FileName + " line " + strconv.Itoa(parseErr.Line) + ": " + parseErr.Reason,
		Details: []string{"line " + strconv.Itoa(parseErr.Line) + ": " + parseErr.Text},
		Data:    map[string]any{"line": parseErr.Line, "text": parseErr.Text},
		Hints:   []clierr.Hint{clierr.Say("Fix line " + strconv.Itoa(parseErr.Line) + " of " + project + "/" + ownfile.FileName + ", commit it, then run the update again.")}}
}

// checkNamedPaths is PATH_NOT_FOUND: every --take-upstream and --keep-own
// path must be in at least one of the file sets.
func checkNamedPaths(specs []pathSpec, project, upstream string, sets ...map[string]git.TreeEntry) error {
	for _, spec := range specs {
		found, folder := false, false
		for _, files := range sets {
			for path := range files {
				if spec.matches(path) {
					found = true
				}
				if !spec.dir && strings.HasPrefix(path, spec.path+"/") {
					folder = true
				}
			}
		}
		if !found {
			failure := &clierr.Error{Code: clierr.PathNotFound, Message: spec.text() + " is in neither " + project + " nor " + upstream,
				Data:  map[string]any{"path": spec.text()},
				Hints: []clierr.Hint{clierr.Command("Files of the project: ", "ls", project, "-r")}}
			if folder {
				failure.Hints = append([]clierr.Hint{clierr.Say(spec.path + " is a folder: end it with / to take the whole folder.")}, failure.Hints...)
			}
			return failure
		}
	}
	return nil
}

// bestSpec is the named path that decides file: the longest match.
func bestSpec(specs []pathSpec, file string) *pathSpec {
	var pick *pathSpec
	for i := range specs {
		if specs[i].matches(file) && (pick == nil || len(specs[i].path) > len(pick.path)) {
			pick = &specs[i]
		}
	}
	return pick
}

// editTree applies edits to a tree in a disposable index.
func (s *Store) editTree(ctx context.Context, tree string, edits []git.TreeEdit) (string, error) {
	if len(edits) == 0 {
		return tree, nil
	}
	dir, err := os.MkdirTemp(filepath.Join(s.Root, ".store", "tmp"), "update-")
	if err != nil {
		return "", storeIOError("create temporary index", filepath.Join(s.Root, ".store", "tmp"), err)
	}
	defer os.RemoveAll(dir)
	editor := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, IndexFile: filepath.Join(dir, "index")})
	return editor.EditTree(ctx, tree, edits)
}

// adjustUpdate applies what is special to an update to git's merge result:
//
//   - a path matched by the project's .clade-own takes I's entry (or none, when
//     I has none), so conflicts there disappear and are reported as kept;
//   - a path named by --take-upstream or --keep-own takes F's or I's entry, for
//     this update only. The longest (most specific) name wins, and a named path
//     wins over .clade-own.
//
// Everything else is the merge as git made it.
func (s *Store) adjustUpdate(ctx context.Context, project string, specs []pathSpec, intoHead string, src mergeSource, merged git.MergeTreeResult, details *UpdateDetails) (git.MergeTreeResult, error) {
	ours, err := s.treeFiles(ctx, intoHead)
	if err != nil {
		return merged, err
	}
	matcher, err := s.ownedPaths(ctx, project, ours)
	if err != nil {
		return merged, err
	}
	theirs, err := s.treeFiles(ctx, src.Commit)
	if err != nil {
		return merged, err
	}
	result, err := s.treeFiles(ctx, merged.Tree)
	if err != nil {
		return merged, err
	}
	// Every named path must be somewhere: in the project, upstream or the result.
	if err := checkNamedPaths(specs, project, src.Name, ours, theirs, result); err != nil {
		return merged, err
	}
	best := func(path string) *pathSpec { return bestSpec(specs, path) }

	conflicted := map[string]bool{}
	for _, c := range merged.Conflicts {
		conflicted[c.Path] = true
	}
	candidates := map[string]bool{}
	changed, err := s.Executor().ChangedPaths(ctx, intoHead, merged.Tree)
	if err != nil {
		return merged, err
	}
	for _, path := range changed {
		candidates[path] = true
	}
	for path := range conflicted {
		candidates[path] = true
	}
	if len(specs) > 0 {
		for _, files := range []map[string]git.TreeEntry{ours, theirs, result} {
			for path := range files {
				if best(path) != nil {
					candidates[path] = true
				}
			}
		}
	}
	paths := make([]string, 0, len(candidates))
	for path := range candidates {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var edits []git.TreeEdit
	resolved := map[string]bool{}
	for _, path := range paths {
		var want map[string]git.TreeEntry
		var report *[]string
		if spec := best(path); spec != nil {
			want, report = ours, &details.KeptOwn
			if spec.take {
				want, report = theirs, &details.TakenUpstream
			}
		} else if matcher.Owned(path) {
			want, report = ours, &details.KeptOwned
		} else {
			continue
		}
		resolved[path] = true
		desired, hasDesired := want[path]
		current, hasCurrent := result[path]
		same := hasDesired == hasCurrent && (!hasDesired || (desired.Mode == current.Mode && desired.SHA == current.SHA))
		if !same {
			edit := git.TreeEdit{Path: path}
			if hasDesired {
				edit.Mode, edit.SHA = desired.Mode, desired.SHA
			}
			edits = append(edits, edit)
		}
		// A conflict that was dropped counts too, even when the result already
		// had the project's version (git leaves it for a modify/delete).
		if !same || conflicted[path] {
			*report = append(*report, path)
		}
	}
	if len(edits) > 0 {
		if merged.Tree, err = s.editTree(ctx, merged.Tree, edits); err != nil {
			return merged, err
		}
	}
	var remaining []git.Conflict
	for _, c := range merged.Conflicts {
		if !resolved[c.Path] {
			remaining = append(remaining, c)
		}
	}
	merged.Conflicts, merged.Clean = remaining, len(remaining) == 0
	return merged, nil
}

// MergeResolved is the outcome of settling paths of an update in progress when
// no conflicted file is left (roadmap spec 21).
const MergeResolved = "resolved"

// settleUpdate is --take-upstream and --keep-own while an update is in
// progress: for each named path the workspace gets F's or I's version (content
// and mode, or no file when that side has none), in place. Other files, with
// the user's edits and markers, are left as they are. A conflict on a named path
// is resolved: it leaves the merge state, so status stops listing it, and
// commit finishes the update as usual. The caller holds the locks and has
// checked that the state's base is the branch head I.
func (s *Store) settleUpdate(ctx context.Context, project string, specs []pathSpec, dryRun bool, intoHead string, state *MergeState, result MergeResult) (MergeResult, error) {
	into := result.Into
	if err := s.requireWorkspace(project, into); err != nil {
		return MergeResult{}, err
	}
	src := mergeSource{Name: state.From, Commit: state.FromCommit,
		Update: &UpdateSource{Project: state.Source.Project, Branch: state.Source.Branch, Commit: state.FromCommit}}
	result.From, result.FromCommit = state.From, state.FromCommit
	result.Update = &UpdateDetails{Source: *src.Update, InProgress: true}
	details := result.Update
	if err := s.describeUpdate(ctx, intoHead, src, details); err != nil {
		return MergeResult{}, err
	}
	ours, err := s.treeFiles(ctx, intoHead)
	if err != nil {
		return MergeResult{}, err
	}
	theirs, err := s.treeFiles(ctx, state.FromCommit)
	if err != nil {
		return MergeResult{}, err
	}
	// The workspace as it is now: markers and the user's own edits included.
	tree, err := s.stage(ctx, project, into, intoHead)
	if err != nil {
		return MergeResult{}, err
	}
	work, err := s.treeFiles(ctx, tree)
	if err != nil {
		return MergeResult{}, err
	}
	if err := checkNamedPaths(specs, project, src.Name, ours, theirs, work); err != nil {
		return MergeResult{}, err
	}
	conflicted := map[string]bool{}
	for _, c := range state.Conflicts {
		conflicted[c.Path] = true
	}
	candidates := map[string]bool{}
	for _, files := range []map[string]git.TreeEntry{ours, theirs, work} {
		for path := range files {
			if bestSpec(specs, path) != nil {
				candidates[path] = true
			}
		}
	}
	paths := make([]string, 0, len(candidates))
	for path := range candidates {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var edits []git.TreeEdit
	// Which files the merge brings in changes with the sides taken.
	incoming := map[string]bool{}
	for _, path := range state.Incoming {
		incoming[path] = true
	}
	for _, path := range paths {
		spec := bestSpec(specs, path)
		want, report := ours, &details.KeptOwn
		if spec.take {
			want, report = theirs, &details.TakenUpstream
		}
		desired, hasDesired := want[path]
		current, hasCurrent := work[path]
		if _, inHead := ours[path]; hasDesired && !inHead {
			incoming[path] = true
		} else if !hasDesired {
			delete(incoming, path)
		}
		same := hasDesired == hasCurrent && (!hasDesired || (desired.Mode == current.Mode && desired.SHA == current.SHA))
		if !same {
			edit := git.TreeEdit{Path: path}
			if hasDesired {
				edit.Mode, edit.SHA = desired.Mode, desired.SHA
			}
			edits = append(edits, edit)
		}
		if !same || conflicted[path] {
			*report = append(*report, path)
		}
	}
	left := *state
	left.Incoming = nil
	for path := range incoming {
		left.Incoming = append(left.Incoming, path)
	}
	sort.Strings(left.Incoming)
	var settled string
	if len(edits) > 0 {
		if settled, err = s.editTree(ctx, tree, edits); err != nil {
			return MergeResult{}, err
		}
		if err := s.checkIgnoredObstructions(ctx, s.Executor(), project, into, tree, settled, opUpdate); err != nil {
			return MergeResult{}, err
		}
	}
	if !dryRun {
		if ctx, err = noReturn(ctx); err != nil {
			return MergeResult{}, err
		}
		// Recorded before the files appear, so a kill can't leave one that
		// the next snapshot drops as ignored.
		if !slices.Equal(left.Incoming, state.Incoming) {
			if err := s.writeMergeState(project, into, left); err != nil {
				return MergeResult{}, err
			}
		}
		if len(edits) > 0 {
			// The index holds exactly the workspace just staged, so read-tree
			// changes only the named files, safely inside the workspace.
			if _, err := s.BranchExecutor(project, into).Run(ctx, []string{"read-tree", "--reset", "-u", settled}, git.RunOptions{}); err != nil {
				return MergeResult{}, restoreRecovery(project, into, git.Failure(err))
			}
		}
	}
	left.Conflicts = nil
	for _, c := range state.Conflicts {
		if bestSpec(specs, c.Path) == nil {
			left.Conflicts = append(left.Conflicts, c)
		}
	}
	if !dryRun && len(left.Conflicts) != len(state.Conflicts) {
		if err := s.writeMergeState(project, into, left); err != nil {
			return MergeResult{}, err
		}
	}
	unresolved, err := s.unresolvedFiles(project, into, &left)
	if err != nil {
		return MergeResult{}, err
	}
	kinds := map[string]string{}
	for _, c := range left.Conflicts {
		kinds[c.Path] = c.Kind
	}
	for _, path := range unresolved {
		result.Conflicts = append(result.Conflicts, git.Conflict{Path: path, Kind: kinds[path]})
	}
	result.Outcome = MergeResolved
	if len(result.Conflicts) > 0 {
		result.Outcome = MergeConflicted
	}
	return result, nil
}
