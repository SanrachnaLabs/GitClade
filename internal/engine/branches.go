package engine

import (
	"context"
	"errors"
	"fmt"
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

// aheadBehindCap bounds the commit counts shown against main.
const aheadBehindCap = 1000

type BranchInfo struct {
	Name, Head, Workspace string
	Updated               time.Time
	// Ahead and Behind count commits against main, capped at 1000 (1001 means
	// "more than 1000"). They are zero for main itself.
	Ahead, Behind int
	// Merging names the branch being merged in, while a merge is in progress.
	Merging string
	// Created is nil for main and for a branch without a readable record.
	Created *BranchCreation
}

// Branches lists a project's branches, main first. It takes no lock: every
// value comes from refs and the merge state file. However many branches there
// are, it runs two git processes.
func (s *Store) Branches(ctx context.Context, project string) ([]BranchInfo, error) {
	if err := validate.ProjectID(project); err != nil {
		return nil, err
	}
	refs, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return nil, err
	}
	var counts map[string][2]int
	if len(refs) > 1 {
		// One pattern that covers every branch of the project.
		if counts, err = s.Executor().AheadBehind(ctx, refs[0].Head, []string{s.BranchRef(project, "")}); err != nil {
			return nil, err
		}
	}
	var result []BranchInfo
	for _, ref := range refs {
		info := BranchInfo{Name: ref.Name, Head: ref.Head, Updated: ref.Updated, Workspace: s.BranchWorkspace(project, ref.Name)}
		if ref.Name != MainBranch {
			count := counts[s.BranchRef(project, ref.Name)]
			info.Ahead, info.Behind = min(count[0], aheadBehindCap+1), min(count[1], aheadBehindCap+1)
		}
		// Unlocked reads: a corrupt or racing file only hides the value.
		if state, err := s.readMergeState(project, ref.Name); err == nil && state != nil {
			info.Merging = state.Display()
		}
		if ref.Name != MainBranch {
			if record, err := s.readBranchCreation(project, ref.Name); err == nil {
				info.Created = record
			}
		}
		result = append(result, info)
	}
	return result, nil
}

type BranchCreateOptions struct {
	From string
	// Metadata says why the branch exists (--meta key=value), recorded with
	// the actor and session; see BranchCreation.
	Metadata []validate.MetadataEntry
}

type BranchResult struct {
	Project, Branch, Head, Workspace string
	Notes                            []string
}

// CreateBranch adds a branch whose head is --from (default @main). No commit
// is written; the reflog records the creation.
func (s *Store) CreateBranch(ctx context.Context, opts Options, project, branch string, input BranchCreateOptions) (BranchResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return BranchResult{}, err
	}
	if err := validate.BranchName(branch); err != nil {
		return BranchResult{}, err
	}
	if branch == MainBranch {
		return BranchResult{}, &clierr.Error{Code: clierr.BranchExists, Message: "branch main always exists",
			Hints: []clierr.Hint{clierr.Say("Choose another name for the new branch.")}}
	}
	if err := opts.RequireActor(); err != nil {
		return BranchResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return BranchResult{}, err
	}
	if err := validate.Metadata(input.Metadata); err != nil {
		return BranchResult{}, err
	}
	if input.From == "" {
		input.From = "@main"
	}
	if _, err := git.ParseRevision(input.From, false); err != nil {
		return BranchResult{}, err
	}
	return s.createBranch(ctx, opts, project, branch, branchStart{
		Label: input.From,
		Resolve: func(ctx context.Context, heads git.Heads) (string, error) {
			return s.Executor().ResolveRevision(ctx, project, heads, input.From)
		},
	}, input.Metadata)
}

// branchStart says where a new branch begins. Label is what the creation
// record keeps as "from": a revision, or "push" for a branch made by a push
// through git (spec 30). Resolve returns the commit, once the locks are held.
type branchStart struct {
	Label   string
	Resolve func(ctx context.Context, heads git.Heads) (string, error)
	// Push goes into the creation record as it is.
	Push *CreationPush
}

