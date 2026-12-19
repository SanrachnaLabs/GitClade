package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// clade clone (roadmap spec 30): an ordinary git repository whose objects are
// the store's own, read through alternates, with the project as `origin` and
// the parent as `upstream`. Nothing in the store is written, so it takes no
// lock: it reads refs and objects, as every read command does.

// HelperName is the program git runs for a clade:: URL.
const HelperName = "git-remote-clade"

// RemoteScheme is the URL prefix git hands to the helper.
const RemoteScheme = "clade::"

// Git config keys the clone carries (spec 30).
const (
	ConfigRoot    = "clade.root"
	ConfigProject = "clade.project"
)

type CloneOptions struct {
	// Branch is checked out; "" means main.
	Branch string
	// HelperDir is a folder to put in front of PATH while clone runs git, so
	// the git-remote-clade next to the clade binary is found.
	HelperDir string
}

type CloneResult struct {
	Project, Dir, Branch string
	// Origin and Upstream are the remote URLs; Upstream is "" when the
	// project has no upstream.
	Origin, Upstream string
	// Actor is who the clone's commits are made as ("" when none was given).
	Actor string
	Notes []string
}

// Clone makes dir a git clone of a project.
func (s *Store) Clone(ctx context.Context, opts Options, project, dir string, in CloneOptions) (result CloneResult, err error) {
	if err := validate.ProjectID(project); err != nil {
		return CloneResult{}, err
	}
	branch, err := selectBranch(in.Branch)
	if err != nil {
		return CloneResult{}, err
	}
	if dir == "" {
		return CloneResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "clone needs a target folder"}
	}
	target, err := filepath.Abs(dir)
	if err != nil {
		return CloneResult{}, storeIOError("resolve clone target", dir, err)
	}
	if err := s.refuseCloneInsideStore(target); err != nil {
		return CloneResult{}, err
	}
	existed, err := cloneTargetState(target)
	if err != nil {
		return CloneResult{}, err
	}
	if _, err := s.Executor().BranchHead(ctx, project, branch); err != nil {
		return CloneResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return CloneResult{}, err
	}
	actor := ""
	if opts.Actor.String() != "" {
		actor = opts.Actor.String()
	}
	result = CloneResult{Project: project, Dir: target, Branch: branch, Origin: RemoteScheme + project, Actor: actor}

	upstream, gone, err := s.followedUpstream(ctx, project)
	if err != nil {
		return CloneResult{}, err
	}
	if upstream != nil {
		result.Upstream = RemoteScheme + upstream.Project
	} else if gone != nil {
		result.Notes = append(result.Notes, "the upstream "+branchLabel(gone.Project, gone.Branch)+" no longer exists, so the clone has no upstream remote")
	}
	format, err := s.Executor().ObjectFormat(ctx)
	if err != nil {
		return CloneResult{}, err
	}
	helper, err := s.findHelper(in.HelperDir)
	if err != nil {
		return CloneResult{}, err
	}

	created := !existed
	defer func() {
		if err != nil {
			removeCloneTarget(target, created)
		}
	}()
	if err := os.MkdirAll(target, 0755); err != nil {
		return CloneResult{}, storeIOError("create clone folder", target, err)
	}
	plain := git.New(git.Config{Root: s.Root})
	if _, err := plain.Run(ctx, []string{"init", "-q", "--initial-branch=" + branch, "--object-format=" + format, "--", target}, git.RunOptions{}); err != nil {
		return CloneResult{}, git.Failure(err)
	}
	gitDir := filepath.Join(target, ".git")
	// No objects are copied: the clone reads the store's directly.
	alternates := filepath.Join(gitDir, "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(alternates), 0755); err != nil {
		return CloneResult{}, storeIOError("create clone objects folder", alternates, err)
	}
	if err := os.WriteFile(alternates, []byte(filepath.Join(s.GitDir, "objects")+"\n"), 0644); err != nil {
		return CloneResult{}, storeIOError("write clone alternates", alternates, err)
	}
	repo := git.New(git.Config{Root: s.Root, GitDir: gitDir, WorkTree: target, PathPrefix: helper})
	settings := [][2]string{
		{"remote.origin.url", result.Origin},
		{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
	}
	if upstream != nil {
		settings = append(settings,
			[2]string{"remote.upstream.url", result.Upstream},
			[2]string{"remote.upstream.fetch", "+refs/heads/" + upstream.Branch + ":refs/remotes/upstream/" + upstream.Branch})
	}
	settings = append(settings, [2]string{ConfigRoot, s.Root}, [2]string{ConfigProject, project})
	if actor != "" {
		settings = append(settings, [2]string{"user.name", actor}, [2]string{"user.email", opts.Actor.ID + "@" + opts.Actor.Kind + ".clade.invalid"})
	}
	for _, setting := range settings {
		if _, err := repo.Run(ctx, []string{"config", "--local", setting[0], setting[1]}, git.RunOptions{}); err != nil {
			return CloneResult{}, git.Failure(err)
		}
	}
	remotes := []string{"origin"}
	if upstream != nil {
		remotes = append(remotes, "upstream")
	}
	for _, remote := range remotes {
		if _, err := repo.Run(ctx, []string{"fetch", "-q", remote}, git.RunOptions{}); err != nil {
			return CloneResult{}, cloneFetchFailure(err)
		}
	}
	if _, err := repo.Run(ctx, []string{"checkout", "-q", "-B", branch, "--track", "origin/" + branch}, git.RunOptions{}); err != nil {
		return CloneResult{}, git.Failure(err)
	}
	return result, nil
}

