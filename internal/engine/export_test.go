package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// exportFixture is a project with an executable, nested folders, an empty file,
// a .gitattributes that names export-ignore, and an ignored file.
func exportFixture(t *testing.T, s *Store, project string) ProjectResult {
	t.Helper()
	files := map[string]string{
		"README.md":           "# readme\n",
		"bin/run":             "#!/bin/sh\necho hi\n",
		"src/deep/er/file.go": "package er\n",
		"src/empty":           "",
		"secret.txt":          "still exported\n",
		".gitattributes":      "secret.txt export-ignore\n*.md export-subst\nsrc export-ignore\n",
		".gitignore":          "ignored.log\n",
		"ignored.log":         "never exported\n",
		"data.bin":            "\x00\x01\x02\xff",
	}
	p := createProject(t, s, project, files)
	if err := os.Chmod(filepath.Join(p.Workspace, "bin/run"), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshot(t, s, project, "Make executable", "commit")
	return p
}

// committedFiles reads every tracked file of a commit with plain ls-tree and
// cat-file, independently of the export code.
func committedFiles(t *testing.T, s *Store, project, rev string) map[string]string {
	t.Helper()
	ctx := context.Background()
	head, err := s.Executor().BranchHead(ctx, project, MainBranch)
	if err != nil {
		t.Fatal(err)
	}
	if rev == "" {
		rev = head
	}
	entries, err := s.Executor().TreeEntries(ctx, rev, "", true)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		data, err := s.Executor().Blob(ctx, entry.SHA)
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Path] = string(data)
	}
	return files
}

type exportedFile struct {
	content string
	mode    os.FileMode
	mtime   time.Time
}

