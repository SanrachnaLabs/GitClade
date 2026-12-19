package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// forkNames are apps/<prefix>NN, in order.
func forkNames(prefix string, n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("apps/%s%02d", prefix, i+1)
	}
	return names
}

// forkAll forks the template to every name, a few at a time: forks take only
// the short creation lock, so this keeps big fixtures fast.
func forkAll(t *testing.T, s *Store, template string, names []string) {
	t.Helper()
	err := parallelDo(context.Background(), len(names), 6, func(ctx context.Context, i int) error {
		_, err := s.Fork(ctx, projectOptions(), template, names[i], ForkOptions{})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// snapshotDir reads every file under dir, for byte-for-byte comparisons.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func doRollout(t *testing.T, s *Store, template string, in RolloutOptions) RolloutReport {
	t.Helper()
	report, err := s.Rollout(context.Background(), projectOptions(), template, in)
	if err != nil {
		t.Fatalf("rollout %s: %v", template, err)
	}
	return report
}

func rolloutResults(report RolloutReport) map[string]RolloutProject {
	byProject := map[string]RolloutProject{}
	for _, r := range report.Results {
		byProject[r.Project] = r
	}
	return byProject
}

func rolloutSummary(report RolloutReport) string {
	c := report.Counts
	return fmt.Sprintf("%d: %d updated, %d up to date, %d conflicts, %d skipped", c.Total, c.Updated, c.UpToDate, c.Conflicts, c.Skipped)
}

// readRecord parses a rollout record from disk.
func readRecord(t *testing.T, path string) rolloutRecord {
	t.Helper()
	var record rolloutRecord
	if err := json.Unmarshal([]byte(readFile(t, path)), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func conflictingFixture(t *testing.T, forks, conflicting int) (*Store, []string) {
	t.Helper()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "a1\na2\na3\n", "b.txt": "b1\nb2\nb3\n"})
	names := forkNames("f", forks)
	forkAll(t, s, "templates/react", names)
	for i, name := range names {
		if i < conflicting {
			edit(t, s, name, "Own a", map[string]string{"a.txt": "a1\nMINE\na3\n"})
		} else if i%7 == 3 {
			// A few clean forks have work of their own; the rest just follow.
			edit(t, s, name, "Own b", map[string]string{"own.txt": name + "\n"})
		}
	}
	edit(t, s, "templates/react", "Template fix", map[string]string{"a.txt": "a1\nTPL\na3\n", "new.txt": "new\n"})
	return s, names
}

func TestRolloutDefaultLeavesConflictsUntouched(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 30, 3)
	ctx := context.Background()
	F := mainHead(t, s, "templates/react")
	before := map[string]string{}
	filesBefore := map[string]map[string]string{}
	for _, name := range names {
		before[name] = mainHead(t, s, name)
		filesBefore[name] = snapshotDir(t, s.WorkspacePath(name))
	}
	// The template moves after the rollout has been told which commit: below.
	var started RolloutStart
	var lines []string
	report := doRollout(t, s, "templates/react", RolloutOptions{
		OnStart:   func(st RolloutStart) { started = st },
		OnProject: func(p RolloutProject) { lines = append(lines, p.Project+" "+p.Result) },
	})
	if started.Commit != F || report.Commit != F || len(started.Projects) != 30 || len(lines) != 30 || started.Template != "templates/react" || started.Branch != "main" {
		t.Fatalf("start = %+v, lines = %d", started, len(lines))
	}
	if got := rolloutSummary(report); got != "30: 27 updated, 0 up to date, 3 conflicts, 0 skipped" {
		t.Fatalf("summary = %s", got)
	}
	results := rolloutResults(report)
	for i, name := range names {
		r := results[name]
		if i < 3 {
			// Conflicting: nothing changed, byte for byte.
			if r.Result != RolloutConflict || len(r.Conflicts) != 1 || r.Conflicts[0].Path != "a.txt" || r.Branch != "" || r.MarkersLeft {
				t.Fatalf("%s = %+v", name, r)
			}
			if mainHead(t, s, name) != before[name] || !reflect.DeepEqual(snapshotDir(t, s.WorkspacePath(name)), filesBefore[name]) {
				t.Fatalf("%s changed", name)
			}
			if _, err := os.Stat(s.MergeStatePath(name, MainBranch)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s has merge state", name)
			}
			continue
		}
		if r.Result != RolloutUpdated || r.Previous != before[name] || r.Head == before[name] || mainHead(t, s, name) != r.Head {
			t.Fatalf("%s = %+v", name, r)
		}
		commit, err := s.Executor().ReadCommit(ctx, r.Head)
		if err != nil || commit.Op != "update" || commit.Parents[1] != F || commit.Actor != "agent:builder-7" || commit.UpdatedFrom != "templates/react@main@"+F {
			t.Fatalf("%s commit = %+v, %v", name, commit, err)
		}
		if workspaceFile(t, s, name, "a.txt") != "a1\nTPL\na3\n" || workspaceFile(t, s, name, "new.txt") != "new\n" {
			t.Fatalf("%s workspace wrong", name)
		}
		if _, own := filesBefore[name]["own.txt"]; own && workspaceFile(t, s, name, "own.txt") != name+"\n" {
			t.Fatalf("%s lost its own file", name)
		}
	}
	if err := report.Err(); clierr.From(err).Code != clierr.MergeConflict || clierr.ExitCode(err) != 4 {
		t.Fatalf("err = %v", err)
	}
	// The reflog of an updated project says update, like a single update.
	if log := runGit(t, s.Executor(), "reflog", "show", "--format=%gs", "-1", s.MainRef(names[10])); !strings.HasPrefix(log, "clade update agent:builder-7") {
		t.Fatalf("reflog = %q", log)
	}

	// The record: what the spec shows, with every project.
	record := readRecord(t, report.Record)
	if record.Template != "templates/react" || record.Commit != F || record.Branch != "main" || record.Policy != "default" || record.FinishedAt == nil ||
		record.Actor != "agent:builder-7" || record.Session != "sess_123" || len(record.Results) != 30 {
		t.Fatalf("record = %+v", record)
	}
	if !strings.HasPrefix(report.Record, filepath.Join(s.Root, ".store", "rollouts", "templates", "react")+string(filepath.Separator)) {
		t.Fatalf("record path = %s", report.Record)
	}

	// Running it again retries only what is left: the same 3 conflicts.
	again := doRollout(t, s, "templates/react", RolloutOptions{})
	if got := rolloutSummary(again); got != "30: 0 updated, 27 up to date, 3 conflicts, 0 skipped" {
		t.Fatalf("second run = %s", got)
	}
	// forks --missing explains them from the record.
	missing := missingRows(t, s, "templates/react", F, MissingOptions{})
	if missing.Missing != 3 {
		t.Fatalf("missing = %+v", missing)
	}
	for _, row := range missing.Rows {
		if row.State != MissingNotUpdated || row.Reason != "conflict" || row.Since.IsZero() {
			t.Fatalf("row = %+v", row)
		}
	}
}

func TestRolloutConflictsToBranch(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 6, 2)
	ctx := context.Background()
	F := mainHead(t, s, "templates/react")
	before := map[string]string{}
	filesBefore := map[string]map[string]string{}
	for _, name := range names {
		before[name] = mainHead(t, s, name)
		filesBefore[name] = snapshotDir(t, s.WorkspacePath(name))
	}
	report := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"})
	if got := rolloutSummary(report); got != "6: 4 updated, 0 up to date, 2 conflicts, 0 skipped" {
		t.Fatalf("summary = %s", got)
	}
	for _, name := range names[:2] {
		r := rolloutResults(report)[name]
		if r.Result != RolloutConflict || r.Branch != "react-fix" || r.Already || len(r.Conflicts) != 1 {
			t.Fatalf("%s = %+v", name, r)
		}
		// Main is untouched; the branch has the markers and the update in progress.
		if mainHead(t, s, name) != before[name] || !reflect.DeepEqual(snapshotDir(t, s.WorkspacePath(name)), filesBefore[name]) {
			t.Fatalf("%s main changed", name)
		}
		markers := readFile(t, filepath.Join(s.BranchWorkspace(name, "react-fix"), "a.txt"))
		if !strings.Contains(markers, "<<<<<<< react-fix\nMINE\n") || !strings.Contains(markers, "TPL\n>>>>>>> templates/react\n") {
			t.Fatalf("branch markers = %q", markers)
		}
		state, err := s.readMergeState(name, "react-fix")
		if err != nil || state == nil || !state.IsUpdate() || state.FromCommit != F {
			t.Fatalf("branch state = %+v, %v", state, err)
		}
		if branchHead(t, s, name, "react-fix") != before[name] {
			t.Fatalf("branch head moved")
		}
		creation, err := s.readBranchCreation(name, "react-fix")
		if err != nil || creation == nil || creation.Actor != "agent:builder-7" || len(creation.Meta) != 1 || creation.Meta[0].Key != "rollout" || creation.Meta[0].Value != "templates/react@main@"+F {
			t.Fatalf("creation = %+v, %v", creation, err)
		}
	}
	// forks --missing: on branch.
	missing := missingRows(t, s, "templates/react", F, MissingOptions{})
	states := missingStates(missing)
	if states[names[0]] != MissingOnBranch || states[names[1]] != MissingOnBranch || len(states) != 2 || missing.Rows[0].Branch != "react-fix" {
		t.Fatalf("missing = %+v", missing.Rows)
	}
	// Running it again: (already), nothing changes.
	headBefore := branchHead(t, s, names[0], "react-fix")
	again := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"})
	if got := rolloutSummary(again); got != "6: 0 updated, 4 up to date, 2 conflicts, 0 skipped" {
		t.Fatalf("again = %s", got)
	}
	for _, name := range names[:2] {
		r := rolloutResults(again)[name]
		if r.Result != RolloutConflict || r.Branch != "react-fix" || !r.Already || len(r.Conflicts) != 1 {
			t.Fatalf("again %s = %+v", name, r)
		}
	}
	if branchHead(t, s, names[0], "react-fix") != headBefore {
		t.Fatal("branch changed on the second run")
	}
	// The normal way to resolve: fix the markers, commit on the branch, merge.
	putFile(t, filepath.Join(s.BranchWorkspace(names[0], "react-fix"), "a.txt"), "a1\nBOTH\na3\n")
	if _, err := s.Commit(ctx, projectOptions(), names[0], CommitOptions{Branch: "react-fix", Message: "Update from templates/react"}); err != nil {
		t.Fatal(err)
	}
	// Finished but not merged still shows as on branch, and a rerun says (already).
	if states := missingStates(missingRows(t, s, "templates/react", F, MissingOptions{})); states[names[0]] != MissingOnBranch {
		t.Fatalf("finished branch = %v", states)
	}
	third := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"})
	if r := rolloutResults(third)[names[0]]; !r.Already || r.Branch != "react-fix" || len(r.Conflicts) != 0 {
		t.Fatalf("finished branch rerun = %+v", r)
	}
	if _, err := s.Merge(ctx, projectOptions(), names[0], "react-fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	fourth := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"})
	if r := rolloutResults(fourth)[names[0]]; r.Result != RolloutUpToDate {
		t.Fatalf("after merge = %+v", r)
	}
	if states := missingStates(missingRows(t, s, "templates/react", F, MissingOptions{})); states[names[0]] != "" {
		t.Fatalf("merged branch still listed: %v", states)
	}
}

