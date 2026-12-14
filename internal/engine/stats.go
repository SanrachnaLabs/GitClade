package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// StoreStats sizes the store for capacity planning (02, clade stats).
type StoreStats struct {
	Projects, Branches               int
	DeletedProjects, DeletedBranches int
	// MergesInProgress counts merge state files, so a stale one counts too.
	MergesInProgress int
	Objects          git.ObjectStats
	// Workspace figures are the tracked files at every branch head: what the
	// workspaces hold, not counting ignored files such as node_modules.
	WorkspaceFiles, WorkspaceBytes int64
	TrashEntries                   int
	TrashBytes                     int64
	Notes                          []string
}

// Loose objects above which maintenance is worth running; the same threshold
// as automatic maintenance.
const looseObjectsAdvice = 6700

// packsAdvice is the pack count above which maintain --full is worth running.
const packsAdvice = 50

// statsWorkers bounds the git processes sizing branch heads at once.
const statsWorkers = 8

// Stats takes no lock. Figures read while writers run are a snapshot taken
// over a short time, not one instant.
func (s *Store) Stats(ctx context.Context) (StoreStats, error) {
	var stats StoreStats
	branches, err := s.Executor().AllBranches(ctx)
	if err != nil {
		return StoreStats{}, err
	}
	stats.Branches = len(branches)
	for _, b := range branches {
		if b.Branch == MainBranch {
			stats.Projects++
		}
	}
	if stats.DeletedBranches, stats.DeletedProjects, err = s.Executor().DeletedCounts(ctx); err != nil {
		return StoreStats{}, err
	}
	if stats.Objects, err = s.Executor().ObjectStats(ctx); err != nil {
		return StoreStats{}, err
	}
	if stats.WorkspaceFiles, stats.WorkspaceBytes, err = s.workspaceSizes(ctx, branches); err != nil {
		return StoreStats{}, err
	}
	merges := filepath.Join(s.Root, ".store", "merges")
	err = filepath.WalkDir(merges, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") && !strings.HasPrefix(entry.Name(), ".") {
			stats.MergesInProgress++
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return StoreStats{}, storeIOError("count merge states", merges, err)
	}
	trash := filepath.Join(s.Root, ".store", "trash")
	entries, err := os.ReadDir(trash)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return StoreStats{}, storeIOError("read trash", trash, err)
	}
	stats.TrashEntries = len(entries)
	err = filepath.WalkDir(trash, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil // removed by a concurrent maintain
			}
			return err
		}
		if entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				stats.TrashBytes += info.Size()
			}
		}
		return ctx.Err()
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return StoreStats{}, storeIOError("size trash", trash, err)
	}
	if stats.Objects.Loose > looseObjectsAdvice {
		stats.Notes = append(stats.Notes, "many loose objects; pack them with: clade maintain")
	}
	if stats.Objects.Packs > packsAdvice {
		stats.Notes = append(stats.Notes, "many packs; combine them with: clade maintain --full")
	}
	return stats, nil
}

// workspaceSizes sums TreeSize over branch heads, sizing each distinct head
// once, with a bounded number of git processes.
func (s *Store) workspaceSizes(ctx context.Context, branches []git.ProjectBranch) (files, bytes int64, err error) {
	count := map[string]int64{}
	for _, b := range branches {
		count[b.Head]++
	}
	heads := make(chan string)
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for i := 0; i < statsWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for head := range heads {
				f, b, err := s.Executor().TreeSize(ctx, head)
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = err
					cancel()
				}
				files += f * count[head]
				bytes += b * count[head]
				mu.Unlock()
			}
		}()
	}
	for head := range count {
		if ctx.Err() != nil {
			break
		}
		heads <- head
	}
	close(heads)
	wg.Wait()
	if firstErr != nil {
		return 0, 0, firstErr
	}
	return files, bytes, ctx.Err()
}
