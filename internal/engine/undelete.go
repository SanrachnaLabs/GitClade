package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Deletion is one `clade delete` of a project: every branch deleted ref that
// shares the deletion's stamp. Branch deletes (`clade branch delete`) are not
// project deletions and are never listed here.
type Deletion struct {
	Project string
	// Stamp is the unixNano suffix of the deleted refs; At is the same time.
	Stamp string
	At    time.Time
	// Actor is who deleted the project: the author of main's tombstone.
	Actor    string
	Branches []DeletionBranch
}

// DeletionBranch is one deleted branch. Ref points at Tombstone.
type DeletionBranch struct {
	Branch, Ref, Tombstone string
}

type DeletedOptions struct {
	Prefix string
	Limit  int
	Cursor string
}

type DeletedPage struct {
	Deletions  []Deletion
	NextCursor string
}

// deletions groups the deleted refs under prefix into project deletions,
// sorted by project and then oldest first. Main comes first in each.
func (s *Store) deletions(ctx context.Context, prefix string) ([]Deletion, error) {
	refs, err := s.Executor().DeletedRefs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Deletion{}
	var keys []string
	for _, ref := range refs {
		key := ref.Project + "\x00" + ref.Stamp
		d := byKey[key]
		if d == nil {
			nanos, err := strconv.ParseInt(ref.Stamp, 10, 64)
			if err != nil {
				continue
			}
			d = &Deletion{Project: ref.Project, Stamp: ref.Stamp, At: time.Unix(0, nanos).UTC()}
			byKey[key] = d
			keys = append(keys, key)
		}
		d.Branches = append(d.Branches, DeletionBranch{Branch: ref.Branch, Ref: ref.Ref, Tombstone: ref.Commit})
		if ref.Branch == MainBranch {
			d.Actor = ref.Author
		}
	}
	var result []Deletion
	for _, key := range keys {
		d := byKey[key]
		hasMain := false
		for _, b := range d.Branches {
			hasMain = hasMain || b.Branch == MainBranch
		}
		if !hasMain { // a branch delete, not a project delete
			continue
		}
		sort.Slice(d.Branches, func(i, j int) bool {
			if (d.Branches[i].Branch == MainBranch) != (d.Branches[j].Branch == MainBranch) {
				return d.Branches[i].Branch == MainBranch
			}
			return d.Branches[i].Branch < d.Branches[j].Branch
		})
		result = append(result, *d)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Project != result[j].Project {
			return result[i].Project < result[j].Project
		}
		return result[i].At.Before(result[j].At)
	})
	return result, nil
}

// Deleted lists soft-deleted projects, by project path and then oldest
// deletion first. It takes no lock: everything comes from refs.
func (s *Store) Deleted(ctx context.Context, input DeletedOptions) (DeletedPage, error) {
	if input.Limit < 1 || input.Limit > 1000 {
		return DeletedPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "deleted limit must be in 1..1000"}
	}
	afterProject, afterStamp := "", int64(-1)
	if input.Cursor != "" {
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
		project, stamp, found := strings.Cut(string(decoded), "@")
		nanos, stampErr := strconv.ParseInt(stamp, 10, 64)
		if err != nil || base64.RawURLEncoding.EncodeToString(decoded) != input.Cursor || !found || validate.ProjectID(project) != nil || stampErr != nil || nanos < 0 {
			return DeletedPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid deleted cursor"}
		}
		afterProject, afterStamp = project, nanos
	}
	all, err := s.deletions(ctx, "refs/clade/deleted/")
	if err != nil {
		return DeletedPage{}, err
	}
	page := DeletedPage{}
	for _, d := range all {
		if !strings.HasPrefix(d.Project, input.Prefix) {
			continue
		}
		if d.Project < afterProject || (d.Project == afterProject && d.At.UnixNano() <= afterStamp) {
			continue
		}
		if len(page.Deletions) == input.Limit {
			last := page.Deletions[len(page.Deletions)-1]
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.Project + "@" + last.Stamp))
			break
		}
		page.Deletions = append(page.Deletions, d)
	}
	return page, nil
}