func TestRolloutConflictBranchNameTaken(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 3, 2)
	// A branch of that name that doesn't hold this update.
	createBranch(t, s, names[0], "react-fix", "")
	report := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "react-fix"})
	byName := rolloutResults(report)
	if r := byName[names[0]]; r.Result != RolloutSkipped || r.Code != "BRANCH_EXISTS" || r.Branch != "" {
		t.Fatalf("taken = %+v", r)
	}
	if r := byName[names[1]]; r.Result != RolloutConflict || r.Branch != "react-fix" {
		t.Fatalf("free = %+v", r)
	}
	err := report.Err()
	if clierr.From(err).Code != clierr.RolloutIncomplete || clierr.ExitCode(err) != 1 {
		t.Fatalf("err = %v", err)
	}
	// Dry run says the same without creating anything.
	if _, err := s.Executor().BranchHead(context.Background(), names[1], "other"); err == nil {
		t.Fatal("unexpected branch")
	}
	dry := doRollout(t, s, "templates/react", RolloutOptions{ConflictsToBranch: "other", DryRun: true})
	if r := rolloutResults(dry)[names[1]]; r.Result != RolloutWouldConflict || r.Branch != "other" {
		t.Fatalf("dry = %+v", r)
	}
	if _, err := s.Executor().BranchHead(context.Background(), names[1], "other"); err == nil {
		t.Fatal("dry run created a branch")
	}
}

