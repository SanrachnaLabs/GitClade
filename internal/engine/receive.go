package engine

import (
	"context"
	"slices"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Receiving a push made through git (roadmap spec 30). The clade:: remote
// helper reads git's protocol and calls Receive once per pushed ref; every
// rule lives here, so the helper stays protocol and nothing else.
//
// "Receive" is the name of this side on purpose: `clade push` (spec 11) is the
// other direction, pushing a project out to an outside repository, and shares
// nothing with it. The reflog message of a ref moved here is "clade push
// <actor>", so the change feed shows op `push`.

// opReceive is the op of a ref moved by a push through git.
const opReceive = "push"

// ReceiveRequest is one pushed ref.
type ReceiveRequest struct {
	// Project is the project the clade:: URL named.
	Project string
	// ReadOnly is set when that project is not the clone's own (the upstream
	// remote): every push to it is refused.
	ReadOnly bool
	// Dst is the remote ref git pushes to, such as refs/heads/main.
	Dst string
	// Commit is the commit to push, resolved in the clone; empty deletes Dst.
	Commit string
	// Expected is the head of the branch as the client saw it when it listed
	// the refs; empty when the client did not see the branch.
	Expected string
	// Listed is set by a local client that listed the refs, so that an empty
	// Expected means the branch wasn't among them. A push with a Quarantine
	// always follows a listing.
	Listed bool
	// CloneGitDir is the git directory of the clone the objects come from.
	CloneGitDir string
	// Quarantine, set instead of CloneGitDir, is a pushed pack that clade serve
	// indexed into a quarantine of its own (spec 31): the checks run there, and
	// every object the push brings must be one the pack carried.
	Quarantine *git.Quarantine
	// DryRun runs every check and changes nothing, not even the objects.
	DryRun bool
}

// Receive outcomes.
const (
	ReceiveUpToDate = "up_to_date"
	ReceiveUpdated  = "updated"
	ReceiveCreated  = "created"
	ReceiveDeleted  = "deleted"
)

type ReceiveResult struct {
	Project, Branch string
	// Previous and Head are the branch head before and after ("" when it
	// didn't exist, or doesn't any more).
	Previous, Head string
	Outcome        string
	// Commits counts the commits the push brought into the project.
	Commits int
	// Objects is how many objects the push copied into the store, and Packed
	// whether they were kept as a pack (a large push) or became loose objects.
	Objects int
	Packed  bool
	DryRun  bool
	// Notes are what creating a new branch had to say.
	Notes []string
}

// Changed reports whether the push moved a ref.
func (r ReceiveResult) Changed() bool { return !r.DryRun && r.Outcome != ReceiveUpToDate }

// Receive applies one pushed ref, a push of its own.
func (s *Store) Receive(ctx context.Context, opts Options, req ReceiveRequest) (ReceiveResult, error) {
	return s.NewPush(nil).Receive(ctx, opts, req)
}

// Receive applies one ref of the push: ref rules, then the checks of every new
// commit, then, under clade's own locks, the checks of the branch, the objects
// and the branch. A refused ref so copies nothing into the store.
func (p *Push) Receive(ctx context.Context, opts Options, req ReceiveRequest) (ReceiveResult, error) {
	s := p.s
	if from := (pushSource{req.Project, req.CloneGitDir, req.Quarantine}); from != p.from {
		*p = Push{s: s, tips: p.tips, from: from}
	}
	// A listing is good for the next ref only.
	listed := p.listed
	p.listed = nil
	if err := validate.ProjectID(req.Project); err != nil {
		return ReceiveResult{}, err
	}
	if req.ReadOnly {
		return ReceiveResult{}, upstreamReadOnly(req.Project)
	}
	branch, err := receiveBranch(req.Dst)
	if err != nil {
		return ReceiveResult{}, err
	}
	if opts.Actor.String() == "" {
		return ReceiveResult{}, &clierr.Error{Code: clierr.ActorRequired, Message: "a push needs an actor to record who made it",
			Hints: []clierr.Hint{clierr.Say("export CLADE_ACTOR=agent:<your-id>, or git config user.name agent:<your-id> in this clone.")}}
	}
	if err := ValidateSession(opts.Session); err != nil {
		return ReceiveResult{}, err
	}
	if (req.Commit != "" && !git.ValidObjectName(req.Commit)) || (req.Expected != "" && !git.ValidObjectName(req.Expected)) {
		return ReceiveResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "a push names commits by their full object name"}
	}
	if req.Commit == "" {
		return s.receiveDelete(ctx, opts, req, branch)
	}
	if req.CloneGitDir == "" && req.Quarantine == nil {
		return ReceiveResult{}, &clierr.Error{Code: clierr.Internal, Message: "a push needs the clone it comes from"}
	}
	return p.receiveUpdate(ctx, opts, req, branch, listed)
}

