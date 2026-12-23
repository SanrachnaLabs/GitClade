package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/ownfile"
	"github.com/SanrachnaLabs/GitClade/internal/patterns"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type ProjectResult struct {
	Project, Head, Workspace string
	Source, SourceSHA        string
	Notes                    []string
}

type CreateOptions struct {
	Message string
	Adopt   bool
}

// ForkOptions.Branch is the source branch; "" means main.
type ForkOptions struct{ Branch, Revision, Message string }
type ListOptions struct {
	Prefix string
	Limit  int
	Cursor string
}
type ProjectPage struct {
	Projects   []git.ProjectRef
	NextCursor string
}
type ProjectInfo struct {
	Project, Workspace, Head string
	Updated                  time.Time
	// ForkedFrom is <source>@<short sha>; Origin is the full trailer value,
	// <source>@<branch>@<sha>.
	ForkedFrom, Origin string
	WorkspaceMissing   bool
	// Branch and its workspace are what -b selected (main by default).
	Branch   string
	Branches []BranchInfo
	// Parent is the project and branch this one was forked from (nil when it
	// wasn't forked); Emancipated is set when it no longer follows its parent
	// (spec 20). Forks counts the projects forked from it.
	Parent      *LineageParent
	Emancipated *Emancipation
	Forks       int
	// Owned are the patterns of the branch head's .clade-own, as written
	// (spec 23); OwnedError says why the file doesn't parse, when it doesn't.
	Owned      []string
	OwnedError *ownfile.ParseError
}

func (s *Store) creationLocks(ctx context.Context, opts Options, project string) (*lock.Group, error) {
	return lock.AcquireAll(ctx, opts.LockTimeout,
		lock.Request{Path: s.CreationLockPath(), Mode: lock.Exclusive},
		lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Exclusive},
		lock.Request{Path: s.BranchLockPath(project), Mode: lock.Exclusive})
}

func (s *Store) checkDestination(ctx context.Context, project string, adopt bool) (bool, error) {
	eligible, err := patterns.Eligible(ctx, s, project)
	if err != nil {
		return false, err
	}
	if !eligible.Eligible {
		return false, eligible.NotAllowed(project)
	}
	projects, err := s.Executor().ProjectRefs(ctx)
	if err != nil {
		return false, err
	}
	for _, other := range projects {
		if strings.HasPrefix(project, other.Project+"/") || strings.HasPrefix(other.Project, project+"/") {
			return false, &clierr.Error{Code: clierr.ProjectNested, Message: fmt.Sprintf("project %s overlaps existing project %s", project, other.Project), Data: map[string]any{"existing_project": other.Project}, Hints: []clierr.Hint{clierr.Say("Choose a path outside project " + other.Project + ".")}}
		}
	}
	for _, other := range projects {
		if other.Project == project {
			return false, &clierr.Error{Code: clierr.ProjectExists, Message: "project " + project + " already exists", Details: []string{"head: " + other.Head}, Data: map[string]any{"head": other.Head}, Hints: []clierr.Hint{clierr.Command("", "info", project)}}
		}
	}
	// Ref paths are safe by grammar; filesystem components must also stay
	// within the store rather than following a workspace/ancestor symlink.
	path := s.Root
	for _, part := range strings.Split(project, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, storeIOError("inspect workspace path", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, contentError(clierr.SymlinkNotAllowed, "workspace path contains a symlink", []string{path}, "Replace the symlink with a directory.")
		}
		if !info.IsDir() {
			return false, workspaceExists(project)
		}
	}
	if !adopt {
		return false, workspaceExists(project)
	}
	return true, nil
}

func workspaceExists(project string) error {
	return &clierr.Error{Code: clierr.WorkspaceExists, Message: "workspace already exists for " + project, Hints: []clierr.Hint{clierr.Command("", "create", project, "--adopt")}}
}

