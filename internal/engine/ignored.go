package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

const maxObstructionDetails = 20

// checkIgnoredObstructions refuses to update a workspace from tree current
// to tree target when a file the target adds would land on an ignored local
// file. Ignored files are never touched (01 §8), but read-tree --reset -u
// overwrites them silently. A path new in target that already exists on disk
// can only be ignored: the workspace was staged as current, so every
// non-ignored file is in it. trees reads both trees: a pushed one isn't in the
// store yet.
func (s *Store) checkIgnoredObstructions(ctx context.Context, trees *git.Executor, project, branch, current, target, operation string) error {
	added, err := trees.AddedPaths(ctx, current, target)
	if err != nil || len(added) == 0 {
		return err
	}
	workspace := s.BranchWorkspace(project, branch)
	var tracked map[string]bool
	trackedPaths := func() (map[string]bool, error) {
		if tracked != nil {
			return tracked, nil
		}
		entries, err := trees.TreeEntries(ctx, current, "", true)
		if err != nil {
			return nil, err
		}
		tracked = make(map[string]bool, len(entries))
		for _, entry := range entries {
			tracked[entry.Path] = true
		}
		return tracked, nil
	}
	found := map[string]bool{}
	for _, path := range added {
		// Walk the parents top-down. A missing one means nothing below it
		// exists. One that is a file is in the way, unless it is tracked:
		// then the update replaces it on purpose.
		parts := strings.Split(path, "/")
		present := true
		for i := 1; i < len(parts) && present; i++ {
			parent := strings.Join(parts[:i], "/")
			info, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(parent)))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				present = false
			case err != nil:
				return storeIOError("check workspace", filepath.Join(workspace, parent), err)
			case !info.IsDir():
				present = false
				known, err := trackedPaths()
				if err != nil {
					return err
				}
				if !known[parent] {
					found[parent] = true
				}
			}
		}
		if !present {
			continue
		}
		full := filepath.Join(workspace, filepath.FromSlash(path))
		info, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return storeIOError("check workspace", full, err)
		}
		if !info.IsDir() {
			found[path] = true
			continue
		}
		// A folder where the target has a file: only untracked files in it
		// would be lost.
		known, err := trackedPaths()
		if err != nil {
			return err
		}
		walkErr := filepath.WalkDir(full, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(workspace, name)
			if err != nil {
				return err
			}
			if !known[filepath.ToSlash(rel)] {
				found[filepath.ToSlash(rel)] = true
			}
			return nil
		})
		if walkErr != nil {
			return storeIOError("check workspace", full, walkErr)
		}
	}
	if len(found) == 0 {
		return nil
	}
	paths := make([]string, 0, len(found))
	for path := range found {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	details := make([]string, 0, maxObstructionDetails+1)
	for i, path := range paths {
		if i == maxObstructionDetails {
			details = append(details, fmt.Sprintf("… and %d more", len(paths)-i))
			break
		}
		details = append(details, path)
	}
	noun := "files"
	if len(paths) == 1 {
		noun = "file"
	}
	return &clierr.Error{Code: clierr.IgnoredFilesInTheWay,
		Message: fmt.Sprintf("%s would overwrite %d ignored %s in %s", operation, len(paths), noun, branchLabel(project, branch)),
		Details: details,
		Data:    map[string]any{"paths": details[:min(len(paths), maxObstructionDetails)], "paths_omitted": max(0, len(paths)-maxObstructionDetails), "workspace": strings.TrimSuffix(workspace, string(filepath.Separator))},
		Hints: []clierr.Hint{clierr.Say("These files are ignored, so clade never saves or replaces them. Move or delete them, then run the command again."),
			clierr.Say("Workspace: " + strings.TrimSuffix(workspace, string(filepath.Separator)))}}
}
