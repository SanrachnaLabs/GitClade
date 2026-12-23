package engine

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/ownfile"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// clade emancipate and clade rejoin (roadmap spec 23): a project stops
// following its parent, on the record, and can follow it again. Both write one
// commit on main with the head's own tree, so files never change, and history
// is never rewritten: the fork commit and the template's history stay.

// Outcomes of emancipate and rejoin. "already" means nothing was written.
const (
	EmancipateDone    = "emancipated"
	RejoinDone        = "rejoined"
	EmancipateAlready = "already"
)

// EmancipateOptions are the inputs of Emancipate. Reason is required.
type EmancipateOptions struct {
	Reason, ExpectedHead string
}

// RejoinOptions are the inputs of Rejoin. Message is optional: it becomes the
// body of the rejoin commit.
type RejoinOptions struct {
	Message, ExpectedHead string
}

// EmancipateResult is what emancipate did.
type EmancipateResult struct {
	Project, Outcome string
	// Head is main's head after the command; Previous before it. They are equal
	// when nothing was written.
	Head, Previous string
	// Parent is the project and branch the project was forked from.
	Parent LineageParent
	// Emancipation says when, by whom and why: the commit written, or the one
	// that was already there.
	Emancipation Emancipation
	Notes        []string
}

// RejoinResult is what rejoin did. Behind counts the commits on the parent's
// branch that the project lacks, capped like forks (1001: more than 1000); it
// is -1 when the parent branch no longer exists.
type RejoinResult struct {
	Project, Outcome string
	Head, Previous   string
	Parent           LineageParent
	Behind           int
	Notes            []string
}

// emancipationSubject and rejoinSubject are the commit subjects: the parent
// project, with @branch unless main.
func emancipationSubject(parent LineageParent) string {
	return "Emancipate from " + branchLabel(parent.Project, parent.Branch)
}

func rejoinSubject(parent LineageParent) string {
	return "Rejoin " + branchLabel(parent.Project, parent.Branch)
}

// lineageWrite is the state both commands start from, read under main's
// branch lock.
type lineageWrite struct {
	head    string
	lineage Lineage
}

// beginLineageWrite checks everything the two commands share, after the locks
// are held: the project exists and was forked (NO_UPSTREAM), and no merge or
// update is in progress on main. The already-done check sits between them
// through skip: a repeat is a no-op however main looks.
func (s *Store) beginLineageWrite(ctx context.Context, project, expectedHead string, skip func(Lineage) bool) (lineageWrite, bool, error) {
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return lineageWrite{}, false, err
	}
	lineage, _, err := s.lineageOf(ctx, project, head, true)
	if err != nil {
		return lineageWrite{}, false, err
	}
	if lineage.Parent == nil {
		return lineageWrite{}, false, &clierr.Error{Code: clierr.NoUpstream, Message: project + " has no upstream",
			Hints: []clierr.Hint{clierr.Say(project + " wasn't forked from anything, so it has no parent to leave or rejoin.")}}
	}
	w := lineageWrite{head: head, lineage: lineage}
	if skip(lineage) {
		return w, true, nil
	}
	if expectedHead != "" && !strings.EqualFold(expectedHead, head) {
		return lineageWrite{}, false, headMoved(project, MainBranch, strings.ToLower(expectedHead), head)
	}
	state, err := s.loadMergeState(ctx, project, MainBranch, head, false)
	if err != nil {
		return lineageWrite{}, false, err
	}
	if state != nil {
		return lineageWrite{}, false, mergeInProgress(project, MainBranch, state)
	}
	return w, false, nil
}

// writeLineageCommit adds the commit with the head's own tree and moves main to
// it with a compare-and-swap.
func (s *Store) writeLineageCommit(ctx context.Context, opts Options, project string, w lineageWrite, input commitInput) (string, error) {
	tree, err := s.Executor().CommitTree(ctx, w.head)
	if err != nil {
		return "", err
	}
	input.Tree, input.Parent, input.Branch = tree, w.head, MainBranch
	newHead, err := s.writeCommit(ctx, opts, input)
	if err != nil {
		return "", err
	}
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), newHead, w.head, input.Op, opts.Actor.String()); err != nil {
		return "", err
	}
	return newHead, nil
}

