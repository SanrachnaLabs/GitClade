package engine

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func doEmancipate(t *testing.T, s *Store, project, reason string) EmancipateResult {
	t.Helper()
	result, err := s.Emancipate(context.Background(), projectOptions(), project, EmancipateOptions{Reason: reason})
	if err != nil {
		t.Fatalf("emancipate %s: %v", project, err)
	}
	return result
}

func doRejoin(t *testing.T, s *Store, project, message string) RejoinResult {
	t.Helper()
	result, err := s.Rejoin(context.Background(), projectOptions(), project, RejoinOptions{Message: message})
	if err != nil {
		t.Fatalf("rejoin %s: %v", project, err)
	}
	return result
}

// cachedLineage reads the lineage cache file as it is, without checking it.
func cachedLineage(t *testing.T, s *Store, project string) lineageRecord {
	t.Helper()
	rec := s.readLineageCache(project)
	if rec == nil {
		t.Fatalf("no readable lineage cache for %s", project)
	}
	return *rec
}

func TestEmancipateWritesOneCommitWithTheHeadsTree(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	mine := edit(t, s, fork.Project, "My change", map[string]string{"mine.txt": "mine\n"})
	// A dirty workspace stays exactly as it is.
	putFile(t, filepath.Join(fork.Workspace, "dirty.txt"), "uncommitted\n")
	putFile(t, filepath.Join(fork.Workspace, "a.txt"), "edited\n")

	result := doEmancipate(t, s, fork.Project, "full redesign\nsecond line")
	if result.Outcome != EmancipateDone || result.Previous != mine.Head || result.Head == mine.Head || result.Head != mainHead(t, s, fork.Project) {
		t.Fatalf("result = %+v", result)
	}
	if result.Parent != (LineageParent{Project: "templates/react", Branch: "main", Commit: fork.SourceSHA}) {
		t.Fatalf("parent = %+v", result.Parent)
	}
	c, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil {
		t.Fatal(err)
	}
	if c.Op != "emancipate" || c.Subject != "Emancipate from templates/react" || c.Body != "full redesign\nsecond line" || c.EmancipatedFrom != "templates/react@main" ||
		c.Actor != "agent:builder-7" || c.Session != "sess_123" || c.Branch != "main" || !reflect.DeepEqual(c.Parents, []string{mine.Head}) {
		t.Fatalf("commit = %+v", c)
	}
	if got, want := runGit(t, s.Executor(), "rev-parse", result.Head+"^{tree}"), runGit(t, s.Executor(), "rev-parse", mine.Head+"^{tree}"); got != want {
		t.Fatalf("tree changed: %s, want %s", got, want)
	}
	if e := result.Emancipation; e.Commit != result.Head || e.Actor != "agent:builder-7" || e.Reason != "full redesign\nsecond line" || e.At.IsZero() {
		t.Fatalf("emancipation = %+v", e)
	}
	if workspaceFile(t, s, fork.Project, "dirty.txt") != "uncommitted\n" || workspaceFile(t, s, fork.Project, "a.txt") != "edited\n" {
		t.Fatal("the workspace was touched")
	}
	// The cache was refreshed to the new head, with the emancipation in it.
	rec := cachedLineage(t, s, fork.Project)
	if rec.CheckedHead != result.Head || rec.Emancipated == nil || rec.Emancipated.Commit != result.Head || rec.Emancipated.Reason != "full redesign\nsecond line" {
		t.Fatalf("cache = %+v", rec)
	}
	want := Lineage{ForkCommit: fork.Head, Parent: &LineageParent{Project: "templates/react", Branch: "main", Commit: fork.SourceSHA}, Emancipated: rec.Emancipated}
	wantLineage(t, s, fork.Project, want) // with the cache, then without it
	// The reflog form of every other operation.
	if log := runGit(t, s.Executor(), "reflog", "show", "--format=%gs", "-n", "1", s.MainRef(fork.Project)); log != "clade emancipate agent:builder-7" {
		t.Fatalf("reflog = %q", log)
	}
	doRejoin(t, s, fork.Project, "")
	if log := runGit(t, s.Executor(), "reflog", "show", "--format=%gs", "-n", "1", s.MainRef(fork.Project)); log != "clade rejoin agent:builder-7" {
		t.Fatalf("reflog = %q", log)
	}
}

