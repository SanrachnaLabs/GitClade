package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

func TestLogHistoryAndPaging(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	source := createProject(t, s, "templates/source", map[string]string{"src/file": "one\n", "doc": "first\n", "a*": "literal\n", "abc": "other\n"})
	putFile(t, filepath.Join(source.Workspace, "src/file"), "two\n")
	second := snapshot(t, s, source.Project, "Source change", "commit")
	putFile(t, filepath.Join(source.Workspace, "doc"), "second\n")
	third := snapshot(t, s, source.Project, "Documentation", "commit")
	fork, err := s.Fork(ctx, projectOptions(), source.Project, "apps/fork", ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(fork.Workspace, "src/file"), "three\n")
	last := snapshot(t, s, fork.Project, "Tabs\tand 日本語", "commit")
	want := []string{last, fork.Head, third, second, source.Head}
	var got []string
	cursor, pages := "", 0
	for {
		page, err := s.Log(ctx, fork.Project, LogOptions{Revision: "HEAD", Limit: 2, Cursor: cursor, Stat: true})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, entry := range page.Entries {
			got = append(got, entry.Commit.SHA)
			if entry.Commit.SHA == last && entry.Commit.Subject != "Tabs\tand 日本語" {
				t.Fatalf("subject corrupted: %q", entry.Commit.Subject)
			}
			if entry.Commit.SHA == source.Head && (entry.Summary.Additions != 4 || len(entry.Summary.Changes) != 4) {
				t.Fatalf("root stat: %+v", entry.Summary)
			}
			if entry.Commit.SHA == fork.Head && len(entry.Summary.Changes) != 0 {
				t.Fatal("fork should have an empty first-parent diff")
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
		if pages > 3 {
			t.Fatal("cursor did not advance")
		}
	}
	if pages != 3 || !reflect.DeepEqual(got, want) {
		t.Fatalf("%d pages: %v, want %v", pages, got, want)
	}
	for _, path := range []string{"src", "src/file"} {
		page, err := s.Log(ctx, fork.Project, LogOptions{Revision: "HEAD", Path: path, Limit: 20, Stat: true})
		if err != nil {
			t.Fatal(err)
		}
		var shas []string
		for _, entry := range page.Entries {
			shas = append(shas, entry.Commit.SHA)
			if entry.Commit.SHA == last && (len(entry.Summary.Changes) != 1 || entry.Summary.Changes[0].Path != "src/file") {
				t.Fatalf("path-filtered stat used a rewritten parent: %+v", entry.Summary)
			}
		}
		if !reflect.DeepEqual(shas, []string{last, second, source.Head}) {
			t.Fatalf("path %q: %v", path, shas)
		}
	}
	page, err := s.Log(ctx, fork.Project, LogOptions{Revision: "HEAD~1", Limit: 20})
	if err != nil || page.Entries[0].Commit.SHA != fork.Head || len(page.Entries) != 4 {
		t.Fatalf("rev: %+v, %v", page, err)
	}
	page, err = s.Log(ctx, fork.Project, LogOptions{Revision: "HEAD", Path: "a*", Limit: 20})
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Commit.SHA != source.Head {
		t.Fatalf("literal log path: %+v, %v", page, err)
	}
	other := createProject(t, s, "apps/other", nil)
	_, err = s.Log(ctx, fork.Project, LogOptions{Revision: other.Head, Limit: 20})
	wantCode(t, err, clierr.RevisionNotFound)
	for _, cursor := range []string{"bad!", encodeCursor("HEAD"), encodeCursor(other.Head), encodeCursor(strings.Repeat("f", 40)), encodeCursor(strings.ToUpper(last)), "YQ=="} {
		_, err := s.Log(ctx, fork.Project, LogOptions{Revision: "HEAD", Limit: 20, Cursor: cursor})
		wantCode(t, err, clierr.InvalidArgument)
	}
}

func TestLogFirstParentAndAuthorFallback(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/parents", map[string]string{"file": "root\n"})
	tree := runGit(t, s.Executor(), "rev-parse", p.Head+"^{tree}")
	makeCommit := func(message string, parents ...string) string {
		args := []string{"commit-tree", tree}
		for _, parent := range parents {
			args = append(args, "-p", parent)
		}
		out, err := s.Executor().Run(ctx, args, git.RunOptions{Stdin: strings.NewReader(message + "\n"), Identity: &git.CommitIdentity{
			AuthorName: "Ordinary Author", AuthorEmail: "author@example.invalid", CommitterName: "Test", CommitterEmail: "test@example.invalid", Time: time.Unix(100, 0),
		}})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	side := makeCommit("Side", p.Head)
	main := makeCommit("Main", p.Head)
	merge := makeCommit("Merge\t日本語\n\nBody with\ttabs", main, side)
	if err := s.Executor().UpdateRef(ctx, s.MainRef(p.Project), merge, p.Head, "fixture", "user:test"); err != nil {
		t.Fatal(err)
	}
	page, err := s.Log(ctx, p.Project, LogOptions{Revision: "HEAD", Limit: 20})
	if err != nil || len(page.Entries) != 3 || page.Entries[1].Commit.SHA != main || page.Entries[2].Commit.SHA != p.Head {
		t.Fatalf("first-parent: %+v, %v", page, err)
	}
	c := page.Entries[0].Commit
	if c.Author != "Ordinary Author" || c.Actor != "" || c.Op != "" || c.Subject != "Merge\t日本語" || c.Body != "Body with\ttabs" || !reflect.DeepEqual(c.Parents, []string{main, side}) {
		t.Fatalf("ordinary commit: %+v", c)
	}
}

func diffOptions(from, to string) DiffOptions {
	return DiffOptions{From: from, To: to, Context: 3, MaxBytes: 65536}
}

func TestDiffSummaryLiteralPathsAndPatch(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/diffs", map[string]string{"file": "one\nkeep\n", "deleted": "old\n", "a*": "literal\n", "abc": "glob\n", "binary": "\x00old"})
	putFile(t, filepath.Join(p.Workspace, "file"), "two\nkeep\nthree\n")
	putFile(t, filepath.Join(p.Workspace, "a*"), "new literal\n")
	putFile(t, filepath.Join(p.Workspace, "abc"), "new glob\n")
	putFile(t, filepath.Join(p.Workspace, "binary"), "\x00new")
	for _, path := range []string{"space name", `quote"name`, "日本語", "ctrl\rname", "colon:name", "-flag", "dir/child"} {
		putFile(t, filepath.Join(p.Workspace, path), "diff --git is content\n")
	}
	if err := os.Remove(filepath.Join(p.Workspace, "deleted")); err != nil {
		t.Fatal(err)
	}
	input := diffOptions("HEAD", "WORKSPACE")
	input.Patch = true
	workspace, err := s.Diff(ctx, Options{LockTimeout: time.Second}, p.Project, input)
	if err != nil {
		t.Fatal(err)
	}
	if workspace.From != p.Head || workspace.To != "WORKSPACE" || len(workspace.Summary.Changes) != 12 || workspace.Summary.Additions != 11 || workspace.Summary.Deletions != 4 {
		t.Fatalf("workspace summary: %+v", workspace)
	}
	newHead := snapshot(t, s, p.Project, "Change files", "commit")
	input.To = "HEAD"
	input.From = "HEAD~1"
	committed, err := s.Diff(ctx, Options{}, p.Project, input)
	if err != nil || !reflect.DeepEqual(workspace.Summary, committed.Summary) || !bytes.Equal(workspace.Patch, committed.Patch) || committed.To != newHead {
		t.Fatalf("committed diff: %+v, %v", committed, err)
	}
	wantPatch, err := s.Executor().Run(ctx, []string{"diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--color=never", "--src-prefix=a/", "--dst-prefix=b/", "-U3", p.Head, newHead, "--"}, git.RunOptions{ReadOnly: true})
	if err != nil || !bytes.Equal(committed.Patch, wantPatch) || bytes.Contains(committed.Patch, []byte("GIT binary patch")) || !bytes.Contains(committed.Patch, []byte("Binary files a/binary and b/binary differ")) {
		t.Fatalf("patch disagrees with git: %s, %v", committed.Patch, err)
	}
	for _, path := range []string{"a*", "dir", "space name", "-flag", "colon:name"} {
		input.Paths = []string{path}
		filtered, err := s.Diff(ctx, Options{}, p.Project, input)
		if err != nil || len(filtered.Summary.Changes) != 1 {
			t.Fatalf("literal %q: %+v, %v", path, filtered, err)
		}
		if path == "a*" && filtered.Summary.Changes[0].Path != "a*" {
			t.Fatal("star was interpreted as a glob")
		}
	}
	input.Paths = []string{"file"}
	input.Context = 0
	zero, err := s.Diff(ctx, Options{}, p.Project, input)
	if err != nil || bytes.Contains(zero.Patch, []byte("\n keep\n")) {
		t.Fatalf("context zero: %s, %v", zero.Patch, err)
	}
	input = diffOptions("HEAD", "HEAD")
	input.Patch = true
	clean, err := s.Diff(ctx, Options{}, p.Project, input)
	if err != nil || len(clean.Summary.Changes) != 0 || len(clean.Patch) != 0 {
		t.Fatalf("clean: %+v, %v", clean, err)
	}
	input = diffOptions("HEAD~1", "HEAD")
	input.Paths = []string{"", "a*"}
	all, err := s.Diff(ctx, Options{}, p.Project, input)
	if err != nil || !reflect.DeepEqual(all.Summary, committed.Summary) {
		t.Fatalf("empty path prefix: %+v, %v", all, err)
	}
}

func TestDiffPatchBudget(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/budget", nil)
	putFile(t, filepath.Join(p.Workspace, "a-large"), strings.Repeat("long line\n", 300))
	putFile(t, filepath.Join(p.Workspace, "b-small"), "small\n")
	putFile(t, filepath.Join(p.Workspace, "c-large"), strings.Repeat("other line\n", 300))
	input := diffOptions("HEAD", "WORKSPACE")
	input.Patch, input.MaxBytes = true, 1024
	result, err := s.Diff(ctx, Options{LockTimeout: time.Second}, p.Project, input)
	if err != nil || !reflect.DeepEqual(result.Omitted, []string{"a-large", "c-large"}) || !bytes.HasPrefix(result.Patch, []byte("diff --git a/b-small b/b-small\n")) || bytes.Count(result.Patch, []byte("diff --git ")) != 1 || int64(len(result.Patch)) > input.MaxBytes {
		t.Fatalf("budget: %+v, %v", result, err)
	}
	// Check the retained file's bytes against a complete per-file git patch.
	patches, err := s.Executor().TreePatches(ctx, p.Head, runGit(t, s.WorkspaceExecutor(p.Project), "write-tree"), []string{"b-small"}, 3, []git.FileChange{{Path: "b-small"}})
	if err != nil || len(patches) != 1 || !bytes.Equal(result.Patch, patches[0]) {
		t.Fatalf("complete file: %q, %v", patches, err)
	}
	input.Paths = []string{"a-large"}
	input.MaxBytes = 65536
	full, err := s.Diff(ctx, Options{}, p.Project, input)
	if err != nil {
		t.Fatal(err)
	}
	input.MaxBytes = int64(len(full.Patch))
	exact, err := s.Diff(ctx, Options{}, p.Project, input)
	if err != nil || len(exact.Omitted) != 0 || !bytes.Equal(exact.Patch, full.Patch) {
		t.Fatalf("exact boundary: %+v, %v", exact, err)
	}
}

func TestCatWindowsBinaryAndPaths(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/cats", map[string]string{"text": "a€日z\n", "binary": "nul\x00tail", "invalid": "bad\xfftail", "dir/file": "nested", "a*": "literal", "abc": "glob", "probe": strings.Repeat("a", 8191) + "€text", "empty": ""})
	for _, tc := range []struct {
		path        string
		offset, max int64
		binary      bool
		want        string
		end         int64
		cut, notice bool
	}{
		{"text", 0, 100, false, "a€日z\n", 9, false, false},
		{"text", 0, 3, false, "a", 1, true, false},
		{"text", 1, 3, false, "€", 4, true, false},
		{"text", 4, 100, false, "日z\n", 9, false, false},
		{"text", 9, 100, false, "", 9, false, false},
		{"binary", 5, 100, false, "", 0, false, true},
		{"invalid", 5, 100, false, "", 0, false, true},
		{"binary", 0, 4, true, "nul\x00", 4, true, false},
		{"invalid", 0, 100, true, "bad\xfftail", 8, false, false},
		{"a*", 0, 100, false, "literal", 7, false, false},
		{"probe", 8191, 3, false, "€", 8194, true, false},
		{"empty", 0, 1, false, "", 0, false, false},
	} {
		result, err := s.Cat(ctx, p.Project, tc.path, CatOptions{Revision: "HEAD", Offset: tc.offset, MaxBytes: tc.max, Binary: tc.binary})
		if err != nil || string(result.Data) != tc.want || result.End != tc.end || result.Truncated != tc.cut || result.BinaryNotice != tc.notice {
			t.Errorf("%+v: %+v, %v", tc, result, err)
		}
	}
	_, err := s.Cat(ctx, p.Project, "dir", CatOptions{Revision: "HEAD", MaxBytes: 100})
	wantCode(t, err, clierr.NotAFile)
	_, err = s.Cat(ctx, p.Project, "missing", CatOptions{Revision: "HEAD", MaxBytes: 100})
	wantCode(t, err, clierr.PathNotFound)
	for _, path := range []string{"../x", ".git/config", "/etc/passwd", "./text", "dir/", "a\\b", "a\tb"} {
		_, err := s.Cat(ctx, p.Project, path, CatOptions{Revision: "HEAD", MaxBytes: 100})
		wantCode(t, err, clierr.InvalidPath)
	}
	for _, input := range []CatOptions{{Revision: "HEAD", Offset: -1, MaxBytes: 100}, {Revision: "HEAD", Offset: 10, MaxBytes: 100}, {Revision: "HEAD", MaxBytes: 0}, {Revision: "HEAD", MaxBytes: 10485761}} {
		_, err := s.Cat(ctx, p.Project, "text", input)
		wantCode(t, err, clierr.InvalidArgument)
	}
	_, err = s.Cat(ctx, p.Project, "text", CatOptions{Revision: "WORKSPACE", MaxBytes: 100})
	wantCode(t, err, clierr.InvalidRevision)
	putFile(t, filepath.Join(p.Workspace, "text"), "changed")
	snapshot(t, s, p.Project, "New text", "commit")
	old, err := s.Cat(ctx, p.Project, "text", CatOptions{Revision: "HEAD~1", MaxBytes: 100})
	if err != nil || string(old.Data) != "a€日z\n" {
		t.Fatalf("old revision: %+v, %v", old, err)
	}
}

func TestLSShapesAndPaging(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/ls", map[string]string{"a": "one", "dir/file": "nested", "dir/sub/exec": "executable", "dir.ext": "x", "z": "last"})
	if err := os.Chmod(filepath.Join(p.Workspace, "dir/sub/exec"), 0755); err != nil {
		t.Fatal(err)
	}
	snapshot(t, s, p.Project, "Executable", "commit")
	for _, tc := range []struct {
		path      string
		recursive bool
		want      []string
	}{
		{"", false, []string{"a", "dir.ext", "dir/", "z"}},
		{"dir", false, []string{"dir/file", "dir/sub/"}},
		{"", true, []string{"a", "dir.ext", "dir/file", "dir/sub/exec", "z"}},
		{"dir", true, []string{"dir/file", "dir/sub/exec"}},
		{"a", false, []string{"a"}},
		{"a", true, []string{"a"}},
	} {
		page, err := s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Path: tc.path, Recursive: tc.recursive, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, entry := range page.Entries {
			paths = append(paths, entry.Path)
			if entry.Path == "dir/sub/exec" && (entry.Size != 10 || entry.Mode != "100755") {
				t.Fatalf("exec: %+v", entry)
			}
		}
		if !reflect.DeepEqual(paths, tc.want) {
			t.Fatalf("%+v: %v", tc, paths)
		}
	}
	cursor := ""
	for _, want := range []string{"dir/file", "dir/sub/"} {
		page, err := s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Path: "dir", Limit: 1, Cursor: cursor})
		if err != nil || len(page.Entries) != 1 || page.Entries[0].Path != want {
			t.Fatalf("page: %+v, %v", page, err)
		}
		cursor = page.NextCursor
	}
	if cursor != "" {
		t.Fatal("extra page")
	}
	_, err := s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Path: "missing", Limit: 1000})
	wantCode(t, err, clierr.PathNotFound)
	for _, cursor := range []string{"bad!", base64.RawURLEncoding.EncodeToString([]byte("../x"))} {
		_, err := s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Limit: 1000, Cursor: cursor})
		wantCode(t, err, clierr.InvalidArgument)
	}
	empty := createProject(t, s, "apps/empty-ls", nil)
	page, err := s.LS(ctx, empty.Project, LSOptions{Revision: "HEAD", Limit: 1000})
	if err != nil || len(page.Entries) != 0 || page.NextCursor != "" {
		t.Fatalf("empty: %+v, %v", page, err)
	}
}

