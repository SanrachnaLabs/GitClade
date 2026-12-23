package git

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func objectCommit(t *testing.T, e *Executor, tree, parent, message string) string {
	t.Helper()
	args := []string{"commit-tree", tree}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	out, err := e.Run(context.Background(), args, RunOptions{Stdin: strings.NewReader(message + "\n"), Identity: &CommitIdentity{AuthorName: "test", AuthorEmail: "test@example.invalid", CommitterName: "clade", CommitterEmail: "clade@system.clade.invalid", Time: time.Date(2026, 12, 10, 16, 2, 11, 0, time.UTC)}})
	if err != nil {
		t.Fatal(Failure(err))
	}
	return strings.TrimSpace(string(out))
}

func TestRevisionCandidateFiltering(t *testing.T) {
	e := testExecutor(t)
	ctx := context.Background()
	tree := mustRun(t, e, "mktree")
	root := objectCommit(t, e, tree, "", "root")
	head := objectCommit(t, e, tree, root, "child")
	other := objectCommit(t, e, tree, "", "private other project")
	out, err := e.Run(ctx, []string{"hash-object", "-w", "--stdin"}, RunOptions{Stdin: strings.NewReader("private blob")})
	if err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(string(out))
	got, err := e.resolveCandidates(ctx, "apps/a", Heads{Current: head}, "1234567", []string{other, blob, tree, root})
	if err != nil || got != root {
		t.Fatalf("filtered single = %s, %v", got, err)
	}
	_, err = e.resolveCandidates(ctx, "apps/a", Heads{Current: head}, "1234567", []string{other, root, head, blob, root})
	if err == nil || clierr.From(err).Code != clierr.AmbiguousRevision {
		t.Fatalf("ambiguity = %v", err)
	}
	want := []string{root, head}
	sort.Strings(want)
	if !reflect.DeepEqual(clierr.From(err).Details, want) || strings.Contains(err.Error(), other) {
		t.Fatalf("candidate leak: %+v", clierr.From(err))
	}
	_, err = e.resolveCandidates(ctx, "apps/a", Heads{Current: head}, "1234567", []string{other, blob, tree})
	if err == nil || clierr.From(err).Code != clierr.RevisionNotFound {
		t.Fatalf("no reachable candidate = %v", err)
	}
	for _, rev := range []string{"HEAD", "HEAD~1", root[:7], root} {
		want := root
		if rev == "HEAD" {
			want = head
		}
		got, err := e.ResolveRevision(ctx, "apps/a", Heads{Current: head}, rev)
		if err != nil || got != want {
			t.Fatalf("resolve %s = %s, %v", rev, got, err)
		}
	}
	for _, rev := range []string{"HEAD~2", other, blob, tree, strings.Repeat("f", 40)} {
		_, err := e.ResolveRevision(ctx, "apps/a", Heads{Current: head}, rev)
		if err == nil || clierr.From(err).Code != clierr.RevisionNotFound {
			t.Fatalf("invalid project revision %s = %v", rev, err)
		}
	}
}

func TestCASAndObjectFormats(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".store/tmp"), 0755); err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(root, ".store/repo.git")
			bootstrap := New(Config{Root: root})
			mustRun(t, bootstrap, "init", "--bare", "--object-format="+format, "--", repo)
			e := New(Config{Root: root, GitDir: repo})
			ctx := context.Background()
			tree := mustRun(t, e, "mktree")
			a := objectCommit(t, e, tree, "", "A")
			b := objectCommit(t, e, tree, a, "B")
			ref := "refs/heads/projects/apps/a/_b/main"
			if err := e.UpdateRef(ctx, ref, a, "", "create", "agent:test"); err != nil {
				t.Fatal(err)
			}
			if err := e.UpdateRef(ctx, ref, b, a, "commit", "agent:test"); err != nil {
				t.Fatal(err)
			}
			for _, old := range []string{"", a} {
				err := e.UpdateRef(ctx, ref, a, old, "commit", "agent:test")
				if err == nil || clierr.From(err).Code != clierr.HeadMoved || clierr.ExitCode(err) != 3 {
					t.Fatalf("CAS = %v", err)
				}
				if got := mustRun(t, e, "rev-parse", ref); got != b {
					t.Fatal("failed CAS changed ref")
				}
			}
			mustRun(t, e, "update-ref", "-d", ref, b)
			err := e.UpdateRef(ctx, ref, a, b, "commit", "agent:test")
			if err == nil || clierr.From(err).Code != clierr.HeadMoved {
				t.Fatalf("deleted ref CAS = %v", err)
			}
		})
	}
}

func TestIdentityEnvironmentIsExplicit(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "poison")
	t.Setenv("GIT_AUTHOR_EMAIL", "poison@example.invalid")
	t.Setenv("GIT_AUTHOR_DATE", "2000-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_NAME", "poison")
	t.Setenv("GIT_COMMITTER_EMAIL", "poison@example.invalid")
	t.Setenv("GIT_COMMITTER_DATE", "2000-01-01T00:00:00Z")
	e := testExecutor(t)
	tree := mustRun(t, e, "mktree")
	sha := objectCommit(t, e, tree, "", "message")
	raw := mustRun(t, e, "cat-file", "commit", sha)
	if strings.Contains(raw, "poison") || !strings.Contains(raw, "author test <test@example.invalid> 1796918531 +0000") {
		t.Fatalf("identity not isolated: %s", raw)
	}
}

func TestObjectParsers(t *testing.T) {
	for _, bad := range []string{"unterminated", "100644 abc 0\tfile", "100644 abc 2\tfile\x00", "bad\x00"} {
		if _, err := ParseIndex([]byte(bad)); err == nil {
			t.Errorf("accepted index %q", bad)
		}
	}
	entries, err := ParseIndex([]byte("100644 abc 0 42\tfile with spaces\x00120000 def 0 4\tlink\x00"))
	if err != nil || len(entries) != 2 || entries[0].Path != "file with spaces" {
		t.Fatalf("index = %+v, %v", entries, err)
	}
	for _, bad := range []string{"unterminated", "a\x00parents\x00not-time\x00message\x00", "a\x00\x001\x00message\x00trailing"} {
		if _, err := ParseCommits([]byte(bad)); err == nil {
			t.Errorf("accepted commit %q", bad)
		}
	}
	for _, message := range []string{"Subject\n\nBody\n", "Subject\n\nUnrelated: ordinary trailer\n"} {
		commits, err := ParseCommits([]byte("abc\x00\x001\x00Author Name\x00" + message + "\x00"))
		if err != nil || len(commits) != 1 || commits[0].Subject != "Subject" || commits[0].Actor != "" || commits[0].Body == "" {
			t.Fatalf("ordinary commit = %+v, %v", commits, err)
		}
	}
}
