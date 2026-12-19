package engine

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func forksOf(t *testing.T, s *Store, project string, opts ForksOptions) ForksPage {
	t.Helper()
	if opts.Limit == 0 {
		opts.Limit = 200
	}
	page, err := s.Forks(context.Background(), project, opts)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

type forkSummary struct {
	Project string
	Depth   int
	Behind  int
	State   string
}

func summarize(rows []ForkRow) []forkSummary {
	var out []forkSummary
	for _, r := range rows {
		out = append(out, forkSummary{r.Project, r.Depth, r.Behind, r.State})
	}
	return out
}

func wantForks(t *testing.T, got ForksPage, want []forkSummary) {
	t.Helper()
	if g := summarize(got.Rows); !reflect.DeepEqual(g, want) {
		t.Fatalf("forks = %+v\nwant    %+v", g, want)
	}
}

func TestForksListsChildren(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	tpl := createProject(t, s, "templates/react", map[string]string{"package.json": "{}\n"})
	for _, name := range []string{"c1", "c2", "c3", "c4"} {
		forkOf(t, s, "templates/react", "apps/"+name)
	}
	g1 := forkOf(t, s, "apps/c1", "apps/g1")
	advance(t, s, "templates/react", 2)
	advance(t, s, "apps/c1", 1)
	// c2 takes the template's head; c3 stops following it.
	updateCommit(t, s, "apps/c2", "templates/react", mainHead(t, s, "templates/react"))
	emancipateCommit(t, s, "apps/c3", "full redesign")

	page := forksOf(t, s, "templates/react", ForksOptions{})
	wantForks(t, page, []forkSummary{{"apps/c1", 1, 2, "follows"}, {"apps/c2", 1, 0, "follows"}, {"apps/c4", 1, 2, "follows"}})
	if page.HiddenEmancipated != 1 || page.Counts != (ForkCounts{Total: 3, UpToDate: 1, Behind: 2}) {
		t.Fatalf("counts = %+v, hidden %d", page.Counts, page.HiddenEmancipated)
	}
	row := page.Rows[0]
	if row.Parent != (LineageParent{Project: "templates/react", Branch: "main", Commit: tpl.Head}) || row.Updated.IsZero() {
		t.Fatalf("row = %+v", row)
	}

	page = forksOf(t, s, "templates/react", ForksOptions{IncludeEmancipated: true})
	wantForks(t, page, []forkSummary{{"apps/c1", 1, 2, "follows"}, {"apps/c2", 1, 0, "follows"}, {"apps/c3", 1, -1, "emancipated"}, {"apps/c4", 1, 2, "follows"}})
	if e := page.Rows[2].Emancipated; e == nil || e.Reason != "full redesign" || e.Actor != "user:sahil" {
		t.Fatalf("emancipation = %+v", e)
	}
	if page.Counts != (ForkCounts{Total: 4, UpToDate: 1, Behind: 2, Emancipated: 1}) || page.HiddenEmancipated != 0 {
		t.Fatalf("counts = %+v", page.Counts)
	}

	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{BehindOnly: true, IncludeEmancipated: true}),
		[]forkSummary{{"apps/c1", 1, 2, "follows"}, {"apps/c4", 1, 2, "follows"}})

	// Grandchildren come right after their parent and are behind their own
	// parent, not the top template: g1 lacks the one commit c1 made, not the
	// two commits the template made.
	page = forksOf(t, s, "templates/react", ForksOptions{Recursive: true})
	wantForks(t, page, []forkSummary{{"apps/c1", 1, 2, "follows"}, {"apps/g1", 2, 1, "follows"}, {"apps/c2", 1, 0, "follows"}, {"apps/c4", 1, 2, "follows"}})
	if page.Rows[1].Parent != (LineageParent{Project: "apps/c1", Branch: "main", Commit: g1.Head[:0] + page.Rows[1].Parent.Commit}) || page.Rows[1].Parent.Project != "apps/c1" {
		t.Fatalf("grandchild parent = %+v", page.Rows[1].Parent)
	}
	// Without --recursive only direct children.
	wantForks(t, forksOf(t, s, "apps/c1", ForksOptions{}), []forkSummary{{"apps/g1", 1, 1, "follows"}})

	// Only children whose parent branch is -b.
	if _, err := s.CreateBranch(ctx, projectOptions(), "templates/react", "next", BranchCreateOptions{From: "@main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fork(ctx, projectOptions(), "templates/react", "apps/on-next", ForkOptions{Branch: "next"}); err != nil {
		t.Fatal(err)
	}
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{Branch: "next"}), []forkSummary{{"apps/on-next", 1, 0, "follows"}})
	if got := forksOf(t, s, "templates/react", ForksOptions{}); len(got.Rows) != 3 {
		t.Fatalf("main's forks = %+v", summarize(got.Rows))
	}
	// A commit on main doesn't make a fork of next behind, and a commit on next does.
	advance(t, s, "templates/react", 1)
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{Branch: "next"}), []forkSummary{{"apps/on-next", 1, 0, "follows"}})

	// Errors.
	_, err := s.Forks(ctx, "apps/none", ForksOptions{Limit: 10})
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.Forks(ctx, "templates/react", ForksOptions{Branch: "gone", Limit: 10})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Forks(ctx, "Bad Project", ForksOptions{Limit: 10})
	wantCode(t, err, clierr.InvalidProjectID)
	// A project without forks lists nothing.
	if page := forksOf(t, s, "apps/c4", ForksOptions{}); len(page.Rows) != 0 || page.Counts.Total != 0 {
		t.Fatalf("no forks = %+v", page)
	}
}

