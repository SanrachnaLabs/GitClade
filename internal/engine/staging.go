package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

type stageLimits struct {
	bytes int64
}

// fileLimits are the store's, unless a test set its own.
func (s *Store) fileLimits(ctx context.Context) (stageLimits, error) {
	if s.stagingLimits != nil {
		return *s.stagingLimits, nil
	}
	config, err := s.Config(ctx)
	return stageLimits{bytes: config.MaxFileBytes}, err
}

// tooLargeHint says what to do about a file over the limit.
const tooLargeHint = "Add large or generated files to .gitignore, or raise limits.maxFileSize in the store's " + configName + "."

// stage snapshots the whole workspace. The caller must hold the branch flock;
// only that holder may remove an abandoned index lock or rebuild the cache.
func (s *Store) stage(ctx context.Context, project, branch, head string) (string, error) {
	return s.stageIndex(ctx, project, branch, head, s.BranchIndexPath(project, branch))
}

// stageIndex also permits a disposable index for restore previews. Objects are
// shared, but the project's cache and workspace bytes are left untouched.
//
// New objects are written to a folder of this command's own and moved into the
// store once every file has passed, so a refused snapshot leaves nothing there.
func (s *Store) stageIndex(ctx context.Context, project, branch, head, index string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(index), 0755); err != nil {
		return "", storeIOError("create index directory", index, err)
	}
	if err := os.Remove(index + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", storeIOError("remove abandoned index lock", index+".lock", err)
	}
	// A killed command leaves it in .store/tmp, which maintain empties.
	scratch := filepath.Join(s.Root, ".store", "tmp")
	quarantine, err := git.NewQuarantine(scratch)
	if err != nil {
		return "", storeIOError("create a folder for new objects", scratch, err)
	}
	defer quarantine.Remove()
	store := git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: s.BranchWorkspace(project, branch), IndexFile: index}
	executor := quarantine.Overlay(store)
	// Every snapshot starts from the branch head, plus what a merge in progress
	// brought in, never from what an earlier command saw (01 §7): git treats
	// whatever its index holds as tracked, so ignore rules no longer apply to it.
	limits, err := s.fileLimits(ctx)
	if err != nil {
		return "", err
	}
	incoming, err := s.mergeIncoming(project, branch, head)
	if err != nil {
		return "", err
	}
	if err := resetIndex(ctx, executor, index, head); err != nil {
		return "", err
	}
	workspace := s.BranchWorkspace(project, branch)
	if err := trackIncoming(ctx, executor, workspace, incoming); err != nil {
		return "", err
	}
	rules, err := s.storeIgnoreRules()
	if err != nil {
		return "", err
	}
	add := func(skip []string) error {
		args := []string{"add", "-A", "--", "."}
		options := git.RunOptions{}
		if len(skip) > 0 {
			// Any number of files may be skipped, more than a command line holds.
			specs := []string{"."}
			for _, path := range skip {
				specs = append(specs, ":(exclude,literal)"+strings.TrimSuffix(path, "/"))
			}
			args = []string{"add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul"}
			options.Stdin = strings.NewReader(strings.Join(specs, "\x00"))
		}
		// The first commit of a large project writes an object per file, and
		// one disk flush each takes minutes. macOS documents git's batch
		// mode, with one flush for all of them, as just as safe (git-config,
		// core.fsyncMethod); elsewhere the store's setting stays.
		if runtime.GOOS == "darwin" {
			options.ConfigOverrides = []string{"core.fsyncMethod=batch"}
		}
		_, err := executor.Run(ctx, args, options)
		return err
	}
	if err := add(nil); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// A folder the store ignores but an app .gitignore re-includes can
		// hold what git add refuses, such as an unborn nested repository.
		// Retry without everything the store ignores. That listing reads the
		// index too, so with a corrupt index it fails: then fall through to
		// the recovery below.
		skip, err := executor.IgnoredUntracked(ctx, rules)
		if err != nil {
			skip = nil
		}
		if len(skip) == 0 || add(skip) != nil {
			// Unborn nested repositories make git add fail before producing a
			// gitlink. Diagnose only failures; never walk ignored dependency
			// trees on the normal path. Other add failures may be a corrupt
			// index cache.
			if err := s.checkNestedRepositories(ctx, project, branch, skip); err != nil {
				return "", err
			}
			if err := rebuildIndex(ctx, executor, index, head); err != nil {
				return "", err
			}
			if err := trackIncoming(ctx, executor, workspace, incoming); err != nil {
				return "", err
			}
			if err := add(skip); err != nil {
				return "", git.Failure(err)
			}
		}
	}
	// The store's rules win over the workspace's .gitignore files (01 §8):
	// those travel with merges and forks, so they may add ignores but never
	// re-include what the store ignores. git gives .gitignore precedence, so
	// drop what the store's rules alone match. This also keeps the internal
	// .clade-pending marker (info/exclude) out of every snapshot.
	ignored, err := executor.IgnoredInIndex(ctx, rules)
	if err != nil {
		return "", err
	}
	if err := executor.RemoveFromIndex(ctx, ignored); err != nil {
		return "", err
	}
	entries, err := executor.IndexEntries(ctx)
	if err != nil {
		return "", err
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
		return "", nestedRepositoryError(s.workspaceRel(project, branch), nested)
	}
	if len(symlinks) > 0 {
		return "", contentError(clierr.SymlinkNotAllowed, "workspace contains symlinks", symlinks, "Replace symlinks with regular files, or add them to .gitignore.")
	}
	if len(invalid) > 0 {
		return "", contentError(clierr.InvalidPath, "file names contain newline or tab characters", invalid, "Rename these files before retrying.")
	}
	var over []git.IndexEntry
	for _, entry := range entries {
		if entry.Size > limits.bytes {
			over = append(over, entry)
		}
	}
	large, err := s.newContent(ctx, project, branch, head, over)
	if err != nil {
		return "", err
	}
	if len(large) > 0 {
		return "", contentError(clierr.FileTooLarge, "files are over the "+readableBytes(limits.bytes)+" limit", large, tooLargeHint)
	}
	if err := quarantine.Keep(store); err != nil {
		return "", storeIOError("move new objects into the store", s.GitDir, err)
	}
	executor = git.New(store)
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