func upstreamReadOnly(project string) error {
	return &clierr.Error{Code: clierr.UpstreamReadOnly, Message: "upstream " + project + " is read-only here",
		Hints: []clierr.Hint{clierr.Say("upstream is the template and is read-only here. Change it in its own project.")}}
}

// receiveBranch reads the branch a ref names. Only branches can be pushed.
func receiveBranch(ref string) (string, error) {
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || name == "" {
		return "", &clierr.Error{Code: clierr.RefNotAllowed, Message: "can't push " + ref + ": only branches (refs/heads/…) can be pushed",
			Hints: []clierr.Hint{clierr.Say("Only branches can be pushed.")}}
	}
	if err := validate.BranchName(name); err != nil {
		return "", err
	}
	return name, nil
}

func (s *Store) receiveDelete(ctx context.Context, opts Options, req ReceiveRequest, branch string) (ReceiveResult, error) {
	project := req.Project
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return ReceiveResult{}, err
	}
	// No expected head from a client that listed means it saw no such branch:
	// this one was made since, and nobody asked for it to be deleted.
	if req.Expected == "" && (req.Listed || req.Quarantine != nil) && branch != MainBranch {
		return ReceiveResult{}, pushHeadMoved(project, branch, "", head)
	}
	result := ReceiveResult{Project: project, Branch: branch, Previous: head, Outcome: ReceiveDeleted, DryRun: req.DryRun}
	if req.DryRun && branch != MainBranch {
		// DeleteBranch isn't run, so its check of the expected head is made here.
		if req.Expected != "" && req.Expected != head {
			return ReceiveResult{}, pushHeadMoved(project, branch, req.Expected, head)
		}
		return result, nil
	}
	// branch delete, soft, with a tombstone; main is CANNOT_DELETE_MAIN.
	if _, err := s.DeleteBranch(ctx, opts, project, branch, BranchDeleteOptions{Confirm: branch, ExpectedHead: req.Expected}); err != nil {
		return ReceiveResult{}, err
	}
	return result, nil
}