func readExportDir(t *testing.T, root string) (files map[string]exportedFile, dirs map[string]os.FileInfo) {
	t.Helper()
	files, dirs = map[string]exportedFile{}, map[string]os.FileInfo{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if info.IsDir() {
			dirs[filepath.ToSlash(rel)] = info
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = exportedFile{string(data), info.Mode(), info.ModTime()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files, dirs
}

func siblings(t *testing.T, dir string) []string {
	t.Helper()
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		out = append(out, name.Name())
	}
	return out
}

func TestExportDirEqualsCommit(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/export")
	commit, err := s.Executor().ReadCommit(ctx, branchHead(t, s, p.Project, MainBranch))
	if err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "out", "app")
	result, err := s.Export(ctx, p.Project, ExportOptions{To: to}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := committedFiles(t, s, p.Project, "")
	if _, ok := want["secret.txt"]; !ok || want["src/empty"] != "" {
		t.Fatalf("fixture is wrong: %v", want)
	}
	if _, ok := want["ignored.log"]; ok {
		t.Fatal("ignored file was committed")
	}
	files, dirs := readExportDir(t, to)
	got := map[string]string{}
	for path, file := range files {
		got[path] = file.content
		wantMode := os.FileMode(0o644)
		if path == "bin/run" {
			wantMode = 0o755
		}
		if file.mode != wantMode {
			t.Errorf("%s mode %v, want %v", path, file.mode, wantMode)
		}
		if !file.mtime.Equal(commit.Time) {
			t.Errorf("%s mtime %v, want commit time %v", path, file.mtime, commit.Time)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("exported %v, want %v", got, want)
	}
	for path, info := range dirs {
		if info.Mode().Perm() != 0o755 || !info.ModTime().Equal(commit.Time) {
			t.Errorf("dir %q: mode %v mtime %v", path, info.Mode(), info.ModTime())
		}
	}
	var size int64
	for _, content := range want {
		size += int64(len(content))
	}
	head := branchHead(t, s, p.Project, MainBranch)
	if result.Project != p.Project || result.Branch != "main" || result.Commit != head || result.Format != "dir" || result.To != to || result.Files != len(want) || result.Bytes != size {
		t.Fatalf("result = %+v", result)
	}
	if names := siblings(t, filepath.Dir(to)); !reflect.DeepEqual(names, []string{"app"}) {
		t.Fatalf("temporary leftovers: %v", names)
	}
}

func TestExportIgnoresDirtyWorkspaceAndSelectsRevision(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/dirty")
	first := branchHead(t, s, p.Project, MainBranch)
	putFile(t, filepath.Join(p.Workspace, "README.md"), "second\n")
	second := snapshot(t, s, p.Project, "Second", "commit")
	// Uncommitted edits, an added file and a deletion must not appear.
	putFile(t, filepath.Join(p.Workspace, "README.md"), "dirty\n")
	putFile(t, filepath.Join(p.Workspace, "untracked.txt"), "new\n")
	if err := os.Remove(filepath.Join(p.Workspace, "secret.txt")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	result, err := s.Export(ctx, p.Project, ExportOptions{To: filepath.Join(dir, "head")}, nil)
	if err != nil || result.Commit != second {
		t.Fatalf("head export: %+v, %v", result, err)
	}
	files, _ := readExportDir(t, filepath.Join(dir, "head"))
	if files["README.md"].content != "second\n" || files["secret.txt"].content != "still exported\n" || files["untracked.txt"].content != "" {
		t.Fatalf("workspace leaked into export: %v", files)
	}
	if _, ok := files["untracked.txt"]; ok {
		t.Fatal("untracked file exported")
	}
	result, err = s.Export(ctx, p.Project, ExportOptions{To: filepath.Join(dir, "old"), Revision: "HEAD~1"}, nil)
	if err != nil || result.Commit != first {
		t.Fatalf("HEAD~1 export: %+v, %v", result, err)
	}
	files, _ = readExportDir(t, filepath.Join(dir, "old"))
	if files["README.md"].content != "# readme\n" {
		t.Fatalf("old revision content: %q", files["README.md"].content)
	}
}

func TestExportBranchAndRevisionErrors(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/branched")
	other := createProject(t, s, "apps/other", map[string]string{"x": "other\n"})
	b := createBranch(t, s, p.Project, "feature", "@main")
	putFile(t, filepath.Join(b.Workspace, "README.md"), "feature\n")
	featureHead := commitOn(t, s, p.Project, "feature", "Feature").Head
	dir := t.TempDir()

	result, err := s.Export(ctx, p.Project, ExportOptions{Branch: "feature", To: filepath.Join(dir, "f")}, nil)
	if err != nil || result.Commit != featureHead || result.Branch != "feature" {
		t.Fatalf("branch export: %+v, %v", result, err)
	}
	files, _ := readExportDir(t, filepath.Join(dir, "f"))
	if files["README.md"].content != "feature\n" {
		t.Fatalf("branch content %q", files["README.md"].content)
	}
	result, err = s.Export(ctx, p.Project, ExportOptions{Branch: "feature", Revision: "@main", To: filepath.Join(dir, "m")}, nil)
	if err != nil || result.Commit != branchHead(t, s, p.Project, MainBranch) {
		t.Fatalf("@main from branch: %+v, %v", result, err)
	}

	to := filepath.Join(dir, "foreign")
	_, err = s.Export(ctx, p.Project, ExportOptions{Revision: other.Head, To: to}, nil)
	wantCode(t, err, clierr.RevisionNotFound)
	_, err = s.Export(ctx, p.Project, ExportOptions{Revision: "HEAD~9", To: to}, nil)
	wantCode(t, err, clierr.RevisionNotFound)
	_, err = s.Export(ctx, "apps/missing", ExportOptions{To: to}, nil)
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.Export(ctx, p.Project, ExportOptions{Branch: "nope", To: to}, nil)
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Export(ctx, p.Project, ExportOptions{Revision: "bogus", To: to}, nil)
	wantCode(t, err, clierr.InvalidRevision)
	if _, err := os.Lstat(to); !os.IsNotExist(err) {
		t.Fatalf("failed exports created %s: %v", to, err)
	}
	for _, in := range []ExportOptions{{To: to, Format: "zip"}, {Format: "dir"}, {To: ExportStdout}, {To: ExportStdout, Format: "dir"}} {
		_, err = s.Export(ctx, p.Project, in, &bytes.Buffer{})
		wantCode(t, err, clierr.InvalidArgument)
	}
	if names := siblings(t, dir); !reflect.DeepEqual(names, []string{"f", "m"}) {
		t.Fatalf("leftovers: %v", names)
	}
}

func TestExportTargetExists(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/exists")
	dir := t.TempDir()

	full := filepath.Join(dir, "full")
	putFile(t, filepath.Join(full, "keep.txt"), "mine\n")
	_, err := s.Export(ctx, p.Project, ExportOptions{To: full}, nil)
	wantCode(t, err, clierr.ExportTargetExists)
	if e := clierr.From(err); len(e.Hints) != 1 || !strings.Contains(e.Hints[0].Text, "Choose a new path, or remove "+full+" first.") {
		t.Fatalf("hint = %v", e.Hints)
	}
	if got := siblings(t, full); !reflect.DeepEqual(got, []string{"keep.txt"}) {
		t.Fatalf("existing directory was touched: %v", got)
	}

	file := filepath.Join(dir, "file")
	putFile(t, file, "x")
	for _, format := range []string{"dir", "tar", "tgz"} {
		_, err = s.Export(ctx, p.Project, ExportOptions{To: file, Format: format}, nil)
		wantCode(t, err, clierr.ExportTargetExists)
	}
	archive := filepath.Join(dir, "a.tar")
	putFile(t, archive, "precious")
	_, err = s.Export(ctx, p.Project, ExportOptions{To: archive, Format: "tar"}, nil)
	wantCode(t, err, clierr.ExportTargetExists)
	if data, _ := os.ReadFile(archive); string(data) != "precious" {
		t.Fatalf("archive target overwritten: %q", data)
	}
	// An empty directory is a valid target for a directory export only.
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = s.Export(ctx, p.Project, ExportOptions{To: empty, Format: "tar"}, nil)
	wantCode(t, err, clierr.ExportTargetExists)
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: empty}, nil); err != nil {
		t.Fatal(err)
	}
	files, dirs := readExportDir(t, empty)
	if len(files) != len(committedFiles(t, s, p.Project, "")) || dirs["."].Mode().Perm() != 0o755 {
		t.Fatalf("empty target not filled: %d files, mode %v", len(files), dirs["."].Mode())
	}
	// A symlink to an empty directory is not an empty directory.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(empty, link); err != nil {
		t.Fatal(err)
	}
	_, err = s.Export(ctx, p.Project, ExportOptions{To: link}, nil)
	wantCode(t, err, clierr.ExportTargetExists)
	for _, name := range siblings(t, dir) {
		if strings.Contains(name, exportTempMarker) {
			t.Fatalf("temporary leftover %s", name)
		}
	}
}

func readTar(t *testing.T, r io.Reader) (map[string]string, map[string]*tar.Header) {
	t.Helper()
	files, headers := map[string]string{}, map[string]*tar.Header{}
	tr := tar.NewReader(r)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return files, headers
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		headers[header.Name] = header
		if header.Typeflag == tar.TypeReg {
			files[header.Name] = string(data)
		}
	}
}