// refreshLineageCache brings the cache up to date after the ref moved. It only
// saves work, so a failure is a note.
func (s *Store) refreshLineageCache(project, op, head string, lineage Lineage) []string {
	if err := s.writeLineageCache(project, lineageRecord{Lineage: lineage, CheckedHead: head}); err != nil {
		return []string{op + " done; could not write the lineage cache: " + clierr.From(err).Message}
	}
	return nil
}

func (s *Store) checkLineageActor(opts Options, expectedHead string) error {
	if err := opts.RequireActor(); err != nil {
		return err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return err
	}
	if expectedHead != "" {
		return validate.ExpectedHead(expectedHead)
	}
	return nil
}

// Emancipate takes project off its parent: from now on update refuses, forks
// hides it and rollouts leave it out. Safe to repeat.
func (s *Store) Emancipate(ctx context.Context, opts Options, project string, input EmancipateOptions) (EmancipateResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return EmancipateResult{}, err
	}
	if err := s.checkLineageActor(opts, input.ExpectedHead); err != nil {
		return EmancipateResult{}, err
	}
	if strings.TrimSpace(input.Reason) == "" {
		return EmancipateResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "emancipate needs a reason (-m)",
			Hints: []clierr.Hint{clierr.Say("Say why the project stops following its parent, for example: clade emancipate " + project + " -m 'full redesign'.")}}
	}
	reason, err := validate.CommitMessage(input.Reason)
	if err != nil {
		return EmancipateResult{}, err
	}
	locks, err := s.workspaceLocks(ctx, opts, project, MainBranch)
	if err != nil {
		return EmancipateResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	w, already, err := s.beginLineageWrite(ctx, project, input.ExpectedHead, func(l Lineage) bool { return l.Emancipated != nil })
	if err != nil {
		return EmancipateResult{}, err
	}
	parent := *w.lineage.Parent
	result := EmancipateResult{Project: project, Head: w.head, Previous: w.head, Parent: parent}
	if already {
		result.Outcome, result.Emancipation = EmancipateAlready, *w.lineage.Emancipated
		return result, nil
	}
	message := emancipationSubject(parent) + "\n\n" + reason
	head, err := s.writeLineageCommit(ctx, opts, project, w, commitInput{Message: message, Op: "emancipate",
		EmancipatedFrom: parent.Project + "@" + parent.Branch})
	if err != nil {
		return EmancipateResult{}, err
	}
	// The emancipation is read back from the commit that was just written.
	// The ref has moved, so an interrupt from here on changes nothing.
	commit, err := s.Executor().ReadCommit(context.WithoutCancel(ctx), head)
	if err != nil {
		return EmancipateResult{}, err
	}
	emancipation := newEmancipation(commit)
	next := w.lineage
	next.Emancipated = emancipation
	result.Outcome, result.Head, result.Emancipation = EmancipateDone, head, *emancipation
	result.Notes = s.refreshLineageCache(project, "emancipate", head, next)
	return result, nil
}

// Rejoin makes an emancipated project follow its original parent again.
// Catching up is a normal update. Safe to repeat.
func (s *Store) Rejoin(ctx context.Context, opts Options, project string, input RejoinOptions) (RejoinResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return RejoinResult{}, err
	}
	if err := s.checkLineageActor(opts, input.ExpectedHead); err != nil {
		return RejoinResult{}, err
	}
	body := ""
	if input.Message != "" {
		var err error
		if body, err = validate.CommitMessage(input.Message); err != nil {
			return RejoinResult{}, err
		}
	}
	locks, err := s.workspaceLocks(ctx, opts, project, MainBranch)
	if err != nil {
		return RejoinResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	w, already, err := s.beginLineageWrite(ctx, project, input.ExpectedHead, func(l Lineage) bool { return l.Emancipated == nil })
	if err != nil {
		return RejoinResult{}, err
	}
	parent := *w.lineage.Parent
	result := RejoinResult{Project: project, Head: w.head, Previous: w.head, Parent: parent}
	if already {
		result.Outcome = EmancipateAlready
		result.Behind, err = s.behindParent(ctx, project, parent, w.head)
		return result, err
	}
	message := rejoinSubject(parent)
	if body != "" {
		message += "\n\n" + body
	}
	head, err := s.writeLineageCommit(ctx, opts, project, w, commitInput{Message: message, Op: "rejoin"})
	if err != nil {
		return RejoinResult{}, err
	}
	next := w.lineage
	next.Emancipated = nil
	result.Outcome, result.Head = RejoinDone, head
	result.Notes = s.refreshLineageCache(project, "rejoin", head, next)
	// The ref has moved, so an interrupt from here on changes nothing.
	result.Behind, err = s.behindParent(context.WithoutCancel(ctx), project, parent, head)
	return result, err
}