// createBranch is CreateBranch after its input is validated; a push through
// git that names a new branch runs through it as well.
func (s *Store) createBranch(ctx context.Context, opts Options, project, branch string, start branchStart, metadata []validate.MetadataEntry) (_ BranchResult, failure error) {
	locks, err := lock.AcquireAll(ctx, opts.LockTimeout,
		lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Shared},
		lock.Request{Path: s.nameLockPath(project, branch), Mode: lock.Exclusive},
		lock.Request{Path: s.branchLockPath(project, branch), Mode: lock.Exclusive})
	if err != nil {
		return BranchResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	// One listing that reads no commit: a push makes thousands of branches.
	names, branches, err := s.Executor().BranchRefHeads(ctx, project)
	if err != nil {
		return BranchResult{}, err
	}
	if head, ok := branches[branch]; ok {
		return BranchResult{}, &clierr.Error{Code: clierr.BranchExists, Message: "branch " + branch + " of project " + project + " already exists",
			Details: []string{"head: " + head, "workspace: " + s.BranchWorkspace(project, branch)},
			Data:    map[string]any{"head": head, "workspace": s.BranchWorkspace(project, branch)},
			Hints:   []clierr.Hint{clierr.Command("Choose another name, or use the existing branch: ", "status", project, "-b", branch)}}
	}
	// Every ref counts, also one with a name clade can't read.
	for _, name := range names {
		if err := branchNameClash(project, branch, name); err != nil {
			return BranchResult{}, err
		}
	}
	if err := s.checkDeletedRecords(ctx, project, branch); err != nil {
		return BranchResult{}, err
	}
	heads := git.Heads{Current: branches[MainBranch], Branches: branches}
	from, err := start.Resolve(ctx, heads)
	if err != nil {
		return BranchResult{}, err
	}
	scratch, err := os.MkdirTemp(filepath.Join(s.Root, ".store", "tmp"), "branch-")
	if err != nil {
		return BranchResult{}, storeIOError("create branch directory", s.Root, err)
	}
	defer os.RemoveAll(scratch)
	work, index := filepath.Join(scratch, "work"), filepath.Join(scratch, "index")
	if err := os.Mkdir(work, 0755); err != nil {
		return BranchResult{}, storeIOError("create branch workspace", work, err)
	}
	executor := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: work, IndexFile: index})
	if _, err := executor.Run(ctx, []string{"read-tree", "--reset", "-u", from}, git.RunOptions{}); err != nil {
		return BranchResult{}, git.Failure(err)
	}
	if ctx, err = noReturn(ctx); err != nil {
		return BranchResult{}, err
	}
	workspace, indexPath := s.BranchWorkspace(project, branch), s.BranchIndexPath(project, branch)
	kept, putBack, release, err := s.setAsideLeftover(project, branch)
	if err != nil {
		return BranchResult{}, err
	}
	defer release() // after putBack below
	installed := false
	if kept != "" {
		// Deferred first, so it runs after the new workspace is removed.
		defer func() {
			if !installed && putBack() != nil {
				failure = leftBehind(failure, clierr.Say("The folder that was at "+workspace+" is in "+kept+"."))
			}
		}()
	}
	if err := os.MkdirAll(filepath.Dir(workspace), 0755); err != nil {
		return BranchResult{}, storeIOError("create branch workspace directory", workspace, err)
	}
	if err := os.Rename(work, workspace); err != nil {
		return BranchResult{}, storeIOError("install branch workspace", workspace, err)
	}
	defer func() {
		if !installed {
			_ = os.RemoveAll(workspace)
			_ = os.Remove(indexPath)
			_ = os.Remove(s.BranchCreationPath(project, branch))
			s.removeEmptyParents(workspace, filepath.Join(s.Root, ".store", "branches"))
		}
	}()
	if err := os.MkdirAll(filepath.Dir(indexPath), 0755); err != nil {
		return BranchResult{}, storeIOError("create index directory", indexPath, err)
	}
	if err := os.Remove(indexPath + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return BranchResult{}, storeIOError("remove abandoned index lock", indexPath, err)
	}
	if err := os.Rename(index, indexPath); err != nil {
		return BranchResult{}, storeIOError("install branch index", indexPath, err)
	}
	if err := s.removeMergeState(project, branch); err != nil {
		return BranchResult{}, err
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	record := BranchCreation{CreatedAt: now.UTC(), Actor: opts.Actor.String(), Session: opts.Session, From: start.Label, FromCommit: from, Push: start.Push}
	for _, entry := range metadata {
		record.Meta = append(record.Meta, BranchMeta{Key: entry.Key, Value: entry.Value})
	}
	// Written before the ref, so a live branch always has its record; a
	// leftover record without a ref is replaced by the next create.
	if err := writeJSONFile(s.BranchCreationPath(project, branch), record, "branch record"); err != nil {
		return BranchResult{}, err
	}
	if err := s.Executor().CreateBranchRef(ctx, s.BranchRef(project, branch), from, opts.Actor.String()); err != nil {
		if errors.Is(err, git.ErrRefStateUnknown) {
			installed = true // nothing is undone
			if kept != "" {
				err = leftBehind(err, clierr.Say(leftoverNote(kept)))
			}
			return BranchResult{}, leftBehind(err, clierr.Say("The folder "+workspace+" was left as it is. If clade branch list "+project+" doesn't show "+branch+", create it again."))
		}
		return BranchResult{}, err
	}
	installed = true
	result := BranchResult{Project: project, Branch: branch, Head: from, Workspace: workspace}
	if kept != "" {
		result.Notes = []string{leftoverNote(kept)}
	}
	return result, nil
}

