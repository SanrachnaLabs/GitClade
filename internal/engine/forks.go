package engine

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// clade forks (roadmap spec 20): the family of a template, who is behind, and
// who still lacks a fix. Everything is read from refs and history without a
// lock; the only thing written is the lineage cache of a project whose cache
// had fallen behind its head.

// Fork states shown by `forks`.
const (
	ForkFollows     = "follows"
	ForkUpdating    = "updating"
	ForkEmancipated = "emancipated"
	ForkDeleted     = "deleted"
)

// Behind counts are capped like branch ahead/behind counts: 1001 means "more
// than 1000".
const behindCap = aheadBehindCap

// forksLimitMax is the largest --limit; the default is chosen by the caller.
const forksLimitMax = 1000

type ForksOptions struct {
	// Branch is the parent branch whose children are listed; "" means main.
	Branch                             string
	Recursive, BehindOnly              bool
	IncludeEmancipated, IncludeDeleted bool
	Limit                              int
	Cursor                             string
}

// ForkRow is one child of the project.
type ForkRow struct {
	Project string
	// Depth is 1 for a child of the project, 2 for a grandchild, and so on.
	Depth int
	// Parent is the project and branch the child was forked from; Parent.Commit
	// is the commit it started at.
	Parent LineageParent
	// Behind counts the commits on the child's upstream branch that its main
	// lacks, 0..1001 (1001: more than 1000). It is -1 when it doesn't apply:
	// the child is emancipated or deleted, or its parent branch is gone.
	Behind      int
	State       string
	Updated     time.Time // the child's main head; the deletion time for a deleted one
	Emancipated *Emancipation
	Updating    *UpdateProgress
	key         string
}

// ForkCounts summarises the rows `forks` matched, before paging.
type ForkCounts struct {
	Total, UpToDate, Behind, Emancipated, Deleted int
}

type ForksPage struct {
	Rows       []ForkRow
	NextCursor string
	Counts     ForkCounts
	// HiddenEmancipated counts emancipated children left out because
	// --include-emancipated was not given.
	HiddenEmancipated int
}

// forkItem is a family member placed in the tree under a template.
type forkItem struct {
	m     *member
	depth int
	key   string
}

// collectChildren lists the children of root whose parent branch is branch,
// and with recursive their children on any branch, depth first, siblings by
// project path. A key sorts exactly in that order: a child's key is its
// parent's key, a NUL and its path, and NUL sorts before every character a
// project path can hold.
func collectChildren(f *family, root, branch string, recursive bool) []forkItem {
	var items []forkItem
	onPath := map[string]bool{root: true}
	var walk func(parent, parentKey string, depth int, only string)
	walk = func(parent, parentKey string, depth int, only string) {
		for _, m := range f.children[parent] {
			if (only != "" && m.Lineage.Parent.Branch != only) || onPath[m.Project] {
				continue // a path reused by an unrelated project can't make a loop
			}
			key := m.Project
			if parentKey != "" {
				key = parentKey + "\x00" + m.Project
			}
			items = append(items, forkItem{m: m, depth: depth, key: key})
			if recursive {
				onPath[m.Project] = true
				walk(m.Project, key, depth+1, "")
				delete(onPath, m.Project)
			}
		}
	}
	walk(root, "", 1, branch)
	return items
}

// behindCounts counts, for each member, how many commits its upstream branch
// has that its main lacks: one git process per upstream branch, however many
// children it has. A member whose upstream branch no longer exists has no
// entry. Counts are capped at behindCap+1.
func (s *Store) behindCounts(ctx context.Context, f *family, members []*member) (map[string]int, error) {
	type group struct {
		base string
		refs []string
		by   []string
	}
	groups := map[string]*group{}
	var order []string
	for _, m := range members {
		parent := m.Lineage.Parent
		if parent == nil {
			continue
		}
		base, ok := f.head(parent.Project, parent.Branch)
		if !ok {
			continue
		}
		k := parent.Project + "@" + parent.Branch
		if groups[k] == nil {
			groups[k] = &group{base: base}
			order = append(order, k)
		}
		groups[k].refs = append(groups[k].refs, s.MainRef(m.Project))
		groups[k].by = append(groups[k].by, m.Project)
	}
	result := make(map[string]int, len(members))
	var mu sync.Mutex
	err := parallelDo(ctx, len(order), 4, func(ctx context.Context, i int) error {
		g := groups[order[i]]
		counts, err := s.Executor().AheadBehind(ctx, g.base, g.refs)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for j, ref := range g.refs {
			if c, ok := counts[ref]; ok {
				result[g.by[j]] = min(c[1], behindCap+1)
			}
		}
		return nil
	})
	return result, err
}