func (p *Push) receiveUpdate(ctx context.Context, opts Options, req ReceiveRequest, branch string, listed map[string]string) (ReceiveResult, error) {
	s, project, tip := p.s, req.Project, req.Commit
	var clone *git.Executor
	if req.Quarantine != nil {
		clone = req.Quarantine.Overlay(s.storeConfig())
	} else {
		// The checks must read what will be copied: pack-objects ignores the
		// clone's replace refs.
		clone = git.New(git.Config{Root: s.Root, GitDir: req.CloneGitDir, Env: []string{"GIT_NO_REPLACE_OBJECTS=1"}})
	}
	// The listing of the ref before serves only for a branch that is new to the
	// client and in that listing: its locks look again. Any answer given from
	// here on about a branch that exists reads it now.
	heads := listed
	if _, exists := heads[branch]; heads == nil || exists || req.Expected != "" {
		var err error
		if _, heads, err = s.Executor().BranchRefHeads(ctx, project); err != nil {
			return ReceiveResult{}, err
		}
	}
	old := heads[branch]
	result := ReceiveResult{Project: project, Branch: branch, Previous: old, Head: tip, DryRun: req.DryRun}
	if req.Expected != "" && req.Expected != old {
		return ReceiveResult{}, pushHeadMoved(project, branch, req.Expected, old)
	}
	if err := p.recheck(ctx, project, heads); err != nil {
		return ReceiveResult{}, err
	}
	check := pushCheck{Project: project, Branch: branch, Tip: tip, Old: old, Heads: heads}
	for _, head := range heads {
		check.Exclude = append(check.Exclude, head)
	}
	slices.Sort(check.Exclude)
	if p.shared != nil {
		check.UpstreamHead = p.shared.upstreamHead
	} else {
		var err error
		if check.UpstreamHead, err = s.followedHead(ctx, project, heads[MainBranch]); err != nil {
			return ReceiveResult{}, err
		}
	}
	if check.UpstreamHead != "" {
		check.Exclude = append(check.Exclude, check.UpstreamHead)
	}
	if err := p.share(ctx, clone, req, check); err != nil {
		return ReceiveResult{}, err
	}
	pushed := p.shared
	if pushed != nil && !pushed.covers[tip] {
		pushed = nil
	}
	// A pushed pack is held to what it carries before anything reads the pushed
	// commit: nothing about an object outside this project may show in an answer.
	if req.Quarantine != nil && pushed == nil {
		if err := s.checkQuarantine(ctx, clone, req.Quarantine, check); err != nil {
			return ReceiveResult{}, err
		}
	}
	if old == "" {
		result.Outcome = ReceiveCreated
	} else {
		result.Outcome = ReceiveUpdated
		if tip == old {
			result.Outcome = ReceiveUpToDate
			return result, nil
		}
		if ancestor, err := clone.IsAncestor(ctx, old, tip); err != nil {
			return ReceiveResult{}, err
		} else if !ancestor {
			return ReceiveResult{}, nonFastForward(project, branch)
		}
	}
	var commits []git.PushedCommit
	if pushed != nil {
		commits = pushed.newTo(tip)
	} else {
		var err error
		if pushed, err = s.readPushedCommits(ctx, clone, []string{tip}, check.Exclude); err != nil {
			return ReceiveResult{}, err
		}
		commits = pushed.commits
	}
	var err error
	if result.Commits, err = s.checkPush(ctx, clone, check, pushed, commits); err != nil {
		return ReceiveResult{}, err
	}
	if req.DryRun {
		return result, nil
	}
	// Run under the branch's locks, after the last check that can refuse the
	// push.
	copyObjects := func(ctx context.Context) error {
		if result.Commits > 0 {
			exclude := boundary(commits)
			copied, err := git.CopyObjects(ctx, clone, s.Executor(), tip, exclude)
			if err != nil {
				return err
			}
			result.Objects, result.Packed = copied.Objects, copied.Packed
			// The branch must never point at a history with a hole in it.
			if err := s.Executor().RevListObjects(ctx, tip, exclude); err != nil {
				return err
			}
		}
		if s.afterReceiveObjects != nil {
			return s.afterReceiveObjects()
		}
		return nil
	}
	if old == "" {
		var underLock map[string]string
		created, err := s.createBranch(ctx, opts, project, branch, branchStart{
			Label: "push",
			Push:  pushed.brought(tip),
			Resolve: func(ctx context.Context, heads git.Heads) (string, error) {
				underLock = heads.Branches
				// read-tree and the ref update both fail on a commit the store
				// doesn't have.
				return tip, copyObjects(ctx)
			},
		}, nil)
		if err != nil {
			if clierr.From(err).Code == clierr.BranchExists {
				return ReceiveResult{}, pushHeadMoved(project, branch, "", "someone else")
			}
			return ReceiveResult{}, err
		}
		underLock[branch] = tip
		p.listed = underLock
		p.moved(branch, tip, commits)
		result.Notes = created.Notes
		return result, nil
	}
	if err := s.advanceBranch(ctx, opts, project, branch, old, tip, clone, copyObjects); err != nil {
		return ReceiveResult{}, err
	}
	p.moved(branch, tip, commits)
	return result, nil
}