func (s *Store) Create(ctx context.Context, opts Options, project string, input CreateOptions) (ProjectResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return ProjectResult{}, err
	}
	if err := opts.RequireActor(); err != nil {
		return ProjectResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return ProjectResult{}, err
	}
	message, err := validate.CommitMessage(input.Message)
	if err != nil {
		return ProjectResult{}, err
	}
	locks, err := s.creationLocks(ctx, opts, project)
	if err != nil {
		return ProjectResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	existed, err := s.checkDestination(ctx, project, input.Adopt)
	if err != nil {
		return ProjectResult{}, err
	}
	workspace := s.WorkspacePath(project)
	var createdDirs []string
	createdMarker, committed := false, false
	_, indexErr := os.Stat(s.IndexPath(project))
	defer func() {
		if committed {
			return
		}
		if createdMarker {
			_ = os.Remove(filepath.Join(workspace, ".clade-pending"))
		}
		if !existed && len(createdDirs) > 0 && createdDirs[len(createdDirs)-1] == workspace {
			_ = os.RemoveAll(workspace)
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = os.Remove(createdDirs[i])
		}
		if errors.Is(indexErr, os.ErrNotExist) {
			_ = os.Remove(s.IndexPath(project))
		}
	}()
	if !existed {
		if err := makeRoot(workspace, &createdDirs); err != nil {
			return ProjectResult{}, err
		}
	}
	marker := filepath.Join(workspace, ".clade-pending")
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err == nil {
		createdMarker = true
		err = file.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return ProjectResult{}, storeIOError("write pending marker", marker, err)
	}
	tree, err := s.stage(ctx, project, MainBranch, "")
	if err != nil {
		return ProjectResult{}, err
	}
	head, err := s.writeCommit(ctx, opts, commitInput{Tree: tree, Message: message, Op: "create"})
	if err != nil {
		return ProjectResult{}, err
	}
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), head, "", "create", opts.Actor.String()); err != nil {
		if errors.Is(err, git.ErrRefStateUnknown) {
			committed = true // nothing is undone
			err = leftBehind(err, clierr.Say("The folder "+workspace+" was left as it is. If clade list doesn't show "+project+", clade create "+project+" --adopt takes it over."))
		}
		return ProjectResult{}, err
	}
	committed = true
	result := ProjectResult{Project: project, Head: head, Workspace: workspace}
	removePending(&result, marker)
	// A new project has no parent. Only a cache that saves a later walk to its
	// root; failing to write one costs nothing (spec 20).
	_ = s.writeLineageCache(project, lineageRecord{CheckedHead: head})
	return result, nil
}

func removePending(result *ProjectResult, marker string) {
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		// The ref has already committed. Report cleanup as a note, never a
		// failure that would falsely promise the ref was unchanged.
		result.Notes = append(result.Notes, "project created; could not remove "+marker)
	}
}