// branchNameClash is BRANCH_NAME_CONFLICT when two different names can't be
// branches of one project: one is a group of the other, or they differ only in
// capitals at the first part where they differ, which would put them in one
// folder on macOS. The same rule holds everywhere, so a store can move.
func branchNameClash(project, branch, other string) error {
	a, b := strings.Split(branch, "/"), strings.Split(other, "/")
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	var hint string
	switch {
	case i < len(a) && i < len(b) && strings.EqualFold(a[i], b[i]):
		hint = "Names must differ in more than capitals, in every part they share: macOS would put both in one folder. Choose another name."
	case (i == len(a)) != (i == len(b)):
		hint = "A name can't be both a branch and a group of branches (like agent and agent/x). Choose another name."
	default:
		return nil
	}
	return &clierr.Error{Code: clierr.BranchNameConflict,
		Message: fmt.Sprintf("branch %s can't exist next to branch %s of project %s", branch, other, project),
		Hints:   []clierr.Hint{clierr.Say(hint)}}
}

// capitalClashes pairs up branch names of one project that differ only in
// capitals where they first differ. Only plain git can make such a pair.
func capitalClashes(names []string) [][2]string {
	sort.Strings(names)
	type spelling struct{ prefix, name string }
	seen := map[string]spelling{}
	var pairs [][2]string
	for _, name := range names {
		parts := strings.Split(name, "/")
		for i := range parts {
			prefix := strings.Join(parts[:i+1], "/")
			first, ok := seen[strings.ToLower(prefix)]
			if !ok {
				seen[strings.ToLower(prefix)] = spelling{prefix, name}
			} else if first.prefix != prefix {
				pairs = append(pairs, [2]string{first.name, name})
				break
			}
		}
	}
	return pairs
}

// checkDeletedRecords refuses a name that goes on from a deleted branch's
// record, refs/clade/deleted/<project>/_b/<branch>/<stamp>: git can't have a
// ref below another, so such a branch could never be deleted.
func (s *Store) checkDeletedRecords(ctx context.Context, project, branch string) error {
	parts := strings.Split(branch, "/")
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) != 19 || strings.Trim(parts[i], "0123456789") != "" {
			continue // not a stamp: nanoseconds since 1970
		}
		record := "refs/clade/deleted/" + project + "/_b/" + strings.Join(parts[:i+1], "/")
		refs, err := s.Executor().DeletedRefs(ctx, record)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if ref.Ref == record {
				return &clierr.Error{Code: clierr.BranchNameConflict,
					Message: fmt.Sprintf("branch %s of project %s would be where the record of deleted branch %s is", branch, project, ref.Branch),
					Hints:   []clierr.Hint{clierr.Say("Choose another name.")}}
			}
		}
	}
	return nil
}

// setAsideLeftover clears the place of a new branch workspace. .store/branches
// is GitClade's, but a folder there that has no branch can hold someone's only
// copy of a file, so it is moved to trash, not deleted. Its container there is
// new, so maintain keeps it as long as any trash, and has a name no deletion has. An empty
// folder is just removed. kept is "" if there was nothing to keep; putBack is
// for a command that then fails. release is nil only with an error: until the
// command calls it, maintain leaves the trash entry alone, even with
// trash.keepDays at 0 (trash.go).
func (s *Store) setAsideLeftover(project, branch string) (kept string, putBack func() error, release func(), err error) {
	workspace := s.BranchWorkspace(project, branch)
	removeEmptyTree(workspace)
	if _, err := os.Lstat(workspace); errors.Is(err, os.ErrNotExist) {
		return "", nil, func() {}, nil
	} else if err != nil {
		return "", nil, nil, storeIOError("inspect leftover branch workspace", workspace, err)
	}
	container, err := os.MkdirTemp(filepath.Join(s.Root, ".store", "trash"), "leftover@")
	if err != nil {
		return "", nil, nil, storeIOError("create trash directory", s.Root, err)
	}
	release = holdTrash(container)
	kept = filepath.Join(container, filepath.FromSlash(project), filepath.FromSlash(branch))
	err = os.Chmod(container, 0755)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(kept), 0755)
	}
	if err == nil {
		err = os.Rename(workspace, kept)
	}
	if err != nil {
		removeEmptyTree(container)
		release()
		return "", nil, nil, storeIOError("move leftover branch workspace to trash", workspace, err)
	}
	return kept, func() error {
		if err := os.MkdirAll(filepath.Dir(workspace), 0755); err != nil {
			return err
		}
		if err := os.Rename(kept, workspace); err != nil {
			return err
		}
		removeEmptyTree(container)
		return nil
	}, release, nil
}

