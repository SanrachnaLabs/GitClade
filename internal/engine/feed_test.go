package engine

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func actorOptions(actor string) Options {
	opts := projectOptions()
	opts.Actor, _ = ParseActor(actor)
	return opts
}

func newCursor(t *testing.T, s *Store) string {
	t.Helper()
	result, err := s.Changes(context.Background(), ChangesOptions{})
	if err != nil || len(result.Changes) != 0 {
		t.Fatalf("fresh cursor: %+v, %v", result, err)
	}
	return result.Cursor
}

// poll asks for the changes since cursor and returns the next cursor.
func poll(t *testing.T, s *Store, cursor string, opts ChangesOptions) (ChangesResult, string) {
	t.Helper()
	opts.Since = cursor
	result, err := s.Changes(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return result, result.Cursor
}

// onlyChange expects exactly one change and returns it.
func onlyChange(t *testing.T, result ChangesResult) Change {
	t.Helper()
	if len(result.Changes) != 1 {
		t.Fatalf("changes = %+v, want exactly one", result.Changes)
	}
	return result.Changes[0]
}

func wantChange(t *testing.T, c Change, project, branch, op, actor string) {
	t.Helper()
	if c.Project != project || c.Branch != branch || c.Op != op || c.Actor != actor {
		t.Fatalf("change = %s@%s %s by %q, want %s@%s %s by %q (%+v)", c.Project, c.Branch, c.Op, c.Actor, project, branch, op, actor, c)
	}
	if last := c.Updates[len(c.Updates)-1]; last.Op != c.Op || last.Actor != c.Actor || !last.Time.Equal(c.Time) || last.New != c.New {
		t.Fatalf("change %+v disagrees with its last update", c)
	}
}

func snapshotFiles(t *testing.T, s *Store) []string {
	t.Helper()
	entries, err := os.ReadDir(s.changesDir())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func commitFile(t *testing.T, s *Store, p ProjectResult, actor, content string) CommitResult {
	t.Helper()
	putFile(t, filepath.Join(p.Workspace, "file"), content)
	result, err := s.Commit(context.Background(), actorOptions(actor), p.Project, CommitOptions{Message: "Change " + content})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestChangesNoChangeKeepsCursorAndWritesNothing(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/quiet", map[string]string{"file": "one\n"})
	cursor := newCursor(t, s)
	if !cursorPattern.MatchString(cursor) {
		t.Fatalf("cursor = %q", cursor)
	}
	files := snapshotFiles(t, s)
	if !reflect.DeepEqual(files, []string{cursor + ".snap"}) {
		t.Fatalf("snapshot files = %v", files)
	}
	// Asking for a fresh cursor again names the same state, with no new file.
	if again := newCursor(t, s); again != cursor {
		t.Fatalf("fresh cursor changed: %s != %s", again, cursor)
	}
	for i := 0; i < 3; i++ {
		result, next := poll(t, s, cursor, ChangesOptions{})
		if len(result.Changes) != 0 || result.Omitted != 0 || next != cursor {
			t.Fatalf("quiet poll = %+v, %s", result, next)
		}
	}
	if after := snapshotFiles(t, s); !reflect.DeepEqual(after, files) {
		t.Fatalf("a quiet poll wrote %v", after)
	}
	// A state seen before names its old snapshot again, and writes nothing.
	p := createProject(t, s, "apps/other", map[string]string{"file": "one\n"})
	home := runStore(t, s, "rev-parse", s.MainRef(p.Project))
	_, moved := poll(t, s, cursor, ChangesOptions{})
	if moved == cursor || len(snapshotFiles(t, s)) != 2 {
		t.Fatalf("moved cursor %s, files %v", moved, snapshotFiles(t, s))
	}
	runStore(t, s, "update-ref", "-d", s.MainRef(p.Project))
	if back, _ := poll(t, s, moved, ChangesOptions{}); len(back.Changes) != 1 || back.Cursor != cursor || len(snapshotFiles(t, s)) != 2 {
		t.Fatalf("back = %+v, files %v", back, snapshotFiles(t, s))
	}
	_ = home
}

func tombstoneOf(t *testing.T, s *Store, project string) (string, string, bool) {
	t.Helper()
	refs, err := s.Executor().DeletedRefs(context.Background(), "refs/clade/deleted/"+project+"/")
	if err != nil || len(refs) == 0 {
		return "", "", false
	}
	return refs[0].Ref, refs[0].Commit, true
}

func TestChangesSnapshotFormat(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/format", map[string]string{"file": "one\n"})
	if _, err := s.CreateBranch(context.Background(), projectOptions(), p.Project, "feature", BranchCreateOptions{}); err != nil {
		t.Fatal(err)
	}
	cursor := newCursor(t, s)
	data, err := os.ReadFile(filepath.Join(s.Root, ".store", "changes", cursor+".snap"))
	if err != nil {
		t.Fatal(err)
	}
	zip, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(zip)
	want := fmt.Sprintf("refs/heads/projects/apps/format/_b/feature %s\nrefs/heads/projects/apps/format/_b/main %s\n", p.Head, p.Head)
	if string(content) != want {
		t.Fatalf("snapshot content:\n%q\nwant:\n%q", content, want)
	}
	// Same content, same bytes: no timestamp inside the gzip header.
	if id, again := encodeSnapshot([]git.FeedRef{{Name: "refs/heads/projects/apps/format/_b/feature", SHA: p.Head}, {Name: "refs/heads/projects/apps/format/_b/main", SHA: p.Head}}); id != cursor || string(again) != want {
		t.Fatalf("encode = %s %q", id, again)
	}
	if info, err := os.Stat(filepath.Join(s.Root, ".store", "changes", cursor+".snap")); err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("snapshot mode: %v, %v", info, err)
	}
	// Writing leaves no temp file behind.
	if entries, _ := os.ReadDir(filepath.Join(s.Root, ".store", "tmp")); len(entries) != 0 {
		t.Fatalf("tmp has %d entries", len(entries))
	}
}

func TestChangesEveryOperationShowsOnceWithOpAndActor(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	cursor := newCursor(t, s)
	next := func(opts ChangesOptions) Change {
		t.Helper()
		result, c := poll(t, s, cursor, opts)
		cursor = c
		change := onlyChange(t, result)
		// The same state again shows nothing.
		if again, _ := poll(t, s, cursor, opts); len(again.Changes) != 0 {
			t.Fatalf("change shown twice: %+v", again.Changes)
		}
		return change
	}

	// create
	p := createProject(t, s, "apps/feed", map[string]string{"file": "one\n"})
	c := next(ChangesOptions{})
	wantChange(t, c, "apps/feed", "main", "create", "agent:builder-7")
	if c.Old != "" || c.New != p.Head || len(c.Updates) != 1 || c.Time.IsZero() || time.Since(c.Time) > time.Minute {
		t.Fatalf("create = %+v", c)
	}

	// commit
	commit := commitFile(t, s, p, "agent:builder-9", "two\n")
	c = next(ChangesOptions{})
	wantChange(t, c, "apps/feed", "main", "commit", "agent:builder-9")
	if c.Old != p.Head || c.New != commit.Head {
		t.Fatalf("commit = %+v", c)
	}

	// fork
	if _, err := s.Fork(ctx, actorOptions("agent:builder-2"), "apps/feed", "apps/feed-copy", ForkOptions{}); err != nil {
		t.Fatal(err)
	}
	c = next(ChangesOptions{})
	wantChange(t, c, "apps/feed-copy", "main", "fork", "agent:builder-2")
	if c.Old != "" || c.New == "" || c.New == commit.Head { // a fork makes its own first commit
		t.Fatalf("fork = %+v", c)
	}

	// branch create: not shown unless every branch is asked for.
	branch, err := s.CreateBranch(ctx, actorOptions("agent:builder-3"), "apps/feed", "feature", BranchCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if hidden, c2 := poll(t, s, cursor, ChangesOptions{}); len(hidden.Changes) != 0 {
		t.Fatalf("main-only poll showed %+v", hidden.Changes)
	} else {
		// Polling with a cursor but not keeping it: the same change is still there.
		visible, _ := poll(t, s, cursor, ChangesOptions{AllBranches: true})
		c = onlyChange(t, visible)
		wantChange(t, c, "apps/feed", "feature", "branch-create", "agent:builder-3")
		if c.Old != "" || c.New != commit.Head {
			t.Fatalf("branch create = %+v", c)
		}
		cursor = c2
	}

	// merge (fast-forward): the feature branch commits, then main follows it.
	putFile(t, filepath.Join(branch.Workspace, "file"), "three\n")
	featureCommit, err := s.Commit(ctx, actorOptions("agent:builder-3"), "apps/feed", CommitOptions{Branch: "feature", Message: "Feature"})
	if err != nil {
		t.Fatal(err)
	}
	cursor = pollKeep(t, s, cursor, ChangesOptions{AllBranches: true}, "apps/feed", "feature", "commit", "agent:builder-3")
	if _, err := s.Merge(ctx, actorOptions("user:sahil"), "apps/feed", "feature", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	c = next(ChangesOptions{})
	wantChange(t, c, "apps/feed", "main", "merge", "user:sahil")
	if c.Old != commit.Head || c.New != featureCommit.Head {
		t.Fatalf("merge = %+v", c)
	}

	// delete and undelete of the whole project (main and feature).
	if _, err := s.Delete(ctx, actorOptions("user:sahil"), "apps/feed", DeleteOptions{Confirm: "apps/feed"}); err != nil {
		t.Fatal(err)
	}
	c = next(ChangesOptions{})
	wantChange(t, c, "apps/feed", "main", "delete", "user:sahil")
	if c.Old != featureCommit.Head || c.New != "" || len(c.Updates) != 1 || c.Updates[0].New != "" {
		t.Fatalf("delete = %+v", c)
	}
	if _, err := s.Undelete(ctx, actorOptions("user:ann"), "apps/feed", UndeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c = next(ChangesOptions{})
	wantChange(t, c, "apps/feed", "main", "undelete", "user:ann")
	if c.Old != "" || c.New != featureCommit.Head {
		t.Fatalf("undelete = %+v", c)
	}

	// A single branch deleted and brought back is reported the same way.
	if _, err := s.DeleteBranch(ctx, actorOptions("agent:builder-5"), "apps/feed", "feature", BranchDeleteOptions{Confirm: "feature"}); err != nil {
		t.Fatal(err)
	}
	cursor = pollKeep(t, s, cursor, ChangesOptions{AllBranches: true}, "apps/feed", "feature", "delete", "agent:builder-5")
}

// pollKeep expects exactly one change, checks it and returns the next cursor.
func pollKeep(t *testing.T, s *Store, cursor string, opts ChangesOptions, project, branch, op, actor string) string {
	t.Helper()
	result, next := poll(t, s, cursor, opts)
	wantChange(t, onlyChange(t, result), project, branch, op, actor)
	return next
}

func TestChangesDeleteWithoutTombstoneOrReflog(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/raw", map[string]string{"file": "one\n"})
	cursor := newCursor(t, s)
	// Raw git removes the ref: no tombstone, so only an outside tool did it.
	runStore(t, s, "update-ref", "-d", s.MainRef(p.Project))
	result, _ := poll(t, s, cursor, ChangesOptions{})
	c := onlyChange(t, result)
	wantChange(t, c, "apps/raw", "main", "external", "")
	if c.Old != p.Head || c.New != "" {
		t.Fatalf("raw delete = %+v", c)
	}
}

func runStore(t *testing.T, s *Store, args ...string) string {
	t.Helper()
	out, err := s.Executor().Run(context.Background(), args, git.RunOptions{})
	if err != nil {
		t.Fatalf("git %v: %v", args, git.Failure(err))
	}
	return strings.TrimSpace(string(out))
}

func TestChangesTwoCommitsOneLineTwoUpdates(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/twice", map[string]string{"file": "one\n"})
	cursor := newCursor(t, s)
	first := commitFile(t, s, p, "agent:builder-1", "two\n")
	second := commitFile(t, s, p, "agent:builder-2", "three\n")
	result, cursor := poll(t, s, cursor, ChangesOptions{})
	c := onlyChange(t, result)
	wantChange(t, c, "apps/twice", "main", "commit", "agent:builder-2")
	if c.Old != p.Head || c.New != second.Head || len(c.Updates) != 2 {
		t.Fatalf("change = %+v", c)
	}
	want := []ChangeUpdate{
		{Op: "commit", Actor: "agent:builder-1", Old: p.Head, New: first.Head},
		{Op: "commit", Actor: "agent:builder-2", Old: first.Head, New: second.Head},
	}
	for i, u := range c.Updates {
		if u.Op != want[i].Op || u.Actor != want[i].Actor || u.Old != want[i].Old || u.New != want[i].New || u.Time.IsZero() {
			t.Fatalf("update %d = %+v, want %+v", i, u, want[i])
		}
	}
	// Commits made before the cursor don't come back as earlier updates.
	third := commitFile(t, s, p, "agent:builder-3", "four\n")
	result, _ = poll(t, s, cursor, ChangesOptions{})
	c = onlyChange(t, result)
	if len(c.Updates) != 1 || c.Old != second.Head || c.New != third.Head {
		t.Fatalf("third = %+v", c)
	}
}

func TestChangesRawGitUpdateIsExternal(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/ext", map[string]string{"file": "one\n"})
	other := createProject(t, s, "apps/ext-other", map[string]string{"file": "two\n"})
	cursor := newCursor(t, s)
	runStore(t, s, "update-ref", s.MainRef(p.Project), other.Head)
	result, cursor := poll(t, s, cursor, ChangesOptions{})
	c := onlyChange(t, result)
	wantChange(t, c, "apps/ext", "main", "external", "")
	if c.Old != p.Head || c.New != other.Head {
		t.Fatalf("external = %+v", c)
	}
	// A message that merely looks like clade's is not clade's.
	for _, message := range []string{"clade commit someone", "clade commit user:bad actor", "commit agent:x", "clade commit agent:x extra", "clade Commit agent:x"} {
		runStore(t, s, "update-ref", "-m", message, s.MainRef(p.Project), p.Head)
		result, cursor = poll(t, s, cursor, ChangesOptions{})
		wantChange(t, onlyChange(t, result), "apps/ext", "main", "external", "")
		runStore(t, s, "update-ref", s.MainRef(p.Project), other.Head)
		_, cursor = poll(t, s, cursor, ChangesOptions{})
	}
	// Clade writes after the raw one are still named.
	commit := commitFile(t, s, p, "agent:builder-4", "three\n")
	result, _ = poll(t, s, cursor, ChangesOptions{})
	wantChange(t, onlyChange(t, result), "apps/ext", "main", "commit", "agent:builder-4")
	_ = commit
}

// The "kill after the ref update" case: a ref that moved with nothing in the
// reflog to explain it is still reported, as `unknown`, because the feed reads
// the refs and the reflog only explains them.
func TestChangesRefMovedWithoutReflogEntryIsUnknown(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/lost", map[string]string{"file": "one\n"})
	other := createProject(t, s, "apps/lost-other", map[string]string{"file": "two\n"})
	cursor := newCursor(t, s)
	runStore(t, s, "update-ref", s.MainRef(p.Project), other.Head)
	runStore(t, s, "reflog", "expire", "--expire=all", s.MainRef(p.Project))
	result, cursor := poll(t, s, cursor, ChangesOptions{})
	c := onlyChange(t, result)
	wantChange(t, c, "apps/lost", "main", "unknown", "")
	if c.Old != p.Head || c.New != other.Head || time.Since(c.Time) > time.Minute {
		t.Fatalf("unknown = %+v", c)
	}
	// A logged commit followed by an unlogged move: both are accounted for.
	commit := commitFile(t, s, p, "agent:builder-4", "three\n")
	runStore(t, s, "update-ref", s.MainRef(p.Project), p.Head)
	runStore(t, s, "reflog", "expire", "--expire=all", "--updateref", "--rewrite", s.MainRef(p.Project))
	result, cursor = poll(t, s, cursor, ChangesOptions{})
	c = onlyChange(t, result)
	if c.Op != "unknown" || c.New != p.Head || c.Old != other.Head {
		t.Fatalf("partly logged = %+v (commit %s)", c, commit.Head)
	}
	// Deleted with a tombstone whose log is gone.
	if _, err := s.Delete(context.Background(), actorOptions("user:sahil"), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	tomb, _, _ := tombstoneOf(t, s, p.Project)
	runStore(t, s, "reflog", "expire", "--expire=all", tomb)
	result, _ = poll(t, s, cursor, ChangesOptions{})
	wantChange(t, onlyChange(t, result), "apps/lost", "main", "unknown", "")
}

func TestChangesProjectPatternsAndBranches(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	apps := createProject(t, s, "apps/sales", map[string]string{"file": "one\n"})
	hr := createProject(t, s, "apps/hr", map[string]string{"file": "one\n"})
	tpl := createProject(t, s, "templates/react", map[string]string{"file": "one\n"})
	nested := createProject(t, s, "f1/a/deep", map[string]string{"file": "one\n"})
	if _, err := s.CreateBranch(ctx, projectOptions(), apps.Project, "feature", BranchCreateOptions{}); err != nil {
		t.Fatal(err)
	}
	cursor := newCursor(t, s)
	for _, p := range []ProjectResult{apps, hr, tpl, nested} {
		commitFile(t, s, p, "agent:builder-1", "two\n")
	}
	names := func(opts ChangesOptions) []string {
		t.Helper()
		result, _ := poll(t, s, cursor, opts)
		var out []string
		for _, c := range result.Changes {
			out = append(out, c.Project+"@"+c.Branch)
		}
		sortStrings(out)
		return out
	}
	cases := []struct {
		name string
		opts ChangesOptions
		want []string
	}{
		{"all projects", ChangesOptions{}, []string{"apps/hr@main", "apps/sales@main", "f1/a/deep@main", "templates/react@main"}},
		{"one folder", ChangesOptions{Projects: []string{"apps/*"}}, []string{"apps/hr@main", "apps/sales@main"}},
		{"two patterns", ChangesOptions{Projects: []string{"apps/hr", "templates/*"}}, []string{"apps/hr@main", "templates/react@main"}},
		{"negation", ChangesOptions{Projects: []string{"apps/*", "!apps/hr"}}, []string{"apps/sales@main"}},
		{"folder takes children", ChangesOptions{Projects: []string{"f1/"}}, []string{"f1/a/deep@main"}},
		{"match anywhere", ChangesOptions{Projects: []string{"deep"}}, []string{"f1/a/deep@main"}},
		{"no match", ChangesOptions{Projects: []string{"nothing/*"}}, nil},
	}
	for _, tc := range cases {
		if got := names(tc.opts); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// Other branches only with --all-branches, and the patterns still apply.
	putFile(t, filepath.Join(s.BranchWorkspace(apps.Project, "feature"), "file"), "branch\n")
	if _, err := s.Commit(ctx, projectOptions(), apps.Project, CommitOptions{Branch: "feature", Message: "Branch"}); err != nil {
		t.Fatal(err)
	}
	if got, want := names(ChangesOptions{AllBranches: true, Projects: []string{"apps/sales"}}), []string{"apps/sales@feature", "apps/sales@main"}; !reflect.DeepEqual(got, want) {
		t.Errorf("all branches: %v, want %v", got, want)
	}
	if got, want := names(ChangesOptions{Projects: []string{"apps/sales"}}), []string{"apps/sales@main"}; !reflect.DeepEqual(got, want) {
		t.Errorf("main only: %v, want %v", got, want)
	}
	// The cursor advances past changes the filter hid.
	_, next := poll(t, s, cursor, ChangesOptions{Projects: []string{"nothing/*"}})
	if again, _ := poll(t, s, next, ChangesOptions{}); len(again.Changes) != 0 {
		t.Fatalf("filtered changes came back: %+v", again.Changes)
	}
}

func sortStrings(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// changedNames lists "project@branch" of the changes.
func changedNames(result ChangesResult) []string {
	var names []string
	for _, c := range result.Changes {
		names = append(names, c.Project+"@"+c.Branch)
	}
	return names
}

func TestChangesLimitContinuesWithOmittedChanges(t *testing.T) {
	s := projectStore(t)
	cursor := newCursor(t, s)
	for i := 0; i < 3; i++ {
		createProject(t, s, fmt.Sprintf("apps/p-%d", i), map[string]string{"file": "one\n"})
	}
	current := newCursor(t, s)

	first, next := poll(t, s, cursor, ChangesOptions{Limit: 2})
	if len(first.Changes) != 2 || first.Omitted != 1 || next == current || next == cursor {
		t.Fatalf("first = %d changes, %d omitted, cursor %s", len(first.Changes), first.Omitted, next)
	}
	for i := 1; i < len(first.Changes); i++ {
		if first.Changes[i].Time.Before(first.Changes[i-1].Time) {
			t.Fatalf("not oldest first: %+v", first.Changes)
		}
	}
	// The next call returns exactly the omitted change, no repeats.
	second, next := poll(t, s, next, ChangesOptions{Limit: 2})
	if len(second.Changes) != 1 || second.Omitted != 0 {
		t.Fatalf("second = %d changes, %d omitted", len(second.Changes), second.Omitted)
	}
	seen := map[string]bool{}
	for _, name := range append(changedNames(first), changedNames(second)...) {
		if seen[name] {
			t.Fatalf("%s listed twice", name)
		}
		seen[name] = true
	}
	if len(seen) != 3 {
		t.Fatalf("saw %v, want all three projects", seen)
	}
	// Then nothing, and the cursor is the current state.
	third, next := poll(t, s, next, ChangesOptions{Limit: 2})
	if len(third.Changes) != 0 || third.Omitted != 0 || next != current {
		t.Fatalf("third = %+v, cursor %s, want %s", third, next, current)
	}

	// Exactly at the limit: nothing is cut and the cursor is the current one.
	commitFile(t, s, ProjectResult{Project: "apps/p-0", Workspace: s.WorkspacePath("apps/p-0")}, "agent:builder-1", "two\n")
	commitFile(t, s, ProjectResult{Project: "apps/p-1", Workspace: s.WorkspacePath("apps/p-1")}, "agent:builder-1", "two\n")
	full, next := poll(t, s, current, ChangesOptions{Limit: 2})
	if len(full.Changes) != 2 || full.Omitted != 0 || next != newCursor(t, s) {
		t.Fatalf("exact = %d, %d", len(full.Changes), full.Omitted)
	}
}

func TestChangesLimitOmittedBranchKeepsChanging(t *testing.T) {
	s := projectStore(t)
	cursor := newCursor(t, s)
	projects := map[string]ProjectResult{}
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("apps/q-%d", i)
		projects[name] = createProject(t, s, name, map[string]string{"file": "one\n"})
	}
	first, next := poll(t, s, cursor, ChangesOptions{Limit: 2})
	if len(first.Changes) != 2 || first.Omitted != 1 {
		t.Fatalf("first = %d, %d", len(first.Changes), first.Omitted)
	}
	var omitted ProjectResult
	for name, p := range projects {
		if name != first.Changes[0].Project && name != first.Changes[1].Project {
			omitted = p
		}
	}
	if omitted.Project == "" {
		t.Fatal("no omitted project")
	}
	// The omitted branch commits before the next call: one line, with the
	// creation and the commit as its updates.
	commit := commitFile(t, s, omitted, "agent:late", "two\n")
	second, next := poll(t, s, next, ChangesOptions{Limit: 2})
	c := onlyChange(t, second)
	wantChange(t, c, omitted.Project, "main", "commit", "agent:late")
	if c.Old != "" || c.New != commit.Head || len(c.Updates) != 2 || c.Updates[0].Op != "create" || c.Updates[1].Op != "commit" {
		t.Fatalf("second = %+v", c)
	}
	if last, _ := poll(t, s, next, ChangesOptions{Limit: 2}); len(last.Changes) != 0 || last.Cursor != newCursor(t, s) {
		t.Fatalf("after = %+v", last)
	}
}

func TestChangesLimitOmittedDeletionStaysADelete(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		createProject(t, s, fmt.Sprintf("apps/d-%d", i), map[string]string{"file": "one\n"})
	}
	cursor := newCursor(t, s)
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("apps/d-%d", i)
		if _, err := s.Delete(ctx, actorOptions(fmt.Sprintf("user:del-%d", i)), name, DeleteOptions{Confirm: name}); err != nil {
			t.Fatal(err)
		}
	}
	current := newCursor(t, s)
	first, next := poll(t, s, cursor, ChangesOptions{Limit: 2})
	if len(first.Changes) != 2 || first.Omitted != 1 {
		t.Fatalf("first = %d, %d", len(first.Changes), first.Omitted)
	}
	second, next := poll(t, s, next, ChangesOptions{Limit: 2})
	if len(second.Changes) != 1 || second.Omitted != 0 {
		t.Fatalf("second = %+v", second)
	}
	seen := map[string]bool{}
	for _, c := range append(append([]Change(nil), first.Changes...), second.Changes...) {
		var i int
		if _, err := fmt.Sscanf(c.Project, "apps/d-%d", &i); err != nil {
			t.Fatal(err)
		}
		wantChange(t, c, c.Project, "main", "delete", fmt.Sprintf("user:del-%d", i))
		if c.New != "" || c.Old == "" {
			t.Fatalf("delete = %+v", c)
		}
		seen[c.Project] = true
	}
	if len(seen) != 3 {
		t.Fatalf("saw %v", seen)
	}
	if third, next := poll(t, s, next, ChangesOptions{Limit: 2}); len(third.Changes) != 0 || next != current {
		t.Fatalf("third = %+v, cursor %s, want %s", third, next, current)
	}
}

func TestChangesLimitHiddenChangesStayCovered(t *testing.T) {
	s := projectStore(t)
	cursor := newCursor(t, s)
	for _, name := range []string{"apps/h-0", "apps/h-1", "apps/h-2", "apps/other"} {
		createProject(t, s, name, map[string]string{"file": "one\n"})
	}
	opts := ChangesOptions{Limit: 1, Projects: []string{"apps/h-*"}}
	first, next := poll(t, s, cursor, opts)
	if len(first.Changes) != 1 || first.Omitted != 2 {
		t.Fatalf("first = %d, %d", len(first.Changes), first.Omitted)
	}
	// Walk the rest. apps/other is hidden by the filter: it must never show,
	// even when the filter is dropped later, because the cursor covers it.
	var got []string
	got = append(got, changedNames(first)...)
	for len(got) < 3 {
		r, c := poll(t, s, next, opts)
		if len(r.Changes) != 1 {
			t.Fatalf("step = %+v", r)
		}
		got = append(got, changedNames(r)...)
		next = c
	}
	if rest, _ := poll(t, s, next, ChangesOptions{}); len(rest.Changes) != 0 {
		t.Fatalf("hidden change came back: %+v", rest.Changes)
	}
	seen := map[string]bool{}
	for _, n := range got {
		if seen[n] || strings.Contains(n, "other") {
			t.Fatalf("got %v", got)
		}
		seen[n] = true
	}
}

func TestChangesWait(t *testing.T) {
	s := projectStore(t)
	s.changesPoll = 10 * time.Millisecond
	p := createProject(t, s, "apps/wait", map[string]string{"file": "one\n"})
	other := createProject(t, s, "apps/wait-other", map[string]string{"file": "one\n"})
	cursor := newCursor(t, s)
	ctx := context.Background()

	t.Run("wakes on a change", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			time.Sleep(150 * time.Millisecond)
			putFile(t, filepath.Join(p.Workspace, "file"), "two\n")
			_, err := s.Commit(ctx, actorOptions("agent:waker"), p.Project, CommitOptions{Message: "Wake"})
			done <- err
		}()
		started := time.Now()
		result, err := s.Changes(ctx, ChangesOptions{Since: cursor, Wait: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed < 100*time.Millisecond || elapsed > 20*time.Second {
			t.Fatalf("woke after %s", elapsed)
		}
		wantChange(t, onlyChange(t, result), "apps/wait", "main", "commit", "agent:waker")
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		cursor = result.Cursor
	})

	t.Run("times out with the same cursor", func(t *testing.T) {
		started := time.Now()
		result, err := s.Changes(ctx, ChangesOptions{Since: cursor, Wait: 200 * time.Millisecond})
		elapsed := time.Since(started)
		if err != nil || len(result.Changes) != 0 || result.Cursor != cursor {
			t.Fatalf("timeout = %+v, %v", result, err)
		}
		if elapsed < 190*time.Millisecond || elapsed > 5*time.Second {
			t.Fatalf("waited %s, want about 200ms", elapsed)
		}
	})

	t.Run("a change the filter hides does not wake it", func(t *testing.T) {
		// The hidden commit runs in git processes, which under load can take
		// longer than any short wait: the wait is long enough that it lands inside
		// it, and the commit is joined before the subtest ends so that it can't
		// leak into the next one. (A 400ms wait made this flaky: the wait ended
		// first, and the cursor had nothing to move past.)
		const wait = 3 * time.Second
		committed := make(chan error, 1)
		go func() {
			time.Sleep(50 * time.Millisecond)
			putFile(t, filepath.Join(other.Workspace, "file"), "two\n")
			_, err := s.Commit(ctx, actorOptions("agent:other"), other.Project, CommitOptions{Message: "Other"})
			committed <- err
		}()
		started := time.Now()
		result, err := s.Changes(ctx, ChangesOptions{Since: cursor, Wait: wait, Projects: []string{"apps/wait"}})
		elapsed := time.Since(started)
		if err != nil || len(result.Changes) != 0 || elapsed < wait-10*time.Millisecond {
			t.Fatalf("filtered wait = %+v, %v after %s", result, err, elapsed)
		}
		if err := <-committed; err != nil {
			t.Fatal(err)
		}
		// The cursor still moved past the hidden change.
		if result.Cursor == cursor {
			t.Fatal("cursor did not advance")
		}
	})

	t.Run("a change already there returns at once", func(t *testing.T) {
		putFile(t, filepath.Join(p.Workspace, "file"), "three\n")
		if _, err := s.Commit(ctx, actorOptions("agent:waker"), p.Project, CommitOptions{Message: "Again"}); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		result, err := s.Changes(ctx, ChangesOptions{Since: cursor, Wait: time.Minute})
		if err != nil || len(result.Changes) == 0 || time.Since(started) > 5*time.Second {
			t.Fatalf("immediate = %+v, %v", result, err)
		}
	})

	t.Run("cancellation ends the wait", func(t *testing.T) {
		cancelled, cancel := context.WithCancel(ctx)
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		started := time.Now()
		_, err := s.Changes(cancelled, ChangesOptions{Since: newCursor(t, s), Wait: time.Minute})
		if err == nil || clierr.From(err).Code != clierr.Interrupted || time.Since(started) > 10*time.Second {
			t.Fatalf("cancel = %v after %s", err, time.Since(started))
		}
	})
}

func TestChangesCursorAndOptionErrors(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/err", map[string]string{"file": "one\n"})
	cursor := newCursor(t, s)
	ctx := context.Background()

	for _, bad := range []string{"nope", strings.ToUpper(cursor), cursor[:63], cursor + "0", "../../etc/passwd"} {
		_, err := s.Changes(ctx, ChangesOptions{Since: bad})
		wantCode(t, err, clierr.InvalidArgument)
	}
	// Well formed, but there is no such snapshot.
	missing := strings.Repeat("ab", 32)
	_, err := s.Changes(ctx, ChangesOptions{Since: missing})
	wantCode(t, err, clierr.CursorExpired)
	e := clierr.From(err)
	if e.Retryable || len(e.Hints) != 2 || e.Hints[0].Text != "Start again; this prints a new cursor: clade changes" || !reflect.DeepEqual(e.Hints[1].Argv, []string{"clade", "list"}) {
		t.Fatalf("expired error = %+v", e)
	}
	// A snapshot removed by maintain after its week is expired the same way.
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(s.snapshotPath(cursor), old, old); err != nil {
		t.Fatal(err)
	}
	// Using it first refreshes it (it was not idle, a consumer is polling).
	if _, err := s.Changes(ctx, ChangesOptions{Since: cursor}); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(s.snapshotPath(cursor)); time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("a used snapshot kept its old time %s", info.ModTime())
	}
	// A damaged snapshot can't be used.
	damaged := strings.Repeat("cd", 32)
	if err := os.WriteFile(s.snapshotPath(damaged), []byte("not gzip"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err = s.Changes(ctx, ChangesOptions{Since: damaged})
	wantCode(t, err, clierr.CursorExpired)
	if details := clierr.From(err).Details; len(details) != 1 {
		t.Fatalf("details = %v", details)
	}

	for name, opts := range map[string]ChangesOptions{
		"limit zero":      {Since: cursor, Limit: -1},
		"limit too big":   {Since: cursor, Limit: MaxChangesLimit + 1},
		"negative wait":   {Since: cursor, Wait: -time.Second},
		"wait too long":   {Since: cursor, Wait: MaxChangesWait + time.Second},
		"wait no cursor":  {Wait: time.Second},
		"empty pattern":   {Since: cursor, Projects: []string{" "}},
		"comment pattern": {Since: cursor, Projects: []string{"#apps"}},
		"newline pattern": {Since: cursor, Projects: []string{"apps\n*"}},
	} {
		if _, err := s.Changes(ctx, opts); err == nil || clierr.From(err).Code != clierr.InvalidArgument {
			t.Errorf("%s: error = %v, want INVALID_ARGUMENT", name, err)
		}
	}
	// A wait of exactly five minutes is allowed (checked without waiting: a
	// change is already there).
	createProject(t, s, "apps/err-two", map[string]string{"file": "one\n"})
	if result, err := s.Changes(ctx, ChangesOptions{Since: cursor, Wait: MaxChangesWait}); err != nil || len(result.Changes) != 1 {
		t.Fatalf("5m wait = %+v, %v", result, err)
	}
}

func TestChangesDeletedThenRecreatedProject(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/again", map[string]string{"file": "one\n"})
	cursor := newCursor(t, s)
	if _, err := s.Delete(ctx, actorOptions("user:sahil"), p.Project, DeleteOptions{Confirm: p.Project}); err != nil {
		t.Fatal(err)
	}
	// The deleted ref's reflog is gone, so a new project at the same path has
	// only its own create entry; it is still newer than the cursor.
	again := createProject(t, s, "apps/again", map[string]string{"file": "other\n"})
	result, _ := poll(t, s, cursor, ChangesOptions{})
	c := onlyChange(t, result)
	wantChange(t, c, "apps/again", "main", "create", "agent:builder-7")
	if c.Old != p.Head || c.New != again.Head || len(c.Updates) != 1 {
		t.Fatalf("recreated = %+v", c)
	}
}

func TestChangesEmptyStore(t *testing.T) {
	s := projectStore(t)
	cursor := newCursor(t, s)
	if result, next := poll(t, s, cursor, ChangesOptions{}); len(result.Changes) != 0 || next != cursor {
		t.Fatalf("empty store = %+v", result)
	}
}

func TestMaintainRemovesOldSnapshots(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/old", map[string]string{"file": "one\n"})
	stale := newCursor(t, s)
	commitFile(t, s, p, "agent:builder-1", "two\n")
	fresh := newCursor(t, s)
	idle := time.Now().Add(-8 * 24 * time.Hour)
	recent := time.Now().Add(-6 * 24 * time.Hour)
	if err := os.Chtimes(s.snapshotPath(stale), idle, idle); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(s.snapshotPath(fresh), recent, recent); err != nil {
		t.Fatal(err)
	}
	// Other files in the folder are not snapshots and are left alone.
	if err := os.WriteFile(filepath.Join(s.changesDir(), "README"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(s.changesDir(), "README"), idle, idle); err != nil {
		t.Fatal(err)
	}
	result, err := s.Maintain(ctx, false)
	if err != nil || result.SnapshotsRemoved != 1 {
		t.Fatalf("maintain = %+v, %v", result, err)
	}
	if _, err := s.Changes(ctx, ChangesOptions{Since: stale}); err == nil || clierr.From(err).Code != clierr.CursorExpired {
		t.Fatalf("stale cursor still works: %v", err)
	}
	if _, err := s.Changes(ctx, ChangesOptions{Since: fresh}); err != nil {
		t.Fatalf("fresh cursor: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.changesDir(), "README")); err != nil {
		t.Fatal(err)
	}
	// Nothing left to remove.
	if result, err := s.Maintain(ctx, false); err != nil || result.SnapshotsRemoved != 0 {
		t.Fatalf("second maintain = %+v, %v", result, err)
	}
	// A store that never polled has no changes folder; maintain still works.
	empty := projectStore(t)
	if result, err := empty.Maintain(ctx, false); err != nil || result.SnapshotsRemoved != 0 {
		t.Fatalf("maintain without folder = %+v, %v", result, err)
	}
}

func TestVerifyReportsBadSnapshots(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/v", map[string]string{"file": "one\n"})
	good := newCursor(t, s)
	issues := func() []Issue {
		t.Helper()
		result, err := s.Verify(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		var found []Issue
		for _, issue := range result.Issues {
			if issue.Kind == IssueBadSnapshot {
				found = append(found, issue)
			}
		}
		if result.Errors != 0 {
			t.Fatalf("a bad snapshot made errors: %+v", result)
		}
		return found
	}
	if got := issues(); len(got) != 0 {
		t.Fatalf("good store: %+v", got)
	}
	gzipped := func(content string) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Write([]byte(content))
		w.Close()
		return buf.Bytes()
	}
	bad := map[string][]byte{
		strings.Repeat("1", 64) + ".snap": []byte("not gzip"),
		strings.Repeat("2", 64) + ".snap": gzipped("refs/heads/projects/a/_b/main not-a-sha\n"),
		strings.Repeat("3", 64) + ".snap": gzipped("refs/heads/projects/a/_b/main " + strings.Repeat("a", 40) + "\n"), // hash differs from its name
		"short.snap":                      gzipped(""),
	}
	for name, data := range bad {
		if err := os.WriteFile(filepath.Join(s.changesDir(), name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Other files are not snapshots.
	if err := os.WriteFile(filepath.Join(s.changesDir(), "notes.txt"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}
	got := issues()
	if len(got) != len(bad) {
		t.Fatalf("issues = %+v", got)
	}
	for _, issue := range got {
		if issue.Severity != SeverityWarning || !strings.HasPrefix(issue.Subject, ".store/changes/") || issue.Detail == "" {
			t.Fatalf("issue = %+v", issue)
		}
	}
	if _, err := os.Stat(s.snapshotPath(good)); err != nil {
		t.Fatal(err)
	}
}

func TestParseSnapshot(t *testing.T) {
	refs := []git.FeedRef{{Name: "refs/clade/deleted/a/_b/main/1", SHA: strings.Repeat("a", 40)}, {Name: "refs/heads/projects/a/_b/main", SHA: strings.Repeat("b", 64)}}
	id, content := encodeSnapshot(refs)
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(content)
	w.Close()
	got, err := ParseSnapshot(buf.Bytes(), id)
	if err != nil || !reflect.DeepEqual(got, refs) {
		t.Fatalf("parse = %v, %v", got, err)
	}
	// Unsorted input is sorted before hashing, so callers need not.
	if again, _ := encodeSnapshot([]git.FeedRef{refs[1], refs[0]}); again != id {
		t.Fatal("encode depends on input order")
	}
	if _, err := ParseSnapshot(buf.Bytes(), strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong id accepted")
	}
	if _, err := ParseSnapshot(buf.Bytes()[:10], id); err == nil {
		t.Fatal("truncated file accepted")
	}
}