func TestRolloutLeaveConflicts(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 4, 2)
	F := mainHead(t, s, "templates/react")
	report := doRollout(t, s, "templates/react", RolloutOptions{LeaveConflicts: true})
	if got := rolloutSummary(report); got != "4: 2 updated, 0 up to date, 2 conflicts, 0 skipped" {
		t.Fatalf("summary = %s", got)
	}
	for _, name := range names[:2] {
		r := rolloutResults(report)[name]
		if r.Result != RolloutConflict || !r.MarkersLeft || r.Branch != "" {
			t.Fatalf("%s = %+v", name, r)
		}
		if markers := workspaceFile(t, s, name, "a.txt"); !strings.Contains(markers, "<<<<<<< main\nMINE\n") {
			t.Fatalf("%s markers = %q", name, markers)
		}
		state, err := s.readMergeState(name, MainBranch)
		if err != nil || state == nil || !state.IsUpdate() || state.FromCommit != F {
			t.Fatalf("%s state = %+v, %v", name, state, err)
		}
	}
	// forks shows them as updating; a second run skips them: MERGE_IN_PROGRESS.
	if page := forksOf(t, s, "templates/react", ForksOptions{}); page.Rows[0].State != ForkUpdating {
		t.Fatalf("forks = %+v", page.Rows[0])
	}
	again := doRollout(t, s, "templates/react", RolloutOptions{LeaveConflicts: true})
	if r := rolloutResults(again)[names[0]]; r.Result != RolloutSkipped || r.Code != "MERGE_IN_PROGRESS" {
		t.Fatalf("again = %+v", r)
	}
}