func TestForksPaging(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a": "1"})
	for i := 1; i <= 5; i++ {
		forkOf(t, s, "templates/react", fmt.Sprintf("apps/c%d", i))
	}
	forkOf(t, s, "apps/c2", "apps/g1")
	var seen []string
	cursor := ""
	pages := 0
	for {
		page := forksOf(t, s, "templates/react", ForksOptions{Recursive: true, Limit: 2, Cursor: cursor})
		pages++
		for _, r := range page.Rows {
			seen = append(seen, r.Project)
		}
		// The summary describes every matching fork, not the page.
		if page.Counts.Total != 6 {
			t.Fatalf("counts = %+v", page.Counts)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if want := []string{"apps/c1", "apps/c2", "apps/g1", "apps/c3", "apps/c4", "apps/c5"}; !reflect.DeepEqual(seen, want) || pages != 3 {
		t.Fatalf("paged %v in %d pages", seen, pages)
	}
	ctx := context.Background()
	for _, opts := range []ForksOptions{{Limit: 0}, {Limit: 1001}, {Limit: 10, Cursor: "!!!"}, {Limit: 10, Cursor: "bm90IGJhc2U2NA=="}} {
		_, err := s.Forks(ctx, "templates/react", opts)
		wantCode(t, err, clierr.InvalidArgument)
	}
}

// chain adds n commits with the head's tree on top of the project's main
// without staging each: git fast-import writes them in one process.
func chain(t *testing.T, s *Store, project string, n int) {
	t.Helper()
	head := mainHead(t, s, project)
	var in strings.Builder
	for i := 1; i <= n; i++ {
		from := fmt.Sprintf(":%d", i-1)
		if i == 1 {
			from = head
		}
		fmt.Fprintf(&in, "commit refs/clade-test/chain\nmark :%d\ncommitter clade <clade@system.clade.invalid> 1796918531 +0000\ndata 3\nc%02d\nfrom %s\n\n", i, i%100, from)
	}
	if _, err := s.Executor().Run(context.Background(), []string{"fast-import", "--quiet"}, git.RunOptions{Stdin: strings.NewReader(in.String())}); err != nil {
		t.Fatal(git.Failure(err))
	}
	tip := runGit(t, s.Executor(), "rev-parse", "refs/clade-test/chain")
	if err := s.Executor().UpdateRef(context.Background(), s.MainRef(project), tip, head, "commit", "user:sahil"); err != nil {
		t.Fatal(err)
	}
	runGit(t, s.Executor(), "update-ref", "-d", "refs/clade-test/chain")
}

func TestForksBehindIsCapped(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a": "1"})
	forkOf(t, s, "templates/react", "apps/c1")
	forkOf(t, s, "templates/react", "apps/c2")
	chain(t, s, "templates/react", 1000)
	// Exactly 1000 behind is shown as is.
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{}), []forkSummary{{"apps/c1", 1, 1000, "follows"}, {"apps/c2", 1, 1000, "follows"}})
	chain(t, s, "templates/react", 5)
	page := forksOf(t, s, "templates/react", ForksOptions{BehindOnly: true})
	wantForks(t, page, []forkSummary{{"apps/c1", 1, 1001, "follows"}, {"apps/c2", 1, 1001, "follows"}})
}