// advanceBranch moves a branch from old to its descendant tip: the order of a
// fast-forward merge (04 §6). Under the locks, the head is checked again, the
// workspace must be clean and free of ignored files in the way (read through
// pushed, as tip isn't in the store yet), then copyObjects brings tip in, the
// workspace is brought from old to tip, and the ref is compare-and-swapped,
// last. A failed swap puts the workspace back (switchAndMove).
func (s *Store) advanceBranch(ctx context.Context, opts Options, project, branch, old, tip string, pushed *git.Executor, copyObjects func(context.Context) error) error {
	locks, err := s.workspaceLocks(ctx, opts, project, branch)
	if err != nil {
		return err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		if clierr.From(err).Code == clierr.BranchNotFound {
			return pushHeadMoved(project, branch, old, "")
		}
		return err
	}
	if head != old {
		return pushHeadMoved(project, branch, old, head)
	}
	state, err := s.loadMergeState(ctx, project, branch, head, false)
	if err != nil {
		return err
	}
	if state != nil {
		return mergeInProgress(project, branch, state)
	}
	if err := s.requireWorkspace(project, branch); err != nil {
		return err
	}
	tree, err := s.stage(ctx, project, branch, head)
	if err != nil {
		return err
	}
	headTree, err := s.Executor().CommitTree(ctx, head)
	if err != nil {
		return err
	}
	if tree != headTree {
		summary, err := s.CompareTrees(ctx, headTree, tree)
		if err != nil {
			return err
		}
		failure := dirtyWorkspace(project, branch, "HEAD", summary)
		failure.Message += "; a push never mixes with uncommitted work"
		return failure
	}
	if err := s.checkIgnoredObstructions(ctx, pushed, project, branch, head, tip, opReceive); err != nil {
		return err
	}
	if err := copyObjects(ctx); err != nil {
		return err
	}
	if ctx, err = noReturn(ctx); err != nil {
		return err
	}
	err = s.switchAndMove(ctx, project, branch, head, tip, []string{"read-tree", "-m", "-u", head, tip}, func() error {
		if s.beforeReceiveRef != nil {
			if err := s.beforeReceiveRef(); err != nil {
				return err
			}
		}
		return s.Executor().UpdateRef(ctx, s.BranchRef(project, branch), tip, head, opReceive, opts.Actor.String())
	})
	// The ref is elsewhere and the workspace is back where it was.
	if err != nil && !clierr.IsFinal(err) && clierr.From(err).Code == clierr.HeadMoved {
		return pushHeadMoved(project, branch, old, "")
	}
	return err
}

// pushHeadMoved is HEAD_MOVED for a push: the branch isn't where the client
// last saw it. Retryable: fetch, then push again.
func pushHeadMoved(project, branch, expected, head string) error {
	message := "branch " + branch + " of " + project + " moved since you last fetched"
	if head == "" || head == "someone else" {
		message = "branch " + branch + " of " + project + " changed since you last fetched"
	}
	data := map[string]any{}
	var details []string
	if expected != "" {
		data["expected"] = expected
		details = append(details, "you saw: "+expected)
	}
	if head != "" && head != "someone else" {
		data["head"] = head
		details = append(details, "now:     "+head)
	}
	return &clierr.Error{Code: clierr.HeadMoved, Message: message, Retryable: true, Details: details, Data: data,
		Hints: []clierr.Hint{clierr.Say("Someone committed first. Run `git pull --no-rebase`, then push again.")}}
}

func nonFastForward(project, branch string) error {
	return &clierr.Error{Code: clierr.NonFastForward, Message: "the push to " + branch + " of " + project + " is not a fast-forward",
		Hints: []clierr.Hint{clierr.Say("Run `git pull --no-rebase`, then push again. clade never rewrites history.")}}
}
