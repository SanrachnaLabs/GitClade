package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func initStore(t *testing.T, root string, patterns []string) *Store {
	t.Helper()
	store, err := Init(context.Background(), Options{Root: root}, patterns)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	return store
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func runGit(t *testing.T, executor *git.Executor, args ...string) string {
	t.Helper()
	out, err := executor.Run(context.Background(), args, git.RunOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("git %v: %v", args, git.Failure(err))
	}
	return strings.TrimSpace(string(out))
}

func TestInitLayout(t *testing.T) {
	for _, absent := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty root", true: "absent root and parents"}[absent], func(t *testing.T) {
			root := t.TempDir()
			if absent {
				root = filepath.Join(root, "missing parent", "store")
			}
			before := time.Now().UTC().Truncate(time.Second)
			store := initStore(t, root, nil)
			if store.Root != root || !filepath.IsAbs(store.Root) {
				t.Fatalf("root = %q, want %q", store.Root, root)
			}
			for _, dir := range []string{"repo.git", "tmp", "trash", "indexes", "locks"} {
				info, err := os.Stat(filepath.Join(root, ".store", dir))
				if err != nil || !info.IsDir() {
					t.Fatalf("missing directory %s: %v", dir, err)
				}
			}
			for _, excluded := range []string{"branches", "merges"} {
				if _, err := os.Stat(filepath.Join(root, ".store", excluded)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("out-of-scope directory %s exists: %v", excluded, err)
				}
			}
			marker := readFile(t, filepath.Join(root, ".store", "clade.json"))
			var metadata map[string]json.RawMessage
			if err := json.Unmarshal([]byte(marker), &metadata); err != nil || len(metadata) != 2 || string(metadata["format"]) != "1" {
				t.Fatalf("metadata = %q, %v", marker, err)
			}
			var createdAt string
			if err := json.Unmarshal(metadata["createdAt"], &createdAt); err != nil {
				t.Fatal(err)
			}
			created, err := time.Parse(time.RFC3339, createdAt)
			if err != nil || !strings.HasSuffix(createdAt, "Z") || created.Before(before) || created.After(time.Now()) {
				t.Fatalf("createdAt = %q, %v", createdAt, err)
			}
			wantIgnore := "node_modules/\n.pnpm-store/\ndist/\nbuild/\n.next/\n.nuxt/\n.svelte-kit/\n.turbo/\n.cache/\n.vercel/\ncoverage/\n*.log\n.DS_Store\n.env\n.env.*\n!.env.example\n"
			if got := readFile(t, store.IgnoreFile); got != wantIgnore {
				t.Fatalf("ignore = %q; want %q", got, wantIgnore)
			}
			if got := readFile(t, store.PatternFile); !strings.HasPrefix(got, "# ") || !strings.HasSuffix(got, "\napps/*/\n") {
				t.Fatalf("patterns = %q", got)
			}
			if got := readFile(t, filepath.Join(store.GitDir, "info", "exclude")); got != ".clade-pending\n" {
				t.Fatalf("exclude = %q", got)
			}
			executor := store.Executor()
			if got := runGit(t, executor, "rev-parse", "--show-ref-format"); got != "reftable" {
				t.Fatalf("ref format = %q", got)
			}
			if got := runGit(t, executor, "rev-parse", "--is-bare-repository"); got != "true" {
				t.Fatalf("bare = %q", got)
			}
			if got := runGit(t, executor, "symbolic-ref", "HEAD"); got != "refs/heads/clade-unused" {
				t.Fatalf("HEAD = %q", got)
			}
			if got := runGit(t, executor, "for-each-ref", "--format=%(refname)"); got != "" {
				t.Fatalf("init created refs: %q", got)
			}
			for key, want := range map[string]string{
				"gc.pruneExpire": "2.weeks.ago", "core.logAllRefUpdates": "always", "core.fsync": "committed",
				"core.fsyncMethod": "fsync", "pack.window": "250", "pack.depth": "50", "repack.writeBitmaps": "false",
			} {
				if got := runGit(t, executor, "config", "--local", "--get", key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			out, err := executor.Run(context.Background(), []string{"config", "--local", "--get", "merge.conflictStyle"}, git.RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
			if err != nil || len(out) != 0 {
				t.Fatalf("merge setting exists: %q, %v", out, err)
			}
			opened, err := OpenStore(context.Background(), Options{Root: root})
			if err != nil || !reflect.DeepEqual(opened, store) {
				t.Fatalf("open = %+v, %v; want %+v", opened, err, store)
			}
			if after := readFile(t, filepath.Join(root, ".store", "clade.json")); after != marker {
				t.Fatal("open rewrote metadata")
			}
		})
	}
}

func TestInitPatternsVerbatim(t *testing.T) {
	patterns := []string{"teams/*/apps/*/", "!teams/archive/", "# keep this comment", "apps/*/  "}
	store := initStore(t, t.TempDir(), patterns)
	content := readFile(t, store.PatternFile)
	if !strings.HasSuffix(content, strings.Join(patterns, "\n")+"\n") {
		t.Fatalf("pattern lines changed: %q", content)
	}
	if err := os.WriteFile(store.PatternFile, []byte("unsupported-marker\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(context.Background(), Options{Root: store.Root}); err != nil {
		t.Fatalf("opening should not evaluate patterns: %v", err)
	}
}

func TestInitInvalidPatternsWritesNothing(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, line := range []string{"marker.json", "!marker.json", "apps/*/\t", "apps/*/\nmarker"} {
			t.Run(fmt.Sprintf("existing=%v/%q", existing, line), func(t *testing.T) {
				parent := t.TempDir()
				root := filepath.Join(parent, "absent-parent", "root")
				if existing {
					root = parent
				}
				_, err := Init(context.Background(), Options{Root: root}, []string{"apps/*/", line})
				if err == nil || clierr.From(err).Code != clierr.InvalidPatternFile || !strings.Contains(clierr.From(err).Message, "line ") || len(clierr.From(err).HintTexts()) == 0 {
					t.Fatalf("invalid init pattern = %v", err)
				}
				entries, err := os.ReadDir(parent)
				if err != nil || len(entries) != 0 {
					t.Fatalf("invalid init wrote to root or ancestors: %v, %v", entries, err)
				}
			})
		}
	}
}

func TestStorePathsAndExecutors(t *testing.T) {
	root := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, root)
	if err != nil {
		t.Fatal(err)
	}
	// Preserve a redundant component for the root resolver to clean.
	store := initStore(t, relative+"/unused/..", nil)
	if store.Root != root {
		t.Fatalf("resolved root = %q, want %q", store.Root, root)
	}
	opened, err := OpenStore(context.Background(), Options{Root: relative + "/./"})
	if err != nil || !reflect.DeepEqual(opened, store) {
		t.Fatalf("relative open = %+v, %v", opened, err)
	}
	project := "teams/finance/apps/budget"
	for name, paths := range map[string][2]string{
		"workspace": {store.WorkspacePath(project), filepath.Join(root, project)},
		"index":     {store.IndexPath(project), filepath.Join(root, ".store/indexes/teams/finance/apps/budget/_b/main.index")},
		"creation":  {store.CreationLockPath(), filepath.Join(root, ".store/locks/_create.lock")},
		"project":   {store.ProjectLockPath(project), filepath.Join(root, ".store/locks/teams/finance/apps/budget/_p.lock")},
		"branch":    {store.BranchLockPath(project), filepath.Join(root, ".store/locks/teams/finance/apps/budget/_b/main.lock")},
		"main ref":  {store.MainRef(project), "refs/heads/projects/teams/finance/apps/budget/_b/main"},
	} {
		if paths[0] != paths[1] {
			t.Errorf("%s = %q, want %q", name, paths[0], paths[1])
		}
	}
	if err := os.MkdirAll(store.WorkspacePath(project), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.IndexPath(project)), 0755); err != nil {
		t.Fatal(err)
	}
	workspace := store.WorkspaceExecutor(project)
	if _, err := workspace.Run(context.Background(), []string{"read-tree", "--empty"}, git.RunOptions{}); err != nil {
		t.Fatal(git.Failure(err))
	}
	if _, err := os.Stat(store.IndexPath(project)); err != nil {
		t.Fatalf("workspace executor did not select index: %v", err)
	}
	canonical, err := filepath.EvalSymlinks(store.WorkspacePath(project))
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, workspace, "rev-parse", "--show-toplevel"); got != canonical {
		t.Fatalf("workspace = %q, want %q", got, canonical)
	}
}