func TestRolloutSkipReasons(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	names := forkNames("s", 7)
	forkAll(t, s, "templates/react", names)
	// 0 dirty, 1 merge in progress, 2 workspace missing, 3 ignored files in the
	// way, 4 bad .clade-own, 5 locked, 6 clean.
	putFile(t, filepath.Join(s.WorkspacePath(names[0]), "a.txt"), "dirty\n")
	putFile(t, filepath.Join(s.WorkspacePath(names[0]), "extra.txt"), "dirty\n")
	edit(t, s, names[1], "Own", map[string]string{"a.txt": "mine\n"})
	edit(t, s, "templates/react", "Conflicting", map[string]string{"a.txt": "theirs\n"})
	if r := doUpdate(t, s, names[1], UpdateOptions{}); r.Outcome != MergeConflicted {
		t.Fatalf("setup = %+v", r)
	}
	if err := os.RemoveAll(s.WorkspacePath(names[2])); err != nil {
		t.Fatal(err)
	}
	edit(t, s, names[3], "Ignore", map[string]string{".gitignore": "secret.txt\n"})
	putFile(t, filepath.Join(s.WorkspacePath(names[3]), "secret.txt"), "local\n")
	edit(t, s, names[4], "Bad own file", map[string]string{".clade-own": "broken[\n"})
	held, err := lock.Acquire(ctx, s.BranchLockPath(names[5]), lock.Exclusive, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	edit(t, s, "templates/react", "Add secret", map[string]string{"secret.txt": "template\n", "a.txt": "1\n"})
	// The template's a.txt is back to the original, so it only conflicts for the
	// fork that is mid-update; the others merge.
	opts := projectOptions()
	opts.LockTimeout = 50 * time.Millisecond
	report, err := s.Rollout(ctx, opts, "templates/react", RolloutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	byName := rolloutResults(report)
	want := map[string]string{names[0]: "DIRTY_WORKSPACE", names[1]: "MERGE_IN_PROGRESS", names[2]: "WORKSPACE_MISSING",
		names[3]: "IGNORED_FILES_IN_THE_WAY", names[4]: "INVALID_OWN_FILE", names[5]: "LOCKED"}
	for name, code := range want {
		if r := byName[name]; r.Result != RolloutSkipped || r.Code != code {
			t.Fatalf("%s = %+v, want %s", name, r, code)
		}
	}
	if r := byName[names[0]]; r.Files != 2 {
		t.Fatalf("dirty files = %d", r.Files)
	}
	if r := byName[names[6]]; r.Result != RolloutUpdated {
		t.Fatalf("clean one = %+v", r)
	}
	err = report.Err()
	if clierr.From(err).Code != clierr.RolloutIncomplete || clierr.ExitCode(err) != 1 || clierr.From(err).Retryable {
		t.Fatalf("err = %v", err)
	}
	if hints := clierr.From(err).HintTexts(); len(hints) != 2 || !strings.HasPrefix(hints[0], "Fix the skipped projects (listed above), then run the same command again; finished projects") ||
		!strings.HasPrefix(hints[1], "see who still lacks it:  clade forks templates/react --missing ") {
		t.Fatalf("hints = %v", hints)
	}
	// Skipped projects are untouched.
	if workspaceFile(t, s, names[0], "a.txt") != "dirty\n" {
		t.Fatal("dirty fork changed")
	}
	// forks --missing explains them from the record.
	F := mainHead(t, s, "templates/react")
	reasons := map[string]string{}
	for _, row := range missingRows(t, s, "templates/react", F, MissingOptions{}).Rows {
		reasons[row.Project] = row.State + ":" + row.Reason
	}
	if reasons[names[0]] != "not_updated:DIRTY_WORKSPACE" || reasons[names[5]] != "not_updated:LOCKED" || reasons[names[1]] != "not_updated:MERGE_IN_PROGRESS" {
		t.Fatalf("reasons = %v", reasons)
	}
	held.Release()

	// Rerun after committing the dirty fork: it is updated, the rest stay skipped.
	commitOn(t, s, names[0], "", "Commit dirty work")
	again := doRollout(t, s, "templates/react", RolloutOptions{})
	byName = rolloutResults(again)
	if r := byName[names[0]]; r.Result != RolloutUpdated {
		t.Fatalf("after commit = %+v", r)
	}
	if r := byName[names[5]]; r.Result != RolloutUpdated {
		t.Fatalf("after unlock = %+v", r)
	}
	if r := byName[names[6]]; r.Result != RolloutUpToDate {
		t.Fatalf("clean one again = %+v", r)
	}
	if r := byName[names[2]]; r.Code != "WORKSPACE_MISSING" {
		t.Fatalf("missing again = %+v", r)
	}
}

func TestRolloutOnlyLockedSkipsAreRetryable(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	names := forkNames("l", 3)
	forkAll(t, s, "templates/react", names)
	edit(t, s, "templates/react", "Change", map[string]string{"a.txt": "2\n"})
	held, err := lock.Acquire(ctx, s.BranchLockPath(names[1]), lock.Exclusive, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	opts := projectOptions()
	opts.LockTimeout = 0
	report, err := s.Rollout(ctx, opts, "templates/react", RolloutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := rolloutSummary(report); got != "3: 2 updated, 0 up to date, 0 conflicts, 1 skipped" {
		t.Fatalf("summary = %s", got)
	}
	err = report.Err()
	if clierr.From(err).Code != clierr.RolloutIncomplete || !clierr.From(err).Retryable || clierr.ExitCode(err) != 3 {
		t.Fatalf("err = %v, exit %d", err, clierr.ExitCode(err))
	}
	// A conflict next to a non-LOCKED skip still reports the skip first (exit 1).
	report.Results = append(report.Results, RolloutProject{Project: "x", Result: RolloutSkipped, Code: "DIRTY_WORKSPACE"})
	report.Counts.Skipped++
	if err := report.Err(); clierr.ExitCode(err) != 1 {
		t.Fatalf("mixed skips exit %d", clierr.ExitCode(err))
	}
}

func TestRolloutPinsTheTemplateCommit(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	names := forkNames("p", 6)
	forkAll(t, s, "templates/react", names)
	F := edit(t, s, "templates/react", "First fix", map[string]string{"a.txt": "2\n"}).Head
	var once sync.Once
	var later atomic.Value
	s.rolloutHook = func(string) {
		once.Do(func() {
			// A second template commit lands while the rollout is running.
			putFile(t, filepath.Join(s.WorkspacePath("templates/react"), "late.txt"), "late\n")
			result, err := s.Commit(context.Background(), projectOptions(), "templates/react", CommitOptions{Message: "Late fix"})
			if err != nil {
				t.Error(err)
				return
			}
			later.Store(result.Head)
		})
	}
	report := doRollout(t, s, "templates/react", RolloutOptions{Jobs: 2})
	lateHead, _ := later.Load().(string)
	if lateHead == "" || lateHead == F || mainHead(t, s, "templates/react") != lateHead {
		t.Fatalf("late commit = %q", lateHead)
	}
	if report.Commit != F {
		t.Fatalf("commit = %s", report.Commit)
	}
	for _, name := range names {
		r := rolloutResults(report)[name]
		commit, err := s.Executor().ReadCommit(context.Background(), r.Head)
		if r.Result != RolloutUpdated || err != nil || commit.Parents[1] != F {
			t.Fatalf("%s = %+v (%v)", name, r, err)
		}
		if _, err := os.Stat(filepath.Join(s.WorkspacePath(name), "late.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s got the late commit", name)
		}
	}
	// A rerun brings the late commit, since F is then the new head.
	again := doRollout(t, s, "templates/react", RolloutOptions{})
	if got := rolloutSummary(again); got != "6: 6 updated, 0 up to date, 0 conflicts, 0 skipped" {
		t.Fatalf("again = %s", got)
	}
}

func TestRolloutRevOnTemplateBranch(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	forkOf(t, s, "templates/react", "apps/r1")
	first := edit(t, s, "templates/react", "One", map[string]string{"a.txt": "2\n"}).Head
	edit(t, s, "templates/react", "Two", map[string]string{"a.txt": "3\n"})
	createBranch(t, s, "templates/react", "next", "")
	branchOnly := commitOnBranch(t, s, "templates/react", "next", "Only on next", map[string]string{"n.txt": "n\n"})
	ctx := context.Background()
	report, err := s.Rollout(ctx, projectOptions(), "templates/react", RolloutOptions{Revision: "HEAD~1"})
	if err != nil || report.Commit != first {
		t.Fatalf("rev HEAD~1 = %+v, %v", report.Commit, err)
	}
	if workspaceFile(t, s, "apps/r1", "a.txt") != "2\n" {
		t.Fatal("did not bring HEAD~1")
	}
	// A commit that is only on another branch is not on the template branch.
	_, err = s.Rollout(ctx, projectOptions(), "templates/react", RolloutOptions{Revision: branchOnly})
	wantCode(t, err, clierr.RevisionNotFound)
	_, err = s.Rollout(ctx, projectOptions(), "templates/react", RolloutOptions{Revision: "deadbeef"})
	wantCode(t, err, clierr.RevisionNotFound)
}

// commitOnBranch writes files into a branch's workspace and commits them.
func commitOnBranch(t *testing.T, s *Store, project, branch, message string, files map[string]string) string {
	t.Helper()
	for path, content := range files {
		putFile(t, filepath.Join(s.BranchWorkspace(project, branch), path), content)
	}
	return commitOn(t, s, project, branch, message).Head
}

func TestRolloutDifferentTemplatesSideBySide(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	createProject(t, s, "templates/vue", map[string]string{"a.txt": "1\n"})
	var all []string
	for _, tpl := range []struct{ name, prefix string }{{"templates/react", "r"}, {"templates/vue", "v"}} {
		names := forkNames(tpl.prefix, 8)
		forkAll(t, s, tpl.name, names)
		all = append(all, names...)
		edit(t, s, tpl.name, "Fix", map[string]string{"a.txt": "2\n"})
	}
	// No waiting at all for a lock: any project shared between the two
	// rollouts, or any lock held across projects, would show up as LOCKED.
	opts := projectOptions()
	opts.LockTimeout = 0
	var wg sync.WaitGroup
	reports := make([]RolloutReport, 2)
	errs := make([]error, 2)
	for i, tpl := range []string{"templates/react", "templates/vue"} {
		wg.Add(1)
		go func(i int, tpl string) {
			defer wg.Done()
			reports[i], errs[i] = s.Rollout(context.Background(), opts, tpl, RolloutOptions{Jobs: 4})
		}(i, tpl)
	}
	wg.Wait()
	for i := range reports {
		if errs[i] != nil || reports[i].Err() != nil || reports[i].Counts.Updated != 8 || reports[i].Counts.Skipped != 0 {
			t.Fatalf("rollout %d = %+v, %v", i, reports[i].Counts, errs[i])
		}
	}
	for _, name := range all {
		if workspaceFile(t, s, name, "a.txt") != "2\n" {
			t.Fatalf("%s not updated", name)
		}
	}
	// Records of different templates are separate.
	if len(s.rolloutRecordPaths("templates/react")) != 1 || len(s.rolloutRecordPaths("templates/vue")) != 1 {
		t.Fatal("records")
	}
}

func TestRolloutSameTemplateTwiceFindsProjectsUpToDate(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	names := forkNames("t", 6)
	forkAll(t, s, "templates/react", names)
	edit(t, s, "templates/react", "Fix", map[string]string{"a.txt": "2\n"})
	var wg sync.WaitGroup
	reports := make([]RolloutReport, 2)
	for i := range reports {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			reports[i], err = s.Rollout(context.Background(), projectOptions(), "templates/react", RolloutOptions{Jobs: 3})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	updated, upToDate := reports[0].Counts.Updated+reports[1].Counts.Updated, reports[0].Counts.UpToDate+reports[1].Counts.UpToDate
	if updated != 6 || upToDate != 6 || reports[0].Counts.Skipped+reports[1].Counts.Skipped != 0 {
		t.Fatalf("counts = %+v, %+v", reports[0].Counts, reports[1].Counts)
	}
	if reports[0].Record == reports[1].Record || len(s.rolloutRecordPaths("templates/react")) != 2 {
		t.Fatal("records should be separate files")
	}
}

func TestRolloutRecursiveUpdatesGrandchildrenFromTheParentsNewHead(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	forkOf(t, s, "templates/react", "apps/child")
	edit(t, s, "apps/child", "Child own", map[string]string{"child.txt": "c\n"})
	forkOf(t, s, "apps/child", "apps/grand")
	forkOf(t, s, "apps/child", "apps/grand2")
	edit(t, s, "templates/react", "Fix", map[string]string{"a.txt": "2\n"})
	F := mainHead(t, s, "templates/react")
	grandBefore := mainHead(t, s, "apps/grand")
	order := []string{}
	var mu sync.Mutex
	report := doRollout(t, s, "templates/react", RolloutOptions{Recursive: true, Jobs: 4,
		OnProject: func(p RolloutProject) { mu.Lock(); order = append(order, p.Project); mu.Unlock() }})
	if got := rolloutSummary(report); got != "3: 3 updated, 0 up to date, 0 conflicts, 0 skipped" {
		t.Fatalf("summary = %s", got)
	}
	if order[0] != "apps/child" || len(order) != 3 {
		t.Fatalf("order = %v", order)
	}
	results := rolloutResults(report)
	if results["apps/child"].Depth != 1 || results["apps/grand"].Depth != 2 {
		t.Fatalf("depths = %+v", results)
	}
	childHead := results["apps/child"].Head
	for _, grand := range []string{"apps/grand", "apps/grand2"} {
		commit, err := s.Executor().ReadCommit(ctx, results[grand].Head)
		if err != nil || commit.Parents[1] != childHead || commit.UpdatedFrom != "apps/child@main@"+childHead || commit.Parents[0] == "" {
			t.Fatalf("%s update = %+v (%v)", grand, commit, err)
		}
		// The grandchild has the template's fix through its parent, and not F itself as a parent.
		if workspaceFile(t, s, grand, "a.txt") != "2\n" || commit.Parents[1] == F {
			t.Fatalf("%s files", grand)
		}
	}
	if results["apps/grand"].Previous != grandBefore {
		t.Fatal("previous")
	}
	// Without --recursive grandchildren are not touched.
	s2 := projectStore(t)
	createProject(t, s2, "templates/react", map[string]string{"a.txt": "1\n"})
	forkOf(t, s2, "templates/react", "apps/child")
	forkOf(t, s2, "apps/child", "apps/grand")
	edit(t, s2, "templates/react", "Fix", map[string]string{"a.txt": "2\n"})
	flat := doRollout(t, s2, "templates/react", RolloutOptions{})
	if len(flat.Results) != 1 || workspaceFile(t, s2, "apps/grand", "a.txt") != "1\n" {
		t.Fatalf("flat = %+v", flat.Results)
	}
}

func TestRolloutKilledMidRun(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	names := forkNames("k", 6)
	forkAll(t, s, "templates/react", names)
	before := map[string]string{}
	for _, name := range names {
		before[name] = mainHead(t, s, name)
	}
	F := edit(t, s, "templates/react", "Fix", map[string]string{"a.txt": "2\n"}).Head
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var started int
	s.rolloutHook = func(string) {
		started++
		if started == 4 { // the process dies as the fourth project is about to start
			cancel()
		}
	}
	report, err := s.Rollout(ctx, projectOptions(), "templates/react", RolloutOptions{Jobs: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(report.Results) != 3 || report.Record == "" {
		t.Fatalf("report = %+v", report)
	}
	updated := 0
	for _, name := range names {
		head := mainHead(t, s, name)
		if head == before[name] {
			if workspaceFile(t, s, name, "a.txt") != "1\n" {
				t.Fatalf("%s untouched but changed", name)
			}
			continue
		}
		updated++
		commit, err := s.Executor().ReadCommit(context.Background(), head)
		if err != nil || commit.Parents[1] != F || workspaceFile(t, s, name, "a.txt") != "2\n" {
			t.Fatalf("%s = %+v, %v", name, commit, err)
		}
	}
	if updated != 3 {
		t.Fatalf("updated = %d", updated)
	}
	// The record exists, lists the three finished projects and says it is unfinished.
	record := readRecord(t, report.Record)
	if len(record.Results) != 3 || record.FinishedAt != nil || record.Commit != F {
		t.Fatalf("record = %+v", record)
	}
	for _, r := range record.Results {
		if r.Result != "updated" || r.Head == "" {
			t.Fatalf("record result = %+v", r)
		}
	}
	// No merge state or leftovers anywhere: running again finishes the rest.
	s.rolloutHook = nil
	again := doRollout(t, s, "templates/react", RolloutOptions{})
	if got := rolloutSummary(again); got != "6: 3 updated, 3 up to date, 0 conflicts, 0 skipped" {
		t.Fatalf("again = %s", got)
	}
}

func TestRolloutDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	s, names := conflictingFixture(t, 6, 2)
	putFile(t, filepath.Join(s.WorkspacePath(names[5]), "dirty.txt"), "x\n")
	heads, files := map[string]string{}, map[string]map[string]string{}
	for _, name := range names {
		heads[name] = mainHead(t, s, name)
		files[name] = snapshotDir(t, s.WorkspacePath(name))
	}
	refsBefore := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)")
	report := doRollout(t, s, "templates/react", RolloutOptions{DryRun: true, ConflictsToBranch: "react-fix"})
	if got := rolloutSummary(report); got != "6: 3 updated, 0 up to date, 2 conflicts, 1 skipped" {
		t.Fatalf("summary = %s", got)
	}
	byName := rolloutResults(report)
	if byName[names[0]].Result != RolloutWouldConflict || len(byName[names[0]].Conflicts) != 1 || byName[names[2]].Result != RolloutWouldUpdate ||
		byName[names[5]].Result != RolloutWouldSkip || byName[names[5]].Code != "DIRTY_WORKSPACE" {
		t.Fatalf("results = %+v", byName)
	}
	if report.Record != "" {
		t.Fatalf("dry run record = %q", report.Record)
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".store", "rollouts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run wrote a record folder")
	}
	for _, name := range names {
		if mainHead(t, s, name) != heads[name] || !reflect.DeepEqual(snapshotDir(t, s.WorkspacePath(name)), files[name]) {
			t.Fatalf("%s changed", name)
		}
	}
	if refsAfter := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)"); refsAfter != refsBefore {
		t.Fatalf("refs changed:\n%s\n---\n%s", refsBefore, refsAfter)
	}
	// Same exit codes as a real run: the skip comes first.
	if err := report.Err(); clierr.From(err).Code != clierr.RolloutIncomplete || clierr.ExitCode(err) != 1 {
		t.Fatalf("err = %v", err)
	}
	clean, err := s.Rollout(context.Background(), projectOptions(), "templates/react", RolloutOptions{DryRun: true, Only: []string{"apps/f03", "apps/f04"}})
	if err != nil || clean.Counts.Updated != 2 || clean.Err() != nil {
		t.Fatalf("clean dry run = %+v, %v", clean.Counts, err)
	}
}

// A dry run must say what the real run will do to a fork of a fork: it can't
// be compared with the parent's head as it is now, because the real run moves
// that head first.
func TestRolloutDryRunDescendantsDependOnTheirParents(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "a1\na2\na3\n"})
	for _, name := range []string{"ok", "cf", "dirty", "done"} {
		forkOf(t, s, "templates/react", "apps/"+name)
	}
	edit(t, s, "apps/cf", "Own a", map[string]string{"a.txt": "a1\nMINE\na3\n"})
	for _, pair := range [][2]string{{"ok", "ok2"}, {"cf", "cf2"}, {"dirty", "dirty2"}, {"done", "done2"}, {"ok2", "ok3"}, {"cf2", "cf3"}} {
		forkOf(t, s, "apps/"+pair[0], "apps/"+pair[1])
	}
	edit(t, s, "templates/react", "Template fix", map[string]string{"a.txt": "a1\nTPL\na3\n"})
	putFile(t, filepath.Join(s.WorkspacePath("apps/dirty"), "wip.txt"), "x\n")
	// done is up to date on its own; done2 still lags behind it.
	edit(t, s, "apps/done", "Own file", map[string]string{"own.txt": "own\n"})
	if r := doUpdate(t, s, "apps/done", UpdateOptions{}); r.Outcome != MergeMerged {
		t.Fatalf("setup = %+v", r)
	}
	heads := map[string]string{}
	for _, name := range []string{"ok", "cf", "dirty", "done", "ok2", "cf2", "dirty2", "done2", "ok3", "cf3"} {
		heads[name] = mainHead(t, s, "apps/"+name)
	}
	refsBefore := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)")

	dry := doRollout(t, s, "templates/react", RolloutOptions{DryRun: true, Recursive: true, Jobs: 1})
	got := rolloutResults(dry)
	want := map[string][3]string{ // result, after, message
		"apps/ok":     {RolloutWouldUpdate, "", ""},
		"apps/cf":     {RolloutWouldConflict, "", ""},
		"apps/dirty":  {RolloutWouldSkip, "", ""},
		"apps/done":   {RolloutUpToDate, "", ""},
		"apps/ok2":    {RolloutWouldUpdate, "apps/ok", ""},
		"apps/ok3":    {RolloutWouldUpdate, "apps/ok2", ""},
		"apps/cf2":    {RolloutWouldWait, "apps/cf", "apps/cf would conflict"},
		"apps/cf3":    {RolloutWouldWait, "apps/cf2", "apps/cf2 would wait"},
		"apps/dirty2": {RolloutWouldWait, "apps/dirty", "apps/dirty would be skipped"},
		// A parent that is up to date keeps the ordinary check against its head.
		"apps/done2": {RolloutWouldUpdate, "", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("results = %+v", got)
	}
	for name, w := range want {
		if r := got[name]; r.Result != w[0] || r.After != w[1] || (w[2] != "" && r.Message != w[2]) {
			t.Errorf("%s = %+v, want %v", name, r, w)
		}
	}
	// would update counts the dependent ones; waiting is counted apart and
	// doesn't change the exit status beyond what the skip and conflict cause.
	if c := dry.Counts; c.Total != 10 || c.Updated != 4 || c.UpToDate != 1 || c.Conflicts != 1 || c.Skipped != 1 || c.Waiting != 3 {
		t.Fatalf("counts = %+v", c)
	}
	if clierr.From(dry.Err()).Code != clierr.RolloutIncomplete {
		t.Fatalf("err = %v", dry.Err())
	}
	for name, head := range heads {
		if mainHead(t, s, "apps/"+name) != head {
			t.Fatalf("%s changed", name)
		}
	}
	if refsAfter := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)"); refsAfter != refsBefore {
		t.Fatal("a dry run changed refs")
	}

	// The real run does what the preview said: nothing it called would update
	// was left, and what waited had nothing to take.
	real := doRollout(t, s, "templates/react", RolloutOptions{Recursive: true, Jobs: 1})
	for name, r := range rolloutResults(real) {
		switch want[name][0] {
		case RolloutWouldUpdate:
			if r.Result != RolloutUpdated {
				t.Errorf("real %s = %+v", name, r)
			}
		case RolloutWouldWait:
			if r.Result != RolloutUpToDate {
				t.Errorf("real %s = %+v", name, r)
			}
		}
	}
}