func (s *Store) Fork(ctx context.Context, opts Options, source, project string, input ForkOptions) (ProjectResult, error) {
	for _, id := range []string{source, project} {
		if err := validate.ProjectID(id); err != nil {
			return ProjectResult{}, err
		}
	}
	if err := opts.RequireActor(); err != nil {
		return ProjectResult{}, err
	}
	if err := ValidateSession(opts.Session); err != nil {
		return ProjectResult{}, err
	}
	sourceBranch, err := selectBranch(input.Branch)
	if err != nil {
		return ProjectResult{}, err
	}
	head, err := s.Executor().BranchHead(ctx, source, sourceBranch)
	if err != nil {
		return ProjectResult{}, err
	}
	if input.Revision == "" {
		input.Revision = "HEAD"
	}
	sha, err := s.resolve(ctx, source, head, input.Revision)
	if err != nil {
		return ProjectResult{}, err
	}
	message := input.Message
	if message == "" {
		message = "Fork from " + source + "@" + sha[:12]
		if sourceBranch != MainBranch {
			message = "Fork from " + source + "@" + sourceBranch + "@" + sha[:12]
		}
	}
	message, err = validate.CommitMessage(message)
	if err != nil {
		return ProjectResult{}, err
	}
	scratch, err := os.MkdirTemp(filepath.Join(s.Root, ".store", "tmp"), "fork-")
	if err != nil {
		return ProjectResult{}, storeIOError("create fork directory", s.Root, err)
	}
	defer os.RemoveAll(scratch)
	work, index := filepath.Join(scratch, "work"), filepath.Join(scratch, "index")
	if err := os.Mkdir(work, 0755); err != nil {
		return ProjectResult{}, storeIOError("create fork workspace", work, err)
	}
	executor := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: work, IndexFile: index})
	if _, err := executor.Run(ctx, []string{"read-tree", sha}, git.RunOptions{}); err != nil {
		return ProjectResult{}, git.Failure(err)
	}
	if _, err := executor.Run(ctx, []string{"checkout-index", "--all", "--force"}, git.RunOptions{}); err != nil {
		return ProjectResult{}, git.Failure(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".clade-pending"), nil, 0644); err != nil {
		return ProjectResult{}, storeIOError("write pending marker", work, err)
	}
	treeOut, err := executor.Run(ctx, []string{"write-tree"}, git.RunOptions{})
	if err != nil {
		return ProjectResult{}, git.Failure(err)
	}
	locks, err := s.creationLocks(ctx, opts, project)
	if err != nil {
		return ProjectResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	if _, err := s.checkDestination(ctx, project, false); err != nil {
		return ProjectResult{}, err
	}
	newHead, err := s.writeCommit(ctx, opts, commitInput{Tree: strings.TrimSpace(string(treeOut)), Parent: sha, Message: message, Op: "fork", ForkedFrom: source + "@" + sourceBranch + "@" + sha})
	if err != nil {
		return ProjectResult{}, err
	}
	if ctx, err = noReturn(ctx); err != nil {
		return ProjectResult{}, err
	}
	workspace := s.WorkspacePath(project)
	var parents []string
	renamed, indexMoved, committed := false, false, false
	defer func() {
		if committed {
			return
		}
		if renamed {
			_ = os.RemoveAll(workspace)
		}
		if indexMoved {
			_ = os.Remove(s.IndexPath(project))
		}
		for i := len(parents) - 1; i >= 0; i-- {
			_ = os.Remove(parents[i])
		}
	}()
	if err := makeRoot(filepath.Dir(workspace), &parents); err != nil {
		return ProjectResult{}, err
	}
	if err := os.Rename(work, workspace); err != nil {
		return ProjectResult{}, storeIOError("install fork workspace", workspace, err)
	}
	renamed = true
	if err := os.MkdirAll(filepath.Dir(s.IndexPath(project)), 0755); err != nil {
		return ProjectResult{}, storeIOError("create index directory", s.IndexPath(project), err)
	}
	if err := os.Remove(s.IndexPath(project) + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ProjectResult{}, storeIOError("remove abandoned index lock", s.IndexPath(project), err)
	}
	if err := os.Rename(index, s.IndexPath(project)); err != nil {
		return ProjectResult{}, storeIOError("install fork index", s.IndexPath(project), err)
	}
	indexMoved = true
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), newHead, "", "fork", opts.Actor.String()); err != nil {
		if errors.Is(err, git.ErrRefStateUnknown) {
			committed = true // nothing is undone
			err = leftBehind(err, clierr.Say("The folder "+workspace+" was left as it is. If clade list doesn't show "+project+", remove the folder and fork again."))
		}
		return ProjectResult{}, err
	}
	committed = true
	result := ProjectResult{Project: project, Head: newHead, Workspace: workspace, Source: source, SourceSHA: sha}
	if sourceBranch != MainBranch {
		result.Source = source + "@" + sourceBranch
	}
	removePending(&result, filepath.Join(workspace, ".clade-pending"))
	// After the ref update, like every cache write (spec 20): a missing cache is
	// rebuilt from history, so a failure here is only a note.
	cache := lineageRecord{Lineage: Lineage{ForkCommit: newHead, Parent: &LineageParent{Project: source, Branch: sourceBranch, Commit: sha}}, CheckedHead: newHead}
	if err := s.writeLineageCache(project, cache); err != nil {
		result.Notes = append(result.Notes, "project forked; could not write its lineage cache: "+clierr.From(err).Message)
	}
	return result, nil
}

