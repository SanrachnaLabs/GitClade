package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

const storeFormat = 1

type storeMetadata struct {
	Format    int    `json:"format"`
	CreatedAt string `json:"createdAt"`
}

// Store derives paths from a cleaned absolute root. Methods taking a project
// require a validated project ID; validation belongs to the command layer.
type Store struct {
	Root        string
	GitDir      string
	IgnoreFile  string
	PatternFile string
	// The staging-limit hook is set before use in engine tests.
	stagingLimits *stageLimits
	configCache   configCache
	// Set before use in tests; nil uses Git's default loose-object threshold.
	autoMaintainThreshold *int
	// Set before use in tests; nil uses autoPackLimit.
	autoPackLimit *int
	// Called only when a failed git add triggers the diagnostic walk. Set
	// before use in tests; production leaves it nil.
	nestedWalkHook func()
	// Set before use in tests; nil uses the snapshot defaults (feed_snapshots.go).
	snapshotTuning *snapshotTuning
	// Set before use in tests; nil makes changes --wait re-check every second.
	changesPoll time.Duration
	// Set before use in tests; nil makes maintain delete with os.RemoveAll.
	removeAll func(path string) error
	// Failure-injection boundaries; tests still execute real git operations.
	beforeDeleteRefs       func()
	beforeUndeleteRefs     func()
	beforeRestoreWorkspace func()
	// Failure-injection points of a push through git (spec 30): after the
	// objects are copied into the store, and after the workspace was updated,
	// just before the ref is swapped. An error is the failure; tests only.
	afterReceiveObjects func() error
	beforeReceiveRef    func() error
	// Failure-injection points of an archive export (tests only): the link that
	// moves it into place, and a call before the copy made where links fail,
	// which returns what to copy.
	linkArchive     func(oldname, newname string) error
	archiveFallback func(io.Reader) io.Reader
	// Called with each project's name as a rollout starts it (tests only).
	rolloutHook func(project string)
	// Parsed rollout records by path, valid while the file is unchanged.
	rolloutCache sync.Map
}

func storeAt(root string) *Store {
	return &Store{
		Root: root, GitDir: filepath.Join(root, ".store", "repo.git"),
		IgnoreFile: filepath.Join(root, ".store", "ignore"), PatternFile: filepath.Join(root, ".cladeprojects"),
	}
}

func resolveRoot(root string) (string, error) {
	if root == "" {
		return "", &clierr.Error{
			Code: clierr.StoreNotFound, Message: "no store root is set",
			Hints: []clierr.Hint{clierr.Say("Set CLADE_ROOT=/path/to/store or pass --root /path/to/store, then run clade init.")},
		}
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", storeIOError("resolve root", root, err)
	}
	return filepath.Clean(abs), nil
}

// OpenStore reads the format marker before checking git. It neither creates
// directories nor parses project patterns, so existing projects can still be
// opened after their eligibility rules change.
func OpenStore(ctx context.Context, opts Options) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := resolveRoot(opts.Root)
	if err != nil {
		return nil, err
	}
	store := storeAt(root)
	marker := filepath.Join(root, ".store", "clade.json")
	data, err := os.ReadFile(marker)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, &clierr.Error{
				Code: clierr.StoreNotFound, Message: root + " is not a clade store",
				Hints: []clierr.Hint{clierr.Say("Run clade init with --root pointing to an absent or empty directory.")}, Cause: err,
			}
		}
		return nil, storeIOError("read store metadata", marker, err)
	}
	var metadata storeMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, &clierr.Error{Code: clierr.UnsupportedFormat, Message: "invalid store metadata in " + marker, Cause: err}
	}
	if metadata.Format != storeFormat {
		return nil, &clierr.Error{Code: clierr.UnsupportedFormat, Message: fmt.Sprintf("unsupported store format %d in %s", metadata.Format, marker)}
	}
	if format := objectFormatOf(store.GitDir); format != "" && format != "sha1" {
		return nil, &clierr.Error{Code: clierr.UnsupportedFormat,
			Message: "the git repository of the store " + root + " uses " + format + " object names; clade supports SHA-1 repositories only",
			Hints:   []clierr.Hint{clierr.Say("Use a store made by clade init.")}}
	}
	if err := store.Executor().CheckVersionCached(ctx); err != nil {
		return nil, err
	}
	return store, nil
}