func leftoverNote(kept string) string {
	return "a folder with files but no branch was at the new workspace; it is now in trash: " + kept
}

// removeEmptyParents removes now-empty folders left by a branch name with
// slashes, stopping at stop or at the first folder that isn't empty.
func (s *Store) removeEmptyParents(path, stop string) {
	separator := string(filepath.Separator)
	for dir := filepath.Dir(path); dir != stop && strings.HasPrefix(dir, stop+separator); dir = filepath.Dir(dir) {
		// The project's _b folder stays. A part of a branch name may be _b too:
		// only the first one below stop is the project's.
		projects := filepath.Base(dir) == "_b" && !strings.Contains(filepath.Dir(dir)[len(stop):]+separator, separator+"_b"+separator)
		if projects || os.Remove(dir) != nil {
			return
		}
	}
}

type BranchDeleteOptions struct {
	Confirm, Message string
	// ExpectedHead is set by a push through git: the head its client listed. A
	// branch that is elsewhere by now stays, with the push's HEAD_MOVED.
	ExpectedHead string
}

type BranchDeleteResult struct {
	Project, Branch, Ref, Tombstone, Trash string
	Merged                                 bool
	Notes                                  []string
}

// DeleteBranch soft-deletes one branch other than main. Uncommitted work and a
// merge in progress are kept in a tombstone commit.
func (s *Store) DeleteBranch(ctx context.Context, opts Options, project, branch string, input BranchDeleteOptions) (BranchDeleteResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return BranchDeleteResult{}, err
	}
	if err := validate.BranchName(branch); err != nil {
		return BranchDeleteResult{}, err
	}
	if branch == MainBranch {
		return BranchDeleteResult{}, &clierr.Error{Code: clierr.CannotDeleteMain, Message: "branch main can't be deleted on its own",
			Hints: []clierr.Hint{clierr.Command("To delete the whole project: ", "delete", project, "--confirm", project)}}
	}
	if input.Confirm != branch {
		return BranchDeleteResult{}, &clierr.Error{Code: clierr.ConfirmationRequired, Message: "deleting branch " + branch + " requires exact confirmation",
			Hints: []clierr.Hint{clierr.Command("", "branch", "delete", project, branch, "--confirm", branch)}}
	}
	if err := opts.RequireActor(); err != nil {
		return BranchDeleteResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return BranchDeleteResult{}, err
	}
	message := input.Message
	if message == "" {
		message = "Delete branch " + branch
	}
	message, err := validate.CommitMessage(message)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	locks, err := lock.AcquireAll(ctx, opts.LockTimeout,
		lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Shared},
		lock.Request{Path: s.nameLockPath(project, branch), Mode: lock.Exclusive},
		lock.Request{Path: s.branchLockPath(project, branch), Mode: lock.Exclusive})
	if err != nil {
		return BranchDeleteResult{}, err
	}
	defer locks.Release()
	refuseSharedFolder(locks, project, branch) // the delete snapshots and moves the workspace
	ctx = locks.Context(ctx)
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	// Under the locks, so no commit can slip in between this and the delete.
	if input.ExpectedHead != "" && input.ExpectedHead != head {
		return BranchDeleteResult{}, pushHeadMoved(project, branch, input.ExpectedHead, head)
	}
	mainHead, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	merged, err := s.Executor().IsAncestor(ctx, head, mainHead)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	state, err := s.loadMergeState(ctx, project, branch, head, true)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	missing, err := s.workspaceMissing(project, branch)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	headTree, err := s.Executor().CommitTree(ctx, head)
	if err != nil {
		return BranchDeleteResult{}, err
	}
	tree := headTree
	if !missing {
		if tree, err = s.stage(ctx, project, branch, head); err != nil {
			return BranchDeleteResult{}, err
		}
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	stamp := strconv.FormatInt(now.UnixNano(), 10)
	result := BranchDeleteResult{Project: project, Branch: branch, Merged: merged, Ref: "refs/clade/deleted/" + project + "/_b/" + branch + "/" + stamp}
	deletedAt := head
	if tree != headTree || state != nil {
		result.Tombstone, err = s.writeCommit(ctx, opts, commitInput{Tree: tree, Parent: head, Message: message, Op: "delete", Branch: branch})
		if err != nil {
			return BranchDeleteResult{}, err
		}
		deletedAt = result.Tombstone
	}
	if ctx, err = noReturn(ctx); err != nil {
		return BranchDeleteResult{}, err
	}
	workspace := s.BranchWorkspace(project, branch)
	if !missing {
		// The workspace keeps its old file times when moved. Maintain dates a
		// trash entry by its newest time, so it goes into a folder made now.
		container := s.deletionContainer(project+"@"+branch, stamp)
		// Mkdir is exclusive: never replace an earlier deletion's workspace.
		if err := os.Mkdir(container, 0755); err != nil {
			return BranchDeleteResult{}, storeIOError("create trash directory", container, err)
		}
		defer os.Remove(container) // Only removes an empty container after a failure.
		defer holdTrash(container)()
		result.Trash = filepath.Join(container, trashName(branch, maxName))
		if err := os.Rename(workspace, result.Trash); err != nil {
			return BranchDeleteResult{}, storeIOError("move branch workspace to trash", workspace, err)
		}
	}
	if s.beforeDeleteRefs != nil {
		s.beforeDeleteRefs()
	}
	if err := s.Executor().DeleteRefs(ctx, []git.RefDeletion{{Ref: s.BranchRef(project, branch), Deleted: result.Ref, Tombstone: deletedAt, Head: head}}, opts.Actor.String()); err != nil {
		if errors.Is(err, git.ErrRefStateUnknown) {
			if result.Trash != "" {
				err = leftBehind(err, clierr.Say("The workspace is in "+result.Trash+". If clade branch list "+project+" still shows "+branch+", move it back to "+workspace+"."))
			}
			return BranchDeleteResult{}, err
		}
		if result.Trash != "" {
			if rollbackErr := os.Rename(result.Trash, workspace); rollbackErr != nil {
				return BranchDeleteResult{}, leftBehind(err, clierr.Say("Move "+result.Trash+" back to "+workspace+" to recover the workspace."))
			}
		}
		return BranchDeleteResult{}, err
	}
	// The ref transaction has committed: cleanup problems are only notes.
	for _, file := range []struct{ path, dir string }{
		{s.BranchIndexPath(project, branch), "indexes"},
		{s.MergeStatePath(project, branch), "merges"},
		{s.BranchCreationPath(project, branch), "branch-created"},
	} {
		if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			result.Notes = append(result.Notes, "branch deleted; could not remove "+file.path)
		}
		s.removeEmptyParents(file.path, filepath.Join(s.Root, ".store", file.dir))
	}
	s.removeEmptyParents(workspace, filepath.Join(s.Root, ".store", "branches"))
	return result, nil
}