func TestEmancipateAndRejoinAreSafeToRepeat(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	// Following already: rejoin writes nothing.
	head := mainHead(t, s, fork.Project)
	if r := doRejoin(t, s, fork.Project, ""); r.Outcome != EmancipateAlready || r.Head != head || mainHead(t, s, fork.Project) != head {
		t.Fatalf("rejoin of a follower = %+v", r)
	}
	first := doEmancipate(t, s, fork.Project, "full redesign")
	head = mainHead(t, s, fork.Project)
	// The second call, with another reason and a stale --expected-head, is a no-op that
	// reports the first emancipation.
	second, err := s.Emancipate(context.Background(), projectOptions(), fork.Project, EmancipateOptions{Reason: "another reason", ExpectedHead: fork.Head})
	if err != nil {
		t.Fatal(err)
	}
	if second.Outcome != EmancipateAlready || second.Head != head || mainHead(t, s, fork.Project) != head ||
		second.Emancipation.Reason != "full redesign" || second.Emancipation.Commit != first.Head || second.Emancipation.Actor != "agent:builder-7" {
		t.Fatalf("second emancipate = %+v", second)
	}
	r1 := doRejoin(t, s, fork.Project, "")
	if r1.Outcome != RejoinDone || r1.Previous != head || r1.Head == head {
		t.Fatalf("rejoin = %+v", r1)
	}
	r2 := doRejoin(t, s, fork.Project, "again")
	if r2.Outcome != EmancipateAlready || r2.Head != r1.Head || mainHead(t, s, fork.Project) != r1.Head {
		t.Fatalf("second rejoin = %+v", r2)
	}
	// And it can be emancipated again after rejoining.
	if third := doEmancipate(t, s, fork.Project, "second thoughts"); third.Outcome != EmancipateDone || third.Emancipation.Reason != "second thoughts" {
		t.Fatalf("third = %+v", third)
	}
}

func TestRejoinCommitAndBehind(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	doEmancipate(t, s, fork.Project, "full redesign")
	edit(t, s, "templates/react", "Fix one", map[string]string{"a.txt": "2\n"})
	edit(t, s, "templates/react", "Fix two", map[string]string{"a.txt": "3\n"})
	before := mainHead(t, s, fork.Project)
	putFile(t, filepath.Join(fork.Workspace, "dirty.txt"), "uncommitted\n")

	result := doRejoin(t, s, fork.Project, "the redesign shipped")
	if result.Outcome != RejoinDone || result.Behind != 2 || result.Previous != before {
		t.Fatalf("rejoin = %+v", result)
	}
	c, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil {
		t.Fatal(err)
	}
	if c.Op != "rejoin" || c.Subject != "Rejoin templates/react" || c.Body != "the redesign shipped" || !reflect.DeepEqual(c.Parents, []string{before}) || c.Actor != "agent:builder-7" {
		t.Fatalf("commit = %+v", c)
	}
	if got, want := runGit(t, s.Executor(), "rev-parse", result.Head+"^{tree}"), runGit(t, s.Executor(), "rev-parse", before+"^{tree}"); got != want {
		t.Fatal("tree changed")
	}
	if workspaceFile(t, s, fork.Project, "dirty.txt") != "uncommitted\n" {
		t.Fatal("the workspace was touched")
	}
	// The cache says "follows" at the new head, and forks shows the project
	// behind immediately.
	if rec := cachedLineage(t, s, fork.Project); rec.CheckedHead != result.Head || rec.Emancipated != nil || rec.Parent == nil {
		t.Fatalf("cache = %+v", rec)
	}
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{}), []forkSummary{{fork.Project, 1, 2, "follows"}})
	// Without -m the commit has only a subject.
	doEmancipate(t, s, fork.Project, "again")
	if r := doRejoin(t, s, fork.Project, ""); r.Behind != 2 {
		t.Fatalf("rejoin without a message = %+v", r)
	} else if c, _ := s.Executor().ReadCommit(ctx, r.Head); c.Body != "" || c.Subject != "Rejoin templates/react" {
		t.Fatalf("commit = %+v", c)
	}
}