// behindParent counts the commits on the parent's branch that the project's
// main (at head) lacks, as forks does: capped at behindCap+1, -1 when the
// parent branch is gone.
func (s *Store) behindParent(ctx context.Context, project string, parent LineageParent, head string) (int, error) {
	base, err := s.Executor().BranchHead(ctx, parent.Project, parent.Branch)
	if err != nil {
		code := clierr.From(err).Code
		if code == clierr.ProjectNotFound || code == clierr.BranchNotFound {
			return -1, nil
		}
		return 0, err
	}
	counts, err := s.Executor().AheadBehind(ctx, base, []string{s.MainRef(project)})
	if err != nil {
		return 0, err
	}
	c, ok := counts[s.MainRef(project)]
	if !ok {
		return -1, nil
	}
	return min(c[1], behindCap+1), nil
}

// ownFileAt reads .clade-own from a commit or tree. found is false when the
// project has none. A file that doesn't parse gives a *ownfile.ParseError in
// parseErr (not err): it is content, and only updates insist on it.
func (s *Store) ownFileAt(ctx context.Context, tree string) (matcher *ownfile.Matcher, blob string, parseErr *ownfile.ParseError, err error) {
	entries, err := s.Executor().TreeEntries(ctx, tree, ownfile.FileName, false)
	if err != nil {
		return nil, "", nil, err
	}
	for _, entry := range entries {
		if entry.Path != ownfile.FileName || entry.Type != "blob" {
			continue
		}
		data, err := s.Executor().Blob(ctx, entry.SHA)
		if err != nil {
			return nil, "", nil, err
		}
		matcher, perr := ownfile.Parse(data)
		if perr != nil {
			if pe, ok := perr.(*ownfile.ParseError); ok {
				return nil, entry.SHA, pe, nil
			}
			return nil, "", nil, perr
		}
		return matcher, entry.SHA, nil, nil
	}
	return nil, "", nil, nil
}

// ownFileNotes are status's warnings about a .clade-own that doesn't parse, in
// the committed head and in the workspace (its staged tree). A bad file is only
// content, so these are notes; update is what fails (INVALID_OWN_FILE).
//
// status is pinned to a fixed number of git calls (performance_test.go), so the
// usual case, where .clade-own is not among the changes and the workspace file
// is the head's, reads the file from disk and starts no git process.
func (s *Store) ownFileNotes(ctx context.Context, project, branch, head, workspaceTree string, changes []git.FileChange) ([]string, error) {
	var headBlob, workBlob string
	var headErr, workErr *ownfile.ParseError
	changed := false
	for _, c := range changes {
		changed = changed || c.Path == ownfile.FileName
	}
	if changed {
		var err error
		if _, headBlob, headErr, err = s.ownFileAt(ctx, head); err != nil {
			return nil, err
		}
		if _, workBlob, workErr, err = s.ownFileAt(ctx, workspaceTree); err != nil {
			return nil, err
		}
	} else {
		path := filepath.Join(s.BranchWorkspace(project, branch), ownfile.FileName)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return nil, nil // none, or not something to parse: nothing to warn about
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil
		}
		if _, perr := ownfile.Parse(data); perr != nil {
			if pe, ok := perr.(*ownfile.ParseError); ok {
				headErr, workErr, headBlob, workBlob = pe, pe, "same", "same"
			}
		}
	}
	describe := func(where string, e *ownfile.ParseError) string {
		return ownfile.FileName + " in " + where + " doesn't parse: line " + strconv.Itoa(e.Line) + ": " + e.Reason + " (" + e.Text + ")"
	}
	var notes []string
	switch {
	case headErr != nil && workErr != nil && headBlob == workBlob:
		notes = append(notes, describe("the head and the workspace", headErr)+"; clade update fails until it is fixed and committed")
	default:
		if headErr != nil {
			notes = append(notes, describe("the head", headErr)+"; clade update fails until it is fixed and committed")
		}
		if workErr != nil {
			notes = append(notes, describe("the workspace", workErr)+"; fix it before committing")
		}
	}
	return notes, nil
}