type MergeOptions struct {
	Into, Message, ExpectedHead string
	NoFF, DryRun                bool
}

// Merge outcomes. MergeSkipped is update --skip (roadmap spec 21).
const (
	MergeUpToDate    = "up-to-date"
	MergeFastForward = "fast-forward"
	MergeMerged      = "merged"
	MergeConflicted  = "conflict"
	MergeSkipped     = "skipped"
)

type MergeResult struct {
	Project, From, Into        string
	FromCommit, Previous, Head string
	Outcome, Workspace         string
	DryRun                     bool
	Summary                    ChangeSummary
	Conflicts                  []git.Conflict
	// Update is set by update only: where the commit came from and what the
	// update did to owned and named paths.
	Update *UpdateDetails
}

// Merge merges the committed head of from into --into (default main). Only
// committed work of from is merged. A conflict is not an error: the target
// workspace gets conflict markers and the next commit there finishes it.
func (s *Store) Merge(ctx context.Context, opts Options, project, from string, input MergeOptions) (MergeResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return MergeResult{}, err
	}
	if err := validate.BranchName(from); err != nil {
		return MergeResult{}, err
	}
	into, err := selectBranch(input.Into)
	if err != nil {
		return MergeResult{}, err
	}
	if from == into {
		return MergeResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "can't merge branch " + from + " into itself",
			Hints: []clierr.Hint{clierr.Say("Use --into to choose the target branch.")}}
	}
	if err := opts.RequireActor(); err != nil {
		return MergeResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return MergeResult{}, err
	}
	message := input.Message
	if message == "" {
		message = MergeSubject(from, into)
	}
	if message, err = validate.CommitMessage(message); err != nil {
		return MergeResult{}, err
	}
	if input.ExpectedHead != "" {
		if err := validate.ExpectedHead(input.ExpectedHead); err != nil {
			return MergeResult{}, err
		}
	}
	return s.mergeInto(ctx, opts, mergeRun{
		Project: project, Into: into, Message: message, ExpectedHead: input.ExpectedHead, NoFF: input.NoFF, DryRun: input.DryRun,
		Source: func(ctx context.Context, _ string) (mergeSource, error) {
			head, err := s.Executor().BranchHead(ctx, project, from)
			return mergeSource{Name: from, Commit: head}, err
		},
	})
}