func TestForksDeletedChildren(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a": "1"})
	createProject(t, s, "templates/vue", map[string]string{"b": "1"})
	forkOf(t, s, "templates/react", "apps/c1")
	forkOf(t, s, "templates/react", "apps/c2")
	forkOf(t, s, "apps/c1", "apps/g1")
	if _, err := s.Delete(ctx, projectOptions(), "apps/c1", DeleteOptions{Confirm: "apps/c1"}); err != nil {
		t.Fatal(err)
	}
	// Hidden by default, everywhere.
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{Recursive: true}), []forkSummary{{"apps/c2", 1, 0, "follows"}})
	if got := lineageOfT(t, s, "templates/react").Forks; got != 1 {
		t.Fatalf("forks of react = %d", got)
	}
	page := forksOf(t, s, "templates/react", ForksOptions{IncludeDeleted: true})
	wantForks(t, page, []forkSummary{{"apps/c1", 1, -1, "deleted"}, {"apps/c2", 1, 0, "follows"}})
	if page.Counts != (ForkCounts{Total: 2, UpToDate: 1, Deleted: 1}) || page.Rows[0].Updated.IsZero() {
		t.Fatalf("counts = %+v, %+v", page.Counts, page.Rows[0])
	}
	// --behind drops them: a deleted project is not behind anything.
	if got := forksOf(t, s, "templates/react", ForksOptions{IncludeDeleted: true, BehindOnly: true}); len(got.Rows) != 0 {
		t.Fatalf("behind + deleted = %+v", summarize(got.Rows))
	}
	templates, err := s.Templates(ctx, 100, "")
	if err != nil || len(templates.Rows) != 1 || templates.Rows[0] != (TemplateRow{Project: "templates/react", Forks: 1, UpToDate: 1}) {
		t.Fatalf("templates = %+v, %v", templates.Rows, err)
	}

	// The path is reused by a fork of another template: the live project is a
	// child of vue, the deleted one still shows under react from its tombstone.
	forkOf(t, s, "templates/vue", "apps/c1")
	wantForks(t, forksOf(t, s, "templates/vue", ForksOptions{}), []forkSummary{{"apps/c1", 1, 0, "follows"}})
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{}), []forkSummary{{"apps/c2", 1, 0, "follows"}})
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{IncludeDeleted: true}), []forkSummary{{"apps/c1", 1, -1, "deleted"}, {"apps/c2", 1, 0, "follows"}})

	// Undeleted, a project is a live child again. (The test clock is fixed, so
	// the second deletion gets a later one to have its own stamp.)
	later := projectOptions()
	later.Now = func() time.Time { return time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC) }
	if _, err := s.Delete(ctx, later, "apps/c2", DeleteOptions{Confirm: "apps/c2"}); err != nil {
		t.Fatal(err)
	}
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{}), nil)
	if _, err := s.Undelete(ctx, later, "apps/c2", UndeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{}), []forkSummary{{"apps/c2", 1, 0, "follows"}})
}