func TestCommittedReadsIgnoreLocksIndexesAndWorkspace(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/read-only", map[string]string{"file": "content\n"})
	if err := os.WriteFile(s.IndexPath(p.Project), []byte("corrupt cache"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p.Workspace); err != nil {
		t.Fatal(err)
	}
	locks, err := lock.AcquireAll(ctx, time.Second,
		lock.Request{Path: s.ProjectLockPath(p.Project), Mode: lock.Exclusive},
		lock.Request{Path: s.BranchLockPath(p.Project), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Release()
	_, err = s.Log(ctx, p.Project, LogOptions{Revision: "HEAD", Limit: 20, Stat: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Cat(ctx, p.Project, "file", CatOptions{Revision: "HEAD", MaxBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Diff(ctx, Options{}, p.Project, diffOptions("HEAD", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Diff(ctx, Options{}, p.Project, diffOptions("HEAD", "WORKSPACE"))
	wantCode(t, err, clierr.Locked)
	data, err := os.ReadFile(s.IndexPath(p.Project))
	if err != nil || string(data) != "corrupt cache" {
		t.Fatalf("reads changed index: %q, %v", data, err)
	}
	locks.Release()
	_, err = s.Diff(ctx, Options{}, p.Project, diffOptions("HEAD", "WORKSPACE"))
	wantCode(t, err, clierr.WorkspaceMissing)
}

func TestReadCommandErrors(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/errors", map[string]string{"file": "one"})
	other := createProject(t, s, "apps/unrelated", nil)
	for _, project := range []string{"apps/missing", "../bad"} {
		want := clierr.ProjectNotFound
		if project == "../bad" {
			want = clierr.InvalidProjectID
		}
		_, err := s.Log(ctx, project, LogOptions{Revision: "HEAD", Limit: 20})
		wantCode(t, err, want)
		_, err = s.Diff(ctx, Options{}, project, diffOptions("HEAD", "HEAD"))
		wantCode(t, err, want)
		_, err = s.Cat(ctx, project, "file", CatOptions{Revision: "HEAD", MaxBytes: 100})
		wantCode(t, err, want)
		_, err = s.LS(ctx, project, LSOptions{Revision: "HEAD", Limit: 1000})
		wantCode(t, err, want)
	}
	for _, rev := range []string{other.Head, "HEAD~1", "--output=x", "WORKSPACE"} {
		want := clierr.RevisionNotFound
		if rev == "WORKSPACE" || strings.HasPrefix(rev, "--") {
			want = clierr.InvalidRevision
		}
		_, err := s.Log(ctx, p.Project, LogOptions{Revision: rev, Limit: 20})
		wantCode(t, err, want)
		_, err = s.Diff(ctx, Options{}, p.Project, diffOptions(rev, "HEAD"))
		wantCode(t, err, want)
		_, err = s.Cat(ctx, p.Project, "file", CatOptions{Revision: rev, MaxBytes: 100})
		wantCode(t, err, want)
		_, err = s.LS(ctx, p.Project, LSOptions{Revision: rev, Limit: 1000})
		wantCode(t, err, want)
	}
	for _, limit := range []int{0, 201} {
		_, err := s.Log(ctx, p.Project, LogOptions{Revision: "HEAD", Limit: limit})
		wantCode(t, err, clierr.InvalidArgument)
	}
	for _, limit := range []int{0, 10001} {
		_, err := s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Limit: limit})
		wantCode(t, err, clierr.InvalidArgument)
	}
	for _, path := range []string{"../x", ".git/config", "/etc/passwd"} {
		_, err := s.Log(ctx, p.Project, LogOptions{Revision: "HEAD", Limit: 20, Path: path})
		wantCode(t, err, clierr.InvalidPath)
		input := diffOptions("HEAD", "HEAD")
		input.Paths = []string{path}
		_, err = s.Diff(ctx, Options{}, p.Project, input)
		wantCode(t, err, clierr.InvalidPath)
		_, err = s.LS(ctx, p.Project, LSOptions{Revision: "HEAD", Limit: 1000, Path: path})
		wantCode(t, err, clierr.InvalidPath)
	}
	for _, mutate := range []func(*DiffOptions){
		func(o *DiffOptions) { o.Context = -1 }, func(o *DiffOptions) { o.Context = 21 },
		func(o *DiffOptions) { o.MaxBytes = 1023 }, func(o *DiffOptions) { o.MaxBytes = 1048577 },
		func(o *DiffOptions) { o.Paths = make([]string, 101) },
	} {
		input := diffOptions("HEAD", "HEAD")
		mutate(&input)
		_, err := s.Diff(ctx, Options{}, p.Project, input)
		wantCode(t, err, clierr.InvalidArgument)
	}
	input := diffOptions("HEAD", "WORKSPACE")
	putFile(t, filepath.Join(p.Workspace, "bad\nname"), "invalid")
	_, err := s.Diff(ctx, Options{}, p.Project, input)
	wantCode(t, err, clierr.InvalidPath)
	if got := runGit(t, s.Executor(), "rev-parse", s.MainRef(p.Project)); got != p.Head {
		t.Fatalf("diff changed ref to %s", got)
	}
}

func TestDiffFileDirectoryAndModeChanges(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/types", map[string]string{"to-dir": "old\n", "to-file/child": "old\n", "mode": "executable\n"})
	if err := os.Remove(filepath.Join(p.Workspace, "to-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(p.Workspace, "to-file")); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(p.Workspace, "to-dir/child"), "new\n")
	putFile(t, filepath.Join(p.Workspace, "to-file"), "new\n")
	if err := os.Chmod(filepath.Join(p.Workspace, "mode"), 0755); err != nil {
		t.Fatal(err)
	}
	input := diffOptions("HEAD", "WORKSPACE")
	input.Patch = true
	result, err := s.Diff(context.Background(), Options{}, p.Project, input)
	if err != nil || len(result.Summary.Changes) != 5 || !bytes.Contains(result.Patch, []byte("old mode 100644\nnew mode 100755\n")) {
		t.Fatalf("type changes: %+v, %v", result, err)
	}
}