func TestEmancipatedProjectIsHiddenRefusedAndStillAParent(t *testing.T) {
	t.Parallel()
	s, _, child := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	grand := forkOf(t, s, child.Project, "apps/grandchild")
	other := forkOf(t, s, "templates/react", "apps/other")
	edit(t, s, "templates/react", "Template change", map[string]string{"t.txt": "t\n"})
	doEmancipate(t, s, child.Project, "full redesign")
	ctx := context.Background()

	// Hidden from forks, counted, never behind; shown with --include-emancipated.
	page := forksOf(t, s, "templates/react", ForksOptions{})
	wantForks(t, page, []forkSummary{{other.Project, 1, 1, "follows"}})
	if page.HiddenEmancipated != 1 {
		t.Fatalf("hidden = %d", page.HiddenEmancipated)
	}
	page = forksOf(t, s, "templates/react", ForksOptions{IncludeEmancipated: true})
	wantForks(t, page, []forkSummary{{child.Project, 1, -1, "emancipated"}, {other.Project, 1, 1, "follows"}})
	if page.Counts.Emancipated != 1 {
		t.Fatalf("counts = %+v", page.Counts)
	}
	// forks --missing: emancipated, with date and reason.
	missing, err := s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: "HEAD", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var row *MissingRow
	for i := range missing.Rows {
		if missing.Rows[i].Project == child.Project {
			row = &missing.Rows[i]
		}
	}
	if row == nil || row.State != MissingEmancipated || row.Reason != "full redesign" || row.Actor != "agent:builder-7" || row.Since.IsZero() {
		t.Fatalf("missing rows = %+v", missing.Rows)
	}

	// update is refused, with a hint that is a command.
	head := mainHead(t, s, child.Project)
	_, err = s.Update(ctx, projectOptions(), child.Project, UpdateOptions{})
	wantCode(t, err, clierr.Emancipated)
	hints := clierr.From(err).Hints
	if len(hints) != 1 || !reflect.DeepEqual(hints[0].Argv, []string{"clade", "rejoin", child.Project}) || !strings.HasSuffix(hints[0].Text, "To follow it again: clade rejoin apps/hr-portal") {
		t.Fatalf("hints = %+v", hints)
	}
	if mainHead(t, s, child.Project) != head {
		t.Fatal("update moved an emancipated project")
	}

	// Its own fork can still update from it: the emancipated project is still a parent.
	own := edit(t, s, child.Project, "Child change after emancipating", map[string]string{"c.txt": "c\n"})
	result := doUpdate(t, s, grand.Project, UpdateOptions{})
	if result.Outcome != MergeMerged || result.FromCommit != own.Head || workspaceFile(t, s, grand.Project, "c.txt") != "c\n" {
		t.Fatalf("grandchild update = %+v", result)
	}
	wantForks(t, forksOf(t, s, child.Project, ForksOptions{}), []forkSummary{{grand.Project, 1, 0, "follows"}})
}

func TestRejoinThenUpdateCatchesUpOnEverythingMissed(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	doEmancipate(t, s, fork.Project, "full redesign")
	edit(t, s, fork.Project, "Own work", map[string]string{"own.txt": "own\n"})
	edit(t, s, "templates/react", "Missed one", map[string]string{"a.txt": "a2\n"})
	edit(t, s, "templates/react", "Missed two", map[string]string{"b.txt": "b2\n"})
	edit(t, s, "templates/react", "Missed three", map[string]string{"c.txt": "c\n"})
	if _, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{}); clierr.From(err).Code != clierr.Emancipated {
		t.Fatalf("update while emancipated = %v", err)
	}
	if r := doRejoin(t, s, fork.Project, ""); r.Behind != 3 {
		t.Fatalf("behind = %d", r.Behind)
	}
	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeMerged || len(result.Update.Changes) != 3 {
		t.Fatalf("update = %+v", result.Update)
	}
	for file, want := range map[string]string{"a.txt": "a2\n", "b.txt": "b2\n", "c.txt": "c\n", "own.txt": "own\n"} {
		if got := workspaceFile(t, s, fork.Project, file); got != want {
			t.Fatalf("%s = %q, want %q", file, got, want)
		}
	}
	wantForks(t, forksOf(t, s, "templates/react", ForksOptions{}), []forkSummary{{fork.Project, 1, 0, "follows"}})
}