func missingRows(t *testing.T, s *Store, project, rev string, opts MissingOptions) MissingPage {
	t.Helper()
	opts.Revision = rev
	if opts.Limit == 0 {
		opts.Limit = 200
	}
	page, err := s.ForksMissing(context.Background(), project, opts)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func missingStates(page MissingPage) map[string]string {
	states := map[string]string{}
	for _, r := range page.Rows {
		states[r.Project] = r.State
	}
	return states
}

func TestForksMissingStatesFromRealScenarios(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"package.json": "{}\n"})
	for _, name := range []string{"has", "skipper", "lagging", "gone", "skip-old", "skip-first"} {
		forkOf(t, s, "templates/react", "apps/"+name)
	}
	r0 := advance(t, s, "templates/react", 1)
	// has: takes R0 by an update. skip-old: skips R0 on the record.
	updateCommit(t, s, "apps/has", "templates/react", r0)
	skipCommit(t, s, "apps/skip-old", "templates/react", r0, "uses webpack")
	r := advance(t, s, "templates/react", 1)
	// skipper skips R, with the reason in the body; skip-first updates R0 then skips R;
	// gone is emancipated and never updates.
	skipCommit(t, s, "apps/skipper", "templates/react", r, "uses webpack, not Vite")
	updateCommit(t, s, "apps/skip-first", "templates/react", r0)
	skipCommit(t, s, "apps/skip-first", "templates/react", r, "second thoughts")
	emancipateCommit(t, s, "apps/gone", "full redesign")
	updateCommit(t, s, "apps/has", "templates/react", r)
	// late is forked after R: it has R through its fork commit, not an update.
	forkOf(t, s, "templates/react", "apps/late")
	// A grandchild of lagging lacks R too; a grandchild of has gets it from its parent.
	forkOf(t, s, "apps/lagging", "apps/lagging-kid")
	forkOf(t, s, "apps/has", "apps/has-kid")

	page := missingRows(t, s, "templates/react", r, MissingOptions{})
	states := missingStates(page)
	want := map[string]string{"apps/gone": MissingEmancipated, "apps/lagging": MissingNotUpdated, "apps/skip-first": MissingSkipped, "apps/skip-old": MissingNotUpdated, "apps/skipper": MissingSkipped}
	if !reflect.DeepEqual(states, want) || page.Missing != 5 || page.Total != 7 || page.Commit != r {
		t.Fatalf("missing R = %v, %d of %d, commit %s", states, page.Missing, page.Total, page.Commit)
	}
	for _, row := range page.Rows {
		switch row.Project {
		case "apps/skipper":
			if row.Reason != "uses webpack, not Vite" || row.Actor != "user:sahil" || row.Since.IsZero() || row.Depth != 1 {
				t.Fatalf("skipper = %+v", row)
			}
		case "apps/gone":
			if row.Reason != "full redesign" || row.Actor != "user:sahil" || row.Since.IsZero() {
				t.Fatalf("gone = %+v", row)
			}
		case "apps/lagging":
			if row.Reason != "" || !row.Since.IsZero() {
				t.Fatalf("lagging = %+v", row) // no rollout record yet (spec 22)
			}
		}
	}
	// Children are listed in path order.
	var order []string
	for _, row := range page.Rows {
		order = append(order, row.Project)
	}
	if !sort.StringsAreSorted(order) {
		t.Fatalf("order = %v", order)
	}

	// --all adds the children that have it.
	all := missingRows(t, s, "templates/react", r, MissingOptions{All: true})
	if st := missingStates(all); len(st) != 7 || st["apps/has"] != MissingHasIt || st["apps/late"] != MissingHasIt || all.Missing != 5 || all.Total != 7 {
		t.Fatalf("--all = %v", st)
	}

	// An older commit: skip-old declined it, skip-first took it by an update, skipper's
	// skip of the newer commit brought both in.
	page = missingRows(t, s, "templates/react", r0, MissingOptions{All: true})
	want = map[string]string{"apps/has": MissingHasIt, "apps/late": MissingHasIt, "apps/gone": MissingEmancipated, "apps/lagging": MissingNotUpdated,
		"apps/skip-first": MissingHasIt, "apps/skip-old": MissingSkipped, "apps/skipper": MissingSkipped}
	if got := missingStates(page); !reflect.DeepEqual(got, want) || page.Missing != 4 {
		t.Fatalf("missing R0 = %v (%d)", got, page.Missing)
	}

	// Recursive: grandchildren count, with their depth.
	page = missingRows(t, s, "templates/react", r, MissingOptions{Recursive: true, All: true})
	st := missingStates(page)
	if st["apps/lagging-kid"] != MissingNotUpdated || st["apps/has-kid"] != MissingHasIt || page.Total != 9 {
		t.Fatalf("recursive = %v", st)
	}
	for _, row := range page.Rows {
		if (row.Project == "apps/lagging-kid" || row.Project == "apps/has-kid") && row.Depth != 2 {
			t.Fatalf("depth of %s = %d", row.Project, row.Depth)
		}
	}
	// ...and without --recursive they don't.
	if got := missingRows(t, s, "templates/react", r, MissingOptions{}); got.Total != 7 {
		t.Fatalf("total = %d", got.Total)
	}

	// Revisions follow the reachability rule (01 §4): another project's commit isn't found.
	ctx := context.Background()
	solo := createProject(t, s, "apps/solo", map[string]string{"x": "1"})
	_, err := s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: solo.Head, Limit: 10})
	wantCode(t, err, clierr.RevisionNotFound)
	_, err = s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: mainHead(t, s, "apps/lagging-kid"), Limit: 10})
	wantCode(t, err, clierr.RevisionNotFound) // a fork's own commit isn't part of the template's history
	_, err = s.ForksMissing(ctx, "apps/none", MissingOptions{Revision: "HEAD", Limit: 10})
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: "HEAD", Branch: "gone", Limit: 10})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: "nope", Limit: 10})
	wantCode(t, err, clierr.InvalidRevision)
	// HEAD and short SHAs resolve on the project; HEAD is the head of -b.
	if got := missingRows(t, s, "templates/react", "HEAD", MissingOptions{}); got.Commit != r || got.Missing != 5 {
		t.Fatalf("HEAD = %s, %d missing", got.Commit, got.Missing)
	}
	if got := missingRows(t, s, "templates/react", r[:10], MissingOptions{}); got.Commit != r {
		t.Fatalf("short = %s", got.Commit)
	}

	// Paging walks the same list as one big page.
	var seen []string
	cursor := ""
	for {
		part := missingRows(t, s, "templates/react", r, MissingOptions{All: true, Limit: 3, Cursor: cursor})
		for _, row := range part.Rows {
			seen = append(seen, row.Project)
		}
		if part.Missing != 5 || part.Total != 7 {
			t.Fatalf("page summary = %d of %d", part.Missing, part.Total)
		}
		if part.NextCursor == "" {
			break
		}
		cursor = part.NextCursor
	}
	if len(seen) != 7 || !sort.StringsAreSorted(seen) {
		t.Fatalf("paged = %v", seen)
	}
}