func TestExportArchivesRoundTrip(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/archive")
	commit, err := s.Executor().ReadCommit(ctx, branchHead(t, s, p.Project, MainBranch))
	if err != nil {
		t.Fatal(err)
	}
	want := committedFiles(t, s, p.Project, "")
	dir := t.TempDir()
	check := func(files map[string]string, headers map[string]*tar.Header) {
		t.Helper()
		if !reflect.DeepEqual(files, want) {
			t.Fatalf("archive files %v, want %v", files, want)
		}
		for name, header := range headers {
			if !header.ModTime.Equal(commit.Time) || header.Uid != 0 || header.Gid != 0 {
				t.Errorf("%s: mtime %v uid %d gid %d", name, header.ModTime, header.Uid, header.Gid)
			}
			wantMode := int64(0o644)
			if header.Typeflag == tar.TypeDir || name == "bin/run" {
				wantMode = 0o755
			}
			if header.Mode != wantMode {
				t.Errorf("%s mode %o, want %o", name, header.Mode, wantMode)
			}
		}
		for _, d := range []string{"bin/", "src/", "src/deep/", "src/deep/er/"} {
			if headers[d] == nil || headers[d].Typeflag != tar.TypeDir {
				t.Errorf("missing directory entry %s", d)
			}
		}
	}

	to := filepath.Join(dir, "app.tar")
	result, err := s.Export(ctx, p.Project, ExportOptions{To: to, Format: "tar"}, nil)
	if err != nil || result.Format != "tar" || result.Files != len(want) {
		t.Fatalf("tar export: %+v, %v", result, err)
	}
	f, err := os.Open(to)
	if err != nil {
		t.Fatal(err)
	}
	check(readTar(t, f))
	f.Close()
	if info, _ := os.Stat(to); info.Mode().Perm() != 0o644 {
		t.Fatalf("archive mode %v", info.Mode())
	}

	to = filepath.Join(dir, "app.tgz")
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: to, Format: "tgz"}, nil); err != nil {
		t.Fatal(err)
	}
	f, err = os.Open(to)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	check(readTar(t, gz))
	f.Close()

	// stdout: only the archive, and it is the same bytes as the file.
	var out bytes.Buffer
	result, err = s.Export(ctx, p.Project, ExportOptions{To: ExportStdout, Format: "tar"}, &out)
	if err != nil || result.To != ExportStdout {
		t.Fatalf("stdout export: %+v, %v", result, err)
	}
	check(readTar(t, bytes.NewReader(out.Bytes())))
	fileBytes, _ := os.ReadFile(filepath.Join(dir, "app.tar"))
	if !bytes.Equal(fileBytes, out.Bytes()) {
		t.Fatal("stdout archive differs from the file archive")
	}
	var zipped bytes.Buffer
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: ExportStdout, Format: "tgz"}, &zipped); err != nil {
		t.Fatal(err)
	}
	gz, err = gzip.NewReader(&zipped)
	if err != nil {
		t.Fatal(err)
	}
	check(readTar(t, gz))
	for _, name := range siblings(t, dir) {
		if strings.Contains(name, exportTempMarker) {
			t.Fatalf("temporary leftover %s", name)
		}
	}
}