func validateForksPaging(limit int, cursor string) (after string, err error) {
	if limit < 1 || limit > forksLimitMax {
		return "", &clierr.Error{Code: clierr.InvalidArgument, Message: "forks limit must be in 1..1000"}
	}
	if cursor != "" {
		return decodeCursor(cursor)
	}
	return "", nil
}

// pageByKey applies a cursor and a limit to items already sorted by key. The
// next cursor is the key of the last item shown.
func pageByKey[T any](items []T, key func(T) string, after string, limit int) (page []T, next string) {
	for i, item := range items {
		if after != "" && key(item) <= after {
			continue
		}
		if len(page) == limit {
			return page, encodeCursor(key(items[i-1]))
		}
		page = append(page, item)
	}
	return page, ""
}

// Forks lists the children of a project. Read-only, no lock.
func (s *Store) Forks(ctx context.Context, project string, opts ForksOptions) (ForksPage, error) {
	if err := validate.ProjectID(project); err != nil {
		return ForksPage{}, err
	}
	branch, err := selectBranch(opts.Branch)
	if err != nil {
		return ForksPage{}, err
	}
	after, err := validateForksPaging(opts.Limit, opts.Cursor)
	if err != nil {
		return ForksPage{}, err
	}
	if _, err := s.Executor().BranchHead(ctx, project, branch); err != nil {
		return ForksPage{}, err
	}
	f, err := s.loadFamily(ctx)
	if err != nil {
		return ForksPage{}, err
	}
	items := collectChildren(f, project, branch, opts.Recursive)
	var following []*member
	for _, item := range items {
		if item.m.Lineage.Emancipated == nil {
			following = append(following, item.m)
		}
	}
	behind, err := s.behindCounts(ctx, f, following)
	if err != nil {
		return ForksPage{}, err
	}
	var rows []ForkRow
	for _, item := range items {
		m := item.m
		row := ForkRow{Project: m.Project, Depth: item.depth, Parent: *m.Lineage.Parent, Behind: -1, State: ForkFollows, Updated: m.Updated, key: item.key}
		if e := m.Lineage.Emancipated; e != nil {
			row.State, row.Emancipated = ForkEmancipated, e
		} else {
			if n, ok := behind[m.Project]; ok {
				row.Behind = n
			}
			if u, err := s.updateInProgress(ctx, m.Project, ""); err != nil {
				return ForksPage{}, err
			} else if u != nil {
				row.State, row.Updating = ForkUpdating, u
			}
		}
		rows = append(rows, row)
	}
	if opts.IncludeDeleted {
		deleted, err := s.deletedForks(ctx, project, branch, items)
		if err != nil {
			return ForksPage{}, err
		}
		rows = append(rows, deleted...)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].key < rows[j].key })

	page := ForksPage{}
	var kept []ForkRow
	for _, row := range rows {
		if row.State == ForkEmancipated && !opts.IncludeEmancipated {
			page.HiddenEmancipated++
			continue
		}
		if opts.BehindOnly && !(row.Behind > 0) {
			continue
		}
		kept = append(kept, row)
		page.Counts.Total++
		switch {
		case row.State == ForkEmancipated:
			page.Counts.Emancipated++
		case row.State == ForkDeleted:
			page.Counts.Deleted++
		case row.Behind == 0:
			page.Counts.UpToDate++
		case row.Behind > 0:
			page.Counts.Behind++
		}
	}
	page.Rows, page.NextCursor = pageByKey(kept, func(r ForkRow) string { return r.key }, after, opts.Limit)
	return page, nil
}

