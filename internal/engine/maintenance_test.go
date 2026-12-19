package engine

import (
	"context"
	"crypto/sha1"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestMaintainPreservesHistoryAndRecovery(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			s := projectStore(t)
			ctx, opts := context.Background(), projectOptions()
			type savedProject struct {
				project string
				files   map[string]string
				heads   []string
			}
			var saved []savedProject
			for p := 0; p < 3; p++ {
				files := map[string]string{}
				for f := 0; f < 16; f++ {
					files[fmt.Sprintf("file-%02d", f)] = fmt.Sprintf("project %d file %d\n", p, f) + strings.Repeat("export const task = 'shared TodoMVC content';\n", 200)
				}
				project := createProject(t, s, fmt.Sprintf("apps/p-%d", p), files)
				putFile(t, filepath.Join(project.Workspace, "file-00"), "updated\n")
				commit, err := s.Commit(ctx, opts, project.Project, CommitOptions{Message: "Update"})
				if err != nil {
					t.Fatal(err)
				}
				files["file-00"] = "updated\n"
				saved = append(saved, savedProject{project.Project, files, []string{commit.Head, project.Head}})
			}
			putFile(t, filepath.Join(s.WorkspacePath(saved[0].project), "discarded"), "recover this discarded file\n")
			restored, err := s.Restore(ctx, opts, saved[0].project, RestoreOptions{Revision: "HEAD", Discard: true})
			if err != nil || restored.DiscardedTree == "" {
				t.Fatalf("discard: %+v, %v", restored, err)
			}
			deleted := createProject(t, s, "apps/deleted", map[string]string{"gone": "deleted history\n"})
			putFile(t, filepath.Join(deleted.Workspace, "gone"), "uncommitted tombstone content\n")
			tombstone, err := s.Delete(ctx, opts, deleted.Project, DeleteOptions{Confirm: deleted.Project})
			if err != nil {
				t.Fatal(err)
			}
			if full {
				// Geometric repack packs unreachable trees too. A subsequent full
				// repack must retain them rather than deleting their old pack.
				if _, err := s.Maintain(ctx, false); err != nil {
					t.Fatal(err)
				}
				for f := 0; f < 40; f++ {
					name := fmt.Sprintf("extra-%02d", f)
					content := fmt.Sprintf("extra %d\n", f) + strings.Repeat("shared contents for delta compression\n", 200)
					putFile(t, filepath.Join(s.WorkspacePath(saved[0].project), name), content)
					saved[0].files[name] = content
				}
				commit, err := s.Commit(ctx, opts, saved[0].project, CommitOptions{Message: "More loose objects"})
				if err != nil {
					t.Fatal(err)
				}
				saved[0].heads = append([]string{commit.Head}, saved[0].heads...)
			}
			result, err := s.Maintain(ctx, full)
			if err != nil {
				t.Fatal(err, clierr.From(err).Details)
			}
			if result.Before.Loose < 40 || result.After.Loose != 0 || result.After.Packs == 0 || result.After.Bytes >= result.Before.Bytes || result.Duration <= 0 || result.Full != full {
				t.Fatalf("maintenance did not shrink loose store: %+v", result)
			}
			for _, p := range saved {
				page, err := s.Log(ctx, p.project, LogOptions{Revision: "HEAD", Limit: 20, Stat: true})
				if err != nil || len(page.Entries) != len(p.heads) {
					t.Fatalf("history %s: %+v, %v", p.project, page, err)
				}
				for i, head := range p.heads {
					if page.Entries[i].Commit.SHA != head {
						t.Fatalf("history changed for %s", p.project)
					}
				}
				for path, content := range p.files {
					got, err := s.Cat(ctx, p.project, path, CatOptions{Revision: "HEAD", MaxBytes: 100000})
					if err != nil || string(got.Data) != content {
						t.Fatalf("file %s/%s changed: %v", p.project, path, err)
					}
				}
			}
			if got := runGit(t, s.Executor(), "show", restored.DiscardedTree+":discarded"); got != "recover this discarded file" {
				t.Fatalf("discarded tree lost: %q", got)
			}
			if got := runGit(t, s.Executor(), "show", tombstone.Ref+":gone"); got != "uncommitted tombstone content" {
				t.Fatalf("tombstone lost: %q", got)
			}
			// pack-refs --all must actually compact this reftable store.
			tables, err := os.ReadFile(filepath.Join(s.GitDir, "reftable", "tables.list"))
			if err != nil || len(strings.Fields(string(tables))) != 1 {
				t.Fatalf("reftable not compacted: %q, %v", tables, err)
			}
			runGit(t, s.Executor(), "fsck", "--strict")
		})
	}
}