func TestHistoryAfterEmancipateStillHasTheForkCommitAndTemplateHistory(t *testing.T) {
	t.Parallel()
	s, tpl, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	edit(t, s, fork.Project, "Own work", map[string]string{"own.txt": "own\n"})
	doEmancipate(t, s, fork.Project, "full redesign")
	doRejoin(t, s, fork.Project, "")
	doEmancipate(t, s, fork.Project, "for good")
	page, err := s.Log(context.Background(), fork.Project, LogOptions{Revision: "HEAD", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var ops, subjects []string
	for _, e := range page.Entries {
		ops = append(ops, e.Commit.Op)
		subjects = append(subjects, e.Commit.Subject)
	}
	wantOps := []string{"emancipate", "rejoin", "emancipate", "commit", "fork", "create"}
	if !reflect.DeepEqual(ops, wantOps) {
		t.Fatalf("ops = %v\nsubjects = %v", ops, subjects)
	}
	if page.Entries[4].Commit.SHA != fork.Head || page.Entries[5].Commit.SHA != tpl.Head {
		t.Fatalf("fork commit or template history missing: %v", subjects)
	}
	// The fork commit still names the parent, and nothing was rewritten: the
	// fork commit is an ancestor of the head.
	if ok, err := s.Executor().IsAncestor(context.Background(), fork.Head, mainHead(t, s, fork.Project)); err != nil || !ok {
		t.Fatalf("fork commit not an ancestor: %v", err)
	}
}

func TestEmancipateAndRejoinErrors(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	standalone := createProject(t, s, "apps/standalone", map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	opts := projectOptions()

	// Not a fork: NO_UPSTREAM, for both commands, and nothing is written.
	_, err := s.Emancipate(ctx, opts, standalone.Project, EmancipateOptions{Reason: "why"})
	wantCode(t, err, clierr.NoUpstream)
	_, err = s.Rejoin(ctx, opts, standalone.Project, RejoinOptions{})
	wantCode(t, err, clierr.NoUpstream)
	if mainHead(t, s, standalone.Project) != standalone.Head {
		t.Fatal("moved")
	}
	// The reason is required, and it follows the commit message rules.
	for _, reason := range []string{"", "   ", "\n", "Clade-Op: update", "fine\nClade-Actor: user:mallory", "Subject\n\nClade-Emancipated-From: x@main"} {
		_, err = s.Emancipate(ctx, opts, fork.Project, EmancipateOptions{Reason: reason})
		wantCode(t, err, clierr.InvalidArgument)
	}
	_, err = s.Rejoin(ctx, opts, fork.Project, RejoinOptions{Message: "x\nClade-Op: merge"})
	wantCode(t, err, clierr.InvalidArgument)
	// Actor, project and expected-head are validated.
	_, err = s.Emancipate(ctx, Options{LockTimeout: opts.LockTimeout}, fork.Project, EmancipateOptions{Reason: "why"})
	wantCode(t, err, clierr.ActorRequired)
	_, err = s.Rejoin(ctx, Options{LockTimeout: opts.LockTimeout}, fork.Project, RejoinOptions{})
	wantCode(t, err, clierr.ActorRequired)
	_, err = s.Emancipate(ctx, opts, "apps/missing", EmancipateOptions{Reason: "why"})
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.Emancipate(ctx, opts, "Bad Name", EmancipateOptions{Reason: "why"})
	wantCode(t, err, clierr.InvalidProjectID)
	_, err = s.Emancipate(ctx, opts, fork.Project, EmancipateOptions{Reason: "why", ExpectedHead: "xyz"})
	wantCode(t, err, clierr.InvalidArgument)
	if mainHead(t, s, fork.Project) != fork.Head {
		t.Fatal("a failed command moved main")
	}

	// --expected-head must be the current head.
	_, err = s.Emancipate(ctx, opts, fork.Project, EmancipateOptions{Reason: "why", ExpectedHead: strings.Repeat("a", 40)})
	wantCode(t, err, clierr.HeadMoved)
	if mainHead(t, s, fork.Project) != fork.Head {
		t.Fatal("moved on a head mismatch")
	}
	r, err := s.Emancipate(ctx, opts, fork.Project, EmancipateOptions{Reason: "why", ExpectedHead: strings.ToUpper(fork.Head)})
	if err != nil || r.Outcome != EmancipateDone {
		t.Fatalf("emancipate with the right head = %+v, %v", r, err)
	}
	_, err = s.Rejoin(ctx, opts, fork.Project, RejoinOptions{ExpectedHead: fork.Head})
	wantCode(t, err, clierr.HeadMoved)
	if r, err := s.Rejoin(ctx, opts, fork.Project, RejoinOptions{ExpectedHead: mainHead(t, s, fork.Project)}); err != nil || r.Outcome != RejoinDone {
		t.Fatalf("rejoin with the right head = %+v, %v", r, err)
	}
}

func TestEmancipateWhileAnUpdateOrMergeIsInProgress(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "base\n"})
	ctx := context.Background()
	edit(t, s, fork.Project, "Mine", map[string]string{"a.txt": "mine\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"a.txt": "theirs\n"})
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeConflicted {
		t.Fatalf("setup: %+v", r)
	}
	head := mainHead(t, s, fork.Project)
	_, err := s.Emancipate(ctx, projectOptions(), fork.Project, EmancipateOptions{Reason: "why"})
	wantCode(t, err, clierr.MergeInProgress)
	if !strings.Contains(clierr.From(err).Message, "an update from templates/react is in progress") {
		t.Fatalf("message = %q", clierr.From(err).Message)
	}
	if mainHead(t, s, fork.Project) != head {
		t.Fatal("moved")
	}
	// A project that stopped following and has a plain merge in progress: rejoin refuses too.
	if _, err := s.Restore(ctx, projectOptions(), fork.Project, RestoreOptions{Revision: "HEAD", Discard: true}); err != nil {
		t.Fatal(err)
	}
	doEmancipate(t, s, fork.Project, "why")
	createBranch(t, s, fork.Project, "side", "")
	putFile(t, filepath.Join(s.BranchWorkspace(fork.Project, "side"), "a.txt"), "side\n")
	commitOn(t, s, fork.Project, "side", "Side")
	putFile(t, filepath.Join(fork.Workspace, "a.txt"), "main\n")
	commitOn(t, s, fork.Project, "", "Main")
	if r, err := s.Merge(ctx, projectOptions(), fork.Project, "side", MergeOptions{}); err != nil || r.Outcome != MergeConflicted {
		t.Fatalf("merge = %+v, %v", r, err)
	}
	_, err = s.Rejoin(ctx, projectOptions(), fork.Project, RejoinOptions{})
	wantCode(t, err, clierr.MergeInProgress)
	// A merge on another branch doesn't matter, and the workspace may be dirty.
	if _, err := os.Stat(filepath.Join(fork.Workspace, "a.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestEmancipateOnlyTouchesMain(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	branch := createBranch(t, s, fork.Project, "side", "")
	putFile(t, filepath.Join(branch.Workspace, "side.txt"), "s\n")
	side := commitOn(t, s, fork.Project, "side", "Side work")
	doEmancipate(t, s, fork.Project, "why")
	if branchHead(t, s, fork.Project, "side") != side.Head {
		t.Fatal("emancipate moved another branch")
	}
	// A branch of an emancipated project is refused an update like main.
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{Branch: "side"})
	wantCode(t, err, clierr.Emancipated)
}

func TestLineageCacheStaysCorrectAcrossEmancipateAndRejoin(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	parent := &LineageParent{Project: "templates/react", Branch: "main", Commit: fork.SourceSHA}
	e := doEmancipate(t, s, fork.Project, "why")
	// Commits after the lineage op leave the cache valid and it just moves along.
	edit(t, s, fork.Project, "Later", map[string]string{"x.txt": "x\n"})
	got := lineageOfT(t, s, fork.Project).Lineage
	if got.Emancipated == nil || got.Emancipated.Commit != e.Head || got.Parent == nil || *got.Parent != *parent {
		t.Fatalf("lineage = %s", describeLineage(got))
	}
	doRejoin(t, s, fork.Project, "")
	wantLineage(t, s, fork.Project, Lineage{ForkCommit: fork.Head, Parent: parent})
	// maintain's refresh finds nothing to correct: the caches are what history says.
	if n, err := s.refreshLineage(context.Background()); err != nil || n != 0 {
		t.Fatalf("refreshLineage = %d, %v", n, err)
	}
}

func TestInfoShowsOwnedPatternsAndEmancipation(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	info, err := s.Info(ctx, fork.Project)
	if err != nil || len(info.Owned) != 0 || info.OwnedError != nil || info.Emancipated != nil {
		t.Fatalf("info = %+v, %v", info, err)
	}
	edit(t, s, fork.Project, "Own paths", map[string]string{".clade-own": "# our own look\nsrc/theme.css\nsrc/config/\n!src/config/shared.json   \n\n"})
	doEmancipate(t, s, fork.Project, "full redesign")
	info, err = s.Info(ctx, fork.Project)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"src/theme.css", "src/config/", "!src/config/shared.json"}; !reflect.DeepEqual(info.Owned, want) || info.OwnedError != nil {
		t.Fatalf("owned = %v (%v)", info.Owned, info.OwnedError)
	}
	if info.Emancipated == nil || info.Emancipated.Reason != "full redesign" || info.Parent == nil {
		t.Fatalf("info = %+v", info)
	}
	// Only committed content counts: a workspace edit isn't shown until it is committed.
	putFile(t, filepath.Join(fork.Workspace, ".clade-own"), "other/\n")
	if info, _ = s.Info(ctx, fork.Project); len(info.Owned) != 3 {
		t.Fatalf("owned = %v", info.Owned)
	}
	// A file that doesn't parse is reported, not an error.
	edit(t, s, fork.Project, "Break it", map[string]string{".clade-own": "ok/\n[bad\n"})
	info, err = s.Info(ctx, fork.Project)
	if err != nil || info.OwnedError == nil || info.OwnedError.Line != 2 || len(info.Owned) != 0 {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestStatusWarnsAboutAnOwnFileThatDoesNotParse(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	status := func() StatusResult {
		t.Helper()
		result, err := s.Status(ctx, projectOptions(), fork.Project)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if r := status(); len(r.Notes) != 0 {
		t.Fatalf("notes = %v", r.Notes)
	}
	// Bad in the workspace only.
	putFile(t, filepath.Join(fork.Workspace, ".clade-own"), "good/\n[oops\n")
	r := status()
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], ".clade-own in the workspace doesn't parse: line 2") || !strings.Contains(r.Notes[0], "[oops") {
		t.Fatalf("notes = %v", r.Notes)
	}
	// A plain commit of a bad file is allowed; then it is bad in both.
	commitOn(t, s, fork.Project, "", "Commit a bad file")
	r = status()
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "in the head and the workspace doesn't parse: line 2") || !strings.Contains(r.Notes[0], "clade update fails") {
		t.Fatalf("notes = %v", r.Notes)
	}
	// Fixed in the workspace but not committed: only the head is bad.
	putFile(t, filepath.Join(fork.Workspace, ".clade-own"), "good/\n")
	r = status()
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], ".clade-own in the head doesn't parse: line 2") {
		t.Fatalf("notes = %v", r.Notes)
	}
	// Bad in the workspace in a different way from the head: two notes.
	putFile(t, filepath.Join(fork.Workspace, ".clade-own"), "good/\n[a\n[b\n")
	if r = status(); len(r.Notes) != 2 {
		t.Fatalf("notes = %v", r.Notes)
	}
	// Fixing and committing the file ends the warning.
	if err := os.WriteFile(filepath.Join(fork.Workspace, ".clade-own"), []byte("good/\n"), 0644); err != nil {
		t.Fatal(err)
	}
	commitOn(t, s, fork.Project, "", "Fix it")
	if r = status(); len(r.Notes) != 0 {
		t.Fatalf("notes after the fix = %v", r.Notes)
	}
}
