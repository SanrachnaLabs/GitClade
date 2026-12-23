package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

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
	// Refuse a used folder before doing any work; BuildClone checks again.
	if _, err := cloneTargetState(target); err != nil {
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

	err = BuildClone(ctx, target, func(dir string) error {
		plain := git.New(git.Config{Root: s.Root})
		if _, err := plain.Run(ctx, []string{"init", "-q", "--initial-branch=" + branch, "--object-format=" + format, "--", dir}, git.RunOptions{}); err != nil {
			return git.Failure(err)
		}
		gitDir := filepath.Join(dir, ".git")
		// No objects are copied: the clone reads the store's directly.
		alternates := filepath.Join(gitDir, "objects", "info", "alternates")
		if err := os.MkdirAll(filepath.Dir(alternates), 0755); err != nil {
			return storeIOError("create clone objects folder", alternates, err)
		}
		if err := os.WriteFile(alternates, []byte(filepath.Join(s.GitDir, "objects")+"\n"), 0644); err != nil {
			return storeIOError("write clone alternates", alternates, err)
		}
		repo := git.New(git.Config{Root: s.Root, GitDir: gitDir, WorkTree: dir, PathPrefix: helper})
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
				return git.Failure(err)
			}
		}
		remotes := []string{"origin"}
		if upstream != nil {
			remotes = append(remotes, "upstream")
		}
		for _, remote := range remotes {
			if _, err := repo.Run(ctx, []string{"fetch", "-q", remote}, git.RunOptions{}); err != nil {
				return cloneFetchFailure(err)
			}
		}
		if _, err := repo.Run(ctx, []string{"checkout", "-q", "-B", branch, "--track", "origin/" + branch}, git.RunOptions{}); err != nil {
			return git.Failure(err)
		}
		return nil
	})
	if err != nil {
		return CloneResult{}, err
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
	return false, cloneTargetExists(target, "exists and is not an empty folder")
}

func cloneTargetExists(target, reason string) error {
	return &clierr.Error{Code: clierr.CloneTargetExists, Message: target + " " + reason,
		Data:  map[string]any{"path": target},
		Hints: []clierr.Hint{clierr.Say("Choose a new folder.")}}
}

// cloneTempPattern names the private folder a clone is built in, inside its
// target. A killed clone leaves it behind.
const cloneTempPattern = ".clade-tmp-*"

// BuildClone makes a clone in target, which must be missing or an empty folder.
// build fills a private folder inside target, and what it made is then moved
// up. Others may write into target meanwhile, so nothing is ever replaced, and
// a failure removes only the private folder, and target if this call made it
// and it is empty. The private folder is inside target, not next to it, so
// that target stays the same folder: a shell standing in it, a mount point, a
// link to it and its permissions all keep working.
func BuildClone(ctx context.Context, target string, build func(dir string) error) (err error) {
	created, err := claimCloneTarget(target)
	if err != nil {
		return err
	}
	private := ""
	defer func() {
		if err == nil {
			_ = os.Remove(private)
			return
		}
		if private != "" {
			_ = os.RemoveAll(private)
		}
		if created {
			// Rmdir removes only an empty folder, never a file.
			_ = syscall.Rmdir(target)
		}
	}()
	private, err = os.MkdirTemp(target, cloneTempPattern)
	if err != nil {
		return storeIOError("create clone folder", target, err)
	}
	if err := build(private); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return moveClone(ctx, private, target)
}

// claimCloneTarget makes target, or accepts an empty folder that is there.
func claimCloneTarget(target string) (created bool, err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return false, storeIOError("create clone folder", target, err)
	}
	err = os.Mkdir(target, 0755)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return false, storeIOError("create clone folder", target, err)
	}
	existed, err := cloneTargetState(target)
	if err != nil {
		return false, err
	}
	if !existed {
		// Something is there that leads nowhere: a dangling link.
		return false, cloneTargetExists(target, "exists and is not an empty folder")
	}
	return false, nil
}

// moveClone moves the finished clone from private up into target. .git goes
// first: a folder with files in it can't be replaced, so of two clones into one
// target only one gets past it. From then on the clone is finished or undone,
// also when ctx is cancelled.
func moveClone(ctx context.Context, private, target string) error {
	entries, err := os.ReadDir(private)
	if err != nil {
		return storeIOError("read clone folder", private, err)
	}
	// Where a file system can't hold a file's attributes (exFAT), macOS keeps
	// them in ._<name>, which moves and goes away with the file. So those come
	// last, and only what is still there is moved.
	names := []string{".git"}
	var companions []string
	for _, entry := range entries {
		switch name := entry.Name(); {
		case strings.HasPrefix(name, "._"):
			companions = append(companions, name)
		case name != ".git":
			names = append(names, name)
		}
	}
	var moved []string
	for _, name := range append(names, companions...) {
		from, to := filepath.Join(private, name), filepath.Join(target, name)
		if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) && name != ".git" {
			continue
		}
		if err := moveNew(from, to); err != nil {
			// private is ours and these names are free in it again.
			for i := len(moved) - 1; i >= 0; i-- {
				_ = os.Rename(filepath.Join(target, moved[i]), filepath.Join(private, moved[i]))
			}
			if _, statErr := os.Lstat(to); statErr == nil {
				return cloneTargetExists(target, "is not empty: "+name+" appeared in it during the clone")
			}
			return storeIOError("move clone into place", to, err)
		}
		moved = append(moved, name)
	}
	// Moving a file changes details git's index records; record them again, so
	// the clone is clean for every git command. It is only a cache.
	repo := git.New(git.Config{GitDir: filepath.Join(target, ".git"), WorkTree: target})
	_, _ = repo.Run(context.WithoutCancel(ctx), []string{"update-index", "-q", "--refresh"}, git.RunOptions{})
	return nil
}

// moveNew moves src to dst and fails if dst exists: unlike os.Rename, it never
// replaces a file or a link.
func moveNew(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		// os.Rename refuses an existing folder, and the system a file or link.
		return os.Rename(src, dst)
	case info.Mode()&os.ModeSymlink != 0:
		// Not os.Link: on macOS it links what the symlink points to.
		to, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.Symlink(to, dst); err != nil {
			return err
		}
	default:
		if err := os.Link(src, dst); err != nil {
			if !linkUnavailable(err) {
				return err
			}
			file, err := os.Open(src)
			if err != nil {
				return err
			}
			defer file.Close()
			if err := copyNewFile(context.Background(), dst, file, info.Mode().Perm()); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(src); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

// The pieces of clone that a clone of a server (spec 31) shares with it, which
// has no store to hang them on.

// SelectBranch validates -b and applies the default, main.
func SelectBranch(branch string) (string, error) { return selectBranch(branch) }

// CheckCloneTarget says whether target exists already; an existing one must be
// an empty folder.
func CheckCloneTarget(target string) (existed bool, err error) { return cloneTargetState(target) }

// CloneFetchFailure is the error of the git fetch a clone runs.
func CloneFetchFailure(err error) error { return cloneFetchFailure(err) }