func TestMaintainCleanup(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	old := time.Now().Add(-8 * 24 * time.Hour)
	for _, dir := range []string{"trash", "tmp"} {
		for _, name := range []string{"old", "new", "old-with-new-child", "old-link", "two-days-old"} {
			path := filepath.Join(s.Root, ".store", dir, name)
			if name == "old-link" {
				if err := os.Symlink(s.Root, path); err != nil {
					t.Fatal(err)
				}
				continue // New symlinks must remain, without following them.
			}
			putFile(t, filepath.Join(path, "file"), "keep\n")
			stamp := old
			if name == "two-days-old" {
				stamp = time.Now().Add(-48 * time.Hour)
			}
			if name == "old" || name == "two-days-old" {
				if err := os.Chtimes(filepath.Join(path, "file"), stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			if name != "new" {
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	cache := filepath.Join(s.Root, ".store", "tmp", "git-version")
	putFile(t, cache, "cache kept even when old\n")
	if err := os.Chtimes(cache, old, old); err != nil {
		t.Fatal(err)
	}
	result, err := s.Maintain(context.Background(), false)
	if err != nil || result.TrashRemoved != 1 || result.TmpRemoved != 2 {
		t.Fatalf("cleanup = %+v, %v", result, err)
	}
	for _, dir := range []string{"trash", "tmp"} {
		for _, name := range []string{"old", "new", "old-with-new-child", "old-link", "two-days-old"} {
			_, err := os.Lstat(filepath.Join(s.Root, ".store", dir, name))
			removed := name == "old" || name == "two-days-old" && dir == "tmp"
			if (removed && !os.IsNotExist(err)) || (!removed && err != nil) {
				t.Fatalf("%s/%s: %v", dir, name, err)
			}
		}
	}
	if got, err := os.ReadFile(cache); err != nil || string(got) != "cache kept even when old\n" {
		t.Fatalf("version cache removed: %q, %v", got, err)
	}
}

func TestFullMaintainRetainsRecentTreeAndItsOldBlobs(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/recovery", map[string]string{"tracked": "keep\n"})
	putFile(t, filepath.Join(p.Workspace, "discarded"), "old blob needed by a young tree\n")
	restored, err := s.Restore(ctx, projectOptions(), p.Project, RestoreOptions{Revision: "HEAD", Discard: true})
	if err != nil {
		t.Fatal(err)
	}
	needed := runGit(t, s.Executor(), "rev-parse", restored.DiscardedTree+":discarded")
	out, err := s.Executor().Run(ctx, []string{"hash-object", "-w", "--stdin"}, git.RunOptions{Stdin: strings.NewReader("expired orphan\n")})
	if err != nil {
		t.Fatal(err)
	}
	orphan := strings.TrimSpace(string(out))
	old := time.Now().Add(-21 * 24 * time.Hour)
	for _, sha := range []string{needed, orphan} {
		if err := os.Chtimes(filepath.Join(s.GitDir, "objects", sha[:2], sha[2:]), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Maintain(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, s.Executor(), "show", restored.DiscardedTree+":discarded"); got != "old blob needed by a young tree" {
		t.Fatalf("lost dependency of recent tree: %q", got)
	}
	if _, err := s.Executor().Run(ctx, []string{"cat-file", "-e", orphan}, git.RunOptions{ReadOnly: true}); err == nil {
		t.Fatal("expired orphan was not pruned")
	}
	runGit(t, s.Executor(), "fsck", "--strict")
}

func TestMaintainRetriesReftableContention(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/contention", nil)
	var refs strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&refs, "create refs/clade/deleted/apps/p-%d/_b/main/1 %s\n", i, p.Head)
	}
	if _, err := s.Executor().Run(context.Background(), []string{"update-ref", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(refs.String())}); err != nil {
		t.Fatal(err)
	}
	runGit(t, s.Executor(), "update-ref", "refs/clade/deleted/apps/last/_b/main/1", p.Head)
	tables, err := os.ReadFile(filepath.Join(s.GitDir, "reftable", "tables.list"))
	if err != nil || len(strings.Fields(string(tables))) < 2 {
		t.Fatalf("fixture needs multiple tables: %q, %v", tables, err)
	}
	lockPath := filepath.Join(s.GitDir, "reftable", "tables.list.lock")
	defer os.Remove(lockPath)
	attempts := 0
	ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
		if args[0] != "pack-refs" {
			return
		}
		attempts++
		if attempts == 1 {
			if err := os.WriteFile(lockPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
		} else if attempts == 2 {
			if err := os.Remove(lockPath); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := s.Maintain(ctx, false); err != nil || attempts != 2 {
		t.Fatalf("compaction retry = %d attempts, %v", attempts, err)
	}
	runGit(t, s.Executor(), "fsck", "--strict")
}

func TestMaintainNeverWaitsOrTakesProjectLocks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	held, err := s.creationLocks(ctx, projectOptions(), "apps/project")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	observed := git.WithInvocationObserver(ctx, func(args []string) {
		if args[0] == "repack" {
			close(entered)
			<-release
		}
	})
	done := make(chan error, 1)
	go func() { _, err := s.Maintain(observed, false); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("maintenance tried to take a command lock")
	}
	started := time.Now()
	_, err = s.Maintain(ctx, true)
	wantCode(t, err, clierr.Locked)
	if time.Since(started) > 500*time.Millisecond {
		t.Fatal("second maintenance waited")
	}
	once.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAutoMaintain(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	threshold := 0
	s.autoMaintainThreshold = &threshold
	// Write a real blob whose hash lands in Git's sampled fanout directory.
	// Generate candidates in Go, then persist just the matching blob via git.
	seedSampledBlob(t, s)
	t.Setenv("CLADE_AUTO_MAINTAIN", "0")
	calls := 0
	observed := git.WithInvocationObserver(ctx, func([]string) { calls++ })
	if note := s.AutoMaintain(observed); note != "" || calls != 0 {
		t.Fatalf("disabled: %q, %d git calls", note, calls)
	}
	t.Setenv("CLADE_AUTO_MAINTAIN", "1")
	threshold = 256 // Equal to the estimate does not trigger.
	if note := s.AutoMaintain(observed); note != "" || calls != 0 {
		t.Fatalf("at threshold: %q, %d git calls", note, calls)
	}
	threshold = 0
	held, err := lock.Acquire(ctx, lock.MaintenancePath(s.Root), lock.Exclusive, 0)
	if err != nil {
		t.Fatal(err)
	}
	if note := s.AutoMaintain(observed); note != "" || calls != 0 {
		t.Fatalf("busy: %q, %d git calls", note, calls)
	}
	_ = held.Release()
	if note := s.AutoMaintain(observed); !strings.Contains(note, "automatic maintenance ran") || calls != 5 {
		t.Fatalf("automatic: %q, %d git calls", note, calls)
	}
	if note := s.AutoMaintain(observed); note != "" || calls != 5 {
		t.Fatalf("already packed: %q, %d git calls", note, calls)
	}
	seedSampledBlob(t, s)
	// A real count-objects failure is sufficient to exercise the note path.
	if err := os.Rename(filepath.Join(s.GitDir, "config"), filepath.Join(s.GitDir, "config.saved")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.GitDir, "config"), []byte("[invalid config\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if note := s.AutoMaintain(ctx); !strings.Contains(note, "automatic maintenance failed: GIT_FAILED") {
		t.Fatalf("failure note = %q", note)
	}
}

func seedSampledBlob(t *testing.T, s *Store) {
	t.Helper()
	prefix := time.Now().String()
	for n := 0; ; n++ {
		content := fmt.Sprintf("sample %s %d\n", prefix, n)
		hash := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
		if hash[0] != 0x17 {
			continue
		}
		if _, err := s.Executor().Run(context.Background(), []string{"hash-object", "-w", "--stdin"}, git.RunOptions{Stdin: strings.NewReader(content)}); err != nil {
			t.Fatal(err)
		}
		return
	}
}
