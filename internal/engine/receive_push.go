package engine

import (
	"context"
	"maps"
	"slices"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// A push of several refs is received one ref at a time, and each ref is moved
// on its own, under its own locks. What the refs have in common is read once:
// their new commits and the checks of each. A ref then costs the same few git
// processes however many refs the push has and branches the project has.
//
// What is shared serves the checks before a ref's locks only. Whatever decides
// about moving the ref is read again under them.

// Push receives the refs of one push.
type Push struct {
	s *Store
	// tips are the commits the refs of the push name.
	tips []string
	// from is what the fields below were read for.
	from pushSource
	// listed are the branches as the ref before this one found them under its
	// locks, when it made a branch; nil when they must be read.
	listed map[string]string
	// shared is nil until a ref needs it, and when it no longer holds.
	shared *pushedCommits
	// alone is set when reading for all tips failed: every ref then reads for
	// itself, and gets the error that is its own.
	alone bool
}

type pushSource struct {
	project, cloneGitDir string
	quarantine           *git.Quarantine
}

// NewPush starts a push of the commits named, one per ref that isn't a
// deletion. Its refs belong to one project and come from one source.
func (s *Store) NewPush(commits []string) *Push { return &Push{s: s, tips: commits} }

// pushedCommits are the new commits of one or more tips, and what the checks of
// each of them alone found.
type pushedCommits struct {
	// commits are in git's order, parents before children; at is their place.
	commits []git.PushedCommit
	at      map[string]int
	// known are those the store already had when they were read.
	known        map[string]bool
	found        []violation
	maxFileBytes int64

	// The rest is for the commits shared by a push.
	//
	// base are the branches whose history counted as the project's, and
	// upstreamHead the followed upstream's head; both say what is not new.
	base         map[string]string
	upstreamHead string
	// covers are the tips whose new commits are all here.
	covers map[string]bool
	// added are the commits that refs of this push brought into the project.
	added map[string]bool
}

// newTo lists, parents first, the commits tip has that no ref of this push has
// brought in yet.
func (c *pushedCommits) newTo(tip string) []git.PushedCommit { return c.reach(tip, c.added) }

// brought is what the record of a new branch at tip keeps: the commits this
// push brought, whichever of its refs did first, and none the store had before.
// It is nil when there are none, or too many commits under them to record.
func (c *pushedCommits) brought(tip string) *CreationPush {
	commits := c.reach(tip, c.known)
	if len(commits) == 0 {
		return nil
	}
	builtOn := boundary(commits)
	if len(builtOn) > maxPushBoundary {
		return nil
	}
	return &CreationPush{BuiltOn: builtOn}
}

// reach lists, parents first, the commits read here that tip reaches without
// going through one of stop.
func (c *pushedCommits) reach(tip string, stop map[string]bool) []git.PushedCommit {
	var places []int
	seen := map[string]bool{}
	for queue := []string{tip}; len(queue) > 0; {
		sha := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		place, ok := c.at[sha]
		if !ok || seen[sha] || stop[sha] {
			continue
		}
		seen[sha] = true
		places = append(places, place)
		queue = append(queue, c.commits[place].Parents...)
	}
	slices.Sort(places)
	commits := make([]git.PushedCommit, len(places))
	for i, place := range places {
		commits[i] = c.commits[place]
	}
	return commits
}

// boundary are the parents of commits that are not among them: where the new
// history meets what the project has. Excluding these alone gives git the same
// commits as excluding every branch head, without reading every branch.
func boundary(commits []git.PushedCommit) []string {
	inside := make(map[string]bool, len(commits))
	for _, commit := range commits {
		inside[commit.SHA] = true
	}
	var outside []string
	for _, commit := range commits {
		for _, parent := range commit.Parents {
			if !inside[parent] {
				outside = append(outside, parent)
			}
		}
	}
	return dedupe(outside)
}

// readPushedCommits reads the commits reachable from tips and not from exclude
// and checks each, with a few git processes however many there are.
func (s *Store) readPushedCommits(ctx context.Context, clone *git.Executor, tips, exclude []string) (*pushedCommits, error) {
	limits, err := s.fileLimits(ctx)
	if err != nil {
		return nil, err
	}
	commits, err := clone.NewCommits(ctx, tips, exclude)
	if err != nil {
		return nil, err
	}
	c := &pushedCommits{commits: commits, at: make(map[string]int, len(commits)), maxFileBytes: limits.bytes,
		covers: map[string]bool{}, added: map[string]bool{}}
	if len(commits) == 0 {
		return c, nil
	}
	shas := make([]string, len(commits))
	for i, commit := range commits {
		shas[i] = commit.SHA
		c.at[commit.SHA] = i
	}
	if c.known, err = s.Executor().ExistingObjects(ctx, shas); err != nil {
		return nil, err
	}
	for _, commit := range commits {
		c.found = append(c.found, checkPushedCommit(commit)...)
	}
	files, err := s.checkPushedFiles(ctx, clone, commits, limits)
	if err != nil {
		return nil, err
	}
	c.found = append(c.found, files...)
	return c, nil
}

// share reads the new commits of all tips of the push for the refs to use. It
// leaves p.shared nil when that fails.
func (p *Push) share(ctx context.Context, clone *git.Executor, req ReceiveRequest, check pushCheck) error {
	if p.shared != nil || p.alone || len(p.tips) < 2 {
		return nil
	}
	shared, err := p.readShared(ctx, clone, req, check.Exclude)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.alone = true
		return nil
	}
	shared.base, shared.upstreamHead = maps.Clone(check.Heads), check.UpstreamHead
	p.shared = shared
	return nil
}