func (s *Store) List(ctx context.Context, input ListOptions) (ProjectPage, error) {
	if input.Limit < 1 || input.Limit > 1000 {
		return ProjectPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "list limit must be in 1..1000"}
	}
	after := ""
	if input.Cursor != "" {
		decoded, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
		if err != nil || base64.RawURLEncoding.EncodeToString(decoded) != input.Cursor || validate.ProjectID(string(decoded)) != nil {
			return ProjectPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid list cursor"}
		}
		after = string(decoded)
	}
	projects, err := s.Executor().ProjectRefs(ctx)
	if err != nil {
		return ProjectPage{}, err
	}
	page := ProjectPage{}
	for _, project := range projects {
		if project.Project <= after || !strings.HasPrefix(project.Project, input.Prefix) {
			continue
		}
		if len(page.Projects) == input.Limit {
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(page.Projects[len(page.Projects)-1].Project))
			break
		}
		page.Projects = append(page.Projects, project)
	}
	return page, nil
}

func (s *Store) Info(ctx context.Context, project string) (ProjectInfo, error) {
	return s.InfoBranch(ctx, project, "")
}

// InfoBranch reports the project with the workspace of the selected branch.
func (s *Store) InfoBranch(ctx context.Context, project, branch string) (ProjectInfo, error) {
	if err := validate.ProjectID(project); err != nil {
		return ProjectInfo{}, err
	}
	branch, err := selectBranch(branch)
	if err != nil {
		return ProjectInfo{}, err
	}
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return ProjectInfo{}, err
	}
	commit, err := s.Executor().ReadCommit(ctx, head)
	if err != nil {
		return ProjectInfo{}, err
	}
	info := ProjectInfo{Project: project, Branch: branch, Workspace: s.BranchWorkspace(project, branch), Head: head, Updated: commit.Time}
	info.Branches, err = s.Branches(ctx, project)
	if err != nil {
		return ProjectInfo{}, err
	}
	found := false
	for _, b := range info.Branches {
		found = found || b.Name == branch
	}
	if !found {
		return ProjectInfo{}, &clierr.Error{Code: clierr.BranchNotFound, Message: "branch " + branch + " of project " + project + " does not exist",
			Hints: []clierr.Hint{clierr.Command("", "branch", "list", project)}}
	}
	for _, b := range info.Branches {
		if b.Name == branch {
			info.Head, info.Updated = b.Head, b.Updated
		}
	}
	lineage, err := s.Lineage(ctx, project)
	if err != nil {
		return ProjectInfo{}, err
	}
	info.Parent, info.Emancipated, info.Forks = lineage.Parent, lineage.Emancipated, lineage.Forks
	// Only a fork has a "forked from". The lineage is cached, so this keeps
	// info from reading the history of every other project.
	if lineage.Parent != nil {
		origin, err := s.Executor().OriginCommit(ctx, head)
		if err != nil {
			return ProjectInfo{}, err
		}
		parts := strings.Split(origin.ForkedFrom, "@")
		if origin.Op == "fork" && len(parts) == 3 && len(parts[2]) >= 12 {
			info.ForkedFrom = parts[0] + "@" + parts[2][:12]
			info.Origin = origin.ForkedFrom
		}
	}
	matcher, _, parseErr, err := s.ownFileAt(ctx, info.Head)
	if err != nil {
		return ProjectInfo{}, err
	}
	if matcher != nil {
		info.Owned = matcher.Patterns()
	}
	info.OwnedError = parseErr
	stat, err := os.Stat(info.Workspace)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !stat.IsDir()) {
		info.WorkspaceMissing = true
	} else if err != nil {
		return ProjectInfo{}, storeIOError("inspect workspace", info.Workspace, err)
	}
	return info, nil
}