// mergeRun is one merge of a commit into a branch. Merge (a branch into
// another) and Update (the upstream's commit into a branch) both run through
// mergeInto, so there is one conflict model (roadmap spec 21).
type mergeRun struct {
	Project, Into string
	// Message is the commit message when set; DefaultMessage names it
	// otherwise. For a skip, Message is the reason and goes under the subject.
	Message, ExpectedHead string
	NoFF, DryRun, Skip    bool
	// Source reads the commit to merge once the locks are held and the
	// target's head I is known.
	Source         func(ctx context.Context, intoHead string) (mergeSource, error)
	DefaultMessage func(mergeSource) string
	// Describe and Adjust are update's: Describe fills in what the update
	// brings, and Adjust applies owned paths and --take-upstream/--keep-own
	// to the merge result before anything is written.
	Describe func(ctx context.Context, intoHead string, src mergeSource, details *UpdateDetails) error
	Adjust   func(ctx context.Context, intoHead string, src mergeSource, merged git.MergeTreeResult, details *UpdateDetails) (git.MergeTreeResult, error)
	// Resume, when set, takes over where an update is already in progress on
	// the target: it settles the paths named on the command line in place.
	// The base is the result so far (project, branch, head).
	Resume func(ctx context.Context, intoHead string, src mergeSource, state *MergeState, base MergeResult) (MergeResult, error)
	// ReadOnlyOnConflict makes a conflicting merge report its conflicts and
	// stop, as a dry run does, while a clean merge still happens: the
	// conflicts are found before anything is written (roadmap spec 22).
	ReadOnlyOnConflict bool
}

// mergeSource is F: what is merged in. Name labels it in messages and
// conflict markers: a branch, or the upstream project of an update.
type mergeSource struct {
	Name, Commit string
	Update       *UpdateSource
}

func (r mergeRun) op() string {
	if r.Describe != nil {
		return opUpdate
	}
	return "merge"
}