type UndeleteOptions struct {
	// At picks one deletion when the project was deleted more than once: the
	// DELETED AT time from clade deleted (RFC 3339) or the refs' unixNano stamp.
	At string
	// As restores under another project ID; "" means the original one.
	As string
}

type UndeleteResult struct {
	// Project is the restored ID; Source is the ID that was deleted.
	Project, Source string
	Deletion        Deletion
	Head, Workspace string
	Branches        []UndeletedBranch
	Notes           []string
}

type UndeletedBranch struct {
	Branch, Head, Workspace string
	// Uncommitted is set when the tombstone captured work that was never
	// committed; it is back in the workspace, not in a commit.
	Uncommitted bool
	// Rebuilt is set when the trash copy of the workspace was gone, so the
	// workspace was written from the tombstone: ignored files are not back.
	Rebuilt bool
}

// Undelete brings back a project deleted with clade delete: every branch head,
// every workspace (from trash, or else from its tombstone), and the merge
// states and branch records that were kept in trash. The deleted refs are
// removed in the same ref transaction that recreates the heads.
func (s *Store) Undelete(ctx context.Context, opts Options, source string, input UndeleteOptions) (_ UndeleteResult, failure error) {
	if err := validate.ProjectID(source); err != nil {
		return UndeleteResult{}, err
	}
	target := input.As
	if target == "" {
		target = source
	}
	if err := validate.ProjectID(target); err != nil {
		return UndeleteResult{}, err
	}
	match, err := parseDeletionTime(input.At)
	if err != nil {
		return UndeleteResult{}, err
	}
	if err := opts.RequireActor(); err != nil {
		return UndeleteResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return UndeleteResult{}, err
	}
	// The creation lock also serializes undelete with delete, so the deleted
	// refs can't change while they're read and restored.
	locks, err := s.creationLocks(ctx, opts, target)
	if err != nil {
		return UndeleteResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	deletion, err := s.findDeletion(ctx, source, input.At, match)
	if err != nil {
		return UndeleteResult{}, err
	}
	if _, err := s.checkDestination(ctx, target, false); err != nil {
		return UndeleteResult{}, undeleteDestinationError(err, source, target, deletion)
	}
	// The target has no main, but plain git can have left branches under it.
	if err := s.checkRestoredNames(ctx, target, deletion); err != nil {
		return UndeleteResult{}, err
	}
	var requests []lock.Request
	for _, b := range deletion.Branches {
		if b.Branch != MainBranch {
			requests = append(requests, lock.Request{Path: s.branchLockPath(target, b.Branch), Mode: lock.Exclusive})
		}
	}
	branchLocks, err := lock.AcquireAll(ctx, opts.LockTimeout, requests...)
	if err != nil {
		return UndeleteResult{}, err
	}
	defer branchLocks.Release()

	result := UndeleteResult{Project: target, Source: source, Deletion: deletion}
	container := s.deletionContainer(source, deletion.Stamp)
	// Waits if maintain is removing it: then what is gone is rebuilt below.
	defer holdTrash(container)()
	// Plan every branch before touching anything: read the tombstones and
	// write rebuilt workspaces into scratch, which nobody else can see.
	scratch, err := os.MkdirTemp(filepath.Join(s.Root, ".store", "tmp"), "undelete-")
	if err != nil {
		return UndeleteResult{}, storeIOError("create undelete directory", s.Root, err)
	}
	defer os.RemoveAll(scratch)
	type plan struct {
		from, index string // from: trash or scratch folder; index: scratch index, if rebuilt
	}
	plans := make([]plan, len(deletion.Branches))
	var restores []git.RefRestore
	for i, b := range deletion.Branches {
		tombstone, err := s.Executor().ReadCommit(ctx, b.Tombstone)
		if err != nil {
			return UndeleteResult{}, err
		}
		head := b.Tombstone
		if tombstone.Op == "delete" && len(tombstone.Parents) == 1 {
			head = tombstone.Parents[0]
		}
		headTree, err := s.Executor().CommitTree(ctx, head)
		if err != nil {
			return UndeleteResult{}, err
		}
		tree, err := s.Executor().CommitTree(ctx, b.Tombstone)
		if err != nil {
			return UndeleteResult{}, err
		}
		restored := UndeletedBranch{Branch: b.Branch, Head: head, Workspace: s.BranchWorkspace(target, b.Branch), Uncommitted: tree != headTree}
		trash := filepath.Join(container, trashName(b.Branch, maxName))
		if info, err := os.Lstat(trash); err == nil && info.IsDir() {
			plans[i].from = trash
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return UndeleteResult{}, storeIOError("inspect trash", trash, err)
		} else {
			restored.Rebuilt = true
			work, index := filepath.Join(scratch, strconv.Itoa(i)), filepath.Join(scratch, strconv.Itoa(i)+".index")
			if err := os.Mkdir(work, 0755); err != nil {
				return UndeleteResult{}, storeIOError("create undelete workspace", work, err)
			}
			executor := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: work, IndexFile: index})
			if _, err := executor.Run(ctx, []string{"read-tree", tree}, git.RunOptions{}); err != nil {
				return UndeleteResult{}, git.Failure(err)
			}
			if _, err := executor.Run(ctx, []string{"checkout-index", "--all", "--force"}, git.RunOptions{}); err != nil {
				return UndeleteResult{}, git.Failure(err)
			}
			plans[i] = plan{from: work, index: index}
		}
		result.Branches = append(result.Branches, restored)
		restores = append(restores, git.RefRestore{Ref: s.BranchRef(target, b.Branch), Head: head, Deleted: b.Ref, Tombstone: b.Tombstone})
	}

	// Install the workspaces, undoing every move if anything fails before the
	// ref transaction commits.
	if ctx, err = noReturn(ctx); err != nil {
		return UndeleteResult{}, err
	}
	var undo []func()
	// Trash entries of set-aside folders, held until anything is undone.
	var held []func()
	defer func() {
		for _, release := range held {
			release()
		}
	}()
	committed := false
	defer func() {
		if committed {
			return
		}
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}()
	for i, b := range result.Branches {
		workspace, index := b.Workspace, s.BranchIndexPath(target, b.Branch)
		if b.Branch == MainBranch {
			var parents []string
			if err := makeRoot(filepath.Dir(workspace), &parents); err != nil {
				return UndeleteResult{}, err
			}
			undo = append(undo, func() {
				for j := len(parents) - 1; j >= 0; j-- {
					_ = os.Remove(parents[j])
				}
			})
		} else {
			kept, putBack, release, err := s.setAsideLeftover(target, b.Branch)
			if err != nil {
				return UndeleteResult{}, err
			}
			held = append(held, release)
			if kept != "" {
				result.Notes = append(result.Notes, leftoverNote(kept))
				undo = append(undo, func() {
					if putBack() != nil {
						failure = leftBehind(failure, clierr.Say("The folder that was at "+workspace+" is in "+kept+"."))
					}
				})
			}
			if err := os.MkdirAll(filepath.Dir(workspace), 0755); err != nil {
				return UndeleteResult{}, storeIOError("create branch workspace directory", workspace, err)
			}
			undo = append(undo, func() { s.removeEmptyParents(workspace, filepath.Join(s.Root, ".store", "branches")) })
		}
		// A leftover index is a stale cache: drop it so staging rebuilds it.
		for _, stale := range []string{index, index + ".lock"} {
			if err := os.Remove(stale); err != nil && !errors.Is(err, os.ErrNotExist) {
				return UndeleteResult{}, storeIOError("remove stale index", stale, err)
			}
		}
		from := plans[i].from
		if err := os.Rename(from, workspace); err != nil {
			return UndeleteResult{}, storeIOError("restore workspace", workspace, err)
		}
		undo = append(undo, func() { _ = os.Rename(workspace, from) })
		if plans[i].index != "" {
			if err := os.MkdirAll(filepath.Dir(index), 0755); err != nil {
				return UndeleteResult{}, storeIOError("create index directory", index, err)
			}
			if err := os.Rename(plans[i].index, index); err != nil {
				return UndeleteResult{}, storeIOError("install index", index, err)
			}
			undo = append(undo, func() { _ = os.Remove(index) })
		}
		for _, kept := range []struct{ dir, path string }{
			{"merges", s.MergeStatePath(target, b.Branch)},
			{"branch-created", s.BranchCreationPath(target, b.Branch)},
		} {
			saved := filepath.Join(container, "."+kept.dir, filepath.FromSlash(b.Branch)+stateSuffix)
			if _, err := os.Lstat(saved); errors.Is(err, os.ErrNotExist) {
				// Nothing kept (or kept by an older version): clear a leftover.
				if err := os.Remove(kept.path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return UndeleteResult{}, storeIOError("remove leftover "+kept.dir+" file", kept.path, err)
				}
				continue
			}
			if err := os.MkdirAll(filepath.Dir(kept.path), 0755); err != nil {
				return UndeleteResult{}, storeIOError("create "+kept.dir+" directory", kept.path, err)
			}
			if err := os.Rename(saved, kept.path); err != nil {
				return UndeleteResult{}, storeIOError("restore "+kept.dir+" file", kept.path, err)
			}
			path := kept.path
			undo = append(undo, func() { _ = os.Rename(path, saved) })
		}
	}
	if s.beforeUndeleteRefs != nil {
		s.beforeUndeleteRefs()
	}
	if err := s.Executor().RestoreRefs(ctx, restores, opts.Actor.String()); err != nil {
		if errors.Is(err, git.ErrRefStateUnknown) {
			committed = true // nothing is undone
			for _, note := range result.Notes {
				err = leftBehind(err, clierr.Say(note))
			}
			err = leftBehind(err, clierr.Say("The workspaces were left in place. If clade list doesn't show "+target+", move each back to "+container+"/<branch> and run clade undelete again."))
		}
		return UndeleteResult{}, err
	}
	committed = true
	// The ref transaction has committed: cleanup problems are only notes.
	removeEmptyTree(container)
	result.Head, result.Workspace = result.Branches[0].Head, result.Branches[0].Workspace
	var uncommitted, rebuilt []string
	for _, b := range result.Branches {
		if b.Uncommitted {
			uncommitted = append(uncommitted, b.Branch)
		}
		if b.Rebuilt {
			rebuilt = append(rebuilt, b.Branch)
		}
	}
	if len(uncommitted) > 0 {
		result.Notes = append(result.Notes, fmt.Sprintf("uncommitted changes from before the delete are back in the workspace of %s; review them: clade status %s%s",
			strings.Join(uncommitted, ", "), target, branchArgs(uncommitted[0])))
	}
	if len(rebuilt) > 0 {
		result.Notes = append(result.Notes, "rebuilt from the tombstone commit because the trash copy was gone: workspace of "+strings.Join(rebuilt, ", ")+"; ignored files (such as .env or node_modules) were not restored")
	}
	return result, nil
}