func TestRolloutLeavesOutEmancipatedAndDeleted(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	names := forkNames("e", 5)
	forkAll(t, s, "templates/react", names)
	emancipateCommit(t, s, names[0], "full redesign")
	if _, err := s.Delete(context.Background(), projectOptions(), names[1], DeleteOptions{Confirm: names[1]}); err != nil {
		t.Fatal(err)
	}
	edit(t, s, "templates/react", "Fix", map[string]string{"a.txt": "2\n"})
	emancipatedBefore := mainHead(t, s, names[0])
	var started RolloutStart
	report := doRollout(t, s, "templates/react", RolloutOptions{OnStart: func(st RolloutStart) { started = st }})
	if started.Emancipated != 1 || started.Deleted != 1 || len(started.Projects) != 3 || report.Counts.Total != 3 || report.Counts.Updated != 3 {
		t.Fatalf("start = %+v, counts = %+v", started, report.Counts)
	}
	if mainHead(t, s, names[0]) != emancipatedBefore || workspaceFile(t, s, names[0], "a.txt") != "1\n" {
		t.Fatal("emancipated fork changed")
	}
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestRolloutOnlyPatterns(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	for _, name := range []string{"apps/sales/dash", "apps/sales/api", "apps/hr/portal", "apps/hr/old-crm"} {
		forkOf(t, s, "templates/react", name)
	}
	edit(t, s, "templates/react", "Fix", map[string]string{"a.txt": "2\n"})
	report := doRollout(t, s, "templates/react", RolloutOptions{Only: []string{"apps/sales", "apps/hr/portal"}, DryRun: true})
	var got []string
	for _, r := range report.Results {
		got = append(got, r.Project)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"apps/hr/portal", "apps/sales/api", "apps/sales/dash"}) {
		t.Fatalf("projects = %v", got)
	}
	// Gitignore semantics: a later ! rule drops one back out.
	report = doRollout(t, s, "templates/react", RolloutOptions{Only: []string{"apps/hr/*", "!apps/hr/old-crm"}})
	if len(report.Results) != 1 || report.Results[0].Project != "apps/hr/portal" {
		t.Fatalf("with ! = %+v", report.Results)
	}
	if workspaceFile(t, s, "apps/hr/old-crm", "a.txt") != "1\n" {
		t.Fatal("excluded project changed")
	}
	_, err := s.Rollout(context.Background(), projectOptions(), "templates/react", RolloutOptions{Only: []string{""}})
	wantCode(t, err, clierr.InvalidArgument)
}

