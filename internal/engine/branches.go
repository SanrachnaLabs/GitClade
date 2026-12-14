package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
// value comes from refs and the merge state file.
func (s *Store) Branches(ctx context.Context, project string) ([]BranchInfo, error) {
	if err := validate.ProjectID(project); err != nil {
		return nil, err
	}
	refs, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return nil, err
	}
	main := refs[0].Head
	var result []BranchInfo
	for _, ref := range refs {
		info := BranchInfo{Name: ref.Name, Head: ref.Head, Updated: ref.Updated, Workspace: s.BranchWorkspace(project, ref.Name)}
		if ref.Name != MainBranch {
			if info.Ahead, err = s.Executor().CountCommits(ctx, ref.Head, main, aheadBehindCap); err != nil {
				return nil, err
			}
			if info.Behind, err = s.Executor().CountCommits(ctx, main, ref.Head, aheadBehindCap); err != nil {
				return nil, err
			}
		}
		// Unlocked reads: a corrupt or racing file only hides the value.
		if state, err := s.readMergeState(project, ref.Name); err == nil && state != nil {
			info.Merging = state.From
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
	locks, err := lock.AcquireAll(ctx, opts.LockTimeout,
		lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Shared},
		lock.Request{Path: s.nameLockPath(project, branch), Mode: lock.Exclusive},
		lock.Request{Path: s.branchLockPath(project, branch), Mode: lock.Exclusive})
	if err != nil {
		return BranchResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	refs, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return BranchResult{}, err
	}
	for _, ref := range refs {
		if ref.Name == branch {
			return BranchResult{}, &clierr.Error{Code: clierr.BranchExists, Message: "branch " + branch + " of project " + project + " already exists",
				Details: []string{"head: " + ref.Head, "workspace: " + s.BranchWorkspace(project, branch)},
				Data:    map[string]any{"head": ref.Head, "workspace": s.BranchWorkspace(project, branch)},
				Hints:   []clierr.Hint{clierr.Command("Choose another name, or use the existing branch: ", "status", project, "-b", branch)}}
		}
		if strings.HasPrefix(ref.Name, branch+"/") || strings.HasPrefix(branch, ref.Name+"/") {
			return BranchResult{}, &clierr.Error{Code: clierr.BranchNameConflict,
				Message: fmt.Sprintf("branch %s can't exist next to branch %s of project %s", branch, ref.Name, project),
				Hints:   []clierr.Hint{clierr.Say("A name can't be both a branch and a group of branches (like agent and agent/x). Choose another name.")}}
		}
	}
	mainHead := refs[0].Head
	heads := git.Heads{Current: mainHead, Branches: map[string]string{}}
	for _, ref := range refs {
		heads.Branches[ref.Name] = ref.Head
	}
	from, err := s.Executor().ResolveRevision(ctx, project, heads, input.From)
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
	if _, err := executor.Run(ctx, []string{"read-tree", from}, git.RunOptions{}); err != nil {
		return BranchResult{}, git.Failure(err)
	}
	if _, err := executor.Run(ctx, []string{"checkout-index", "--all", "--force"}, git.RunOptions{}); err != nil {
		return BranchResult{}, git.Failure(err)
	}
	workspace, indexPath := s.BranchWorkspace(project, branch), s.BranchIndexPath(project, branch)
	// .store/branches is owned by GitClade: a folder left at the target by an
	// interrupted create or delete has no ref and is replaced.
	if err := os.RemoveAll(workspace); err != nil {
		return BranchResult{}, storeIOError("remove leftover branch workspace", workspace, err)
	}
	if err := os.MkdirAll(filepath.Dir(workspace), 0755); err != nil {
		return BranchResult{}, storeIOError("create branch workspace directory", workspace, err)
	}
	if err := os.Rename(work, workspace); err != nil {
		return BranchResult{}, storeIOError("install branch workspace", workspace, err)
	}
	installed := false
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
	record := BranchCreation{CreatedAt: now.UTC(), Actor: opts.Actor.String(), Session: opts.Session, From: input.From, FromCommit: from}
	for _, entry := range input.Metadata {
		record.Meta = append(record.Meta, BranchMeta{Key: entry.Key, Value: entry.Value})
	}
	// Written before the ref, so a live branch always has its record; a
	// leftover record without a ref is replaced by the next create.
	if err := writeJSONFile(s.BranchCreationPath(project, branch), record, "branch record"); err != nil {
		return BranchResult{}, err
	}
	if err := s.Executor().CreateBranchRef(ctx, s.BranchRef(project, branch), from, opts.Actor.String()); err != nil {
		return BranchResult{}, err
	}
	installed = true
	return BranchResult{Project: project, Branch: branch, Head: from, Workspace: workspace}, nil
}

// removeEmptyParents removes now-empty folders left by a branch name with
// slashes, stopping at stop or at the first folder that isn't empty.
func (s *Store) removeEmptyParents(path, stop string) {
	for dir := filepath.Dir(path); dir != stop && strings.HasPrefix(dir, stop+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "_b" || os.Remove(dir) != nil {
			return
		}
	}
}