func TestExportEmptyProjectAndLargeFiles(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	empty := createProject(t, s, "apps/blank", nil)
	dir := t.TempDir()
	result, err := s.Export(ctx, empty.Project, ExportOptions{To: filepath.Join(dir, "d")}, nil)
	if err != nil || result.Files != 0 || result.Bytes != 0 {
		t.Fatalf("empty dir export: %+v, %v", result, err)
	}
	var out bytes.Buffer
	if _, err := s.Export(ctx, empty.Project, ExportOptions{To: ExportStdout, Format: "tar"}, &out); err != nil {
		t.Fatal(err)
	}
	if files, _ := readTar(t, &out); len(files) != 0 {
		t.Fatalf("empty archive has %v", files)
	}
	// Content larger than every internal buffer, exactly through the stream.
	big := strings.Repeat("0123456789abcdef", 1<<16+3)
	p := createProject(t, s, "apps/big", map[string]string{"big.txt": big, "small": "s"})
	var archive bytes.Buffer
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: ExportStdout, Format: "tar"}, &archive); err != nil {
		t.Fatal(err)
	}
	if files, _ := readTar(t, &archive); files["big.txt"] != big || files["small"] != "s" {
		t.Fatal("large file corrupted in the archive")
	}
}

// lookalikeTemps puts, beside each target, a folder and a file, old and new,
// whose names look like that target's temporaries. They are the user's. It
// returns their names, sorted, and a check that their contents are intact.
func lookalikeTemps(t *testing.T, targets ...string) (names []string, intact func()) {
	t.Helper()
	past := time.Now().Add(-72 * time.Hour)
	contents := map[string]string{}
	for _, target := range targets {
		for _, sibling := range []struct {
			suffix      string
			folder, old bool
		}{
			{"personal", true, true}, {"123456", false, true},
			{"987654", true, false}, {"notes", false, false},
		} {
			path := target + exportTempMarker + sibling.suffix
			names = append(names, filepath.Base(path))
			file := path
			if sibling.folder {
				file = filepath.Join(path, "keep")
			}
			contents[file] = "mine: " + sibling.suffix
			putFile(t, file, contents[file])
			if sibling.old {
				if err := os.Chtimes(path, past, past); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	sort.Strings(names)
	return names, func() {
		t.Helper()
		for file, want := range contents {
			if data, err := os.ReadFile(file); err != nil || string(data) != want {
				t.Errorf("sibling %s = %q, %v; want %q", file, data, err, want)
			}
		}
	}
}

func TestExportKeepsSiblingsThatLookTemporary(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/siblings")
	dir := t.TempDir()
	to, archive := filepath.Join(dir, "app"), filepath.Join(dir, "a.tar")
	names, intact := lookalikeTemps(t, to, archive)
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: to}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: archive, Format: "tar"}, nil); err != nil {
		t.Fatal(err)
	}
	want := append([]string{"a.tar", "app"}, names...)
	sort.Strings(want)
	if got := siblings(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("after both exports: %v, want %v", got, want)
	}
	intact()
}

