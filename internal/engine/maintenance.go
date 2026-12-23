package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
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
	// Notes name what couldn't be cleaned up; the rest of the run still happens.
	Notes    []string
	Duration time.Duration
}

// Maintain tries the maintenance lock once and passes ownership to its Git
// children so a killed parent cannot start overlapping repacks.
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
	// Before anything is deleted: with a config that can't be read, nothing is.
	config, err := s.Config(ctx)
	if err != nil {
		return MaintainResult{}, err
	}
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
	result.TrashRemoved, err = s.removeOldEntries(ctx, "trash", trashCutoff(started, config.TrashKeepDays), &result.Notes)
	if err != nil {
		return MaintainResult{}, err
	}
	result.TmpRemoved, err = s.removeOldEntries(ctx, "tmp", started.Add(-24*time.Hour), &result.Notes)
	if err != nil {
		return MaintainResult{}, err
	}
	pruned, err := s.pruneSnapshots(ctx, started.Add(-SnapshotMaxAge), s.tuning().capBytes)
	if err != nil {
		return MaintainResult{}, err
	}
	result.SnapshotsRemoved, result.SnapshotBytesRemoved = pruned.Removed, pruned.Bytes
	result.Notes = append(result.Notes, pruned.Notes...)
	result.RolloutsRemoved, err = s.removeOldRollouts(ctx, started.Add(-RolloutRecordMaxAge), &result.Notes)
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

// trashCutoff is the time before which a whole trash entry must have changed
// last to be removed.
func trashCutoff(now time.Time, keepDays int64) time.Time {
	const day = 24 * time.Hour
	switch {
	case keepDays == 0:
		// Everything goes, also what holds a file dated in the future.
		return now.AddDate(1000, 0, 0)
	case keepDays > int64(math.MaxInt64/day):
		return time.Time{}
	}
	return now.Add(-time.Duration(keepDays) * day)
}

// removeOldEntries removes the entries of .store/<name> in which everything is
// older than cutoff. One that can't be inspected or removed gets a note and
// stays, so that it never stops the rest of the cleanup.
func (s *Store) removeOldEntries(ctx context.Context, name string, cutoff time.Time, notes *[]string) (int, error) {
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
		old, newest, err := entryAge(ctx, path, cutoff)
		if old && errors.Is(err, fs.ErrPermission) {
			// Part of it is out of sight, so its age is unknown. Open the
			// folders and look again. A recent entry gets its modes back.
			restore := openFolders(ctx, path)
			old, newest, err = entryAge(ctx, path, cutoff)
			if !old || err != nil {
				restore()
			}
			if !old && err == nil && ctx.Err() == nil {
				*notes = append(*notes, "kept "+path+": a folder in it couldn't be read, and it holds something recent")
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if errors.Is(err, os.ErrNotExist) {
			continue // A concurrent command finished cleaning its own scratch.
		}
		if err != nil {
			*notes = append(*notes, fmt.Sprintf("kept %s: could not inspect it: %v", path, err))
			continue
		}
		if !old {
			continue
		}
		release, free := claimTrash(path)
		if !free {
			continue // A delete or undelete is using it.
		}
		err = s.removeEntry(ctx, path)
		release()
		if err != nil {
			if ctx.Err() != nil {
				return removed, ctx.Err()
			}
			keepAge(path, newest)
			*notes = append(*notes, fmt.Sprintf("could not remove %s: %v", path, err))
			continue
		}
		removed++
	}
	return removed, nil
}

// entryAge reports whether everything in path, itself included, was last
// changed before cutoff, and the newest of those times. Links aren't followed.
// A folder that can't be read doesn't end the walk: old then speaks only for
// what could be seen, and err says what couldn't.
func entryAge(ctx context.Context, path string, cutoff time.Time) (old bool, newest time.Time, err error) {
	old = true
	var hidden error
	err = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var info fs.FileInfo
		if err == nil {
			info, err = entry.Info()
		}
		if errors.Is(err, fs.ErrPermission) {
			if hidden == nil {
				hidden = err
			}
			return nil
		}
		if err != nil {
			return err
		}
		if !info.ModTime().Before(cutoff) {
			old = false
			return fs.SkipAll
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	if err == nil && old {
		err = hidden
	}
	return old, newest, err
}

// removeEntry removes an entry that is old enough to go. Read-only folders,
// such as Go's module cache, refuse that until their owner may write in them.
func (s *Store) removeEntry(ctx context.Context, path string) error {
	remove := os.RemoveAll
	if s.removeAll != nil {
		remove = s.removeAll
	}
	err := remove(path)
	if errors.Is(err, fs.ErrPermission) {
		openFolders(ctx, path)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = remove(path)
	}
	return err
}

// openFolders gives the owner read, write and search permission on every real
// folder in path, path included, and returns a function that puts the old modes
// back. It does what it can; the caller finds out what is still shut.
//
// Chmod follows links, so only what is a folder itself is changed. WalkDir
// doesn't go through links either, which keeps all of this inside path.
func openFolders(ctx context.Context, path string) (restore func()) {
	type folder struct {
		path string
		mode fs.FileMode
	}
	var changed []folder
	// A folder is visited before it is read, so opening it here lets the walk in.
	_ = filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || !entry.IsDir() {
			return nil
		}
		info, err := os.Lstat(path)
		if err == nil && info.IsDir() && info.Mode().Perm()&0o700 != 0o700 && os.Chmod(path, info.Mode()|0o700) == nil {
			changed = append(changed, folder{path, info.Mode()})
		}
		return nil
	})
	return func() {
		// Deepest first: a parent's old mode may shut its children in.
		for i := len(changed) - 1; i >= 0; i-- {
			_ = os.Chmod(changed[i].path, changed[i].mode)
		}
	}
}

// keepAge dates the folders left of a partly removed entry back. Removing files
// made them look recent, so later runs would pass over the entry in silence
// instead of trying again.
func keepAge(path string, newest time.Time) {
	_ = filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chtimes(path, newest, newest)
		}
		return nil
	})
}

// autoPackLimit is git's gc.autoPackLimit default: more packs than this make a
// repack due, however few loose objects there are. Pushes through git (spec 30)
// each leave one pack when they are large, and every git command pays for each
// pack it has to search.
const autoPackLimit = 50

// AutoMaintain returns at most one note, on one line; its caller must have released every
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
	note := fmt.Sprintf("automatic maintenance ran (default): %d loose objects, %d packs; took %s", result.After.Loose, result.After.Packs, result.Duration.Round(100*time.Millisecond))
	if len(result.Notes) > 0 {
		// Only the count: the list would follow every write that runs this.
		note += fmt.Sprintf("; cleanup problems: %d, details: clade maintain", len(result.Notes))
	}
	return note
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