type BranchDeleteOptions struct{ Confirm, Message string }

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
	ctx = locks.Context(ctx)
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return BranchDeleteResult{}, err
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
	workspace := s.BranchWorkspace(project, branch)
	if !missing {
		result.Trash = filepath.Join(s.Root, ".store", "trash",
			strings.ReplaceAll(project, "/", "%2F")+"@"+strings.ReplaceAll(branch, "/", "%2F")+"-"+stamp)
		if err := os.Rename(workspace, result.Trash); err != nil {
			return BranchDeleteResult{}, storeIOError("move branch workspace to trash", workspace, err)
		}
	}
	if err := s.Executor().DeleteRefs(ctx, []git.RefDeletion{{Ref: s.BranchRef(project, branch), Deleted: result.Ref, Tombstone: deletedAt, Head: head}}, opts.Actor.String()); err != nil {
		if result.Trash != "" {
			if rollbackErr := os.Rename(result.Trash, workspace); rollbackErr != nil {
				failure := *clierr.From(err)
				failure.Hints = append(append([]clierr.Hint(nil), failure.Hints...), clierr.Say("Move "+result.Trash+" back to "+workspace+" to recover the workspace."))
				return BranchDeleteResult{}, &failure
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

// Merge outcomes.
const (
	MergeUpToDate    = "up-to-date"
	MergeFastForward = "fast-forward"
	MergeMerged      = "merged"
	MergeConflicted  = "conflict"
)

type MergeResult struct {
	Project, From, Into        string
	FromCommit, Previous, Head string
	Outcome, Workspace         string
	DryRun                     bool
	Summary                    ChangeSummary
	Conflicts                  []git.Conflict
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
	fromHead, err := s.Executor().BranchHead(ctx, project, from)
	if err != nil {
		return MergeResult{}, err
	}
	if input.ExpectedHead != "" && !strings.EqualFold(input.ExpectedHead, intoHead) {
		return MergeResult{}, headMoved(project, into, strings.ToLower(input.ExpectedHead), intoHead)
	}
	if state, err := s.loadMergeState(ctx, project, into, intoHead, false); err != nil {
		return MergeResult{}, err
	} else if state != nil {
		return MergeResult{}, &clierr.Error{Code: clierr.MergeInProgress, Message: "a merge of " + state.From + " is already in progress on " + branchLabel(project, into),
			Details: []string{"started: " + state.StartedAt + " by " + state.Actor.Kind + ":" + state.Actor.ID},
			Data:    map[string]any{"merging": state.From, "merging_commit": state.FromCommit, "started_at": state.StartedAt, "started_by": state.Actor.Kind + ":" + state.Actor.ID},
			Hints: []clierr.Hint{branchCommand("Resolve the conflicts and commit: ", "commit", project, into, "-m", MergeSubject(state.From, into)),
				branchCommand("Or abort it: ", "restore", project, into, "--rev", "HEAD", "--discard")}}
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
		failure.Message += "; merges never mix with uncommitted work"
		return MergeResult{}, failure
	}
	result := MergeResult{Project: project, From: from, Into: into, FromCommit: fromHead, Previous: intoHead, Head: intoHead,
		Workspace: s.BranchWorkspace(project, into), DryRun: input.DryRun}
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
	if fastForward && !input.NoFF {
		result.Outcome = MergeFastForward
		if result.Summary, err = s.CompareTrees(ctx, intoHead, fromHead); err != nil {
			return MergeResult{}, err
		}
		if err := s.checkIgnoredObstructions(ctx, project, into, intoHead, fromHead, "merge"); err != nil {
			return MergeResult{}, err
		}
		if input.DryRun {
			return result, nil
		}
		if _, err := executor.Run(ctx, []string{"read-tree", "--reset", "-u", fromHead}, git.RunOptions{}); err != nil {
			return MergeResult{}, restoreRecovery(project, into, git.Failure(err))
		}
		if err := s.Executor().UpdateRef(ctx, s.BranchRef(project, into), fromHead, intoHead, "merge", opts.Actor.String()); err != nil {
			return MergeResult{}, restoreRecovery(project, into, err)
		}
		result.Head = fromHead
		return result, nil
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
	if result.Summary, err = s.CompareTrees(ctx, intoHead, merged.Tree); err != nil {
		return MergeResult{}, err
	}
	if err := s.checkIgnoredObstructions(ctx, project, into, intoHead, merged.Tree, "merge"); err != nil {
		return MergeResult{}, err
	}
	if !merged.Clean {
		result.Outcome, result.Conflicts = MergeConflicted, merged.Conflicts
		if input.DryRun {
			return result, nil
		}
		// State first: if the workspace update is interrupted, status still
		// shows the merge, and restore --discard aborts it.
		if err := s.writeMergeState(project, into, newMergeState(opts, from, fromHead, intoHead, merged.Conflicts)); err != nil {
			return MergeResult{}, err
		}
		if _, err := executor.Run(ctx, []string{"read-tree", "--reset", "-u", merged.Tree}, git.RunOptions{}); err != nil {
			return MergeResult{}, restoreRecovery(project, into, git.Failure(err))
		}
		s.labelConflictMarkers(project, into, merged.Conflicts, intoHead, into, fromHead, from)
		return result, nil
	}
	result.Outcome = MergeMerged
	if input.DryRun {
		return result, nil
	}
	if _, err := executor.Run(ctx, []string{"read-tree", "--reset", "-u", merged.Tree}, git.RunOptions{}); err != nil {
		return MergeResult{}, restoreRecovery(project, into, git.Failure(err))
	}
	newHead, err := s.writeCommit(ctx, opts, commitInput{Tree: merged.Tree, Parent: intoHead, SecondParent: fromHead, Message: message,
		Op: "merge", Branch: into, MergedFrom: from + "@" + fromHead})
	if err != nil {
		return MergeResult{}, restoreRecovery(project, into, err)
	}
	if err := s.Executor().UpdateRef(ctx, s.BranchRef(project, into), newHead, intoHead, "merge", opts.Actor.String()); err != nil {
		return MergeResult{}, restoreRecovery(project, into, err)
	}
	result.Head = newHead
	return result, nil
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