// commitTree adds a commit whose tree holds exactly the given entries (path to
// mode and content), built with plumbing so it can hold what staging refuses.
func commitTree(t *testing.T, s *Store, project string, entries map[string][2]string) string {
	t.Helper()
	ctx := context.Background()
	ex := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, IndexFile: filepath.Join(t.TempDir(), "index")})
	run := func(stdin string, args ...string) string {
		t.Helper()
		opts := git.RunOptions{}
		if stdin != "" {
			opts.Stdin = strings.NewReader(stdin)
		}
		out, err := ex.Run(ctx, args, opts)
		if err != nil {
			t.Fatalf("git %v: %v", args, git.Failure(err))
		}
		return strings.TrimSpace(string(out))
	}
	for path, entry := range entries {
		oid := strings.Repeat("a", 40)
		if entry[0] != "160000" {
			oid = run(entry[1], "hash-object", "-w", "--stdin")
		}
		run("", "update-index", "--add", "--cacheinfo", entry[0]+","+oid+","+path)
	}
	tree := run("", "write-tree")
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := s.writeCommit(ctx, projectOptions(), commitInput{Tree: tree, Parent: head, Message: "Plumbing", Op: "commit"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), sha, head, "commit", projectOptions().Actor.String()); err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestExportSymlinksAreNeverFollowed(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/links", nil)
	commitTree(t, s, p.Project, map[string][2]string{
		"file.txt":     {"100644", "content\n"},
		"links/rel":    {"120000", "../file.txt"},
		"links/escape": {"120000", "../../../../etc/passwd"},
		"links/abs":    {"120000", "/etc/passwd"},
	})
	dir := t.TempDir()
	to := filepath.Join(dir, "out")
	result, err := s.Export(ctx, p.Project, ExportOptions{To: to}, nil)
	if err != nil || result.Files != 4 {
		t.Fatalf("export: %+v, %v", result, err)
	}
	for name, target := range map[string]string{"rel": "../file.txt", "escape": "../../../../etc/passwd", "abs": "/etc/passwd"} {
		got, err := os.Readlink(filepath.Join(to, "links", name))
		if err != nil || got != target {
			t.Errorf("link %s = %q, %v; want %q", name, got, err, target)
		}
	}
	if names := siblings(t, dir); !reflect.DeepEqual(names, []string{"out"}) {
		t.Fatalf("something was written beside the target: %v", names)
	}
	var out bytes.Buffer
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: ExportStdout, Format: "tar"}, &out); err != nil {
		t.Fatal(err)
	}
	_, headers := readTar(t, &out)
	for name, target := range map[string]string{"links/rel": "../file.txt", "links/escape": "../../../../etc/passwd", "links/abs": "/etc/passwd"} {
		if h := headers[name]; h == nil || h.Typeflag != tar.TypeSymlink || h.Linkname != target {
			t.Errorf("tar entry %s = %+v", name, h)
		}
	}
}