// newContent lists the paths of entries whose content neither the head nor the
// other side of a merge in progress has. The rest is stored already: refusing
// it, after the limit was lowered, would save nothing and block the project.
func (s *Store) newContent(ctx context.Context, project, branch, head string, entries []git.IndexEntry) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	commits := []string{head}
	state, err := s.readMergeState(project, branch)
	if err != nil && clierr.From(err).Code != clierr.Internal {
		return nil, err
	}
	if state != nil && state.Base == head {
		commits = append(commits, state.FromCommit)
	}
	stored := map[string]bool{}
	for _, commit := range commits {
		if commit == "" {
			continue // no head yet
		}
		files, err := s.Executor().TreeEntries(ctx, commit, "", true)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			stored[file.SHA] = true
		}
	}
	var paths []string
	for _, entry := range entries {
		if !stored[entry.SHA] {
			paths = append(paths, entry.Path)
		}
	}
	return paths, nil
}

// resetIndex makes the index hold exactly head. The one-tree merge keeps the
// stat data of entries that match head, so unchanged files aren't hashed again.
// -i because files may have changed since they were indexed, which the merge
// would otherwise refuse as not up to date.
func resetIndex(ctx context.Context, executor *git.Executor, index, head string) error {
	if _, err := os.Stat(index); err != nil && !errors.Is(err, os.ErrNotExist) {
		return storeIOError("inspect index", index, err)
	} else if err == nil && head != "" {
		if _, err := executor.Run(ctx, []string{"read-tree", "-m", "-i", head}, git.RunOptions{}); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	// Missing or corrupt, or there is no head yet.
	return rebuildIndex(ctx, executor, index, head)
}

// mergeIncoming lists the files that the merge in progress on head brought in.
// A state file for another head, or one that can't be parsed, is no merge:
// commands that need the merge report those themselves, and restore must still
// be able to abort it.
func (s *Store) mergeIncoming(project, branch, head string) ([]string, error) {
	state, err := s.readMergeState(project, branch)
	if err != nil && clierr.From(err).Code != clierr.Internal {
		return nil, err
	}
	if state == nil || state.Base != head {
		return nil, nil
	}
	return state.Incoming, nil
}

// trackIncoming adds those files to the index, so that the other side's files
// stay tracked even where .gitignore matches them: otherwise the merge commit
// would silently delete them. A file no longer on disk is left out.
func trackIncoming(ctx context.Context, executor *git.Executor, workspace string, paths []string) error {
	var present []string
	for _, path := range paths {
		found, err := fileInWorkspace(workspace, path)
		if err != nil {
			return err
		}
		if found {
			present = append(present, path)
		}
	}
	if len(present) == 0 {
		return nil
	}
	// --replace: a file may now be where head has a folder, or the reverse.
	_, err := executor.Run(ctx, []string{"update-index", "--add", "--replace", "-z", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(strings.Join(present, "\x00") + "\x00")})
	return git.Failure(err)
}

// fileInWorkspace reports whether path is a file (or symlink) reached through
// real folders only.
func fileInWorkspace(workspace, path string) (bool, error) {
	full := workspace
	parts := strings.Split(path, "/")
	for i, part := range parts {
		full = filepath.Join(full, part)
		info, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		if err != nil {
			return false, storeIOError("inspect workspace", full, err)
		}
		if info.IsDir() != (i < len(parts)-1) {
			return false, nil
		}
	}
	return true, nil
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
	data := map[string]any{"paths": append([]string(nil), paths...)}
	for i, path := range paths {
		if strings.ContainsAny(path, "\n\t") {
			paths[i] = strconv.Quote(path)
		}
	}
	return &clierr.Error{Code: code, Message: message, Details: paths, Data: data, Hints: []clierr.Hint{clierr.Say(hint)}}
}

// storeIgnoreRules are the rule files that override every .gitignore: the
// store-wide .store/ignore and the internal info/exclude. A missing file has
// no rules.
func (s *Store) storeIgnoreRules() ([]string, error) {
	var files []string
	for _, path := range []string{filepath.Join(s.Root, ".store", "ignore"), filepath.Join(s.GitDir, "info", "exclude")} {
		if _, err := os.Stat(path); err == nil {
			files = append(files, path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, storeIOError("read ignore rules", path, err)
		}
	}
	return files, nil
}

// checkNestedRepositories skips folders under skip, which the store ignores.
func (s *Store) checkNestedRepositories(ctx context.Context, project, branch string, skip []string) error {
	if s.nestedWalkHook != nil {
		s.nestedWalkHook()
	}
	root := s.BranchWorkspace(project, branch)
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
	out, err := s.BranchExecutor(project, branch).Run(ctx, []string{"check-ignore", "--no-index", "--stdin", "-z"}, git.RunOptions{ReadOnly: true, Stdin: strings.NewReader(strings.Join(queries, "\x00") + "\x00"), AllowedExitCodes: []int{1}})
	if err != nil {
		return git.Failure(err)
	}
	ignored := map[string]bool{}
	for _, path := range strings.Split(string(out), "\x00") {
		ignored[strings.TrimSuffix(path, "/")] = true
	}
	var nested []string
	for _, path := range paths {
		if !ignored[path] && !underAny(path, skip) {
			nested = append(nested, path)
		}
	}
	if len(nested) > 0 {
		return nestedRepositoryError(s.workspaceRel(project, branch), nested)
	}
	return nil
}

// nestedRepositoryError names folders by their root-relative path, which for
// main is the project ID itself.
func nestedRepositoryError(project string, paths []string) error {
	result := &clierr.Error{Code: clierr.NestedRepository, Message: "workspace of " + project + " contains nested repositories"}
	folders := make([]string, len(paths))
	for i, path := range paths {
		folder := project
		if path != "." {
			folder += "/" + path
		}
		folders[i] = folder
		if strings.ContainsAny(folder, "\n\t") {
			folder = strconv.Quote(folder)
		}
		result.Details = append(result.Details, folder)
		if i < 3 {
			result.Hints = append(result.Hints, clierr.Say("Delete "+folder+"/.git (projects can't contain git repositories)."))
		}
	}
	if len(paths) > 3 {
		result.Hints = append(result.Hints, clierr.Say(fmt.Sprintf("Delete the .git paths in the other %d folders listed above, too.", len(paths)-3)))
	}
	result.Data = map[string]any{"paths": folders}
	return result
}

func underAny(path string, folders []string) bool {
	for _, folder := range folders {
		folder = strings.TrimSuffix(folder, "/")
		if path == folder || strings.HasPrefix(path, folder+"/") {
			return true
		}
	}
	return false
}