func TestRolloutArgumentChecks(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	forkOf(t, s, "templates/react", "apps/a")
	edit(t, s, "templates/react", "Fix", map[string]string{"a.txt": "2\n"})
	for name, in := range map[string]RolloutOptions{
		"both policies": {ConflictsToBranch: "x", LeaveConflicts: true},
		"jobs 0 max":    {Jobs: 33},
		"jobs negative": {Jobs: -1},
		"main branch":   {ConflictsToBranch: "main"},
		"bad branch":    {ConflictsToBranch: "bad name"},
		"clade trailer": {Message: "Hello\n\nClade-Op: merge"},
	} {
		if _, err := s.Rollout(ctx, projectOptions(), "templates/react", in); err == nil || clierr.From(err).Code != clierr.InvalidArgument && clierr.From(err).Code != clierr.InvalidBranchName {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	noActor := projectOptions()
	noActor.Actor = Actor{}
	_, err := s.Rollout(ctx, noActor, "templates/react", RolloutOptions{})
	wantCode(t, err, clierr.ActorRequired)
	_, err = s.Rollout(ctx, projectOptions(), "templates/missing", RolloutOptions{})
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.Rollout(ctx, projectOptions(), "templates/react", RolloutOptions{Branch: "nope"})
	wantCode(t, err, clierr.BranchNotFound)
	_, err = s.Rollout(ctx, projectOptions(), "../x", RolloutOptions{})
	wantCode(t, err, clierr.InvalidProjectID)
	if refs := runGit(t, s.Executor(), "rev-parse", s.MainRef("apps/a")); refs == "" || workspaceFile(t, s, "apps/a", "a.txt") != "1\n" {
		t.Fatal("a rejected rollout changed something")
	}
	// -m goes into every update commit.
	report := doRollout(t, s, "templates/react", RolloutOptions{Message: "Roll out the fix"})
	commit, err := s.Executor().ReadCommit(ctx, report.Results[0].Head)
	if err != nil || commit.Subject != "Roll out the fix" || commit.Op != "update" {
		t.Fatalf("commit = %+v, %v", commit, err)
	}
	// Records of a template can't be placed outside their folder.
	if _, err := s.rolloutDir("templates/../../x"); err == nil {
		t.Fatal("unsafe template accepted")
	}
}

func TestRolloutOwnedPathsApply(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n", "theme.css": "t1\nt2\nt3\n"})
	forkOf(t, s, "templates/react", "apps/o1")
	forkOf(t, s, "templates/react", "apps/o2")
	edit(t, s, "apps/o1", "Own theme", map[string]string{"theme.css": "t1\nMINE\nt3\n", ".clade-own": "theme.css\n"})
	edit(t, s, "apps/o2", "Own theme", map[string]string{"theme.css": "t1\nMINE\nt3\n"})
	edit(t, s, "templates/react", "Fix", map[string]string{"theme.css": "t1\nTHEIRS\nt3\n", "a.txt": "2\n"})
	report := doRollout(t, s, "templates/react", RolloutOptions{})
	byName := rolloutResults(report)
	if byName["apps/o1"].Result != RolloutUpdated || workspaceFile(t, s, "apps/o1", "theme.css") != "t1\nMINE\nt3\n" || workspaceFile(t, s, "apps/o1", "a.txt") != "2\n" {
		t.Fatalf("owned = %+v", byName["apps/o1"])
	}
	if byName["apps/o2"].Result != RolloutConflict {
		t.Fatalf("not owned = %+v", byName["apps/o2"])
	}
}

func TestRolloutBranchOfTemplate(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	createBranch(t, s, "templates/react", "next", "")
	// Forks of the next branch are not forks of main.
	if _, err := s.Fork(context.Background(), projectOptions(), "templates/react", "apps/on-next", ForkOptions{Branch: "next"}); err != nil {
		t.Fatal(err)
	}
	forkOf(t, s, "templates/react", "apps/on-main")
	commitOnBranch(t, s, "templates/react", "next", "Next fix", map[string]string{"n.txt": "n\n"})
	report := doRollout(t, s, "templates/react", RolloutOptions{Branch: "next"})
	if len(report.Results) != 1 || report.Results[0].Project != "apps/on-next" || report.Results[0].Result != RolloutUpdated || report.Branch != "next" {
		t.Fatalf("report = %+v", report)
	}
	if workspaceFile(t, s, "apps/on-next", "n.txt") != "n\n" {
		t.Fatal("not updated")
	}
	hint := report.MissingHint()
	if want := []string{"clade", "forks", "templates/react", "-b", "next", "--missing", report.Commit[:8]}; !reflect.DeepEqual(hint.Argv, want) {
		t.Fatalf("hint = %v", hint.Argv)
	}
}

func TestMaintainRemovesOldRolloutRecords(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	old := time.Now().Add(-91 * 24 * time.Hour).UnixNano()
	recent := time.Now().Add(-89 * 24 * time.Hour).UnixNano()
	write := func(template string, stamp int64, name string) string {
		if name == "" {
			name = strconv.FormatInt(stamp, 10) + ".json"
		}
		path := filepath.Join(s.Root, ".store", "rollouts", filepath.FromSlash(template), name)
		putFile(t, path, "{}\n")
		return path
	}
	oldPath := write("templates/react", old, "")
	recentPath := write("templates/react", recent, "")
	goneTemplate := write("templates/vue", old, "")
	notRecord := write("templates/react", 0, "notes.txt")
	result, err := s.Maintain(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.RolloutsRemoved != 2 {
		t.Fatalf("removed = %d", result.RolloutsRemoved)
	}
	for _, gone := range []string{oldPath, goneTemplate, filepath.Dir(goneTemplate)} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still there", gone)
		}
	}
	for _, kept := range []string{recentPath, notRecord} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s: %v", kept, err)
		}
	}
	again, err := s.Maintain(ctx, false)
	if err != nil || again.RolloutsRemoved != 0 {
		t.Fatalf("again = %+v, %v", again, err)
	}
}