func TestInitStoreExists(t *testing.T) {
	for _, kind := range []string{"file", "nonempty directory", "existing store"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			var sentinel string
			switch kind {
			case "file":
				root = filepath.Join(root, "file")
				sentinel = root
			case "nonempty directory":
				sentinel = filepath.Join(root, "keep")
			case "existing store":
				store := initStore(t, root, nil)
				sentinel = store.IgnoreFile
			}
			if kind != "existing store" {
				if err := os.WriteFile(sentinel, []byte("keep me"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			before := readFile(t, sentinel)
			_, err := Init(context.Background(), Options{Root: root}, nil)
			if err == nil || clierr.From(err).Code != clierr.StoreExists {
				t.Fatalf("Init = %v", err)
			}
			if readFile(t, sentinel) != before {
				t.Fatal("existing content changed")
			}
		})
	}
}

func TestOpenStoreErrors(t *testing.T) {
	for _, kind := range []string{"empty root option", "absent", "random directory", "file"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			switch kind {
			case "empty root option":
				root = ""
			case "absent":
				root = filepath.Join(root, "missing")
			case "file":
				root = filepath.Join(root, "file")
				if err := os.WriteFile(root, nil, 0644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := OpenStore(context.Background(), Options{Root: root})
			if err == nil || clierr.From(err).Code != clierr.StoreNotFound || !strings.Contains(strings.Join(clierr.From(err).HintTexts(), " "), "clade init") {
				t.Fatalf("OpenStore = %v", err)
			}
		})
	}
	for _, content := range []string{`{"format":2}`, `{"format":0}`, `{}`, `null`, `{"format":"1"}`, `{"format":`} {
		t.Run(content, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".store"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".store", "clade.json"), []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := OpenStore(context.Background(), Options{Root: root})
			if err == nil || clierr.From(err).Code != clierr.UnsupportedFormat {
				t.Fatalf("OpenStore = %v", err)
			}
		})
	}
}

