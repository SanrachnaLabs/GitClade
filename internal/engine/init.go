package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/patterns"
)

const DefaultPattern = "apps/*/"

// defaultIgnore holds only what protects someone: history is never rewritten,
// so a committed secret can't be taken back. Which other files belong in a
// project is its own choice, made in its .gitignore.
const defaultIgnore = `.env
.env.*
!.env.example
`

const patternHeader = "# Which folders may be projects (gitignore syntax; ! excludes).\n# Only folder patterns ending in / are supported in this version.\n"

// Init requires an absent or empty root and does not require an actor. Pattern
// lines are validated before any writes and preserved verbatim.
func Init(ctx context.Context, opts Options, patternLines []string) (_ *Store, err error) {
	root, err := resolveRoot(opts.Root)
	if err != nil {
		return nil, err
	}
	bootstrap := git.New(git.Config{Root: root})
	if err := bootstrap.CheckVersion(ctx); err != nil {
		return nil, err
	}
	if len(patternLines) == 0 {
		patternLines = []string{DefaultPattern}
	}
	patternContent := patternHeader + strings.Join(patternLines, "\n") + "\n"
	store := storeAt(root)
	if _, err := patterns.Parse(store.PatternFile, []byte(patternContent)); err != nil {
		return nil, err
	}
	if info, statErr := os.Stat(root); statErr == nil {
		if !info.IsDir() {
			return nil, storeExists(root, nil)
		}
		entries, readErr := os.ReadDir(root)
		if readErr != nil {
			return nil, storeIOError("read root", root, readErr)
		}
		if len(entries) != 0 {
			return nil, storeExists(root, nil)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, storeIOError("inspect root", root, statErr)
	}
	storeDir := filepath.Join(root, ".store")
	var createdDirs []string
	var createdStore, createdPatterns bool
	defer func() {
		if err == nil {
			return
		}
		// Only .store and the pattern file belong to this initialization. Remove
		// newly made ancestor directories only if still empty; never a root that
		// existed before Init, nor a racing initializer's files.
		var cleanupErrs []error
		if createdPatterns {
			cleanupErrs = append(cleanupErrs, os.Remove(store.PatternFile))
		}
		if createdStore {
			cleanupErrs = append(cleanupErrs, os.RemoveAll(storeDir))
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			cleanupErrs = append(cleanupErrs, os.Remove(createdDirs[i]))
		}
		err = errors.Join(append([]error{err}, cleanupErrs...)...)
	}()
	if err := makeRoot(root, &createdDirs); err != nil {
		return nil, err
	}
	if err := os.Mkdir(storeDir, 0755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, storeExists(root, err)
		}
		return nil, storeIOError("create store directory", storeDir, err)
	}
	createdStore = true
	for _, name := range []string{"tmp", "trash", "indexes", "locks"} {
		path := filepath.Join(storeDir, name)
		if err := os.Mkdir(path, 0755); err != nil {
			return nil, storeIOError("create store directory", path, err)
		}
	}
	if err := os.WriteFile(store.IgnoreFile, []byte(defaultIgnore), 0644); err != nil {
		return nil, storeIOError("write ignore rules", store.IgnoreFile, err)
	}
	if _, err := bootstrap.Run(ctx, []string{"init", "--bare", "--object-format=sha1", "--ref-format=reftable", "--initial-branch=clade-unused", "--", store.GitDir}, git.RunOptions{}); err != nil {
		return nil, git.Failure(err)
	}
	for _, setting := range [][2]string{
		{"gc.pruneExpire", "2.weeks.ago"},
		{"core.logAllRefUpdates", "always"},
		{"core.fsync", "committed"},
		{"core.fsyncMethod", "fsync"},
		{"pack.window", "250"},
		{"pack.depth", "50"},
		{"repack.writeBitmaps", "false"},
	} {
		if _, err := store.Executor().Run(ctx, []string{"config", "--local", setting[0], setting[1]}, git.RunOptions{}); err != nil {
			return nil, git.Failure(err)
		}
	}
	exclude := filepath.Join(store.GitDir, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0755); err != nil {
		return nil, storeIOError("create internal exclusions directory", filepath.Dir(exclude), err)
	}
	if err := os.WriteFile(exclude, []byte(".clade-pending\n"), 0644); err != nil {
		return nil, storeIOError("write internal exclusions", exclude, err)
	}
	// O_EXCL preserves a file another process may have written since the empty
	// root check. Record ownership immediately so write/close failures roll back.
	file, err := os.OpenFile(store.PatternFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, storeExists(root, err)
		}
		return nil, storeIOError("create pattern file", store.PatternFile, err)
	}
	createdPatterns = true
	_, writeErr := file.WriteString(patternContent)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return nil, storeIOError("write pattern file", store.PatternFile, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Publish the format marker last so an incomplete init cannot be opened.
	metadata, err := json.Marshal(storeMetadata{Format: storeFormat, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return nil, err
	}
	marker := filepath.Join(storeDir, "clade.json")
	if err := os.WriteFile(marker, append(metadata, '\n'), 0644); err != nil {
		return nil, storeIOError("write store metadata", marker, err)
	}
	return store, nil
}

func storeExists(root string, cause error) error {
	return &clierr.Error{Code: clierr.StoreExists, Message: root + " must be absent or an empty directory", Cause: cause}
}

// makeRoot records only directories created by this call, including missing
// ancestors. os.Remove during rollback preserves any files concurrently added.
func makeRoot(path string, created *[]string) error {
	if info, err := os.Stat(path); err == nil {
		if !info.IsDir() {
			return storeExists(path, nil)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return storeIOError("inspect root directory", path, err)
	}
	if err := makeRoot(filepath.Dir(path), created); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0755); err != nil {
		if errors.Is(err, os.ErrExist) {
			if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
				return nil
			}
		}
		return storeIOError("create root directory", path, err)
	}
	*created = append(*created, path)
	return nil
}