// deletedForks finds soft-deleted projects whose parent is one of the
// projects `forks` is showing: the root on its branch, and with --recursive
// the live children found. Deleted projects have no cache of their own (their
// path may be in use again), so each tombstone's history is walked.
func (s *Store) deletedForks(ctx context.Context, root, branch string, items []forkItem) ([]ForkRow, error) {
	type place struct {
		depth int
		key   string
	}
	places := map[string]place{root: {depth: 0}}
	for _, item := range items {
		places[item.m.Project] = place{depth: item.depth, key: item.key}
	}
	tombstones, err := s.Executor().Tombstones(ctx)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		project, stamp string
		tomb           git.Tombstone
	}
	var candidates []candidate
	for _, t := range tombstones {
		if p, b, stamp, ok := parseTombstoneRef(t.Ref); ok && b == MainBranch {
			candidates = append(candidates, candidate{project: p, stamp: stamp, tomb: t})
		}
	}
	lineages := make([]Lineage, len(candidates))
	batch := s.newLineageBatch()
	defer batch.Close()
	err = parallelDo(ctx, len(candidates), lineageWorkers, func(ctx context.Context, i int) error {
		l, err := batch.walk(ctx, candidates[i].tomb.SHA)
		lineages[i] = l
		return err
	})
	if err != nil {
		return nil, err
	}
	var rows []ForkRow
	for i, c := range candidates {
		parent := lineages[i].Parent
		if parent == nil {
			continue
		}
		at, ok := places[parent.Project]
		if !ok || (parent.Project == root && parent.Branch != branch) {
			continue
		}
		key := c.project
		if at.key != "" {
			key = at.key + "\x00" + c.project
		}
		rows = append(rows, ForkRow{Project: c.project, Depth: at.depth + 1, Parent: *parent, Behind: -1, State: ForkDeleted,
			Updated: c.tomb.Time, key: key + "\x01" + c.stamp})
	}
	return rows, nil
}

// Fork states shown by `forks --missing`.
const (
	MissingHasIt       = "has_it"
	MissingSkipped     = "skipped"
	MissingUpdating    = "updating"
	MissingOnBranch    = "on_branch"
	MissingEmancipated = "emancipated"
	MissingNotUpdated  = "not_updated"
)

type MissingOptions struct {
	// Branch is the parent branch whose children are checked; "" means main.
	Branch    string
	Revision  string
	Recursive bool
	// All lists the children that have the commit too.
	All    bool
	Limit  int
	Cursor string
}

// MissingRow is one child and whether it has the commit. Since, Actor and
// Reason say who did what: when it was skipped, emancipated or began updating,
// or the rollout that left it behind. Branch is the branch holding the update
// and Conflicts the conflicted files of an update in progress.
type MissingRow struct {
	Project   string
	Depth     int
	State     string
	Since     time.Time
	Actor     string
	Reason    string
	Branch    string
	Conflicts int
	key       string
}

type MissingPage struct {
	Rows       []MissingRow
	NextCursor string
	// Commit is the full SHA the revision resolved to.
	Commit string
	// Missing counts the children that don't have it (skipped and emancipated
	// ones included); Total counts every child checked.
	Missing, Total int
}

// ForksMissing says, for each child of a project, whether it has a commit of
// the project (spec 20, `forks --missing`). The commit is checked against all
// children with one `for-each-ref --contains`; only a child that has it is
// then looked at for an update-skip that brought it in.
func (s *Store) ForksMissing(ctx context.Context, project string, opts MissingOptions) (MissingPage, error) {
	if err := validate.ProjectID(project); err != nil {
		return MissingPage{}, err
	}
	branch, err := selectBranch(opts.Branch)
	if err != nil {
		return MissingPage{}, err
	}
	after, err := validateForksPaging(opts.Limit, opts.Cursor)
	if err != nil {
		return MissingPage{}, err
	}
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return MissingPage{}, err
	}
	commit, err := s.resolve(ctx, project, head, opts.Revision)
	if err != nil {
		return MissingPage{}, err
	}
	f, err := s.loadFamily(ctx)
	if err != nil {
		return MissingPage{}, err
	}
	items := collectChildren(f, project, branch, opts.Recursive)
	refs := make([]string, len(items))
	for i, item := range items {
		refs[i] = s.MainRef(item.m.Project)
	}
	have, err := s.Executor().RefsContaining(ctx, commit, refs)
	if err != nil {
		return MissingPage{}, err
	}
	rows := make([]MissingRow, len(items))
	err = parallelDo(ctx, len(items), lineageWorkers, func(ctx context.Context, i int) error {
		row, err := s.missingRow(ctx, items[i], commit, have[refs[i]])
		rows[i] = row
		return err
	})
	if err != nil {
		return MissingPage{}, err
	}
	page := MissingPage{Commit: commit, Total: len(rows)}
	var listed []MissingRow
	for _, row := range rows {
		if row.State != MissingHasIt {
			page.Missing++
		}
		if row.State != MissingHasIt || opts.All {
			listed = append(listed, row)
		}
	}
	page.Rows, page.NextCursor = pageByKey(listed, func(r MissingRow) string { return r.key }, after, opts.Limit)
	return page, nil
}