func (s *Store) mergeInto(ctx context.Context, opts Options, run mergeRun) (MergeResult, error) {
	project, into, op := run.Project, run.Into, run.op()
	locks, err := s.workspaceLocks(ctx, opts, project, into)
	if err != nil {
		return MergeResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	intoHead, err := s.Executor().BranchHead(ctx, project, into)
	if err != nil {
		return MergeResult{}, err
	}
	src, err := run.Source(ctx, intoHead)
	if err != nil {
		return MergeResult{}, err
	}
	fromHead, from := src.Commit, src.Name
	if run.ExpectedHead != "" && !strings.EqualFold(run.ExpectedHead, intoHead) {
		return MergeResult{}, headMoved(project, into, strings.ToLower(run.ExpectedHead), intoHead)
	}
	if state, err := s.loadMergeState(ctx, project, into, intoHead, false); err != nil {
		return MergeResult{}, err
	} else if state != nil {
		if run.Resume != nil && state.IsUpdate() && !state.FilesPending {
			return run.Resume(ctx, intoHead, src, state, MergeResult{Project: project, Into: into, Previous: intoHead, Head: intoHead,
				Workspace: s.BranchWorkspace(project, into), DryRun: run.DryRun})
		}
		return MergeResult{}, mergeInProgress(project, into, state)
	}
	result := MergeResult{Project: project, From: from, Into: into, FromCommit: fromHead, Previous: intoHead, Head: intoHead,
		Workspace: s.BranchWorkspace(project, into), DryRun: run.DryRun}
	if src.Update != nil {
		result.Update = &UpdateDetails{Source: *src.Update}
	}
	message := run.Message
	if message == "" && run.DefaultMessage != nil {
		message = run.DefaultMessage(src)
	}
	if run.Skip {
		return s.skipMerge(ctx, opts, run, src, result)
	}
	if err := s.requireWorkspace(project, into); err != nil {
		return MergeResult{}, err
	}
	tree, err := s.stage(ctx, project, into, intoHead)
	if err != nil {
		return MergeResult{}, err
	}
	headTree, err := s.Executor().CommitTree(ctx, intoHead)
	if err != nil {
		return MergeResult{}, err
	}
	if tree != headTree {
		summary, err := s.CompareTrees(ctx, headTree, tree)
		if err != nil {
			return MergeResult{}, err
		}
		failure := dirtyWorkspace(project, into, "HEAD", summary)
		failure.Message += "; " + op + "s never mix with uncommitted work"
		return MergeResult{}, failure
	}
	if upToDate, err := s.Executor().IsAncestor(ctx, fromHead, intoHead); err != nil {
		return MergeResult{}, err
	} else if upToDate {
		result.Outcome = MergeUpToDate
		return result, nil
	}
	fastForward, err := s.Executor().IsAncestor(ctx, intoHead, fromHead)
	if err != nil {
		return MergeResult{}, err
	}
	executor := s.BranchExecutor(project, into)
	// An update is never a fast-forward: the target holds the fork commit,
	// which the upstream never does. Merge may fast-forward.
	if fastForward && !run.NoFF && run.Describe == nil {
		result.Outcome = MergeFastForward
		if result.Summary, err = s.CompareTrees(ctx, intoHead, fromHead); err != nil {
			return MergeResult{}, err
		}
		if err := s.checkIgnoredObstructions(ctx, s.Executor(), project, into, intoHead, fromHead, op); err != nil {
			return MergeResult{}, err
		}
		if run.DryRun {
			return result, nil
		}
		if ctx, err = noReturn(ctx); err != nil {
			return MergeResult{}, err
		}
		if err := s.switchAndMove(ctx, project, into, intoHead, fromHead, []string{"read-tree", "--reset", "-u", fromHead}, func() error {
			return s.Executor().UpdateRef(ctx, s.BranchRef(project, into), fromHead, intoHead, op, opts.Actor.String())
		}); err != nil {
			return MergeResult{}, err
		}
		result.Head = fromHead
		return result, nil
	}
	if run.Describe != nil {
		if err := run.Describe(ctx, intoHead, src, result.Update); err != nil {
			return MergeResult{}, err
		}
	}
	merged, err := s.Executor().MergeTree(ctx, intoHead, fromHead)
	if err != nil {
		return MergeResult{}, err
	}
	// git labels conflicts with the arguments it was given: full SHAs. Show
	// branch names instead, which is what the caller knows them by.
	names := strings.NewReplacer(intoHead, into, fromHead, from)
	for i := range merged.Conflicts {
		merged.Conflicts[i].Message = names.Replace(merged.Conflicts[i].Message)
	}
	if run.Adjust != nil {
		if merged, err = run.Adjust(ctx, intoHead, src, merged, result.Update); err != nil {
			return MergeResult{}, err
		}
	}
	if result.Summary, err = s.CompareTrees(ctx, intoHead, merged.Tree); err != nil {
		return MergeResult{}, err
	}
	if err := s.checkIgnoredObstructions(ctx, s.Executor(), project, into, intoHead, merged.Tree, op); err != nil {
		return MergeResult{}, err
	}
	if !merged.Clean {
		result.Outcome, result.Conflicts = MergeConflicted, merged.Conflicts
		if run.DryRun || run.ReadOnlyOnConflict {
			return result, nil
		}
		// State first: if the workspace update is interrupted, status still
		// shows the merge, and restore --discard aborts it.
		state := newMergeState(opts, from, fromHead, intoHead, merged.Conflicts)
		if src.Update != nil {
			state.Op, state.Source = opUpdate, &MergeSource{Project: src.Update.Project, Branch: src.Update.Branch}
		}
		if state.Incoming, err = s.Executor().AddedPaths(ctx, intoHead, merged.Tree); err != nil {
			return MergeResult{}, err
		}
		if ctx, err = noReturn(ctx); err != nil {
			return MergeResult{}, err
		}
		state.FilesPending = true
		if err := s.writeMergeState(project, into, state); err != nil {
			return MergeResult{}, err
		}
		if _, err := executor.Run(ctx, []string{"read-tree", "--reset", "-u", merged.Tree}, git.RunOptions{}); err != nil {
			return MergeResult{}, restoreRecovery(project, into, git.Failure(err))
		}
		state.FilesPending = false
		if err := s.writeMergeState(project, into, state); err != nil {
			return MergeResult{}, restoreRecovery(project, into, err)
		}
		s.labelConflictMarkers(project, into, merged.Conflicts, intoHead, into, fromHead, from)
		return result, nil
	}
	result.Outcome = MergeMerged
	if run.DryRun {
		return result, nil
	}
	commit := commitInput{Tree: merged.Tree, Parent: intoHead, SecondParent: fromHead, Message: message, Op: op, Branch: into}
	if src.Update != nil {
		commit.UpdatedFrom = src.Update.Trailer()
	} else {
		commit.MergedFrom = from + "@" + fromHead
	}
	// Written first: it changes nothing anyone sees until the ref points at it.
	newHead, err := s.writeCommit(ctx, opts, commit)
	if err != nil {
		return MergeResult{}, err
	}
	if ctx, err = noReturn(ctx); err != nil {
		return MergeResult{}, err
	}
	if err := s.switchAndMove(ctx, project, into, intoHead, newHead, []string{"read-tree", "--reset", "-u", merged.Tree}, func() error {
		return s.Executor().UpdateRef(ctx, s.BranchRef(project, into), newHead, intoHead, op, opts.Actor.String())
	}); err != nil {
		return MergeResult{}, err
	}
	result.Head = newHead
	return result, nil
}

// filesPendingNote is what status and errors say of MergeState.FilesPending.
const filesPendingNote = "it stopped before its files were all in the workspace, so it can't be committed"

// mergeInProgress is MERGE_IN_PROGRESS: the target already holds an
// unfinished merge, or an update.
func mergeInProgress(project, into string, state *MergeState) error {
	by := state.Actor.Kind + ":" + state.Actor.ID
	commit := branchCommand("Resolve the conflicts and commit: ", "commit", project, into, "-m", state.CommitSubject(into))
	abort := branchCommand("Or abort it: ", "restore", project, into, "--rev", "HEAD", "--discard")
	data := map[string]any{"merging": state.From, "merging_commit": state.FromCommit, "started_at": state.StartedAt, "started_by": by}
	message := "a merge of " + state.From + " is already in progress on " + branchLabel(project, into)
	details := []string{"started: " + state.StartedAt + " by " + by}
	hints := []clierr.Hint{commit, abort}
	if state.IsUpdate() {
		message = "an update from " + state.From + " is in progress since " + state.StartedAt + ", started by " + by
		details = []string{"branch: " + branchLabel(project, into)}
		data["op"] = opUpdate
		data["source"] = map[string]any{"project": state.Source.Project, "branch": state.Source.Branch}
		hints = append(hints, clierr.Say("To settle a file during the update, take a side of it: clade update "+project+branchArgs(into)+" --take-upstream <path> or --keep-own <path>."))
	}
	if state.FilesPending {
		details = append(details, filesPendingNote)
		hints = []clierr.Hint{branchCommand("Abort it, then run it again: ", "restore", project, into, "--rev", "HEAD", "--discard")}
	}
	return &clierr.Error{Code: clierr.MergeInProgress, Message: message, Details: details, Data: data, Hints: hints}
}

// labelConflictMarkers rewrites the marker lines git wrote with full SHAs
// ("<<<<<<< <sha>") to branch names ("<<<<<<< main"). Only whole lines that
// match exactly are changed. It is cosmetic, so failures are ignored: the
// markers still work as markers either way.
func (s *Store) labelConflictMarkers(project, branch string, conflicts []git.Conflict, ours, oursName, theirs, theirsName string) {
	replace := map[string]string{"<<<<<<< " + ours: "<<<<<<< " + oursName, ">>>>>>> " + theirs: ">>>>>>> " + theirsName}
	root := s.BranchWorkspace(project, branch)
	for _, conflict := range conflicts {
		if conflict.Kind != git.ConflictContent && conflict.Kind != git.ConflictAddAdd {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(conflict.Path))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		changed := false
		for i, line := range lines {
			if label, ok := replace[line]; ok {
				lines[i], changed = label, true
			}
		}
		if changed {
			_ = os.WriteFile(path, []byte(strings.Join(lines, "\n")), info.Mode().Perm())
		}
	}
}
