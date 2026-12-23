package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Permission tests mean nothing to root, which may read and delete anything.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root: folder permissions don't stop anything")
	}
}

// lockDown sets a mode and puts owner access back before the temp store goes.
func lockDown(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
}

// setAge sets every file and folder under path, but no link, to that long ago.
func setAge(t *testing.T, path string, by time.Duration) {
	t.Helper()
	stamp := time.Now().Add(-by)
	if err := filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Type()&fs.ModeSymlink != 0 {
			return err
		}
		return os.Chtimes(path, stamp, stamp)
	}); err != nil {
		t.Fatal(err)
	}
}

const expired = 8 * 24 * time.Hour

func wantGone(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should be gone: %v", path, err)
		}
	}
}

func wantMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != mode {
		t.Errorf("%s: mode = %v, %v; want %o", path, info, err, mode)
	}
}

func wantNote(t *testing.T, notes []string, parts ...string) {
	t.Helper()
	for _, note := range notes {
		found := true
		for _, part := range parts {
			found = found && strings.Contains(note, part)
		}
		if found {
			return
		}
	}
	t.Errorf("no note with %q in %q", parts, notes)
}

func TestMaintainRemovesProtectedOldEntries(t *testing.T) {
	skipAsRoot(t)
	t.Parallel()
	// 0555 is Go's module cache; the others can't even be looked into.
	for _, mode := range []os.FileMode{0o555, 0o500, 0o300, 0o600, 0o400, 0} {
		t.Run(mode.String(), func(t *testing.T) {
			s := projectStore(t)
			var entries []string
			for _, dir := range []string{"trash", "tmp"} {
				entry := filepath.Join(s.Root, ".store", dir, "old")
				inner := filepath.Join(entry, "mod", "pkg")
				putFile(t, filepath.Join(inner, "deep", "file.go"), "package x\n")
				putFile(t, filepath.Join(inner, "file.go"), "package x\n")
				setAge(t, entry, expired)
				for _, path := range []string{filepath.Join(inner, "deep"), inner, filepath.Dir(inner)} {
					lockDown(t, path, mode)
				}
				entries = append(entries, entry)
			}
			result, err := s.Maintain(context.Background(), false)
			if err != nil || result.TrashRemoved != 1 || result.TmpRemoved != 1 || len(result.Notes) != 0 {
				t.Fatalf("maintain = %+v, %v", result, err)
			}
			wantGone(t, entries...)
		})
	}
}

