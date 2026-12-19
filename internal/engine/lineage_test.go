package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// plumbed describes a commit written the way specs 21 and 23 write theirs:
// git commit-tree with the trailers, then a compare-and-swap of main. The
// lineage walk is tested against commits made by hand, so it is checked
// independently of the commands that write them.
type plumbed struct {
	op, subject, body string
	// second is a second parent (an update's upstream commit, a merged branch).
	second   string
	trailers []string // extra Clade-* lines, after Clade-Branch
	actor    string
	at       time.Time
}

var plumbClock atomic.Int64

func plumbObject(t *testing.T, s *Store, tree string, parents []string, p plumbed) string {
	t.Helper()
	if p.actor == "" {
		p.actor = "user:sahil"
	}
	if p.at.IsZero() {
		p.at = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC).Add(time.Duration(plumbClock.Add(1)) * time.Minute)
	}
	if p.subject == "" {
		p.subject = p.op + " commit"
	}
	message := p.subject + "\n\n"
	if p.body != "" {
		message += p.body + "\n\n"
	}
	lines := append([]string{"Clade-Actor: " + p.actor, "Clade-Op: " + p.op, "Clade-Branch: main"}, p.trailers...)
	message += strings.Join(lines, "\n") + "\n"
	args := []string{"commit-tree", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	kind, id, _ := strings.Cut(p.actor, ":")
	out, err := s.Executor().Run(context.Background(), args, git.RunOptions{Stdin: strings.NewReader(message), Identity: &git.CommitIdentity{
		AuthorName: p.actor, AuthorEmail: id + "@" + kind + ".clade.invalid", CommitterName: "clade", CommitterEmail: "clade@system.clade.invalid", Time: p.at}})
	if err != nil {
		t.Fatal(git.Failure(err))
	}
	return strings.TrimSpace(string(out))
}

// plumbMain adds a commit on main with the head's tree, parents [head, second],
// and moves main to it.
func plumbMain(t *testing.T, s *Store, project string, p plumbed) string {
	t.Helper()
	ctx := context.Background()
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	tree := runGit(t, s.Executor(), "rev-parse", head+"^{tree}")
	parents := []string{head}
	if p.second != "" {
		parents = append(parents, p.second)
	}
	sha := plumbObject(t, s, tree, parents, p)
	if err := s.Executor().UpdateRef(ctx, s.MainRef(project), sha, head, p.op, "user:sahil"); err != nil {
		t.Fatal(err)
	}
	return sha
}

func emancipateCommit(t *testing.T, s *Store, project, reason string) string {
	t.Helper()
	l := lineageOfT(t, s, project)
	return plumbMain(t, s, project, plumbed{op: "emancipate", subject: "Emancipate from " + l.Parent.Project, body: reason,
		trailers: []string{"Clade-Emancipated-From: " + l.Parent.Project + "@" + l.Parent.Branch}})
}

func rejoinCommit(t *testing.T, s *Store, project string) string {
	t.Helper()
	return plumbMain(t, s, project, plumbed{op: "rejoin", subject: "Rejoin"})
}

// updateCommit merges the upstream's head into the project's main, the way an
// update will: parents [main, upstream], tree of main.
func updateCommit(t *testing.T, s *Store, project, from, upstreamCommit string) string {
	t.Helper()
	return plumbMain(t, s, project, plumbed{op: "update", subject: "Update from " + from, second: upstreamCommit,
		trailers: []string{"Clade-Updated-From: " + from + "@main@" + upstreamCommit}})
}

func skipCommit(t *testing.T, s *Store, project, from, upstreamCommit, reason string) string {
	t.Helper()
	return plumbMain(t, s, project, plumbed{op: "update-skip", subject: "Skip update from " + from, body: reason, second: upstreamCommit,
		trailers: []string{"Clade-Updated-From: " + from + "@main@" + upstreamCommit}})
}