func TestRolloutReasonUsesNewestCoveringRecord(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	createProject(t, s, "templates/react", map[string]string{"a.txt": "1\n"})
	forkOf(t, s, "templates/react", "apps/c1")
	// No record: no reason, and no branch.
	if r, err := s.rolloutReason(ctx, "apps/c1", mainHead(t, s, "templates/react")); r != nil || err != nil {
		t.Fatalf("rolloutReason = %+v, %v", r, err)
	}
	if b, err := s.updateBranch(ctx, "apps/c1", mainHead(t, s, "templates/react")); b != "" || err != nil {
		t.Fatalf("updateBranch = %q, %v", b, err)
	}
	f1 := edit(t, s, "templates/react", "One", map[string]string{"a.txt": "2\n"}).Head
	f2 := edit(t, s, "templates/react", "Two", map[string]string{"a.txt": "3\n"}).Head
	dir := filepath.Join(s.Root, ".store", "rollouts", "templates", "react")
	record := func(stamp int64, commit, result, code string) {
		data, _ := json.Marshal(rolloutRecord{Template: "templates/react", Branch: "main", Commit: commit, StartedAt: "2026-12-12T10:00:00Z", Actor: "user:sahil", Policy: "default",
			Results: []rolloutRecordResult{{Project: "apps/c1", Result: result, Code: code}}})
		putFile(t, filepath.Join(dir, strconv.FormatInt(stamp, 10)+".json"), string(data))
	}
	record(100, f1, "skipped", "LOCKED")
	// A record for f1 doesn't cover f2.
	if r, _ := s.rolloutReason(ctx, "apps/c1", f2); r != nil {
		t.Fatalf("f1 record covers f2: %+v", r)
	}
	if r, _ := s.rolloutReason(ctx, "apps/c1", f1); r == nil || r.Code != "LOCKED" || r.At.Format(time.RFC3339) != "2026-12-12T10:00:00Z" {
		t.Fatalf("reason = %+v", r)
	}
	// A newer record covering f2 covers f1 too, and decides.
	record(200, f2, "skipped", "DIRTY_WORKSPACE")
	if r, _ := s.rolloutReason(ctx, "apps/c1", f1); r == nil || r.Code != "DIRTY_WORKSPACE" {
		t.Fatalf("newest = %+v", r)
	}
	// Garbage in the folder is ignored.
	putFile(t, filepath.Join(dir, "300.json"), "not json")
	putFile(t, filepath.Join(dir, "x.json"), "{}")
	if r, _ := s.rolloutReason(ctx, "apps/c1", f2); r == nil || r.Code != "DIRTY_WORKSPACE" {
		t.Fatalf("with garbage = %+v", r)
	}
	// A record of another template branch doesn't apply.
	data, _ := json.Marshal(rolloutRecord{Template: "templates/react", Branch: "next", Commit: f2, StartedAt: "2026-12-13T10:00:00Z", Results: []rolloutRecordResult{{Project: "apps/c1", Result: "skipped", Code: "BRANCH_EXISTS"}}})
	putFile(t, filepath.Join(dir, "400.json"), string(data))
	if r, _ := s.rolloutReason(ctx, "apps/c1", f2); r == nil || r.Code != "DIRTY_WORKSPACE" {
		t.Fatalf("other branch = %+v", r)
	}
	// A project the record shows as updated has no reason.
	record(500, f2, "updated", "")
	if r, _ := s.rolloutReason(ctx, "apps/c1", f2); r != nil {
		t.Fatalf("updated = %+v", r)
	}
}