func TestStoreGitVersionCheckOrder(t *testing.T) {
	store := initStore(t, t.TempDir(), nil)
	absent := filepath.Join(t.TempDir(), "absent")
	t.Setenv("PATH", t.TempDir())
	for _, root := range []string{store.Root, absent} {
		_, err := Init(context.Background(), Options{Root: root}, nil)
		if err == nil || clierr.From(err).Code != clierr.GitUnsupported {
			t.Fatalf("Init must check git first: %v", err)
		}
	}
	if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed version check created root: %v", err)
	}
	_, err := OpenStore(context.Background(), Options{Root: store.Root})
	if err == nil || clierr.From(err).Code != clierr.GitUnsupported {
		t.Fatalf("open must check git version: %v", err)
	}
	_, err = OpenStore(context.Background(), Options{Root: absent})
	if err == nil || clierr.From(err).Code != clierr.StoreNotFound {
		t.Fatalf("open must check store marker first: %v", err)
	}
}

func TestInitRollback(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent root", true: "preexisting root"}[existing], func(t *testing.T) {
			root := t.TempDir()
			if !existing {
				root = filepath.Join(root, "missing-parent", "store")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := Init(ctx, Options{Root: root}, nil)
				done <- err
			}()
			waitForInitPath(t, filepath.Join(root, ".store", "repo.git"), done)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("init cancellation = %v", err)
			}
			if existing {
				entries, err := os.ReadDir(root)
				if err != nil || len(entries) != 0 {
					t.Fatalf("preexisting root was removed or not emptied: %v, %v", entries, err)
				}
			} else if _, err := os.Stat(filepath.Dir(root)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("created root/parent remain after rollback: %v", err)
			}
			initStore(t, root, nil)
		})
	}
}

func TestInitRollbackPreservesConcurrentFile(t *testing.T) {
	root := t.TempDir()
	done := make(chan error, 1)
	go func() {
		_, err := Init(context.Background(), Options{Root: root}, nil)
		done <- err
	}()
	waitForInitPath(t, filepath.Join(root, ".store", "repo.git"), done)
	patternFile := filepath.Join(root, ".cladeprojects")
	if err := os.WriteFile(patternFile, []byte("keep me\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || clierr.From(err).Code != clierr.StoreExists {
		t.Fatalf("concurrent pattern creation = %v", err)
	}
	if readFile(t, patternFile) != "keep me\n" {
		t.Fatal("rollback removed or overwrote another process's file")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != ".cladeprojects" {
		t.Fatalf("rollback left files: %v, %v", entries, err)
	}
}

func waitForInitPath(t *testing.T, path string, done <-chan error) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("Init finished before observing %s: %v", path, err)
		case <-deadline.C:
			t.Fatalf("Init did not create %s", path)
		case <-ticker.C:
		}
	}
}

func TestStoreCancelledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := filepath.Join(t.TempDir(), "absent")
	if _, err := Init(ctx, Options{Root: root}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Init = %v", err)
	}
	if _, err := OpenStore(ctx, Options{Root: root}); !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenStore = %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled operation created root: %v", err)
	}
}
