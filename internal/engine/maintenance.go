package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

type MaintainResult struct {
	Full                     bool
	Before, After            git.ObjectStats
	TrashRemoved, TmpRemoved int
	// SnapshotsRemoved counts change-feed snapshots unused for seven days or
	// evicted to keep the folder under its size cap; SnapshotBytesRemoved is
	// their size on disk.
	SnapshotsRemoved     int
	SnapshotBytesRemoved int64
	// RolloutsRemoved counts rollout records older than 90 days (spec 22).
	RolloutsRemoved int
	// LineageRefreshed counts lineage cache files written (spec 20).
	LineageRefreshed int
	Duration         time.Duration
}

// Maintain takes only the maintenance lock, never waits, and passes ownership
// to its git children so a killed parent cannot start overlapping repacks.
func (s *Store) Maintain(ctx context.Context, full bool) (MaintainResult, error) {
	return s.maintain(ctx, full, true)
}

// maintain does what clade maintain does. The automatic run after a write
// skips the lineage caches (spec 20): it exists to repack, and must stay cheap.
func (s *Store) maintain(ctx context.Context, full, lineage bool) (MaintainResult, error) {
	started := time.Now()
	locks, err := lock.AcquireAll(ctx, 0, lock.Request{Path: lock.MaintenancePath(s.Root), Mode: lock.Exclusive})
	if err != nil {
		return MaintainResult{}, err
	}
	defer locks.Release()
	ctx = locks.Context(ctx)
	result := MaintainResult{Full: full}
	result.Before, err = s.Executor().ObjectStats(ctx)
	if err != nil {
		return MaintainResult{}, err
	}
	if err := s.Executor().Maintain(ctx, full); err != nil {
		return MaintainResult{}, err
	}
	// Use one cutoff for the whole run. A directory is eligible only if every
	// descendant is old too; an old scratch directory may still be in use.
	result.TrashRemoved, err = s.removeOldEntries(ctx, "trash", started.Add(-7*24*time.Hour))
	if err != nil {
		return MaintainResult{}, err
	}
	result.TmpRemoved, err = s.removeOldEntries(ctx, "tmp", started.Add(-24*time.Hour))
	if err != nil {
		return MaintainResult{}, err
	}
	pruned, err := s.pruneSnapshots(ctx, started.Add(-SnapshotMaxAge), s.tuning().capBytes, nil)
	if err != nil {
		return MaintainResult{}, err
	}
	result.SnapshotsRemoved, result.SnapshotBytesRemoved = pruned.Removed, pruned.Bytes
	result.RolloutsRemoved, err = s.removeOldRollouts(ctx, started.Add(-RolloutRecordMaxAge))
	if err != nil {
		return MaintainResult{}, err
	}
	if lineage {
		result.LineageRefreshed, err = s.refreshLineage(ctx)
		if err != nil {
			return MaintainResult{}, err
		}
	}
	result.After, err = s.Executor().ObjectStats(ctx)
	result.Duration = time.Since(started)
	return result, err
}

func (s *Store) removeOldEntries(ctx context.Context, name string, cutoff time.Time) (int, error) {
	dir := filepath.Join(s.Root, ".store", name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, storeIOError("read cleanup directory", dir, err)
	}
	removed := 0
	for _, entry := range entries {
		if name == "tmp" && entry.Name() == "git-version" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		old := true
		err := filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.ModTime().Before(cutoff) {
				old = false
				return fs.SkipAll
			}
			return nil
		})
		if errors.Is(err, os.ErrNotExist) {
			continue // A concurrent command finished cleaning its own scratch.
		}
		if err != nil {
			return removed, storeIOError("inspect cleanup entry", path, err)
		}
		if old {
			if err := os.RemoveAll(path); err != nil {
				return removed, storeIOError("remove old entry", path, err)
			}
			removed++
		}
	}
	return removed, nil
}

// autoPackLimit is git's gc.autoPackLimit default: more packs than this make a
// repack due, however few loose objects there are. Pushes through git (spec 30)
// each leave one pack when they are large, and every git command pays for each
// pack it has to search.
const autoPackLimit = 50

// AutoMaintain returns at most one note; its caller must have released every
// command lock and must preserve the already successful command's exit code.
// Sampling one fanout directory and counting the pack files avoids both a git
// process and an object walk.
func (s *Store) AutoMaintain(ctx context.Context) string {
	if os.Getenv("CLADE_AUTO_MAINTAIN") == "0" {
		return ""
	}
	due, err := s.autoMaintainDue()
	if err != nil {
		return "automatic maintenance check failed: " + clierr.From(err).Error()
	}
	if !due {
		return ""
	}
	result, err := s.maintain(ctx, false, false)
	if err != nil {
		if clierr.From(err).Code == clierr.Locked {
			return ""
		}
		return "automatic maintenance failed: " + clierr.From(err).Error()
	}
	return fmt.Sprintf("automatic maintenance ran (default): %d loose objects, %d packs; took %s", result.After.Loose, result.After.Packs, result.Duration.Round(100*time.Millisecond))
}

// autoMaintainDue is true when the store has about as many loose objects as
// git's gc.auto (estimated from one fanout directory) or more packs than
// autoPackLimit.
func (s *Store) autoMaintainDue() (bool, error) {
	packs, err := os.ReadDir(filepath.Join(s.GitDir, "objects", "pack"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, storeIOError("count packs", s.GitDir, err)
	}
	packLimit := autoPackLimit
	if s.autoPackLimit != nil {
		packLimit = *s.autoPackLimit
	}
	count := 0
	for _, entry := range packs {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".pack") {
			count++
		}
	}
	if count > packLimit {
		return true, nil
	}
	entries, err := os.ReadDir(filepath.Join(s.GitDir, "objects", "17"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, storeIOError("sample loose objects", s.GitDir, err)
	}
	threshold := 6700
	if s.autoMaintainThreshold != nil {
		threshold = *s.autoMaintainThreshold
	}
	loose := 0
	for _, entry := range entries {
		if !entry.IsDir() && (len(entry.Name()) == 38 || len(entry.Name()) == 62) && isHex(entry.Name()) {
			loose++
		}
	}
	return loose*256 > threshold, nil
}

func isHex(value string) bool {
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