// missingRow decides one child's state; the first that applies wins:
// skipped or has it (the commit is in its history), updating, on branch,
// emancipated, not updated.
func (s *Store) missingRow(ctx context.Context, item forkItem, commit string, has bool) (MissingRow, error) {
	m := item.m
	row := MissingRow{Project: m.Project, Depth: item.depth, key: item.key}
	if has {
		skip, err := s.skipThatBroughtIn(ctx, m, commit)
		if err != nil {
			return row, err
		}
		if skip == nil {
			row.State = MissingHasIt
			return row, nil
		}
		row.State, row.Since, row.Reason = MissingSkipped, skip.Time, strings.TrimSpace(skip.Body)
		row.Actor = skip.Actor
		if row.Actor == "" {
			row.Actor = skip.Author
		}
		return row, nil
	}
	if u, err := s.updateInProgress(ctx, m.Project, commit); err != nil {
		return row, err
	} else if u != nil {
		row.State, row.Since, row.Actor, row.Conflicts = MissingUpdating, u.Since, u.Actor, u.Conflicts
		return row, nil
	}
	if b, err := s.updateBranch(ctx, m.Project, commit); err != nil {
		return row, err
	} else if b != "" {
		row.State, row.Branch = MissingOnBranch, b
		return row, nil
	}
	if e := m.Lineage.Emancipated; e != nil {
		row.State, row.Since, row.Actor, row.Reason = MissingEmancipated, e.At, e.Actor, e.Reason
		return row, nil
	}
	row.State = MissingNotUpdated
	if r, err := s.rolloutReason(ctx, m.Project, commit); err != nil {
		return row, err
	} else if r != nil {
		row.Since, row.Reason = r.At, r.Code
	}
	return row, nil
}

// skipThatBroughtIn returns the update-skip commit on the child's own history
// that first brought commit in, or nil. An update-skip has parents [I, F] and
// the tree of I; it brought the commit in when the commit is in F's history
// and not already in I's. At most one commit can: later ones have it in I.
// Skips before the child's fork commit are the template's own, not the child's.
func (s *Store) skipThatBroughtIn(ctx context.Context, m *member, commit string) (*git.Commit, error) {
	skips, err := s.Executor().FirstParentWithOp(ctx, m.Head, m.Lineage.ForkCommit, "update-skip")
	if err != nil {
		return nil, err
	}
	for i := range skips {
		c := skips[i]
		if len(c.Parents) < 2 {
			continue
		}
		fromUpstream, err := s.Executor().IsAncestor(ctx, commit, c.Parents[1])
		if err != nil {
			return nil, err
		}
		if !fromUpstream {
			continue
		}
		alreadyHad, err := s.Executor().IsAncestor(ctx, commit, c.Parents[0])
		if err != nil {
			return nil, err
		}
		if !alreadyHad {
			return &c, nil
		}
	}
	return nil, nil
}

// TemplateRow counts the direct children of one template. Forks is every
// non-deleted child; of them UpToDate and Behind are those following the
// template, Updating those with an update in progress (also counted in Behind
// as long as they are behind), and Emancipated those that no longer follow.
type TemplateRow struct {
	Project                                        string
	Forks, UpToDate, Behind, Updating, Emancipated int
}

type TemplatePage struct {
	Rows       []TemplateRow
	NextCursor string
}

// Templates lists every project that has at least one non-deleted child.
func (s *Store) Templates(ctx context.Context, limit int, cursor string) (TemplatePage, error) {
	after, err := validateForksPaging(limit, cursor)
	if err != nil {
		return TemplatePage{}, err
	}
	f, err := s.loadFamily(ctx)
	if err != nil {
		return TemplatePage{}, err
	}
	var templates []string
	var following []*member
	for parent, children := range f.children {
		if f.byProject[parent] == nil {
			continue // the parent is deleted: not a template any more
		}
		templates = append(templates, parent)
		for _, m := range children {
			if m.Lineage.Emancipated == nil {
				following = append(following, m)
			}
		}
	}
	sort.Strings(templates)
	behind, err := s.behindCounts(ctx, f, following)
	if err != nil {
		return TemplatePage{}, err
	}
	var rows []TemplateRow
	for _, template := range templates {
		row := TemplateRow{Project: template}
		for _, m := range f.children[template] {
			row.Forks++
			if m.Lineage.Emancipated != nil {
				row.Emancipated++
				continue
			}
			if n, ok := behind[m.Project]; ok {
				if n > 0 {
					row.Behind++
				} else {
					row.UpToDate++
				}
			}
			if u, err := s.updateInProgress(ctx, m.Project, ""); err != nil {
				return TemplatePage{}, err
			} else if u != nil {
				row.Updating++
			}
		}
		rows = append(rows, row)
	}
	page := TemplatePage{}
	page.Rows, page.NextCursor = pageByKey(rows, func(r TemplateRow) string { return r.Project }, after, limit)
	return page, nil
}
