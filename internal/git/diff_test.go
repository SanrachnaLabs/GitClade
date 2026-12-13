package git

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func TestTreeChangesPreserveNULDelimitedPaths(t *testing.T) {
	e := testExecutor(t)
	work := filepath.Join(e.config.Root, "work")
	if err := os.Mkdir(work, 0755); err != nil {
		t.Fatal(err)
	}
	workspace := New(Config{Root: e.config.Root, GitDir: e.config.GitDir, WorkTree: work, IndexFile: filepath.Join(e.config.Root, ".store/index")})
	empty := mustRun(t, e, "mktree")
	names := []string{"-leading", ":colon", "a\ttab", "b\nnewline", "quote\"slash\\", "space in name", "日本語"}
	want := make([]FileChange, len(names))
	for i, path := range names {
		if err := os.WriteFile(filepath.Join(work, path), []byte("new\n"), 0644); err != nil {
			t.Fatal(err)
		}
		want[i] = FileChange{Path: path, Status: "A", Additions: 1}
	}
	mustRun(t, workspace, "add", "-A", "--", ".")
	tree := mustRun(t, workspace, "write-tree")
	got, err := e.TreeChanges(context.Background(), empty, tree)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("diff paths = %+v, %v; want %+v", got, err, want)
	}
}

func TestCombinedTreeChanges(t *testing.T) {
	e := testExecutor(t)
	work := filepath.Join(e.config.Root, "work")
	if err := os.Mkdir(work, 0755); err != nil {
		t.Fatal(err)
	}
	w := New(Config{Root: e.config.Root, GitDir: e.config.GitDir, WorkTree: work, IndexFile: filepath.Join(e.config.Root, ".store", "index")})
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"binary": "\x00old", "deleted": "gone\n", "mode": "same\n", "modified": "old\n"} {
		write(name, content)
	}
	mustRun(t, w, "add", "-A", "--", ".")
	tree := mustRun(t, w, "write-tree")
	head := objectCommit(t, e, tree, "", "initial")
	write("binary", "\x00new")
	write("modified", "new\nmore\n")
	write("added", "added\n")
	if err := os.Remove(filepath.Join(work, "deleted")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(work, "mode"), 0755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, w, "add", "-A", "--", ".")
	newTree := mustRun(t, w, "write-tree")
	want := []FileChange{{Path: "added", Status: "A", Additions: 1}, {Path: "binary", Status: "M", Binary: true}, {Path: "deleted", Status: "D", Deletions: 1}, {Path: "mode", Status: "M"}, {Path: "modified", Status: "M", Additions: 2, Deletions: 1}}
	calls := 0
	ctx := WithInvocationObserver(context.Background(), func([]string) { calls++ })
	got, err := e.TreeChanges(ctx, head, newTree)
	if err != nil || !reflect.DeepEqual(got, want) || calls != 1 {
		t.Fatalf("combined diff = %+v, %v (%d calls); want %+v", got, err, calls, want)
	}
	empty, err := e.TreeChanges(ctx, head, tree)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty diff = %+v, %v", empty, err)
	}
}

func TestCombinedTreeChangesRejectsMismatches(t *testing.T) {
	raw := ":100644 100644 a b M\x00file\x00"
	stat := "1\t2\tfile\x00"
	for _, output := range []string{
		raw, stat, raw + "1\t2\tother\x00", raw + stat + stat,
		raw + raw + stat, raw + stat[:len(stat)-1], raw + "-\t2\tfile\x00",
		":100644 100644 a b M\x00", raw + "garbage\x00", stat + raw,
	} {
		if _, err := parseCombinedTreeChanges([]byte(output)); err == nil || clierr.From(err).Code != clierr.Internal {
			t.Errorf("accepted inconsistent combined diff %q: %v", output, err)
		}
	}
}

func TestTreeChangesParserRejectsIncompleteRecords(t *testing.T) {
	raw := ":100644 100644 a b M\x00file\x00"
	stat := "1\t2\tfile\x00"
	for _, tc := range []struct{ raw, stat string }{
		{raw[:len(raw)-1], stat}, {raw, stat[:len(stat)-1]}, {raw, ""},
		{"invalid\x00file\x00", stat}, {":100644 100644 a b R100\x00file\x00", stat},
		{raw, "1\t2\tother\x00"}, {raw, "-\t2\tfile\x00"}, {raw, "1\t-2\tfile\x00"},
		{raw + raw, stat + stat}, {raw, "bad\x00"}, {raw, "1\t2\tfile\x00" + stat},
	} {
		if _, err := parseTreeChanges([]byte(tc.raw), []byte(tc.stat)); err == nil {
			t.Errorf("accepted raw=%q stat=%q", tc.raw, tc.stat)
		}
	}
}