// checkRestoredNames refuses to restore a branch next to a ref of the target
// project that it clashes with.
func (s *Store) checkRestoredNames(ctx context.Context, target string, deletion Deletion) error {
	names, err := s.Executor().BranchRefNames(ctx, target)
	if err != nil {
		return err
	}
	for _, name := range names {
		for _, b := range deletion.Branches {
			if name == b.Branch {
				continue // the ref transaction refuses to create it again
			}
			if err := branchNameClash(target, b.Branch, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeEmptyTree removes the empty folders under root, and root itself if it
// ends up empty. Folders with files are left alone.
func removeEmptyTree(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
}

// deletionMatch says whether a deletion is the one --at named.
type deletionMatch func(Deletion) bool

func parseDeletionTime(at string) (deletionMatch, error) {
	if at == "" {
		return nil, nil
	}
	if nanos, err := strconv.ParseInt(at, 10, 64); err == nil && nanos >= 0 {
		return func(d Deletion) bool { return d.At.UnixNano() == nanos }, nil
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid --at " + strconv.Quote(at),
			Hints: []clierr.Hint{clierr.Say("Use a DELETED AT time from clade deleted, such as 2026-12-11T09:20:00Z.")}, Cause: err}
	}
	if !strings.Contains(at, ".") { // whole seconds, as clade deleted prints them
		return func(d Deletion) bool { return d.At.Truncate(time.Second).Equal(when) }, nil
	}
	return func(d Deletion) bool { return d.At.Equal(when) }, nil
}

// findDeletion picks the deletion of project that --at names, or its only one.
func (s *Store) findDeletion(ctx context.Context, project, at string, match deletionMatch) (Deletion, error) {
	all, err := s.deletions(ctx, "refs/clade/deleted/"+project+"/_b/")
	if err != nil {
		return Deletion{}, err
	}
	var candidates []Deletion
	for _, d := range all {
		if d.Project == project && (match == nil || match(d)) {
			candidates = append(candidates, d)
		}
	}
	switch {
	case len(candidates) == 1:
		return candidates[0], nil
	case len(candidates) == 0 && at == "":
		return Deletion{}, &clierr.Error{Code: clierr.DeletionNotFound, Message: "no deleted project " + project,
			Hints: []clierr.Hint{clierr.Say("clade deleted lists the deleted projects.")}}
	case len(candidates) == 0:
		return Deletion{}, &clierr.Error{Code: clierr.DeletionNotFound, Message: "project " + project + " was not deleted at " + at,
			Hints: []clierr.Hint{clierr.Say("clade deleted --prefix " + project + " lists its deletions.")}}
	}
	failure := &clierr.Error{Code: clierr.AmbiguousDeletion, Message: fmt.Sprintf("project %s was deleted %d times", project, len(candidates))}
	for _, d := range candidates {
		branches := "1 branch"
		if len(d.Branches) > 1 {
			branches = strconv.Itoa(len(d.Branches)) + " branches"
		}
		failure.Details = append(failure.Details, fmt.Sprintf("--at %s  deleted by %s, %s", d.At.Format(time.RFC3339Nano), d.Actor, branches))
	}
	newest := candidates[len(candidates)-1]
	failure.Hints = []clierr.Hint{clierr.Say("Pick one with --at, for example the newest: clade undelete " + project + " --at " + newest.At.Format(time.RFC3339Nano))}
	return Deletion{}, failure
}

// undeleteDestinationError keeps the destination check's code but points at
// --as, the usual way out when the path has been reused.
func undeleteDestinationError(err error, source, target string, d Deletion) error {
	e := clierr.From(err)
	if e.Code != clierr.ProjectExists && e.Code != clierr.WorkspaceExists && e.Code != clierr.ProjectNested {
		return err
	}
	wrapped := *e
	wrapped.Hints = []clierr.Hint{clierr.Say("Restore it under another ID: clade undelete " + source + " --at " + d.At.Format(time.RFC3339Nano) + " --as " + target + "-restored")}
	if e.Code == clierr.WorkspaceExists {
		wrapped.Hints = append([]clierr.Hint{clierr.Say("Or move the folder " + filepath.ToSlash(target) + " out of the way and run the command again.")}, wrapped.Hints...)
	}
	return &wrapped
}
