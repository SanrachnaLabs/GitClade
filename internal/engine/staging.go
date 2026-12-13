package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

const MaxFiles = 20000
const MaxFileBytes = 10 * 1024 * 1024

type stageLimits struct {
	files int
	bytes int64
}

// stage snapshots the whole workspace. The caller must hold the branch flock;
// only that holder may remove an abandoned index lock or rebuild the cache.
func (s *Store) stage(ctx context.Context, project, head string) (string, error) {
	return s.stageIndex(ctx, project, head, s.IndexPath(project))
}

// stageIndex also permits a disposable index for restore previews. Objects are
// shared, but the project's cache and workspace bytes are left untouched.
func (s *Store) stageIndex(ctx context.Context, project, head, index string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(index), 0755); err != nil {
		return "", storeIOError("create index directory", index, err)
	}
	if err := os.Remove(index + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", storeIOError("remove abandoned index lock", index+".lock", err)
	}
	executor := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: s.WorkspacePath(project), IndexFile: index})
	if _, err := os.Stat(index); errors.Is(err, os.ErrNotExist) {
		if err := rebuildIndex(ctx, executor, index, head); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", storeIOError("inspect index", index, err)
	}
	if _, err := executor.Run(ctx, []string{"add", "-A", "--", "."}, git.RunOptions{}); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// Unborn nested repositories make git add fail before producing a
		// gitlink. Diagnose only failures; never walk ignored dependency trees
		// on the normal path. Other add failures may be a corrupt index cache.
		if err := s.checkNestedRepositories(ctx, project); err != nil {
			return "", err
		}
		if err := rebuildIndex(ctx, executor, index, head); err != nil {
			return "", err
		}
		if _, err := executor.Run(ctx, []string{"add", "-A", "--", "."}, git.RunOptions{}); err != nil {
			return "", git.Failure(err)
		}
	}
	entries, err := executor.IndexEntries(ctx)
	if err != nil {
		return "", err
	}
	// A workspace .gitignore can override info/exclude. The internal pending
	// marker must stay untracked even when explicitly re-included there.
	for i, entry := range entries {
		if entry.Path == ".clade-pending" {
			if _, err := executor.Run(ctx, []string{"update-index", "--force-remove", "--", ".clade-pending"}, git.RunOptions{}); err != nil {
				return "", git.Failure(err)
			}
			entries = append(entries[:i], entries[i+1:]...)
			break
		}
	}
	var nested, symlinks, invalid []string
	for _, entry := range entries {
		switch entry.Mode {
		case "160000":
			nested = append(nested, entry.Path)
		case "120000":
			symlinks = append(symlinks, entry.Path)
		}
		if strings.ContainsAny(entry.Path, "\n\t") {
			invalid = append(invalid, strconv.Quote(entry.Path))
		}
	}
	if len(nested) > 0 {
		return "", nestedRepositoryError(project, nested)
	}
	if len(symlinks) > 0 {
		return "", contentError(clierr.SymlinkNotAllowed, "workspace contains symlinks", symlinks, "Replace symlinks with regular files, or add them to .gitignore.")
	}
	if len(invalid) > 0 {
		return "", contentError(clierr.InvalidPath, "file names contain newline or tab characters", invalid, "Rename these files before retrying.")
	}
	limits := stageLimits{files: MaxFiles, bytes: MaxFileBytes}
	if s.stagingLimits != nil {
		limits = *s.stagingLimits
	}
	if len(entries) > limits.files {
		paths := make([]string, len(entries))
		for i, entry := range entries {
			paths[i] = entry.Path
		}
		return "", contentError(clierr.TooManyFiles, fmt.Sprintf("workspace has %d files (limit %d)", len(entries), limits.files), paths, "Add dependency or build folders to .gitignore.")
	}
	var large []string
	for _, entry := range entries {
		if entry.Size > limits.bytes {
			large = append(large, entry.Path)
		}
	}
	if len(large) > 0 {
		return "", contentError(clierr.FileTooLarge, fmt.Sprintf("files exceed the %d byte limit", limits.bytes), large, "Add large or generated files to .gitignore.")
	}
	args := []string{"write-tree"}
	if len(entries) == 0 {
		// read-tree --empty can seed a cache-tree with Git's synthetic empty
		// tree ID. write-tree may return it without storing an object, which
		// commit-tree accepts but fsck reports as missing. Persist it explicitly.
		args = []string{"hash-object", "-w", "-t", "tree", "--stdin"}
	}
	out, err := executor.Run(ctx, args, git.RunOptions{})
	if err != nil {
		return "", git.Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

func rebuildIndex(ctx context.Context, executor *git.Executor, index, head string) error {
	if err := os.Remove(index); err != nil && !errors.Is(err, os.ErrNotExist) {
		return storeIOError("remove corrupt index", index, err)
	}
	args := []string{"read-tree", head}
	if head == "" {
		args = []string{"read-tree", "--empty"}
	}
	_, err := executor.Run(ctx, args, git.RunOptions{})
	return git.Failure(err)
}

func contentError(code clierr.Code, message string, paths []string, hint string) error {
	for i, path := range paths {
		if strings.ContainsAny(path, "\n\t") {
			paths[i] = strconv.Quote(path)
		}
	}
	return &clierr.Error{Code: code, Message: message, Details: paths, Hints: []string{hint}}
}

func (s *Store) checkNestedRepositories(ctx context.Context, project string) error {
	if s.nestedWalkHook != nil {
		s.nestedWalkHook()
	}
	root := s.WorkspacePath(project)
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.EqualFold(entry.Name(), ".git") {
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			paths = append(paths, filepath.ToSlash(rel))
			if entry.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return storeIOError("inspect workspace", root, err)
	}
	if len(paths) == 0 {
		return nil
	}
	queries := make([]string, len(paths))
	for i, path := range paths {
		queries[i] = path + "/"
	}
	out, err := s.WorkspaceExecutor(project).Run(ctx, []string{"check-ignore", "--no-index", "--stdin", "-z"}, git.RunOptions{ReadOnly: true, Stdin: strings.NewReader(strings.Join(queries, "\x00") + "\x00"), AllowedExitCodes: []int{1}})
	if err != nil {
		return git.Failure(err)
	}
	ignored := map[string]bool{}
	for _, path := range strings.Split(string(out), "\x00") {
		ignored[strings.TrimSuffix(path, "/")] = true
	}
	var nested []string
	for _, path := range paths {
		if !ignored[path] {
			nested = append(nested, path)
		}
	}
	if len(nested) > 0 {
		return nestedRepositoryError(project, nested)
	}
	return nil
}

func nestedRepositoryError(project string, paths []string) error {
	result := &clierr.Error{Code: clierr.NestedRepository, Message: "workspace of " + project + " contains nested repositories"}
	for i, path := range paths {
		folder := project
		if path != "." {
			folder += "/" + path
		}
		if strings.ContainsAny(folder, "\n\t") {
			folder = strconv.Quote(folder)
		}
		result.Details = append(result.Details, folder)
		if i < 3 {
			result.Hints = append(result.Hints, "Delete "+folder+"/.git (projects can't contain git repositories).")
		}
	}
	if len(paths) > 3 {
		result.Hints = append(result.Hints, fmt.Sprintf("Delete the .git paths in the other %d folders listed above, too.", len(paths)-3))
	}
	return result
}