func TestMaintainLeavesRecentProtectedEntries(t *testing.T) {
	skipAsRoot(t)
	t.Parallel()
	s := projectStore(t)
	trash := filepath.Join(s.Root, ".store", "trash")

	// Not old, and everything can be seen.
	recent := filepath.Join(trash, "recent")
	putFile(t, filepath.Join(recent, "pkg", "file"), "keep\n")
	setAge(t, recent, 48*time.Hour)
	lockDown(t, filepath.Join(recent, "pkg"), 0o555)

	// Something recent is in plain sight next to the unreadable folder.
	visible := filepath.Join(trash, "visible")
	putFile(t, filepath.Join(visible, "shut", "file"), "keep\n")
	putFile(t, filepath.Join(visible, "z-new"), "keep\n")
	setAge(t, filepath.Join(visible, "shut"), expired)
	lockDown(t, filepath.Join(visible, "shut"), 0)

	// Everything in sight is old; the recent file is inside the unreadable folder.
	hidden := filepath.Join(trash, "hidden")
	putFile(t, filepath.Join(hidden, "shut", "deeper", "new"), "keep\n")
	for _, path := range []string{hidden, filepath.Join(hidden, "shut"), filepath.Join(hidden, "shut", "deeper")} {
		stamp := time.Now().Add(-expired)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	lockDown(t, filepath.Join(hidden, "shut", "deeper"), 0o100)
	lockDown(t, filepath.Join(hidden, "shut"), 0)

	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.TrashRemoved != 0 {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
	wantMode(t, filepath.Join(recent, "pkg"), 0o555)
	wantMode(t, filepath.Join(visible, "shut"), 0)
	wantMode(t, filepath.Join(hidden, "shut"), 0)
	if len(result.Notes) != 1 {
		t.Errorf("notes = %q, want one for hidden", result.Notes)
	}
	wantNote(t, result.Notes, hidden)
	lockDown(t, filepath.Join(hidden, "shut"), 0o700)
	wantMode(t, filepath.Join(hidden, "shut", "deeper"), 0o100)
}

func TestMaintainCarriesOnPastStuckEntry(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "apps/one", map[string]string{"file": "one\n"})
	if err := os.RemoveAll(filepath.Join(s.Root, ".store", "lineage")); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(s.Root, ".store", "trash", "a-stuck")
	later := filepath.Join(s.Root, ".store", "trash", "b-old")
	tmp := filepath.Join(s.Root, ".store", "tmp", "old")
	for _, entry := range []string{stuck, later, tmp} {
		putFile(t, filepath.Join(entry, "sub", "gone"), "x\n")
		putFile(t, filepath.Join(entry, "sub", "held"), "x\n")
		setAge(t, entry, expired)
	}
	snapshot := filepath.Join(s.Root, ".store", "changes", strings.Repeat("a", 64)+snapshotSuffix)
	putFile(t, snapshot, "x")
	setAge(t, snapshot, expired)
	record := filepath.Join(s.rolloutsDir(), "apps", "one", "1.json")
	putFile(t, record, "{}\n")
	// Stands in for a file nobody here may delete: the rest of the entry goes,
	// which changes its folders' times.
	s.removeAll = func(path string) error {
		if path != stuck {
			return os.RemoveAll(path)
		}
		_ = os.Remove(filepath.Join(path, "sub", "gone"))
		return &fs.PathError{Op: "unlinkat", Path: filepath.Join(path, "sub", "held"), Err: syscall.EPERM}
	}
	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.TrashRemoved != 1 || result.TmpRemoved != 1 || result.SnapshotsRemoved != 1 || result.RolloutsRemoved != 1 || result.LineageRefreshed != 1 {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
	wantGone(t, later, tmp, snapshot, record)
	if len(result.Notes) != 1 {
		t.Errorf("notes = %q", result.Notes)
	}
	wantNote(t, result.Notes, stuck, "operation not permitted", "held")
	// A partly removed entry is still old: the next run tries it and says so again.
	result, err = s.Maintain(context.Background(), false)
	if err != nil || result.TrashRemoved != 0 {
		t.Fatalf("second maintain = %+v, %v", result, err)
	}
	wantNote(t, result.Notes, stuck)
}

func TestMaintainDoesNotFollowLinksInEntries(t *testing.T) {
	skipAsRoot(t)
	t.Parallel()
	s := projectStore(t)
	outside := t.TempDir()
	kept := filepath.Join(outside, "dir", "file")
	putFile(t, kept, "keep\n")
	if err := os.Chmod(kept, 0o400); err != nil {
		t.Fatal(err)
	}
	lockDown(t, filepath.Dir(kept), 0o555)
	// One entry needs its folders opened to be looked into, one to be removed.
	for name, mode := range map[string]os.FileMode{"look": 0, "remove": 0o555} {
		entry := filepath.Join(s.Root, ".store", "trash", name)
		inner := filepath.Join(entry, "inner")
		putFile(t, filepath.Join(inner, "file"), "x\n")
		for link, target := range map[string]string{
			filepath.Join(entry, "to-dir"): filepath.Dir(kept), filepath.Join(entry, "to-file"): kept,
			filepath.Join(inner, "to-dir"): filepath.Dir(kept), filepath.Join(inner, "to-parent"): outside,
		} {
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
		}
		// A link's own time can't be set here, so run the cutoff past it instead.
		lockDown(t, inner, mode)
	}
	var notes []string
	removed, err := s.removeOldEntries(context.Background(), "trash", time.Now().Add(time.Hour), &notes)
	if err != nil || removed != 2 || len(notes) != 0 {
		t.Fatalf("removed %d, %q, %v", removed, notes, err)
	}
	wantMode(t, filepath.Dir(kept), 0o555)
	wantMode(t, kept, 0o400)
	if got, err := os.ReadFile(kept); err != nil || string(got) != "keep\n" {
		t.Fatalf("file outside: %q, %v", got, err)
	}
}

func TestMaintainCleanupCancellation(t *testing.T) {
	skipAsRoot(t)
	t.Parallel()
	s := projectStore(t)
	entry := filepath.Join(s.Root, ".store", "trash", "old")
	putFile(t, filepath.Join(entry, "sub", "file"), "x\n")
	lockDown(t, filepath.Join(entry, "sub"), 0o555)
	cutoff := time.Now().Add(time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var notes []string
	removed, err := s.removeOldEntries(ctx, "trash", cutoff, &notes)
	if !errors.Is(err, context.Canceled) || removed != 0 || len(notes) != 0 {
		t.Fatalf("cancelled before: %d, %q, %v", removed, notes, err)
	}
	wantMode(t, filepath.Join(entry, "sub"), 0o555)

	// Cancelled between the refused delete and the retry.
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	s.removeAll = func(path string) error {
		calls++
		cancel()
		return &fs.PathError{Op: "unlinkat", Path: path, Err: syscall.EACCES}
	}
	removed, err = s.removeOldEntries(ctx, "trash", cutoff, &notes)
	if !errors.Is(err, context.Canceled) || removed != 0 || len(notes) != 0 || calls != 1 {
		t.Fatalf("cancelled during: %d calls, %d, %q, %v", calls, removed, notes, err)
	}
}

func TestMaintainCarriesOnPastStuckRecords(t *testing.T) {
	skipAsRoot(t)
	t.Parallel()
	s := projectStore(t)
	changes := filepath.Join(s.Root, ".store", "changes")
	snapshot := filepath.Join(changes, strings.Repeat("a", 64)+snapshotSuffix)
	putFile(t, snapshot, "x")
	setAge(t, snapshot, expired)
	lockDown(t, changes, 0o555)
	stuck := filepath.Join(s.rolloutsDir(), "apps", "a", "1.json")
	shut := filepath.Join(s.rolloutsDir(), "apps", "b", "1.json")
	record := filepath.Join(s.rolloutsDir(), "apps", "c", "1.json")
	for _, path := range []string{stuck, shut, record} {
		putFile(t, path, "{}\n")
	}
	lockDown(t, filepath.Dir(stuck), 0o555)
	lockDown(t, filepath.Dir(shut), 0)
	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.RolloutsRemoved != 1 || result.SnapshotsRemoved != 0 || result.SnapshotBytesRemoved != 0 || len(result.Notes) != 3 {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
	wantGone(t, record)
	for _, path := range []string{snapshot, stuck, filepath.Dir(shut)} {
		wantNote(t, result.Notes, path, "permission denied")
	}
}

func TestMaintainRemovesUnreadableSnapshot(t *testing.T) {
	skipAsRoot(t)
	t.Parallel()
	s := projectStore(t)
	snapshot := filepath.Join(s.Root, ".store", "changes", strings.Repeat("b", 64)+snapshotSuffix)
	putFile(t, snapshot, "x")
	setAge(t, snapshot, expired)
	lockDown(t, snapshot, 0)
	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.SnapshotsRemoved != 1 || len(result.Notes) != 0 {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
}

func TestAutoMaintainKeepsCleanupProblemsToOneLine(t *testing.T) {
	s := projectStore(t)
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	threshold := 0
	s.autoMaintainThreshold = &threshold
	seedSampledBlob(t, s)
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(s.Root, ".store", "trash", name)
		putFile(t, filepath.Join(path, "file"), "x\n")
		setAge(t, path, expired)
	}
	s.removeAll = func(path string) error { return &fs.PathError{Op: "unlinkat", Path: path, Err: syscall.EPERM} }
	note := s.AutoMaintain(context.Background())
	if !strings.HasPrefix(note, "automatic maintenance ran") || !strings.HasSuffix(note, "; cleanup problems: 3, details: clade maintain") || strings.Contains(note, "\n") || strings.Contains(note, s.Root) {
		t.Fatalf("note = %q", note)
	}
}