// objectFormatOf is extensions.objectFormat as git init writes it into a
// repository's config, or "" when there is none, which means SHA-1. It reads
// the file itself so that no command runs one more git process. A file that
// can't be read is left for git to report.
func objectFormatOf(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		return ""
	}
	extensions := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(line, "[") {
			extensions = line == "[extensions]"
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok && extensions && strings.TrimSpace(key) == "objectformat" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// MainBranch always exists while its project does.
const MainBranch = "main"

func (s *Store) WorkspacePath(project string) string { return s.BranchWorkspace(project, MainBranch) }

// BranchWorkspace is <root>/<project> for main. Other branches live under
// .store/branches, outside the project area, so they never look like projects.
func (s *Store) BranchWorkspace(project, branch string) string {
	return filepath.Join(s.Root, filepath.FromSlash(s.workspaceRel(project, branch)))
}

// workspaceRel is the root-relative slash path of a branch workspace.
func (s *Store) workspaceRel(project, branch string) string {
	if branch == MainBranch {
		return project
	}
	return ".store/branches/" + project + "/_b/" + branch
}

// StoreRoot supplies the trusted root to project eligibility evaluation.
func (s *Store) StoreRoot() string { return s.Root }

func (s *Store) IndexPath(project string) string { return s.BranchIndexPath(project, MainBranch) }

func (s *Store) BranchIndexPath(project, branch string) string {
	return filepath.Join(s.Root, ".store", "indexes", filepath.FromSlash(project), "_b", filepath.FromSlash(branch)+indexSuffix)
}

// The suffixes of clade's per-branch files. No branch name has an @, so the
// file of branch a is never where the folder of a branch such as a.index/b goes.
const (
	indexSuffix = "@.index"
	stateSuffix = "@.json" // merge states and creation records
)

// maxName is the most bytes file systems take for one file name.
const maxName = 255

// trashName is a project or branch name as one file name in trash, with / as
// %2F. One longer than max bytes is cut and gets a hash of the whole name after
// a ~, which no name has, so it is still the same every time it is worked out.
func trashName(name string, max int) string {
	encoded := strings.ReplaceAll(name, "/", "%2F")
	if len(encoded) <= max {
		return encoded
	}
	sum := sha256.Sum256([]byte(name))
	suffix := "~" + hex.EncodeToString(sum[:16])
	return encoded[:max-len(suffix)] + suffix
}

// deletionContainer is where a deletion keeps what it moved to trash: name is
// the project, or <project>@<branch>.
func (s *Store) deletionContainer(name, stamp string) string {
	return filepath.Join(s.Root, ".store", "trash", trashName(name, maxName-len(stamp)-1)+"-"+stamp)
}

// MergeStatePath is GitClade's MERGE_HEAD for one branch (01 §6).
// BranchCreationPath records who created a branch and why. main has none:
// the project's first commit records its creation.
func (s *Store) BranchCreationPath(project, branch string) string {
	return filepath.Join(s.Root, ".store", "branch-created", filepath.FromSlash(project), "_b", filepath.FromSlash(branch)+stateSuffix)
}

func (s *Store) MergeStatePath(project, branch string) string {
	return filepath.Join(s.Root, ".store", "merges", filepath.FromSlash(project), "_b", filepath.FromSlash(branch)+stateSuffix)
}

func (s *Store) MainRef(project string) string { return s.BranchRef(project, MainBranch) }

func (s *Store) BranchRef(project, branch string) string {
	return "refs/heads/projects/" + project + "/_b/" + branch
}

func (s *Store) CreationLockPath() string              { return lock.CreationPath(s.Root) }
func (s *Store) ProjectLockPath(project string) string { return lock.ProjectPath(s.Root, project) }
func (s *Store) BranchLockPath(project string) string  { return s.branchLockPath(project, MainBranch) }
func (s *Store) branchLockPath(project, branch string) string {
	return lock.BranchPath(s.Root, project, branch)
}

// nameLockPath serializes branch create and delete for names that share a
// first part, whatever its capitals: the only names whose refs and folders can
// clash (agent and agent/x, fix and Fix). Other names are created and deleted
// in parallel.
func (s *Store) nameLockPath(project, branch string) string {
	first, _, _ := strings.Cut(branch, "/")
	return filepath.Join(s.Root, ".store", "locks", filepath.FromSlash(project), "_n", strings.ToLower(first)+".lock")
}

func (s *Store) Executor() *git.Executor {
	return git.New(git.Config{Root: s.Root, GitDir: s.GitDir})
}

// WorkspaceExecutor selects main's workspace and index without creating them.
func (s *Store) WorkspaceExecutor(project string) *git.Executor {
	return s.BranchExecutor(project, MainBranch)
}

func (s *Store) BranchExecutor(project, branch string) *git.Executor {
	return git.New(git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: s.BranchWorkspace(project, branch), IndexFile: s.BranchIndexPath(project, branch)})
}

func storeIOError(operation, path string, err error) error {
	return &clierr.Error{Code: clierr.Internal, Message: "could not " + operation + " at " + path, Cause: err}
}