func TestExportRejectsGitlinksAndBadPaths(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	dir := t.TempDir()

	p := createProject(t, s, "apps/gitlink", nil)
	commitTree(t, s, p.Project, map[string][2]string{"a.txt": {"100644", "a\n"}, "sub": {"160000", ""}})
	to := filepath.Join(dir, "gitlink")
	_, err := s.Export(ctx, p.Project, ExportOptions{To: to}, nil)
	wantCode(t, err, clierr.NestedRepository)

	// A path staging would never accept fails midway, after "a-ok" was
	// written: the temporary directory must be removed and the target absent.
	q := createProject(t, s, "apps/badpath", nil)
	commitTree(t, s, q.Project, map[string][2]string{"a-ok": {"100644", "ok\n"}, "b\\c": {"100644", "bad\n"}})
	to = filepath.Join(dir, "badpath")
	_, err = s.Export(ctx, q.Project, ExportOptions{To: to}, nil)
	wantCode(t, err, clierr.InvalidPath)
	if names := siblings(t, dir); len(names) != 0 {
		t.Fatalf("failed exports left %v", names)
	}
	_, err = s.Export(ctx, q.Project, ExportOptions{To: filepath.Join(dir, "x.tar"), Format: "tar"}, nil)
	wantCode(t, err, clierr.InvalidPath)
	if names := siblings(t, dir); len(names) != 0 {
		t.Fatalf("failed archive export left %v", names)
	}
}

func TestExportRefusesTargetInsideStore(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/inside")
	realRoot, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	// A symlinked parent outside the store that points into it, and a dangling
	// symlink that will point to a not-yet-existing folder inside it.
	outside := t.TempDir()
	viaLink := filepath.Join(outside, "link")
	if err := os.Symlink(s.Root, viaLink); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(outside, "dangling")
	if err := os.Symlink(filepath.Join(s.Root, "not-yet", "x"), dangling); err != nil {
		t.Fatal(err)
	}
	targets := []string{
		s.Root,
		realRoot,
		filepath.Join(s.Root, "apps", "inside", "copy"),
		filepath.Join(s.Root, "apps", "inside", "copy", "nested"),
		filepath.Join(s.Root, ".store", "x"),
		filepath.Join(s.Root, "new", "deeper", "x"),
		filepath.Join(realRoot, "apps", "inside", "copy"),
		filepath.Join(viaLink, "apps", "inside", "copy"),
		filepath.Join(viaLink, "new", "x"),
		filepath.Join(s.Root, "apps", "..", "apps", "inside", "copy"),
		dangling,
	}
	for _, format := range []string{"dir", "tar", "tgz"} {
		for _, target := range targets {
			_, err := s.Export(ctx, p.Project, ExportOptions{To: target, Format: format}, nil)
			wantCode(t, err, clierr.InvalidArgument)
			e := clierr.From(err)
			abs, _ := filepath.Abs(target)
			if e.Message != "--to "+abs+" is inside the store "+s.Root {
				t.Fatalf("%s %s: message = %q", format, target, e.Message)
			}
			if len(e.Hints) != 1 || e.Hints[0].Text != "Export outside the store root, for example /tmp/inside." {
				t.Fatalf("%s %s: hints = %v", format, target, e.Hints)
			}
		}
	}
	// Nothing was created, in the workspace, clade's folder or the store root.
	for _, path := range []string{
		filepath.Join(s.Root, "apps", "inside", "copy"), filepath.Join(s.Root, ".store", "x"),
		filepath.Join(s.Root, "new"), filepath.Join(s.Root, "not-yet"),
	} {
		if _, err := os.Lstat(path); err == nil {
			t.Fatalf("%s was created", path)
		}
	}
	if names := siblings(t, filepath.Join(s.Root, "apps", "inside")); containsMarker(names) {
		t.Fatalf("temporary leftover in workspace: %v", names)
	}

	// A refused dir export must not touch a leftover temporary inside the store.
	stale := filepath.Join(s.Root, "apps", "inside", "copy"+exportTempMarker+"old")
	putFile(t, filepath.Join(stale, "f"), "x")
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	_, err = s.Export(ctx, p.Project, ExportOptions{To: filepath.Join(s.Root, "apps", "inside", "copy")}, nil)
	wantCode(t, err, clierr.InvalidArgument)
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("stale temporary inside the store was touched: %v", err)
	}
	if err := os.RemoveAll(stale); err != nil {
		t.Fatal(err)
	}

	// Paths that only share a prefix with the root, a symlink that points
	// away, and stdout are fine.
	sibling := s.Root + "-other"
	t.Cleanup(func() { _ = os.RemoveAll(sibling) })
	away := filepath.Join(outside, "away")
	if err := os.Symlink(outside, away); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{filepath.Join(sibling, "x"), filepath.Join(away, "export")} {
		if _, err := s.Export(ctx, p.Project, ExportOptions{To: target}, nil); err != nil {
			t.Fatalf("export to %s: %v", target, err)
		}
	}
	var buf bytes.Buffer
	if _, err := s.Export(ctx, p.Project, ExportOptions{To: ExportStdout, Format: "tar"}, &buf); err != nil || buf.Len() == 0 {
		t.Fatalf("stdout export: %v, %d bytes", err, buf.Len())
	}
}