func (p *Push) readShared(ctx context.Context, clone *git.Executor, req ReceiveRequest, exclude []string) (*pushedCommits, error) {
	tips := dedupe(p.tips)
	types, err := clone.ObjectTypes(ctx, tips)
	if err != nil {
		return nil, err
	}
	tips = slices.DeleteFunc(tips, func(tip string) bool { return types[tip] != "commit" })
	// A pushed pack is held to what it carries before anything reads a pushed
	// commit, here as for a single ref.
	if req.Quarantine != nil {
		if tips, err = p.s.carriedTips(ctx, clone, req.Quarantine, tips, exclude); err != nil {
			return nil, err
		}
	}
	shared, err := p.s.readPushedCommits(ctx, clone, tips, exclude)
	if err != nil {
		return nil, err
	}
	for _, tip := range tips {
		shared.covers[tip] = true
	}
	return shared, nil
}

// carriedTips returns the tips that need no object the pack didn't carry, with
// one walk when that is all of them. The others are left to checkQuarantine,
// which refuses them one by one.
func (s *Store) carriedTips(ctx context.Context, overlay *git.Executor, q *git.Quarantine, tips, exclude []string) ([]string, error) {
	if len(tips) == 0 {
		return nil, nil
	}
	stray, err := git.FirstStrayObject(ctx, overlay, q.Own(s.storeConfig()), tips, exclude, q.Objects)
	if err != nil || stray == "" {
		return tips, err
	}
	if len(tips) == 1 {
		return nil, nil
	}
	first, err := s.carriedTips(ctx, overlay, q, tips[:len(tips)/2], exclude)
	if err != nil {
		return nil, err
	}
	second, err := s.carriedTips(ctx, overlay, q, tips[len(tips)/2:], exclude)
	if err != nil {
		return nil, err
	}
	return append(slices.Clip(first), second...), nil
}

// recheck drops what is shared unless everything it counted as the project's
// history still is: heads is how the branches are now. A branch that moved on
// keeps its history; one that was deleted may not, and main decides what the
// project follows.
func (p *Push) recheck(ctx context.Context, project string, heads map[string]string) error {
	if p.shared == nil {
		return nil
	}
	var changed, previous []string
	for name, head := range p.shared.base {
		if heads[name] != head {
			changed = append(changed, name)
			previous = append(previous, head)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	now := make([]string, 0, len(heads))
	for _, head := range heads {
		now = append(now, head)
	}
	left, err := p.s.Executor().NotReachable(ctx, dedupe(previous), now)
	if err != nil {
		return err
	}
	holds := len(left) == 0
	if holds && slices.Contains(changed, MainBranch) {
		upstream, err := p.s.followedHead(ctx, project, heads[MainBranch])
		if err != nil {
			return err
		}
		holds = upstream == p.shared.upstreamHead
	}
	if !holds {
		p.shared = nil
		return nil
	}
	for _, name := range changed {
		if head, ok := heads[name]; ok {
			p.shared.base[name] = head
		} else {
			delete(p.shared.base, name)
		}
	}
	return nil
}

// moved records that a ref of this push moved branch to tip, which brought
// commits into the project.
func (p *Push) moved(branch, tip string, commits []git.PushedCommit) {
	if p.shared == nil {
		return
	}
	p.shared.base[branch] = tip
	for _, commit := range commits {
		p.shared.added[commit.SHA] = true
	}
}

// followedHead is the head of the branch a project follows, "" for none. The
// upstream branch may be gone; then the project has none to merge.
func (s *Store) followedHead(ctx context.Context, project, mainHead string) (string, error) {
	lineage, _, err := s.lineageOf(ctx, project, mainHead, false)
	if err != nil {
		return "", err
	}
	up := lineage.Upstream()
	if up == nil {
		return "", nil
	}
	head, err := s.Executor().BranchHead(ctx, up.Project, up.Branch)
	if err != nil {
		if code := clierr.From(err).Code; code != clierr.ProjectNotFound && code != clierr.BranchNotFound {
			return "", err
		}
		return "", nil
	}
	return head, nil
}