func forkOf(t *testing.T, s *Store, from, to string) ProjectResult {
	t.Helper()
	result, err := s.Fork(context.Background(), projectOptions(), from, to, ForkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// advance commits a change to the project's main, n times.
func advance(t *testing.T, s *Store, project string, n int) string {
	t.Helper()
	var sha string
	for i := 0; i < n; i++ {
		putFile(t, s.WorkspacePath(project)+"/change.txt", fmt.Sprintf("%s change %d\n", project, i+int(plumbClock.Add(1))))
		sha = snapshot(t, s, project, "Change", "commit")
	}
	return sha
}

func mainHead(t *testing.T, s *Store, project string) string {
	t.Helper()
	head, err := s.Executor().ProjectHead(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func lineageOfT(t *testing.T, s *Store, project string) LineageInfo {
	t.Helper()
	info, err := s.Lineage(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// wantLineage checks the lineage with the cache as it is, then with the cache
// deleted, and both must give the same answer.
func wantLineage(t *testing.T, s *Store, project string, want Lineage) {
	t.Helper()
	for _, cached := range []bool{true, false} {
		if !cached {
			if err := os.Remove(s.lineagePath(project)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		if got := lineageOfT(t, s, project).Lineage; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s lineage (cache %v) = %s, want %s", project, cached, describeLineage(got), describeLineage(want))
		}
	}
}

func describeLineage(l Lineage) string {
	text := fmt.Sprintf("fork %s", l.ForkCommit)
	if l.Parent != nil {
		text += fmt.Sprintf(" parent %+v", *l.Parent)
	}
	if l.Emancipated != nil {
		text += fmt.Sprintf(" emancipated %+v", *l.Emancipated)
	}
	return text
}

func TestLineageForkOfForkAndNonFork(t *testing.T) {
	s := projectStore(t)
	tpl := createProject(t, s, "templates/react", map[string]string{"package.json": "{}\n"})
	a := forkOf(t, s, "templates/react", "apps/a")
	b := forkOf(t, s, "apps/a", "apps/b")
	createProject(t, s, "apps/solo", map[string]string{"x.txt": "1\n"})
	advance(t, s, "apps/solo", 2)

	wantLineage(t, s, "apps/a", Lineage{ForkCommit: a.Head, Parent: &LineageParent{Project: "templates/react", Branch: "main", Commit: tpl.Head}})
	wantLineage(t, s, "apps/b", Lineage{ForkCommit: b.Head, Parent: &LineageParent{Project: "apps/a", Branch: "main", Commit: a.Head}})
	wantLineage(t, s, "apps/solo", Lineage{})
	wantLineage(t, s, "templates/react", Lineage{})

	// Counting the forks: a is a template of b, and react of a.
	for project, want := range map[string]int{"templates/react": 1, "apps/a": 1, "apps/b": 0, "apps/solo": 0} {
		if got := lineageOfT(t, s, project).Forks; got != want {
			t.Errorf("%s has %d forks, want %d", project, got, want)
		}
	}
	if _, err := s.Lineage(context.Background(), "apps/none"); err == nil || clierr.From(err).Code != clierr.ProjectNotFound {
		t.Fatalf("missing project: %v", err)
	}

	// A fork of a branch has that branch as its parent.
	if _, err := s.CreateBranch(context.Background(), projectOptions(), "templates/react", "next", BranchCreateOptions{From: "@main"}); err != nil {
		t.Fatal(err)
	}
	n, err := s.Fork(context.Background(), projectOptions(), "templates/react", "apps/on-next", ForkOptions{Branch: "next"})
	if err != nil {
		t.Fatal(err)
	}
	wantLineage(t, s, "apps/on-next", Lineage{ForkCommit: n.Head, Parent: &LineageParent{Project: "templates/react", Branch: "next", Commit: tpl.Head}})
}

func TestLineageCacheFileShape(t *testing.T) {
	s := projectStore(t)
	tpl := createProject(t, s, "templates/react", map[string]string{"a": "1"})
	a := forkOf(t, s, "templates/react", "apps/a")
	var cache map[string]any
	data, err := os.ReadFile(s.lineagePath("apps/a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cache); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"fork_commit": a.Head, "checked_head": a.Head, "emancipated": nil,
		"parent": map[string]any{"project": "templates/react", "branch": "main", "commit": tpl.Head}}
	if !reflect.DeepEqual(cache, want) {
		t.Fatalf("cache = %v, want %v", cache, want)
	}
	// create writes one too, so a project without a parent is not walked to its root later.
	if _, err := os.Stat(s.lineagePath("templates/react")); err != nil {
		t.Fatal(err)
	}
	// Nothing stays behind in tmp.
	entries, _ := os.ReadDir(s.Root + "/.store/tmp")
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "lineage-") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestLineageWalkIsNotFooled(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/z", map[string]string{"z": "1"})
	// templates/a is itself a fork, so its history holds a fork commit: b's
	// walk must stop at b's own and name a, not z.
	forkOf(t, s, "templates/z", "templates/a")
	b := forkOf(t, s, "templates/a", "apps/b")
	want := Lineage{ForkCommit: b.Head, Parent: &LineageParent{Project: "templates/a", Branch: "main", Commit: mainHead(t, s, "templates/a")}}
	wantLineage(t, s, "apps/b", want)

	// A merge from a branch whose history carries emancipate and fork commits
	// does not decide anything: only first parents count.
	head := mainHead(t, s, "apps/b")
	tree := runGit(t, s.Executor(), "rev-parse", head+"^{tree}")
	emancipated := plumbObject(t, s, tree, []string{head}, plumbed{op: "emancipate", trailers: []string{"Clade-Emancipated-From: templates/a@main"}, body: "side branch"})
	forged := plumbObject(t, s, tree, []string{emancipated}, plumbed{op: "fork", trailers: []string{"Clade-Forked-From: templates/z@main@" + strings.Repeat("a", 40)}})
	plumbMain(t, s, "apps/b", plumbed{op: "merge", subject: "Merge side into main", second: forged, trailers: []string{"Clade-Merged-From: side@" + forged}})
	wantLineage(t, s, "apps/b", want)

	// An update merges the template's newer history in as the second parent.
	advance(t, s, "templates/a", 2)
	updateCommit(t, s, "apps/b", "templates/a", mainHead(t, s, "templates/a"))
	wantLineage(t, s, "apps/b", want)
	// So does a skip, and so can a second update.
	advance(t, s, "templates/a", 1)
	skipCommit(t, s, "apps/b", "templates/a", mainHead(t, s, "templates/a"), "uses webpack")
	advance(t, s, "apps/b", 1)
	wantLineage(t, s, "apps/b", want)
}

func TestLineageEmancipateAndRejoin(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	b := forkOf(t, s, "templates/a", "apps/b")
	parent := &LineageParent{Project: "templates/a", Branch: "main", Commit: mainHead(t, s, "templates/a")}
	follows := Lineage{ForkCommit: b.Head, Parent: parent}

	e1 := emancipateCommit(t, s, "apps/b", "full redesign\nsecond line")
	got := lineageOfT(t, s, "apps/b").Lineage
	if got.Emancipated == nil || got.Emancipated.Commit != e1 || got.Emancipated.Actor != "user:sahil" || got.Emancipated.Reason != "full redesign\nsecond line" || got.Upstream() != nil || got.Parent == nil {
		t.Fatalf("after emancipate: %s", describeLineage(got))
	}
	if want := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC); got.Emancipated.At.Before(want) || got.Emancipated.At.After(want.Add(24*time.Hour)) {
		t.Fatalf("emancipated at %v", got.Emancipated.At)
	}
	wantLineage(t, s, "apps/b", got)
	advance(t, s, "apps/b", 1)
	wantLineage(t, s, "apps/b", got) // later plain commits don't matter

	rejoinCommit(t, s, "apps/b")
	wantLineage(t, s, "apps/b", follows)
	if lineageOfT(t, s, "apps/b").Upstream() == nil {
		t.Fatal("rejoined project has no upstream")
	}

	e2 := emancipateCommit(t, s, "apps/b", "again")
	if got := lineageOfT(t, s, "apps/b").Emancipated; got == nil || got.Commit != e2 || got.Reason != "again" {
		t.Fatalf("second emancipation = %+v", got)
	}
	// The newest of two emancipations without a rejoin between is the one found.
	e3 := emancipateCommit(t, s, "apps/b", "and again")
	if got := lineageOfT(t, s, "apps/b").Emancipated; got == nil || got.Commit != e3 {
		t.Fatalf("newest emancipation = %+v", got)
	}
	// Emancipated but not rejoined at the older end: rejoin, emancipate, rejoin.
	rejoinCommit(t, s, "apps/b")
	wantLineage(t, s, "apps/b", follows)
}

func readCache(t *testing.T, s *Store, project string) lineageFile {
	t.Helper()
	data, err := os.ReadFile(s.lineagePath(project))
	if err != nil {
		t.Fatal(err)
	}
	var f lineageFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLineageCacheIsNeverTrustedOverHistory(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	b := forkOf(t, s, "templates/a", "apps/b")
	e := emancipateCommit(t, s, "apps/b", "redesign")
	truth := lineageOfT(t, s, "apps/b").Lineage
	if truth.Emancipated == nil || truth.Emancipated.Commit != e {
		t.Fatalf("setup: %s", describeLineage(truth))
	}
	if got := readCache(t, s, "apps/b"); got.CheckedHead != e || got.Emancipated == nil {
		t.Fatalf("cache after the call = %+v", got)
	}

	// Missing, truncated, garbage, wrong shape: the same answer, and the cache is rewritten.
	for name, content := range map[string]string{
		"missing":             "",
		"empty":               "empty",
		"truncated":           `{"fork_commit":"` + b.Head[:10],
		"garbage":             "\x00\x01 not json",
		"wrong head":          `{"fork_commit":"","parent":null,"emancipated":null,"checked_head":"nothex"}`,
		"parent no fork":      `{"fork_commit":"` + b.Head + `","parent":{"project":"Bad Project","branch":"main","commit":"` + b.Head + `"},"emancipated":null,"checked_head":"` + e + `"}`,
		"orphan emancipation": `{"fork_commit":"","parent":null,"emancipated":{"commit":"` + e + `","at":"2026-01-01T00:00:00Z","actor":"u:x","reason":"r"},"checked_head":"` + e + `"}`,
	} {
		switch name {
		case "missing":
			os.Remove(s.lineagePath("apps/b"))
		default:
			putFile(t, s.lineagePath("apps/b"), content)
		}
		wantLineageNoDelete(t, s, "apps/b", truth, name)
		if got := readCache(t, s, "apps/b"); got.CheckedHead != e || got.Emancipated == nil || got.Parent == nil {
			t.Fatalf("%s: cache not rewritten: %+v", name, got)
		}
	}

	// Stale after plain commits: same answer from one bounded git call, then the cache is current.
	advance(t, s, "apps/b", 3)
	head := mainHead(t, s, "apps/b")
	calls := 0
	observed := git.WithInvocationObserver(ctx, func([]string) { calls++ })
	got, outcome, err := s.lineageOf(observed, "apps/b", head, true)
	if err != nil || !reflect.DeepEqual(got, truth) || calls != 1 || !outcome.Wrote {
		t.Fatalf("stale cache: %s, %d git calls, wrote %v, %v", describeLineage(got), calls, outcome.Wrote, err)
	}
	calls = 0
	if got, outcome, err := s.lineageOf(observed, "apps/b", head, true); err != nil || !reflect.DeepEqual(got, truth) || calls != 0 || outcome.Wrote {
		t.Fatalf("current cache: %d git calls, wrote %v, %v", calls, outcome.Wrote, err)
	}
	if got := readCache(t, s, "apps/b"); got.CheckedHead != head {
		t.Fatalf("cache head = %s, want %s", got.CheckedHead, head)
	}

	// A lineage op among the new commits makes the cache untrustworthy: rejoin.
	rejoinCommit(t, s, "apps/b")
	wantLineageNoDelete(t, s, "apps/b", Lineage{ForkCommit: b.Head, Parent: truth.Parent}, "rejoin after cache")
	// The same for a cache naming a head that isn't in this project's history.
	forged := readCache(t, s, "apps/b")
	forged.CheckedHead = mainHead(t, s, "templates/a")
	forged.Emancipated = &emancipationFile{Commit: e, At: "2026-01-01T00:00:00Z", Actor: "user:x", Reason: "forged"}
	data, _ := json.Marshal(forged)
	putFile(t, s.lineagePath("apps/b"), string(data))
	wantLineageNoDelete(t, s, "apps/b", Lineage{ForkCommit: b.Head, Parent: truth.Parent}, "foreign head")
}

func wantLineageNoDelete(t *testing.T, s *Store, project string, want Lineage, label string) {
	t.Helper()
	if got := lineageOfT(t, s, project).Lineage; !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: lineage = %s, want %s", label, describeLineage(got), describeLineage(want))
	}
}

// A fast-forward of a branch that had merged main in leaves main's old head
// only as a second parent. The old emancipate commit is no longer on the walk,
// so a cache that names it must not be trusted, though its head is an ancestor.
func TestLineageCacheAfterFastForwardOfMergedBranch(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	b := forkOf(t, s, "templates/a", "apps/b")
	before := mainHead(t, s, "apps/b")
	e := emancipateCommit(t, s, "apps/b", "redesign")
	if lineageOfT(t, s, "apps/b").Emancipated == nil {
		t.Fatal("setup")
	}
	tree := runGit(t, s.Executor(), "rev-parse", e+"^{tree}")
	// A branch made before the emancipation merged main (at e) in, then main fast-forwarded to it.
	merged := plumbObject(t, s, tree, []string{before, e}, plumbed{op: "merge", subject: "Merge main into branch", trailers: []string{"Clade-Merged-From: main@" + e}})
	if err := s.Executor().UpdateRef(ctx, s.MainRef("apps/b"), merged, e, "merge", "user:sahil"); err != nil {
		t.Fatal(err)
	}
	if ancestor, err := s.Executor().IsAncestor(ctx, e, merged); err != nil || !ancestor {
		t.Fatalf("setup: emancipate is not an ancestor: %v", err)
	}
	fresh, err := s.walkLineage(ctx, merged)
	if err != nil || fresh.Emancipated != nil {
		t.Fatalf("the walk sees the emancipation: %s, %v", describeLineage(fresh), err)
	}
	wantLineageNoDelete(t, s, "apps/b", Lineage{ForkCommit: b.Head, Parent: fresh.Parent}, "after fast-forward")
	if got := readCache(t, s, "apps/b"); got.Emancipated != nil || got.CheckedHead != merged {
		t.Fatalf("cache = %+v", got)
	}
}

func TestInfoShowsParentUpstreamAndForks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	forkOf(t, s, "templates/a", "apps/b")
	forkOf(t, s, "templates/a", "apps/c")
	info, err := s.Info(ctx, "templates/a")
	if err != nil || info.Parent != nil || info.Forks != 2 {
		t.Fatalf("template info = %+v, %v", info, err)
	}
	info, err = s.Info(ctx, "apps/b")
	if err != nil || info.Parent == nil || info.Parent.Project != "templates/a" || info.Emancipated != nil || info.Forks != 0 || info.ForkedFrom == "" {
		t.Fatalf("fork info = %+v, %v", info, err)
	}
	emancipateCommit(t, s, "apps/b", "redesign")
	if info, err = s.Info(ctx, "apps/b"); err != nil || info.Parent == nil || info.Emancipated == nil || info.Emancipated.Reason != "redesign" {
		t.Fatalf("emancipated info = %+v, %v", info, err)
	}
}

func TestVerifyAndMaintainLineage(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/a", map[string]string{"a": "1"})
	forkOf(t, s, "templates/a", "apps/b")
	forkOf(t, s, "templates/a", "apps/c")
	stale := func() []Issue {
		t.Helper()
		result, err := s.Verify(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		var found []Issue
		for _, issue := range result.Issues {
			if issue.Kind == IssueStaleLineage {
				found = append(found, issue)
			}
		}
		return found
	}
	if got := stale(); len(got) != 0 {
		t.Fatalf("fresh store: %+v", got)
	}
	// A cache that is only behind, but says the right thing, is not a finding.
	advance(t, s, "apps/b", 2)
	if got := stale(); len(got) != 0 {
		t.Fatalf("behind but right: %+v", got)
	}
	// Missing is not a finding either: it is rebuilt when needed.
	os.Remove(s.lineagePath("apps/c"))
	if got := stale(); len(got) != 0 {
		t.Fatalf("missing: %+v", got)
	}
	// Disagreeing with history, even at the current head, is info, never an error.
	forged := readCache(t, s, "apps/b")
	forged.Parent.Project = "templates/other"
	forged.CheckedHead = mainHead(t, s, "apps/b")
	data, _ := json.Marshal(forged)
	putFile(t, s.lineagePath("apps/b"), string(data))
	putFile(t, s.lineagePath("apps/c"), "not json")
	got := stale()
	if len(got) != 2 || got[0].Severity != SeverityInfo || got[0].Subject != "apps/b" || got[1].Subject != "apps/c" ||
		!strings.Contains(got[0].Detail, "says parent templates/other@main") || !strings.Contains(got[0].Detail, "history says parent templates/a@main") ||
		!strings.Contains(got[1].Detail, "unreadable") {
		t.Fatalf("findings = %+v", got)
	}
	if result, _ := s.Verify(ctx, false); result.Errors != 0 {
		t.Fatalf("a stale cache is not an error: %+v", result.Issues)
	}

	// maintain rewrites both, and a second run has nothing to do.
	result, err := s.Maintain(ctx, false)
	if err != nil || result.LineageRefreshed != 2 {
		t.Fatalf("maintain refreshed %d: %v", result.LineageRefreshed, err)
	}
	if got := stale(); len(got) != 0 {
		t.Fatalf("after maintain: %+v", got)
	}
	if got := lineageOfT(t, s, "apps/b").Parent; got == nil || got.Project != "templates/a" {
		t.Fatalf("parent after maintain = %+v", got)
	}
	if result, err = s.Maintain(ctx, false); err != nil || result.LineageRefreshed != 0 {
		t.Fatalf("second maintain refreshed %d: %v", result.LineageRefreshed, err)
	}
	// Commits move main; maintain brings the caches up to it.
	advance(t, s, "apps/c", 1)
	if result, err = s.Maintain(ctx, false); err != nil || result.LineageRefreshed != 1 {
		t.Fatalf("maintain after a commit refreshed %d: %v", result.LineageRefreshed, err)
	}
	// The automatic run after a write only repacks.
	advance(t, s, "apps/c", 1)
	calls := 0
	if _, err := s.maintain(git.WithInvocationObserver(ctx, func(args []string) {
		if len(args) > 0 && args[0] == "for-each-ref" {
			calls++
		}
	}), false, false); err != nil || calls != 0 {
		t.Fatalf("automatic maintenance read refs for lineage: %d, %v", calls, err)
	}
}