func containsMarker(names []string) bool {
	for _, name := range names {
		if strings.Contains(name, exportTempMarker) {
			return true
		}
	}
	return false
}

func TestRealPathResolvesThroughMissingSegments(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	cycle := filepath.Join(dir, "cycle")
	if err := os.Symlink(cycle, cycle); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		filepath.Join(link, "a", "b"):  filepath.Join(real, "a", "b"),
		filepath.Join(link, "..", "x"): filepath.Join(dir, "x"),
		filepath.Join(real, "missing"): filepath.Join(real, "missing"),
		link:                           real,
	} {
		if got, err := realPath(in); err != nil || got != want {
			t.Fatalf("realPath(%s) = %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := realPath(cycle); err == nil {
		t.Fatalf("symlink loop resolved to %q", got)
	}
}

func TestRemoveEmptyTargetError(t *testing.T) {
	for _, cause := range []error{syscall.ENOTEMPTY, syscall.EEXIST, fs.ErrExist} {
		wantCode(t, removeEmptyTargetError("/x", &os.PathError{Op: "remove", Path: "/x", Err: cause}), clierr.ExportTargetExists)
	}
	for _, cause := range []error{syscall.EBUSY, syscall.EACCES, syscall.EPERM} {
		err := removeEmptyTargetError("/x", &os.PathError{Op: "remove", Path: "/x", Err: cause})
		wantCode(t, err, clierr.Internal)
		if e := clierr.From(err); !strings.Contains(e.Message, "replace empty export target at /x") || !errors.Is(err, cause) {
			t.Fatalf("%v: %v", cause, err)
		}
	}
}

func TestExportCancelledLeavesNothing(t *testing.T) {
	s := projectStore(t)
	p := exportFixture(t, s, "apps/cancel")
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.Export(ctx, p.Project, ExportOptions{To: filepath.Join(dir, "x")}, nil)
	if err == nil || clierr.From(err).Code != clierr.Interrupted {
		t.Fatalf("cancelled export: %v", err)
	}
	if names := siblings(t, dir); len(names) != 0 {
		t.Fatalf("leftovers: %v", names)
	}
}

// A failed or cancelled export removes the temporary it made, and nothing else.
func TestExportFailureRemovesOnlyItsOwnTemporary(t *testing.T) {
	s := projectStore(t)
	good := exportFixture(t, s, "apps/cancelled")
	// The second path fails midway, after the temporary was created.
	bad := createProject(t, s, "apps/failed", nil)
	commitTree(t, s, bad.Project, map[string][2]string{"a-ok": {"100644", "ok\n"}, "b\\c": {"100644", "bad\n"}})
	for _, format := range []string{"dir", "tar", "tgz"} {
		for _, how := range []string{"failed", "cancelled"} {
			t.Run(format+"/"+how, func(t *testing.T) {
				dir := t.TempDir()
				to := filepath.Join(dir, "out")
				names, intact := lookalikeTemps(t, to)
				project, code := bad.Project, clierr.InvalidPath
				if how == "cancelled" {
					project, code = good.Project, clierr.Interrupted
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				// Content is read once the temporary exists: note it then.
				var own []string
				ctx = git.WithInvocationObserver(ctx, func(args []string) {
					if len(args) != 2 || args[0] != "cat-file" || args[1] != "--batch" {
						return
					}
					for _, name := range siblings(t, dir) {
						if !slices.Contains(names, name) {
							own = append(own, name)
						}
					}
					if how == "cancelled" {
						cancel()
					}
				})
				_, err := s.Export(ctx, project, ExportOptions{To: to, Format: format}, nil)
				if err == nil || clierr.From(err).Code != code {
					t.Fatalf("export: %v, want %s", err, code)
				}
				if len(own) != 1 || !strings.HasPrefix(own[0], "out"+exportTempMarker) {
					t.Fatalf("temporary of this run: %v", own)
				}
				if got := siblings(t, dir); !reflect.DeepEqual(got, names) {
					t.Errorf("left beside the target: %v, want %v", got, names)
				}
				intact()
			})
		}
	}
}

func TestRefAndPlainGit(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := exportFixture(t, s, "apps/ref")
	b := createBranch(t, s, p.Project, "agent/run-1", "@main")
	putFile(t, filepath.Join(b.Workspace, "README.md"), "branch\n")
	branchHeadSHA := commitOn(t, s, p.Project, "agent/run-1", "Branch change").Head

	main, err := s.Ref(ctx, p.Project, "")
	if err != nil || main.Ref != "refs/heads/projects/apps/ref/_b/main" || main.Branch != "main" || main.Head != branchHead(t, s, p.Project, MainBranch) {
		t.Fatalf("main ref: %+v, %v", main, err)
	}
	feature, err := s.Ref(ctx, p.Project, "agent/run-1")
	if err != nil || feature.Ref != "refs/heads/projects/apps/ref/_b/agent/run-1" || feature.Head != branchHeadSHA {
		t.Fatalf("branch ref: %+v, %v", feature, err)
	}
	_, err = s.Ref(ctx, "apps/missing", "")
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.Ref(ctx, p.Project, "nope")
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Ref(ctx, "Bad Project", "")
	wantCode(t, err, clierr.InvalidProjectID)

	// Plain git reads the store through the printed names.
	gitDir := s.GitDir
	archive, err := exec.Command("git", "--git-dir="+gitDir, "archive", main.Ref).Output()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := readTar(t, bytes.NewReader(archive))
	if files["README.md"] != "# readme\n" || files["bin/run"] == "" {
		t.Fatalf("git archive: %v", files)
	}
	scratch := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "scratch"}, {"fetch", "-q", gitDir, feature.Ref + ":refs/heads/fetched"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = scratch
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command("git", "rev-parse", "fetched")
	cmd.Dir = scratch
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != branchHeadSHA {
		t.Fatalf("fetched %q, %v; want %s", out, err, branchHeadSHA)
	}
}

// The archive is a function of the commit alone, so a deploy can compare
// checksums of two exports.
func TestExportArchiveIsDeterministic(t *testing.T) {
	s := projectStore(t)
	p := exportFixture(t, s, "apps/stable")
	var first []byte
	for i := 0; i < 2; i++ {
		var out bytes.Buffer
		if _, err := s.Export(context.Background(), p.Project, ExportOptions{To: ExportStdout, Format: "tgz"}, &out); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = out.Bytes()
		} else if !bytes.Equal(first, out.Bytes()) {
			t.Fatal("two exports of one commit differ")
		}
	}
}

// Content is streamed through a single cat-file process, not one process per
// file.
func TestExportUsesOneBlobProcess(t *testing.T) {
	s := projectStore(t)
	p := exportFixture(t, s, "apps/process")
	var mu sync.Mutex
	var calls [][]string
	ctx := git.WithInvocationObserver(context.Background(), func(args []string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, args)
	})
	result, err := s.Export(ctx, p.Project, ExportOptions{To: filepath.Join(t.TempDir(), "out")}, nil)
	if err != nil || result.Files < 5 {
		t.Fatalf("export: %+v, %v", result, err)
	}
	catFiles := 0
	for _, args := range calls {
		if args[0] == "cat-file" && len(args) == 2 && args[1] == "--batch" {
			catFiles++
		} else if args[0] == "cat-file" && args[1] == "blob" {
			t.Fatalf("one process per file: %v", args)
		}
	}
	if catFiles != 1 {
		t.Fatalf("%d cat-file --batch processes", catFiles)
	}
}