func TestForksTemplates(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a": "1"})
	createProject(t, s, "templates/vue", map[string]string{"b": "1"})
	createProject(t, s, "apps/solo", map[string]string{"c": "1"})
	for _, name := range []string{"up", "behind", "gone", "removed"} {
		forkOf(t, s, "templates/react", "apps/"+name)
	}
	forkOf(t, s, "templates/vue", "apps/vue-app")
	forkOf(t, s, "apps/up", "apps/kid")
	advance(t, s, "templates/react", 1)
	updateCommit(t, s, "apps/up", "templates/react", mainHead(t, s, "templates/react"))
	emancipateCommit(t, s, "apps/gone", "redesign")
	if _, err := s.Delete(ctx, projectOptions(), "apps/removed", DeleteOptions{Confirm: "apps/removed"}); err != nil {
		t.Fatal(err)
	}

	page, err := s.Templates(ctx, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []TemplateRow{
		// kid was forked before up took the update commit, so it lacks that merge.
		{Project: "apps/up", Forks: 1, Behind: 1},
		// up to date + behind + emancipated is every fork; the deleted one is not counted.
		{Project: "templates/react", Forks: 3, UpToDate: 1, Behind: 1, Emancipated: 1},
		{Project: "templates/vue", Forks: 1, UpToDate: 1},
	}
	if !reflect.DeepEqual(page.Rows, want) || page.NextCursor != "" {
		t.Fatalf("templates = %+v", page.Rows)
	}
	// Paged like every list.
	first, err := s.Templates(ctx, 2, "")
	if err != nil || len(first.Rows) != 2 || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	second, err := s.Templates(ctx, 2, first.NextCursor)
	if err != nil || !reflect.DeepEqual(second.Rows, want[2:]) || second.NextCursor != "" {
		t.Fatalf("second page = %+v, %v", second, err)
	}
	_, err = s.Templates(ctx, 0, "")
	wantCode(t, err, clierr.InvalidArgument)
}

// A fork whose parent branch was deleted has no upstream head to be behind of.
func TestForksParentBranchDeleted(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a": "1"})
	if _, err := s.CreateBranch(ctx, projectOptions(), "templates/react", "next", BranchCreateOptions{From: "@main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Fork(ctx, projectOptions(), "templates/react", "apps/c1", ForkOptions{Branch: "next"}); err != nil {
		t.Fatal(err)
	}
	forkOf(t, s, "templates/react", "apps/c2")
	if _, err := s.DeleteBranch(ctx, projectOptions(), "templates/react", "next", BranchDeleteOptions{Confirm: "next"}); err != nil {
		t.Fatal(err)
	}
	// c1 is still a fork of react, but there is no branch to be behind of any more.
	page := forksOf(t, s, "templates/react", ForksOptions{Recursive: true})
	wantForks(t, page, []forkSummary{{"apps/c2", 1, 0, "follows"}})
	_, err := s.Forks(ctx, "templates/react", ForksOptions{Branch: "next", Limit: 10})
	wantCode(t, err, clierr.BranchNotFound)
	templates, err := s.Templates(ctx, 10, "")
	if err != nil || len(templates.Rows) != 1 || templates.Rows[0] != (TemplateRow{Project: "templates/react", Forks: 2, UpToDate: 1}) {
		t.Fatalf("templates = %+v, %v", templates.Rows, err)
	}
	if got := lineageOfT(t, s, "templates/react").Forks; got != 2 {
		t.Fatalf("forks = %d", got)
	}
}

// The states later specs create come from seams that say "none" today.
func TestForksSeamsReportNothingYet(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a": "1"})
	forkOf(t, s, "templates/react", "apps/c1")
	if u, err := s.updateInProgress(ctx, "apps/c1", ""); u != nil || err != nil {
		t.Fatalf("updateInProgress = %+v, %v", u, err)
	}
	if b, err := s.updateBranch(ctx, "apps/c1", "abc"); b != "" || err != nil {
		t.Fatalf("updateBranch = %q, %v", b, err)
	}
	if r, err := s.rolloutReason(ctx, "apps/c1", "abc"); r != nil || err != nil {
		t.Fatalf("rolloutReason = %+v, %v", r, err)
	}
}