// followedUpstream is the branch a project still follows, if it exists. When
// the project follows one that is gone (deleted), gone names it instead.
func (s *Store) followedUpstream(ctx context.Context, project string) (upstream, gone *LineageParent, err error) {
	mainHead, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	lineage, _, err := s.lineageOf(ctx, project, mainHead, false)
	if err != nil {
		return nil, nil, err
	}
	up := lineage.Upstream()
	if up == nil {
		return nil, nil, nil
	}
	if _, err := s.Executor().BranchHead(ctx, up.Project, up.Branch); err != nil {
		if code := clierr.From(err).Code; code == clierr.ProjectNotFound || code == clierr.BranchNotFound {
			return nil, up, nil
		}
		return nil, nil, err
	}
	return up, nil, nil
}

// findHelper makes sure git will find git-remote-clade: next to the running
// clade (dir), or already on PATH. It returns the folder to put in front of
// PATH ("" when PATH has it).
func (s *Store) findHelper(dir string) (string, error) { return FindHelper(dir) }

// FindHelper is findHelper for callers without a store (a clone of a server).
func FindHelper(dir string) (string, error) {
	if dir != "" {
		if info, err := os.Stat(filepath.Join(dir, HelperName)); err == nil && !info.IsDir() {
			return dir, nil
		}
	}
	if _, err := exec.LookPath(HelperName); err == nil {
		return "", nil
	}
	return "", &clierr.Error{Code: clierr.GitFailed, Message: HelperName + " was not found next to clade or on PATH",
		Hints: []clierr.Hint{clierr.Say("It is how git talks to the store. Reinstall clade with install.sh, or link it: ln -s \"$(command -v clade)\" <folder-on-PATH>/" + HelperName)}}
}

func cloneFetchFailure(err error) error {
	failure := git.Failure(err)
	if e := clierr.From(failure); e.Code == clierr.GitFailed {
		e.Message = "git could not fetch from the store through " + HelperName
	}
	return failure
}

// refuseCloneInsideStore rejects a target that is the store root or below it,
// by real path: a clone inside a project folder would be versioned as a nested
// repository.
func (s *Store) refuseCloneInsideStore(target string) error {
	root, err := realPath(s.Root)
	if err != nil {
		return storeIOError("resolve store root", s.Root, err)
	}
	real, err := realPath(target)
	if err != nil {
		return storeIOError("resolve clone target", target, err)
	}
	if rel, err := filepath.Rel(root, real); err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return &clierr.Error{Code: clierr.CloneTargetNotAllowed, Message: target + " is inside the store " + s.Root,
			Data:  map[string]any{"path": target},
			Hints: []clierr.Hint{clierr.Say("Clone outside " + s.Root + ", for example ~/work/<name>.")}}
	}
	return nil
}

// cloneTargetState says whether target exists already. An existing target must
// be an empty folder.
func cloneTargetState(target string) (existed bool, err error) {
	info, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, storeIOError("inspect clone target", target, err)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(target)
		if err != nil {
			return false, storeIOError("read clone target", target, err)
		}
		if len(entries) == 0 {
			return true, nil
		}
	}
	return false, &clierr.Error{Code: clierr.CloneTargetExists, Message: target + " exists and is not an empty folder",
		Data:  map[string]any{"path": target},
		Hints: []clierr.Hint{clierr.Say("Choose a new folder.")}}
}

// removeCloneTarget undoes a failed clone: the folder if clone made it, else
// what clone put in the folder that was empty.
func removeCloneTarget(target string, created bool) {
	if created {
		_ = os.RemoveAll(target)
		return
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return
	}
	for _, entry := range entries {
		_ = os.RemoveAll(filepath.Join(target, entry.Name()))
	}
}

// The pieces of clone that a clone of a server (spec 31) shares with it, which
// has no store to hang them on.

// SelectBranch validates -b and applies the default, main.
func SelectBranch(branch string) (string, error) { return selectBranch(branch) }

// CheckCloneTarget says whether target exists already; an existing one must be
// an empty folder.
func CheckCloneTarget(target string) (existed bool, err error) { return cloneTargetState(target) }

// RemoveFailedClone undoes a clone that failed: the folder if it made it, else
// what it put in the empty folder.
func RemoveFailedClone(target string, created bool) { removeCloneTarget(target, created) }

// CloneFetchFailure is the error of the git fetch a clone runs.
func CloneFetchFailure(err error) error { return cloneFetchFailure(err) }
