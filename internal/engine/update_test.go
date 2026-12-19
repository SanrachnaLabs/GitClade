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

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// edit writes files into a project's main workspace and commits them.
func edit(t *testing.T, s *Store, project, message string, files map[string]string) CommitResult {
	t.Helper()
	for path, content := range files {
		if content == "\x00delete" {
			if err := os.Remove(filepath.Join(s.WorkspacePath(project), path)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		putFile(t, filepath.Join(s.WorkspacePath(project), path), content)
	}
	return commitOn(t, s, project, "", message)
}

func doUpdate(t *testing.T, s *Store, project string, in UpdateOptions) MergeResult {
	t.Helper()
	result, err := s.Update(context.Background(), projectOptions(), project, in)
	if err != nil {
		t.Fatalf("update %s: %v", project, err)
	}
	return result
}

func workspaceFile(t *testing.T, s *Store, project, path string) string {
	t.Helper()
	return readFile(t, filepath.Join(s.WorkspacePath(project), path))
}

// templateAndFork makes templates/react with the given files and a fork
// apps/hr-portal of it.
func templateAndFork(t *testing.T, files map[string]string) (*Store, ProjectResult, ProjectResult) {
	t.Helper()
	s := projectStore(t)
	tpl := createProject(t, s, "templates/react", files)
	fork := forkOf(t, s, "templates/react", "apps/hr-portal")
	return s, tpl, fork
}

func TestUpdateCleanKeepsOwnEditsAndAppliesTemplates(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "a1\na2\na3\n", "b.txt": "b1\nb2\nb3\n"})
	ctx := context.Background()
	lineageBefore := lineageOfT(t, s, "apps/hr-portal").Lineage
	mine := edit(t, s, "apps/hr-portal", "My edit", map[string]string{"a.txt": "a1\nMINE\na3\n", "own.txt": "own\n"})
	edit(t, s, "templates/react", "Template fix", map[string]string{"b.txt": "b1\nTPL\nb3\n", "new.txt": "new\n"})
	tplHead := mainHead(t, s, "templates/react")

	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeMerged || result.Previous != mine.Head || result.FromCommit != tplHead || result.From != "templates/react" || result.Head == mine.Head {
		t.Fatalf("update = %+v", result)
	}
	for path, want := range map[string]string{"a.txt": "a1\nMINE\na3\n", "own.txt": "own\n", "b.txt": "b1\nTPL\nb3\n", "new.txt": "new\n"} {
		if got := workspaceFile(t, s, fork.Project, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	commit, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil {
		t.Fatal(err)
	}
	if commit.Op != "update" || !reflect.DeepEqual(commit.Parents, []string{mine.Head, tplHead}) || commit.UpdatedFrom != "templates/react@main@"+tplHead ||
		commit.Subject != "Update from templates/react ("+tplHead[:12]+")" || commit.Actor != "agent:builder-7" || commit.MergedFrom != "" {
		t.Fatalf("update commit = %+v", commit)
	}
	d := result.Update
	if d == nil || d.Source != (UpdateSource{"templates/react", "main", tplHead}) || len(d.Changes) != 1 || d.Changes[0].Subject != "Template fix" || d.MergeBase == "" {
		t.Fatalf("details = %+v", d)
	}
	if got := branchHead(t, s, fork.Project, MainBranch); got != result.Head {
		t.Fatalf("main = %s", got)
	}
	// The reflog says what moved the ref.
	if log := runGit(t, s.Executor(), "reflog", "show", "--format=%gs", "-1", s.MainRef(fork.Project)); !strings.HasPrefix(log, "clade update agent:builder-7") {
		t.Fatalf("reflog = %q", log)
	}
	// Lineage is untouched by the merge of the template into the fork.
	wantLineage(t, s, fork.Project, lineageBefore)

	// Updating again says so, exit 0, and writes nothing.
	again := doUpdate(t, s, fork.Project, UpdateOptions{})
	if again.Outcome != MergeUpToDate || again.Head != result.Head || branchHead(t, s, fork.Project, MainBranch) != result.Head {
		t.Fatalf("second update = %+v", again)
	}
	edited := edit(t, s, fork.Project, "More", map[string]string{"own.txt": "own2\n"})
	if again = doUpdate(t, s, fork.Project, UpdateOptions{}); again.Outcome != MergeUpToDate || branchHead(t, s, fork.Project, MainBranch) != edited.Head {
		t.Fatalf("update after own commit = %+v", again)
	}
}

func TestUpdateConflictLifecycle(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"vite.config.ts": "a\nb\nc\n", "other.txt": "x\n"})
	ctx := context.Background()
	mine := edit(t, s, fork.Project, "My vite", map[string]string{"vite.config.ts": "a\nMINE\nc\n"})
	edit(t, s, "templates/react", "Fix build output path for Vite 6", map[string]string{"vite.config.ts": "a\nTPL\nc\n"})
	edit(t, s, "templates/react", "Other", map[string]string{"other.txt": "y\n"})
	tplHead := mainHead(t, s, "templates/react")

	dry := doUpdate(t, s, fork.Project, UpdateOptions{DryRun: true})
	if dry.Outcome != MergeConflicted || len(dry.Conflicts) != 1 || branchHead(t, s, fork.Project, MainBranch) != mine.Head {
		t.Fatalf("dry run = %+v", dry)
	}
	if _, err := os.Stat(s.MergeStatePath(fork.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run wrote merge state")
	}
	if workspaceFile(t, s, fork.Project, "vite.config.ts") != "a\nMINE\nc\n" || workspaceFile(t, s, fork.Project, "other.txt") != "x\n" {
		t.Fatal("dry run changed the workspace")
	}

	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeConflicted || result.Head != mine.Head || branchHead(t, s, fork.Project, MainBranch) != mine.Head || result.Workspace != fork.Workspace+"/" && result.Workspace != fork.Workspace {
		t.Fatalf("conflict = %+v", result)
	}
	if len(result.Conflicts) != 1 || result.Conflicts[0].Path != "vite.config.ts" || result.Update.MergeBase == "" || len(result.Update.Changes) != 2 || result.Update.Changes[0].Subject != "Other" {
		t.Fatalf("conflicts = %+v, details = %+v", result.Conflicts, result.Update)
	}
	markers := workspaceFile(t, s, fork.Project, "vite.config.ts")
	if !strings.Contains(markers, "<<<<<<< main\nMINE\n") || !strings.Contains(markers, "=======\nTPL\n>>>>>>> templates/react\n") {
		t.Fatalf("markers = %q", markers)
	}
	if workspaceFile(t, s, fork.Project, "other.txt") != "y\n" {
		t.Fatal("the clean part of the update should be in the workspace")
	}

	state := readStateJSON(t, s, fork.Project)
	if state["op"] != "update" || state["from"] != "templates/react" || state["fromCommit"] != tplHead || state["base"] != mine.Head ||
		!reflect.DeepEqual(state["source"], map[string]any{"project": "templates/react", "branch": "main"}) {
		t.Fatalf("state = %v", state)
	}
	status, err := s.Status(ctx, projectOptions(), fork.Project)
	if err != nil || status.Merge == nil || !status.Merge.IsUpdate() || status.Merge.Source.Project != "templates/react" || status.Merge.Display() != "update from templates/react" ||
		!reflect.DeepEqual(status.Unresolved, []string{"vite.config.ts"}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if branches, err := s.Branches(ctx, fork.Project); err != nil || branches[0].Merging != "update from templates/react" {
		t.Fatalf("branches = %+v, %v", branches, err)
	}
	// forks shows the project as updating, and --missing says so too.
	page := forksOf(t, s, "templates/react", ForksOptions{})
	if len(page.Rows) != 1 || page.Rows[0].State != "updating" || page.Rows[0].Updating == nil || page.Rows[0].Updating.Conflicts != 1 || page.Rows[0].Updating.Actor != "agent:builder-7" {
		t.Fatalf("forks = %+v", page.Rows)
	}
	missing, err := s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: "HEAD", Limit: 200})
	if err != nil || len(missing.Rows) != 1 || missing.Rows[0].State != MissingUpdating || missing.Rows[0].Conflicts != 1 {
		t.Fatalf("missing = %+v, %v", missing, err)
	}
	// An older upstream commit inside the update's source counts too.
	older, err := s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: "HEAD~1", Limit: 200})
	if err != nil || len(older.Rows) != 1 || older.Rows[0].State != MissingUpdating {
		t.Fatalf("missing HEAD~1 = %+v, %v", older, err)
	}

	// Everything else refuses while it lasts.
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.MergeInProgress)
	if msg := clierr.From(err).Message; !strings.HasPrefix(msg, "an update from templates/react is in progress since 2026-12-10T16:02:11Z, started by agent:builder-7") {
		t.Fatalf("message = %q", msg)
	}
	_, err = s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Message: "Update from templates/react"})
	wantCode(t, err, clierr.UnresolvedConflicts)
	_, err = s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Message: "x\n\nClade-Op: merge"})
	wantCode(t, err, clierr.InvalidArgument)

	putFile(t, filepath.Join(fork.Workspace, "vite.config.ts"), "a\nMINE+TPL\nc\n")
	done, err := s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Message: "Update from templates/react"})
	if err != nil || !done.Updated || done.MergedFrom != "templates/react" || done.MergedCommit != tplHead {
		t.Fatalf("finish = %+v, %v", done, err)
	}
	commit, err := s.Executor().ReadCommit(ctx, done.Head)
	if err != nil || commit.Op != "update" || !reflect.DeepEqual(commit.Parents, []string{mine.Head, tplHead}) || commit.UpdatedFrom != "templates/react@main@"+tplHead || commit.MergedFrom != "" {
		t.Fatalf("finished commit = %+v, %v", commit, err)
	}
	if _, err := os.Stat(s.MergeStatePath(fork.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("merge state not removed")
	}
	if page = forksOf(t, s, "templates/react", ForksOptions{}); page.Rows[0].State != "follows" || page.Rows[0].Behind != 0 {
		t.Fatalf("forks after = %+v", page.Rows)
	}
	if again := doUpdate(t, s, fork.Project, UpdateOptions{}); again.Outcome != MergeUpToDate {
		t.Fatalf("update after finishing = %+v", again)
	}
}

func readStateJSON(t *testing.T, s *Store, project string) map[string]any {
	t.Helper()
	var state map[string]any
	if err := json.Unmarshal([]byte(readFile(t, s.MergeStatePath(project, MainBranch))), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestUpdateAbortRestores(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"f.txt": "1\n2\n3\n"})
	ctx := context.Background()
	mine := edit(t, s, fork.Project, "Mine", map[string]string{"f.txt": "1\nMINE\n3\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"f.txt": "1\nTHEIRS\n3\n", "added.txt": "a\n"})
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeConflicted {
		t.Fatalf("update = %+v", r)
	}
	_, err := s.Restore(ctx, projectOptions(), fork.Project, RestoreOptions{Revision: "HEAD"})
	wantCode(t, err, clierr.DirtyWorkspace)
	restored, err := s.Restore(ctx, projectOptions(), fork.Project, RestoreOptions{Revision: "HEAD", Discard: true})
	if err != nil || restored.MergeAborted != "update from templates/react" || restored.NewCommit {
		t.Fatalf("restore = %+v, %v", restored, err)
	}
	if workspaceFile(t, s, fork.Project, "f.txt") != "1\nMINE\n3\n" {
		t.Fatal("workspace not restored")
	}
	if _, err := os.Stat(filepath.Join(fork.Workspace, "added.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("added file left behind")
	}
	if _, err := os.Stat(s.MergeStatePath(fork.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("merge state not removed")
	}
	if got := branchHead(t, s, fork.Project, MainBranch); got != mine.Head {
		t.Fatalf("head = %s", got)
	}
	if forksOf(t, s, "templates/react", ForksOptions{}).Rows[0].State != "follows" {
		t.Fatal("still updating after abort")
	}
	// The same update can be run again afterwards.
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeConflicted {
		t.Fatalf("update again = %+v", r)
	}
}

func TestUpdateOwnedPaths(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{
		"src/theme.css": "t1\nt2\nt3\n", "src/config/a.json": "{}\n", "src/config/shared.json": "{\"v\":1}\n", "src/app.ts": "app1\napp2\napp3\n",
		"public/logo.svg": "logo\n", "README.md": "readme\n",
	})
	ctx := context.Background()
	if err := os.Remove(filepath.Join(fork.Workspace, "public/logo.svg")); err != nil {
		t.Fatal(err)
	}
	edit(t, s, fork.Project, "Fork owns things", map[string]string{
		".clade-own":    "# ours\nsrc/theme.css\nsrc/config/\n!src/config/shared.json\npublic/\n",
		"src/theme.css": "t1\nMINE\nt3\n", "src/app.ts": "app1\nMINE\napp3\n",
	})
	edit(t, s, "templates/react", "Template touches owned and free paths", map[string]string{
		"src/theme.css": "t1\nTHEIRS\nt3\n", "src/config/a.json": "{\"a\":1}\n", "src/config/new.json": "{\"new\":1}\n", "src/config/shared.json": "{\"v\":2}\n",
		"public/logo.svg": "logo2\n", "public/extra.svg": "extra\n", "README.md": "readme2\n", ".clade-own": "src/app.ts\n",
	})

	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeMerged || len(result.Conflicts) != 0 {
		t.Fatalf("update = %+v", result)
	}
	kept := []string{".clade-own", "public/extra.svg", "public/logo.svg", "src/config/a.json", "src/config/new.json", "src/theme.css"}
	if !reflect.DeepEqual(result.Update.KeptOwned, kept) {
		t.Fatalf("kept owned = %v, want %v", result.Update.KeptOwned, kept)
	}
	for path, want := range map[string]string{
		"src/theme.css": "t1\nMINE\nt3\n", "src/config/a.json": "{}\n", "src/config/shared.json": "{\"v\":2}\n", // re-included: the template's version
		"src/app.ts": "app1\nMINE\napp3\n", "README.md": "readme2\n", ".clade-own": "# ours\nsrc/theme.css\nsrc/config/\n!src/config/shared.json\npublic/\n",
	} {
		if got := workspaceFile(t, s, fork.Project, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	for _, gone := range []string{"src/config/new.json", "public/logo.svg", "public/extra.svg"} {
		if _, err := os.Stat(filepath.Join(fork.Workspace, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should not exist: owned paths take the project's entry, here none", gone)
		}
	}
	// The result in the repository is what the workspace shows.
	status, err := s.Status(ctx, projectOptions(), fork.Project)
	if err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("status after update = %+v, %v", status, err)
	}
}

func TestUpdateOwnedConflictIsDropped(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"theme.css": "1\n2\n3\n", "app.ts": "a\nb\nc\n"})
	edit(t, s, fork.Project, "Own", map[string]string{".clade-own": "theme.css\n", "theme.css": "1\nMINE\n3\n", "app.ts": "a\nMINE\nc\n"})
	edit(t, s, "templates/react", "Both change", map[string]string{"theme.css": "1\nTHEIRS\n3\n", "app.ts": "a\nTHEIRS\nc\n"})
	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeConflicted || len(result.Conflicts) != 1 || result.Conflicts[0].Path != "app.ts" || !reflect.DeepEqual(result.Update.KeptOwned, []string{"theme.css"}) {
		t.Fatalf("update = %+v / %+v", result, result.Update)
	}
	if workspaceFile(t, s, fork.Project, "theme.css") != "1\nMINE\n3\n" {
		t.Fatal("owned file changed")
	}
	state := readStateJSON(t, s, fork.Project)
	if conflicts := state["conflicts"].([]any); len(conflicts) != 1 {
		t.Fatalf("state conflicts = %v", conflicts)
	}
}

func TestUpdateOwnedModifyDeleteIsDropped(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"theme.css": "1\n2\n3\n"})
	edit(t, s, fork.Project, "Own", map[string]string{".clade-own": "theme.css\n", "theme.css": "1\nMINE\n3\n"})
	edit(t, s, "templates/react", "Delete", map[string]string{"theme.css": "\x00delete"})
	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeMerged || !reflect.DeepEqual(result.Update.KeptOwned, []string{"theme.css"}) || workspaceFile(t, s, fork.Project, "theme.css") != "1\nMINE\n3\n" {
		t.Fatalf("update = %+v / %+v", result, result.Update)
	}
}

func TestUpdateOwnFileIsReadFromTheBranchHeadNotTheWorkspace(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"theme.css": "1\n", "app.ts": "a\n"})
	edit(t, s, "templates/react", "Both", map[string]string{"theme.css": "2\n", "app.ts": "b\n"})
	// An uncommitted .clade-own doesn't count; the workspace must be clean anyway.
	putFile(t, filepath.Join(fork.Workspace, ".clade-own"), "theme.css\n")
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.DirtyWorkspace)
	commitOn(t, s, fork.Project, "", "Own it")
	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if !reflect.DeepEqual(result.Update.KeptOwned, []string{"theme.css"}) || workspaceFile(t, s, fork.Project, "app.ts") != "b\n" {
		t.Fatalf("update = %+v", result.Update)
	}
}

func TestUpdateInvalidOwnFile(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	edit(t, s, fork.Project, "Bad own file", map[string]string{".clade-own": "a.txt\nbroken[\n"})
	edit(t, s, "templates/react", "Change", map[string]string{"a.txt": "2\n"})
	head := mainHead(t, s, fork.Project)
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.InvalidOwnFile)
	e := clierr.From(err)
	if !strings.Contains(e.Message, "line 2") || e.Data["line"] != 2 || len(e.Hints) != 1 ||
		e.Hints[0].Text != "Fix line 2 of apps/hr-portal/.clade-own, commit it, then run the update again." {
		t.Fatalf("error = %+v", e)
	}
	if mainHead(t, s, fork.Project) != head || workspaceFile(t, s, fork.Project, "a.txt") != "1\n" {
		t.Fatal("a failed update changed something")
	}
	// A plain commit of the bad file was allowed, and a skip doesn't read it.
	if r := doUpdate(t, s, fork.Project, UpdateOptions{Skip: true, Message: "later"}); r.Outcome != MergeSkipped {
		t.Fatalf("skip = %+v", r)
	}
}

func TestUpdateTakeUpstreamAndKeepOwnOnlyAffectTheirPaths(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{
		"lock.json": "1\n2\n3\n", "a.txt": "1\n2\n3\n", "c.txt": "1\n2\n3\n", "mine-only.txt": "1\n", "tpl-only.txt": "1\n",
		"src/x.ts": "1\n2\n3\n", "src/y.ts": "1\n2\n3\n", "src/keep.ts": "1\n2\n3\n",
	})
	edit(t, s, fork.Project, "Mine", map[string]string{"lock.json": "1\nMINE\n3\n", "a.txt": "1\nMINE\n3\n", "c.txt": "1\nMINE\n3\n", "mine-only.txt": "mine\n",
		"src/x.ts": "1\nMINE\n3\n", "src/y.ts": "1\nMINE\n3\n", "src/keep.ts": "1\nMINE\n3\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"lock.json": "1\nTHEIRS\n3\n", "a.txt": "1\nTHEIRS\n3\n", "c.txt": "1\nTHEIRS\n3\n", "tpl-only.txt": "tpl\n",
		"src/x.ts": "1\nTHEIRS\n3\n", "src/y.ts": "1\nTHEIRS\n3\n", "src/keep.ts": "1\nTHEIRS\n3\n"})
	in := UpdateOptions{TakeUpstream: []string{"lock.json", "src/"}, KeepOwn: []string{"a.txt", "src/keep.ts"}}

	dry := in
	dry.DryRun = true
	preview := doUpdate(t, s, fork.Project, dry)
	if preview.Outcome != MergeConflicted || len(preview.Conflicts) != 1 || preview.Conflicts[0].Path != "c.txt" {
		t.Fatalf("dry run = %+v", preview)
	}
	result := doUpdate(t, s, fork.Project, in)
	if result.Outcome != MergeConflicted || len(result.Conflicts) != 1 || result.Conflicts[0].Path != "c.txt" {
		t.Fatalf("update = %+v", result)
	}
	d := result.Update
	if !reflect.DeepEqual(d.TakenUpstream, []string{"lock.json", "src/x.ts", "src/y.ts"}) || !reflect.DeepEqual(d.KeptOwn, []string{"a.txt", "src/keep.ts"}) {
		t.Fatalf("taken %v, kept own %v", d.TakenUpstream, d.KeptOwn)
	}
	for path, want := range map[string]string{
		"lock.json": "1\nTHEIRS\n3\n", "a.txt": "1\nMINE\n3\n", "src/x.ts": "1\nTHEIRS\n3\n", "src/y.ts": "1\nTHEIRS\n3\n", "src/keep.ts": "1\nMINE\n3\n",
		"mine-only.txt": "mine\n", "tpl-only.txt": "tpl\n",
	} {
		if got := workspaceFile(t, s, fork.Project, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if !strings.Contains(workspaceFile(t, s, fork.Project, "c.txt"), "<<<<<<< main") {
		t.Fatal("c.txt should still have markers")
	}
	// Resolved paths need no editing: only c.txt is unresolved.
	status, err := s.Status(context.Background(), projectOptions(), fork.Project)
	if err != nil || !reflect.DeepEqual(status.Unresolved, []string{"c.txt"}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestUpdateTakeUpstreamAlsoDiscardsAnUnconflictedForkEdit(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n", "gone.txt": "g\n"})
	edit(t, s, fork.Project, "Mine", map[string]string{"a.txt": "mine\n", "extra.txt": "extra\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"gone.txt": "\x00delete", "other.txt": "o\n"})
	result := doUpdate(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"a.txt", "extra.txt"}})
	if result.Outcome != MergeMerged || !reflect.DeepEqual(result.Update.TakenUpstream, []string{"a.txt", "extra.txt"}) {
		t.Fatalf("update = %+v / %+v", result, result.Update)
	}
	if workspaceFile(t, s, fork.Project, "a.txt") != "1\n" {
		t.Fatal("a.txt should be the upstream's version")
	}
	if _, err := os.Stat(filepath.Join(fork.Workspace, "extra.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the upstream has no extra.txt, so taking it removes the file")
	}
}

func TestUpdateNamedPathBeatsOwnedAndLongerNameWins(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"theme.css": "1\n", "pkg/a.txt": "1\n", "pkg/b.txt": "1\n"})
	edit(t, s, fork.Project, "Own", map[string]string{".clade-own": "theme.css\n"})
	edit(t, s, "templates/react", "Change", map[string]string{"theme.css": "2\n", "pkg/a.txt": "2\n", "pkg/b.txt": "2\n"})
	result := doUpdate(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"theme.css"}, KeepOwn: []string{"pkg/"}})
	if workspaceFile(t, s, fork.Project, "theme.css") != "2\n" || workspaceFile(t, s, fork.Project, "pkg/a.txt") != "1\n" || len(result.Update.KeptOwned) != 0 {
		t.Fatalf("update = %+v", result.Update)
	}
}

func TestUpdatePathArgumentErrors(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n", "src/x.ts": "1\n"})
	edit(t, s, "templates/react", "Change", map[string]string{"a.txt": "2\n"})
	head := mainHead(t, s, fork.Project)
	ctx := context.Background()

	_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{"a.txt"}, KeepOwn: []string{"a.txt"}})
	wantCode(t, err, clierr.InvalidArgument)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{"nope.txt"}})
	wantCode(t, err, clierr.PathNotFound)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{KeepOwn: []string{"nope/"}})
	wantCode(t, err, clierr.PathNotFound)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{KeepOwn: []string{"src"}})
	wantCode(t, err, clierr.PathNotFound)
	if hints := clierr.From(err).HintTexts(); len(hints) == 0 || !strings.Contains(hints[0], "end it with /") {
		t.Fatalf("hints = %v", hints)
	}
	for _, bad := range []string{"../x", "/abs", "a//b", ".git/config"} {
		_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{bad}})
		wantCode(t, err, clierr.InvalidPath)
	}
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Skip: true, Message: "r", TakeUpstream: []string{"a.txt"}})
	wantCode(t, err, clierr.InvalidArgument)
	if mainHead(t, s, fork.Project) != head {
		t.Fatal("a refused update moved main")
	}
	// A path given to an up-to-date update isn't checked: nothing is merged.
	doUpdate(t, s, fork.Project, UpdateOptions{})
	if r := doUpdate(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"nope.txt"}}); r.Outcome != MergeUpToDate {
		t.Fatalf("up to date = %+v", r)
	}
}

func TestUpdateSkip(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	mine := edit(t, s, fork.Project, "Mine", map[string]string{"a.txt": "mine\n"})
	edit(t, s, "templates/react", "Switch to Vite", map[string]string{"a.txt": "vite\n"})
	tplHead := mainHead(t, s, "templates/react")
	// The skip never touches files, so a dirty workspace is fine.
	putFile(t, filepath.Join(fork.Workspace, "wip.txt"), "wip\n")

	_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Skip: true})
	wantCode(t, err, clierr.InvalidArgument)
	if mainHead(t, s, fork.Project) != mine.Head {
		t.Fatal("a refused skip moved main")
	}
	dry := doUpdate(t, s, fork.Project, UpdateOptions{Skip: true, Message: "uses webpack, not Vite", DryRun: true})
	if dry.Outcome != MergeSkipped || mainHead(t, s, fork.Project) != mine.Head {
		t.Fatalf("dry skip = %+v", dry)
	}
	result := doUpdate(t, s, fork.Project, UpdateOptions{Skip: true, Message: "uses webpack, not Vite"})
	if result.Outcome != MergeSkipped || result.Previous != mine.Head || result.Head == mine.Head || branchHead(t, s, fork.Project, MainBranch) != result.Head {
		t.Fatalf("skip = %+v", result)
	}
	commit, err := s.Executor().ReadCommit(ctx, result.Head)
	if err != nil {
		t.Fatal(err)
	}
	if commit.Op != "update-skip" || !reflect.DeepEqual(commit.Parents, []string{mine.Head, tplHead}) || commit.UpdatedFrom != "templates/react@main@"+tplHead ||
		commit.Body != "uses webpack, not Vite" || commit.Subject != "Skip update from templates/react ("+tplHead[:12]+")" {
		t.Fatalf("skip commit = %+v", commit)
	}
	if runGit(t, s.Executor(), "rev-parse", result.Head+"^{tree}") != runGit(t, s.Executor(), "rev-parse", mine.Head+"^{tree}") {
		t.Fatal("a skip must keep the project's tree")
	}
	if workspaceFile(t, s, fork.Project, "a.txt") != "mine\n" || workspaceFile(t, s, fork.Project, "wip.txt") != "wip\n" {
		t.Fatal("workspace changed")
	}
	status, err := s.Status(ctx, projectOptions(), fork.Project)
	if err != nil || len(status.Summary.Changes) != 1 || status.Summary.Changes[0].Path != "wip.txt" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	commitOn(t, s, fork.Project, "", "Save wip")

	// F counts as merged: the next update has nothing to do, and forks agree.
	if again := doUpdate(t, s, fork.Project, UpdateOptions{}); again.Outcome != MergeUpToDate {
		t.Fatalf("update after skip = %+v", again)
	}
	if again := doUpdate(t, s, fork.Project, UpdateOptions{Skip: true, Message: "again"}); again.Outcome != MergeUpToDate {
		t.Fatalf("skip after skip = %+v", again)
	}
	page := forksOf(t, s, "templates/react", ForksOptions{})
	if page.Rows[0].Behind != 0 || page.Counts.UpToDate != 1 {
		t.Fatalf("forks = %+v", page.Rows)
	}
	missing, err := s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: "HEAD", Limit: 200})
	if err != nil || len(missing.Rows) != 1 || missing.Rows[0].State != MissingSkipped || missing.Rows[0].Reason != "uses webpack, not Vite" || missing.Rows[0].Actor != "agent:builder-7" {
		t.Fatalf("missing = %+v, %v", missing, err)
	}
	// The next template change is a normal update; the skipped one stays skipped.
	edit(t, s, "templates/react", "Fix typo", map[string]string{"b.txt": "b\n"})
	next := doUpdate(t, s, fork.Project, UpdateOptions{})
	if next.Outcome != MergeMerged || len(next.Update.Changes) != 1 || next.Update.Changes[0].Subject != "Fix typo" {
		t.Fatalf("next update = %+v / %+v", next, next.Update)
	}
	if workspaceFile(t, s, fork.Project, "a.txt") != "mine\n" {
		t.Fatal("the skipped change came back")
	}
	missing, err = s.ForksMissing(ctx, "templates/react", MissingOptions{Revision: tplHead, Limit: 200})
	if err != nil || len(missing.Rows) != 1 || missing.Rows[0].State != MissingSkipped {
		t.Fatalf("missing after later update = %+v, %v", missing, err)
	}
	// The lineage walk still finds the parent across skip and update commits.
	wantLineage(t, s, fork.Project, lineageOfT(t, s, fork.Project).Lineage)
	if got := lineageOfT(t, s, fork.Project); got.Parent == nil || got.Parent.Project != "templates/react" || got.Emancipated != nil {
		t.Fatalf("lineage = %+v", got)
	}
}

func TestUpdateSkipWithMergeInProgress(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n2\n3\n"})
	edit(t, s, fork.Project, "Mine", map[string]string{"a.txt": "1\nMINE\n3\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"a.txt": "1\nTHEIRS\n3\n"})
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeConflicted {
		t.Fatalf("update = %+v", r)
	}
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{Skip: true, Message: "no"})
	wantCode(t, err, clierr.MergeInProgress)
}

func TestSecondUpdateMergesOnlyNewTemplateCommits(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	edit(t, s, "templates/react", "First fix", map[string]string{"a.txt": "2\n"})
	first := doUpdate(t, s, fork.Project, UpdateOptions{})
	if first.Outcome != MergeMerged || len(first.Update.Changes) != 1 {
		t.Fatalf("first = %+v", first.Update)
	}
	edit(t, s, fork.Project, "Mine", map[string]string{"own.txt": "own\n"})
	for i := 1; i <= 3; i++ {
		edit(t, s, "templates/react", fmt.Sprintf("Second fix %d", i), map[string]string{"a.txt": fmt.Sprintf("%d\n", 2+i)})
	}
	second := doUpdate(t, s, fork.Project, UpdateOptions{})
	if second.Outcome != MergeMerged || second.Update.MergeBase != first.FromCommit || len(second.Update.Changes) != 3 ||
		second.Update.Changes[0].Subject != "Second fix 3" || second.Update.Changes[2].Subject != "Second fix 1" {
		t.Fatalf("second = %+v", second.Update)
	}
	if workspaceFile(t, s, fork.Project, "a.txt") != "5\n" || workspaceFile(t, s, fork.Project, "own.txt") != "own\n" {
		t.Fatal("second update lost something")
	}
}

func TestUpdateListsAtMostTenChanges(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "0\n"})
	for i := 1; i <= 13; i++ {
		edit(t, s, "templates/react", fmt.Sprintf("Change %d", i), map[string]string{"a.txt": fmt.Sprintf("%d\n", i)})
	}
	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	d := result.Update
	if len(d.Changes) != 10 || d.ChangesOmitted != 3 || d.Changes[0].Subject != "Change 13" || d.Changes[9].Subject != "Change 4" {
		t.Fatalf("changes = %+v omitted %d", d.Changes, d.ChangesOmitted)
	}
}

func TestUpdateOfGrandchildTakesItsOwnParentsHead(t *testing.T) {
	t.Parallel()
	s, _, child := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	grand := forkOf(t, s, child.Project, "apps/grandchild")
	edit(t, s, "templates/react", "Template change", map[string]string{"t.txt": "t\n"})
	childEdit := edit(t, s, child.Project, "Child change", map[string]string{"c.txt": "c\n"})

	result := doUpdate(t, s, grand.Project, UpdateOptions{})
	if result.Update.Source != (UpdateSource{Project: child.Project, Branch: "main", Commit: childEdit.Head}) || result.FromCommit != childEdit.Head || result.From != child.Project {
		t.Fatalf("grandchild update = %+v", result.Update)
	}
	if workspaceFile(t, s, grand.Project, "c.txt") != "c\n" {
		t.Fatal("grandchild lacks its parent's change")
	}
	if _, err := os.Stat(filepath.Join(grand.Workspace, "t.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the top template's change must not skip a level")
	}
	// A fix reaches the grandchild in two hops.
	doUpdate(t, s, child.Project, UpdateOptions{})
	doUpdate(t, s, grand.Project, UpdateOptions{})
	if workspaceFile(t, s, grand.Project, "t.txt") != "t\n" {
		t.Fatal("second hop failed")
	}
}

func TestUpdateWithoutUpstream(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	createProject(t, s, "apps/standalone", map[string]string{"a.txt": "1\n"})
	head := mainHead(t, s, "apps/standalone")
	_, err := s.Update(context.Background(), projectOptions(), "apps/standalone", UpdateOptions{})
	wantCode(t, err, clierr.NoUpstream)
	if hints := clierr.From(err).HintTexts(); len(hints) != 1 || hints[0] != "apps/standalone wasn't forked from anything, so it has nothing to update from. To merge a branch, use `clade merge`." {
		t.Fatalf("hints = %v", hints)
	}
	if mainHead(t, s, "apps/standalone") != head {
		t.Fatal("moved")
	}
	_, err = s.Update(context.Background(), projectOptions(), "apps/missing", UpdateOptions{})
	wantCode(t, err, clierr.ProjectNotFound)
	_, err = s.Update(context.Background(), projectOptions(), "apps/standalone", UpdateOptions{Branch: "nope"})
	wantCode(t, err, clierr.BranchNotFound)
}

func TestUpdateOfEmancipatedProject(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	edit(t, s, "templates/react", "Change", map[string]string{"a.txt": "2\n"})
	commit := emancipateCommit(t, s, fork.Project, "full redesign")
	head := mainHead(t, s, fork.Project)
	if head != commit {
		t.Fatal("setup")
	}
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.Emancipated)
	e := clierr.From(err)
	if len(e.Hints) != 1 || e.Hints[0].Text != "apps/hr-portal stopped following templates/react on 2026-12-12: \"full redesign\". To follow it again: clade rejoin apps/hr-portal" ||
		!reflect.DeepEqual(e.Hints[0].Argv, []string{"clade", "rejoin", "apps/hr-portal"}) {
		t.Fatalf("hints = %v", e.HintTexts())
	}
	if mainHead(t, s, fork.Project) != head {
		t.Fatal("moved")
	}
	// Rejoining makes it an ordinary fork again.
	rejoinCommit(t, s, fork.Project)
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeMerged {
		t.Fatalf("update after rejoin = %+v", r)
	}
}

func TestUpdateRevision(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "0\n"})
	ctx := context.Background()
	first := edit(t, s, "templates/react", "One", map[string]string{"a.txt": "1\n"})
	edit(t, s, "templates/react", "Two", map[string]string{"a.txt": "2\n"})
	branch := createBranch(t, s, "templates/react", "side", "")
	putFile(t, filepath.Join(branch.Workspace, "side.txt"), "side\n")
	side := commitOn(t, s, "templates/react", "side", "Side work")
	edit(t, s, "templates/react", "Three", map[string]string{"a.txt": "3\n"})

	// An older commit of the upstream branch, by SHA and by HEAD~N.
	result := doUpdate(t, s, fork.Project, UpdateOptions{Revision: first.Head[:12], DryRun: true})
	if result.FromCommit != first.Head || result.Outcome != MergeMerged || result.Head == "" || branchHead(t, s, fork.Project, MainBranch) != fork.Head {
		t.Fatalf("dry run --rev = %+v", result)
	}
	if r := doUpdate(t, s, fork.Project, UpdateOptions{Revision: "HEAD~2"}); r.FromCommit != first.Head || workspaceFile(t, s, fork.Project, "a.txt") != "1\n" {
		t.Fatalf("--rev HEAD~2 = %+v", r)
	}
	// Not on the upstream branch: another branch's commit, another project's, or nothing.
	for _, rev := range []string{side.Head, "@side", mainHead(t, s, fork.Project), "deadbeefdeadbeef", "HEAD~50"} {
		_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Revision: rev})
		wantCode(t, err, clierr.RevisionNotFound)
	}
	_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Revision: "WORKSPACE"})
	if err == nil {
		t.Fatal("WORKSPACE is not a revision here")
	}
	// The head still comes afterwards.
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeMerged || workspaceFile(t, s, fork.Project, "a.txt") != "3\n" || len(r.Update.Changes) != 2 {
		t.Fatalf("head update = %+v", r)
	}
}

func TestUpdateDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n", "b.txt": "1\n"})
	mine := edit(t, s, fork.Project, "Mine", map[string]string{"own.txt": "own\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"a.txt": "2\n"})
	before := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)")
	result := doUpdate(t, s, fork.Project, UpdateOptions{DryRun: true})
	if result.Outcome != MergeMerged || !result.DryRun || result.Head != mine.Head || len(result.Summary.Changes) != 1 || result.Summary.Changes[0].Path != "a.txt" {
		t.Fatalf("dry run = %+v", result)
	}
	if after := runGit(t, s.Executor(), "for-each-ref", "--format=%(refname) %(objectname)"); after != before {
		t.Fatalf("refs changed:\n%s\n%s", before, after)
	}
	if workspaceFile(t, s, fork.Project, "a.txt") != "1\n" {
		t.Fatal("workspace changed")
	}
	if _, err := os.Stat(s.MergeStatePath(fork.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("merge state written")
	}
	status, err := s.Status(context.Background(), projectOptions(), fork.Project)
	if err != nil || len(status.Summary.Changes) != 0 {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestUpdateExpectedHeadAndDirtyWorkspace(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	ctx := context.Background()
	edit(t, s, "templates/react", "Theirs", map[string]string{"a.txt": "2\n"})
	_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{ExpectedHead: strings.Repeat("a", 40)})
	wantCode(t, err, clierr.HeadMoved)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{ExpectedHead: "short"})
	wantCode(t, err, clierr.InvalidArgument)
	putFile(t, filepath.Join(fork.Workspace, "wip.txt"), "wip\n")
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.DirtyWorkspace)
	if msg := clierr.From(err).Message; !strings.Contains(msg, "updates never mix with uncommitted work") {
		t.Fatalf("message = %q", msg)
	}
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Message: "x\n\nClade-Op: update"})
	wantCode(t, err, clierr.InvalidArgument)
	if mainHead(t, s, fork.Project) != fork.Head {
		t.Fatal("main moved")
	}
	// The right expected head passes.
	if err := os.Remove(filepath.Join(fork.Workspace, "wip.txt")); err != nil {
		t.Fatal(err)
	}
	result := doUpdate(t, s, fork.Project, UpdateOptions{ExpectedHead: strings.ToUpper(fork.Head), Message: "Take the fix"})
	if result.Outcome != MergeMerged {
		t.Fatalf("update = %+v", result)
	}
	if commit, _ := s.Executor().ReadCommit(ctx, result.Head); commit.Subject != "Take the fix" {
		t.Fatalf("subject = %q", commit.Subject)
	}
}

func TestUpdateABranchUsesMainsUpstream(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n", "b.txt": "1\n"})
	ctx := context.Background()
	branch := createBranch(t, s, fork.Project, "feature", "")
	putFile(t, filepath.Join(branch.Workspace, "b.txt"), "mine\n")
	featureHead := commitOn(t, s, fork.Project, "feature", "Feature work")
	edit(t, s, fork.Project, "Main work", map[string]string{"main.txt": "m\n"})
	mainBefore := mainHead(t, s, fork.Project)
	edit(t, s, "templates/react", "Theirs", map[string]string{"a.txt": "2\n"})

	result := doUpdate(t, s, fork.Project, UpdateOptions{Branch: "feature"})
	if result.Outcome != MergeMerged || result.Into != "feature" || result.Previous != featureHead.Head {
		t.Fatalf("update = %+v", result)
	}
	if mainHead(t, s, fork.Project) != mainBefore {
		t.Fatal("main moved")
	}
	if readFile(t, filepath.Join(branch.Workspace, "a.txt")) != "2\n" {
		t.Fatal("branch workspace not updated")
	}
	commit, _ := s.Executor().ReadCommit(ctx, result.Head)
	if commit.Op != "update" || commit.Branch != "feature" || commit.UpdatedFrom == "" {
		t.Fatalf("commit = %+v", commit)
	}
	// A conflicting update on a branch leaves main alone, and main can still update.
	putFile(t, filepath.Join(branch.Workspace, "c.txt"), "c1\nc2\nc3\n")
	commitOn(t, s, fork.Project, "feature", "Add c")
	edit(t, s, "templates/react", "Theirs c", map[string]string{"c.txt": "c1\nTHEIRS\nc3\n"})
	putFile(t, filepath.Join(branch.Workspace, "c.txt"), "c1\nMINE\nc3\n")
	commitOn(t, s, fork.Project, "feature", "Change c")
	conflict := doUpdate(t, s, fork.Project, UpdateOptions{Branch: "feature"})
	if conflict.Outcome != MergeConflicted {
		t.Fatalf("branch update = %+v", conflict)
	}
	if page := forksOf(t, s, "templates/react", ForksOptions{}); page.Rows[0].State != "follows" {
		t.Fatalf("a branch's update is not main's: %+v", page.Rows[0])
	}
	if r := doUpdate(t, s, fork.Project, UpdateOptions{}); r.Outcome != MergeMerged {
		t.Fatalf("main update = %+v", r)
	}
	status, err := s.StatusBranch(ctx, projectOptions(), fork.Project, "feature")
	if err != nil || status.Merge == nil || !status.Merge.IsUpdate() {
		t.Fatalf("branch status = %+v, %v", status, err)
	}
	wantMergeInProgressMessage(t, s, fork.Project, "feature")
}

func wantMergeInProgressMessage(t *testing.T, s *Store, project, branch string) {
	t.Helper()
	_, err := s.Update(context.Background(), projectOptions(), project, UpdateOptions{Branch: branch})
	wantCode(t, err, clierr.MergeInProgress)
	hints := clierr.From(err).HintTexts()
	if len(hints) < 2 || !strings.Contains(hints[0], "clade commit apps/hr-portal -b feature -m 'Update from templates/react'") {
		t.Fatalf("hints = %v", hints)
	}
}

func TestUpdateRefusesIgnoredFilesInTheWay(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	edit(t, s, fork.Project, "Ignore secrets", map[string]string{".gitignore": "secret.txt\n"})
	putFile(t, filepath.Join(fork.Workspace, "secret.txt"), "local only\n")
	edit(t, s, "templates/react", "Add secret.txt", map[string]string{"secret.txt": "template\n"})
	head := mainHead(t, s, fork.Project)
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{DryRun: true})
	wantCode(t, err, clierr.IgnoredFilesInTheWay)
	if !strings.HasPrefix(clierr.From(err).Message, "update would overwrite 1 ignored file") {
		t.Fatalf("message = %q", clierr.From(err).Message)
	}
	if mainHead(t, s, fork.Project) != head || readFile(t, filepath.Join(fork.Workspace, "secret.txt")) != "local only\n" {
		t.Fatal("state changed")
	}
}

func TestUpdateWhenTheUpstreamIsGone(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n"})
	if _, err := s.Delete(context.Background(), projectOptions(), "templates/react", DeleteOptions{Confirm: "templates/react"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Update(context.Background(), projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.ProjectNotFound)
	if !strings.Contains(clierr.From(err).Message, "templates/react") {
		t.Fatalf("message = %q", clierr.From(err).Message)
	}
}

func TestUpdateWalkLineageStillStopsAtTheForkCommit(t *testing.T) {
	t.Parallel()
	// An update merges the template's history, including the template's own
	// fork commit if it has one, into the project's second parent. The walk
	// follows first parents, so it never reads that.
	s := projectStore(t)
	createProject(t, s, "templates/base", map[string]string{"a.txt": "1\n"})
	forkOf(t, s, "templates/base", "templates/react")
	edit(t, s, "templates/react", "React change", map[string]string{"r.txt": "r\n"})
	fork := forkOf(t, s, "templates/react", "apps/hr-portal")
	edit(t, s, "templates/react", "More", map[string]string{"r.txt": "r2\n"})
	doUpdate(t, s, fork.Project, UpdateOptions{})
	doUpdate(t, s, "templates/react", UpdateOptions{}) // up to date with base: nothing, and no error
	got := lineageOfT(t, s, fork.Project)
	if got.Parent == nil || got.Parent.Project != "templates/react" {
		t.Fatalf("lineage = %+v", got)
	}
	wantLineage(t, s, fork.Project, got.Lineage)
	if tpl := lineageOfT(t, s, "templates/react"); tpl.Parent == nil || tpl.Parent.Project != "templates/base" {
		t.Fatalf("template lineage = %+v", tpl)
	}
}

// conflictedLockAndVite is a fork whose update conflicts on package-lock.json
// and vite.config.ts, with other.txt changed on both sides without a conflict,
// and the user's own uncommitted edit to notes.txt in the workspace.
func conflictedLockAndVite(t *testing.T) (*Store, ProjectResult, string) {
	t.Helper()
	s, _, fork := templateAndFork(t, map[string]string{
		"package-lock.json": "1\n2\n3\n", "vite.config.ts": "a\nb\nc\n", "other.txt": "o1\no2\no3\n", "notes.txt": "n\n", "gone.txt": "g\n"})
	edit(t, s, fork.Project, "Mine", map[string]string{"package-lock.json": "1\nMINE\n3\n", "vite.config.ts": "a\nMINE\nc\n", "other.txt": "o1\no2\nMINE\n"})
	edit(t, s, "templates/react", "Theirs", map[string]string{"package-lock.json": "1\nTHEIRS\n3\n", "vite.config.ts": "a\nTHEIRS\nc\n",
		"other.txt": "THEIRS\no2\no3\n", "gone.txt": "\x00delete", "new.txt": "new\n"})
	result := doUpdate(t, s, fork.Project, UpdateOptions{})
	if result.Outcome != MergeConflicted || len(result.Conflicts) != 2 {
		t.Fatalf("update = %+v", result)
	}
	putFile(t, filepath.Join(fork.Workspace, "notes.txt"), "my uncommitted note\n")
	return s, fork, mainHead(t, s, "templates/react")
}

func settle(t *testing.T, s *Store, project string, in UpdateOptions) MergeResult {
	t.Helper()
	return doUpdate(t, s, project, in)
}

func TestUpdateSettlesNamedPathsInPlace(t *testing.T) {
	t.Parallel()
	s, fork, tplHead := conflictedLockAndVite(t)
	ctx := context.Background()
	headBefore := branchHead(t, s, fork.Project, MainBranch)

	// A dry run says what it would do and changes nothing.
	stateBefore, _ := os.ReadFile(s.MergeStatePath(fork.Project, MainBranch))
	dry := settle(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"package-lock.json"}, DryRun: true})
	if dry.Outcome != MergeConflicted || !dry.DryRun || !dry.Update.InProgress || !reflect.DeepEqual(dry.Update.TakenUpstream, []string{"package-lock.json"}) ||
		len(dry.Conflicts) != 1 || dry.Conflicts[0].Path != "vite.config.ts" || dry.Conflicts[0].Kind == "" {
		t.Fatalf("dry run = %+v / %+v", dry, dry.Update)
	}
	if got := workspaceFile(t, s, fork.Project, "package-lock.json"); !strings.Contains(got, "<<<<<<< main") {
		t.Fatalf("dry run changed the lockfile: %q", got)
	}
	if after, _ := os.ReadFile(s.MergeStatePath(fork.Project, MainBranch)); string(after) != string(stateBefore) {
		t.Fatal("dry run changed the merge state")
	}

	result := settle(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"package-lock.json"}})
	if result.Outcome != MergeConflicted || result.Head != headBefore || result.FromCommit != tplHead || result.From != "templates/react" ||
		!result.Update.InProgress || result.Update.Source.Commit != tplHead || result.Update.MergeBase == "" || len(result.Update.Changes) != 1 ||
		!reflect.DeepEqual(result.Update.TakenUpstream, []string{"package-lock.json"}) || len(result.Update.KeptOwn) != 0 ||
		len(result.Conflicts) != 1 || result.Conflicts[0].Path != "vite.config.ts" {
		t.Fatalf("settle = %+v / %+v", result, result.Update)
	}
	if workspaceFile(t, s, fork.Project, "package-lock.json") != "1\nTHEIRS\n3\n" {
		t.Fatalf("lockfile = %q", workspaceFile(t, s, fork.Project, "package-lock.json"))
	}
	if !strings.Contains(workspaceFile(t, s, fork.Project, "vite.config.ts"), "<<<<<<< main\nMINE\n") {
		t.Fatal("vite.config.ts should still have its markers")
	}
	if workspaceFile(t, s, fork.Project, "notes.txt") != "my uncommitted note\n" {
		t.Fatal("the user's edit to another file was not kept")
	}
	status, err := s.Status(ctx, projectOptions(), fork.Project)
	if err != nil || !reflect.DeepEqual(status.Unresolved, []string{"vite.config.ts"}) || status.Merge == nil || !status.Merge.IsUpdate() {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if state := readStateJSON(t, s, fork.Project); len(state["conflicts"].([]any)) != 1 || state["base"] != headBefore || state["fromCommit"] != tplHead {
		t.Fatalf("state = %v", state)
	}
	_, err = s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Message: "Update from templates/react"})
	wantCode(t, err, clierr.UnresolvedConflicts)

	// The last conflict, resolved by taking our side: nothing is left.
	last := settle(t, s, fork.Project, UpdateOptions{KeepOwn: []string{"vite.config.ts"}})
	if last.Outcome != MergeResolved || len(last.Conflicts) != 0 || !reflect.DeepEqual(last.Update.KeptOwn, []string{"vite.config.ts"}) {
		t.Fatalf("last = %+v / %+v", last, last.Update)
	}
	if workspaceFile(t, s, fork.Project, "vite.config.ts") != "a\nMINE\nc\n" {
		t.Fatalf("vite = %q", workspaceFile(t, s, fork.Project, "vite.config.ts"))
	}
	done, err := s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Message: "Update from templates/react"})
	if err != nil || !done.Updated || done.MergedCommit != tplHead {
		t.Fatalf("finish = %+v, %v", done, err)
	}
	commit, err := s.Executor().ReadCommit(ctx, done.Head)
	if err != nil || commit.Op != "update" || !reflect.DeepEqual(commit.Parents, []string{headBefore, tplHead}) || commit.UpdatedFrom != "templates/react@main@"+tplHead {
		t.Fatalf("commit = %+v, %v", commit, err)
	}
	for path, want := range map[string]string{"package-lock.json": "1\nTHEIRS\n3\n", "vite.config.ts": "a\nMINE\nc\n", "notes.txt": "my uncommitted note\n", "new.txt": "new\n"} {
		if got := workspaceFile(t, s, fork.Project, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, err := os.Stat(s.MergeStatePath(fork.Project, MainBranch)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("merge state not removed")
	}
}

func TestUpdateSettleKeepOwnAndUnconflictedPaths(t *testing.T) {
	t.Parallel()
	s, fork, _ := conflictedLockAndVite(t)
	// vite: keep ours. other.txt merged cleanly (both edits), now take the upstream's
	// whole file; gone.txt, deleted upstream, is already gone and reports nothing;
	// new.txt is the upstream's, so keeping our side removes it.
	result := settle(t, s, fork.Project, UpdateOptions{KeepOwn: []string{"vite.config.ts", "new.txt"}, TakeUpstream: []string{"other.txt", "gone.txt"}})
	if result.Outcome != MergeConflicted || len(result.Conflicts) != 1 || result.Conflicts[0].Path != "package-lock.json" {
		t.Fatalf("settle = %+v", result)
	}
	if !reflect.DeepEqual(result.Update.KeptOwn, []string{"new.txt", "vite.config.ts"}) || !reflect.DeepEqual(result.Update.TakenUpstream, []string{"other.txt"}) {
		t.Fatalf("taken %v kept %v", result.Update.TakenUpstream, result.Update.KeptOwn)
	}
	if workspaceFile(t, s, fork.Project, "other.txt") != "THEIRS\no2\no3\n" || workspaceFile(t, s, fork.Project, "vite.config.ts") != "a\nMINE\nc\n" {
		t.Fatal("wrong content")
	}
	for _, gone := range []string{"gone.txt", "new.txt"} {
		if _, err := os.Stat(filepath.Join(fork.Workspace, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should be absent: %v", gone, err)
		}
	}
	if workspaceFile(t, s, fork.Project, "notes.txt") != "my uncommitted note\n" {
		t.Fatal("notes.txt changed")
	}
	// Settling a path already as asked is fine and reports nothing for it.
	again := settle(t, s, fork.Project, UpdateOptions{KeepOwn: []string{"vite.config.ts"}})
	if len(again.Update.KeptOwn) != 0 || len(again.Conflicts) != 1 {
		t.Fatalf("again = %+v / %+v", again, again.Update)
	}
}

func TestUpdateSettleAFolderAndErrors(t *testing.T) {
	t.Parallel()
	s, fork, _ := conflictedLockAndVite(t)
	putFile(t, filepath.Join(fork.Workspace, "src/x.ts"), "uncommitted\n")
	ctx := context.Background()
	_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{"nothing.txt"}})
	wantCode(t, err, clierr.PathNotFound)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{"vite.config.ts"}, KeepOwn: []string{"vite.config.ts"}})
	wantCode(t, err, clierr.InvalidArgument)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{"vite.config.ts"}, ExpectedHead: strings.Repeat("a", 40)})
	wantCode(t, err, clierr.HeadMoved)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Skip: true, Message: "no", TakeUpstream: []string{"vite.config.ts"}})
	wantCode(t, err, clierr.InvalidArgument)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Skip: true, Message: "no"})
	wantCode(t, err, clierr.MergeInProgress)
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{})
	wantCode(t, err, clierr.MergeInProgress)
	if hints := strings.Join(clierr.From(err).HintTexts(), "\n"); !strings.Contains(hints, "clade update apps/hr-portal --take-upstream <path> or --keep-own <path>") || strings.Contains(hints, "abort first") {
		t.Fatalf("hints = %q", hints)
	}
	if workspaceFile(t, s, fork.Project, "src/x.ts") != "uncommitted\n" {
		t.Fatal("failed settles changed the workspace")
	}
	if !strings.Contains(workspaceFile(t, s, fork.Project, "vite.config.ts"), "<<<<<<<") {
		t.Fatal("failed settles changed vite.config.ts")
	}
	// A folder works as in a full update.
	result := settle(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"src/"}})
	if !reflect.DeepEqual(result.Update.TakenUpstream, []string{"src/x.ts"}) {
		t.Fatalf("settle = %+v", result.Update)
	}
	if _, err := os.Stat(filepath.Join(fork.Workspace, "src/x.ts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the upstream has no src/x.ts, so taking src/ removes the user's file")
	}
}

func TestUpdateSettleRevision(t *testing.T) {
	t.Parallel()
	s, fork, tplHead := conflictedLockAndVite(t)
	ctx := context.Background()
	// The upstream moves on after the update started.
	edit(t, s, "templates/react", "Later", map[string]string{"later.txt": "later\n"})
	// HEAD is now a different commit than the update in progress.
	_, err := s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{Revision: "HEAD", TakeUpstream: []string{"package-lock.json"}})
	wantCode(t, err, clierr.MergeInProgress)
	if !strings.Contains(strings.Join(clierr.From(err).HintTexts(), "\n"), "not the upstream commit") {
		t.Fatalf("hints = %v", clierr.From(err).HintTexts())
	}
	if !strings.Contains(workspaceFile(t, s, fork.Project, "package-lock.json"), "<<<<<<<") {
		t.Fatal("a refused settle changed the workspace")
	}
	// The recorded commit is accepted, and so is leaving --rev out.
	r := settle(t, s, fork.Project, UpdateOptions{Revision: "HEAD~1", TakeUpstream: []string{"package-lock.json"}})
	if r.FromCommit != tplHead || workspaceFile(t, s, fork.Project, "package-lock.json") != "1\nTHEIRS\n3\n" {
		t.Fatalf("settle = %+v", r)
	}
	settle(t, s, fork.Project, UpdateOptions{TakeUpstream: []string{"vite.config.ts"}})
	done, err := s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Message: "Update from templates/react"})
	if err != nil || !done.Updated || done.MergedCommit != tplHead {
		t.Fatalf("finish = %+v, %v", done, err)
	}
}

func TestUpdateSettleIsRefusedDuringAPlainMerge(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"a.txt": "1\n2\n3\n"})
	ctx := context.Background()
	edit(t, s, "templates/react", "Theirs", map[string]string{"a.txt": "1\nTHEIRS\n3\n"})
	branch := createBranch(t, s, fork.Project, "feat", "")
	putFile(t, filepath.Join(branch.Workspace, "a.txt"), "1\nFEAT\n3\n")
	commitOn(t, s, fork.Project, "feat", "Feat")
	edit(t, s, fork.Project, "Main", map[string]string{"a.txt": "1\nMAIN\n3\n"})
	merged, err := s.Merge(ctx, projectOptions(), fork.Project, "feat", MergeOptions{})
	if err != nil || merged.Outcome != MergeConflicted {
		t.Fatalf("merge = %+v, %v", merged, err)
	}
	_, err = s.Update(ctx, projectOptions(), fork.Project, UpdateOptions{TakeUpstream: []string{"a.txt"}})
	wantCode(t, err, clierr.MergeInProgress)
	if !strings.Contains(workspaceFile(t, s, fork.Project, "a.txt"), "<<<<<<<") {
		t.Fatal("a plain merge's markers were touched")
	}
}

func TestUpdateSettleOnABranch(t *testing.T) {
	t.Parallel()
	s, _, fork := templateAndFork(t, map[string]string{"go.sum": "1\n2\n3\n"})
	ctx := context.Background()
	branch := createBranch(t, s, fork.Project, "feature", "")
	putFile(t, filepath.Join(branch.Workspace, "go.sum"), "1\nMINE\n3\n")
	commitOn(t, s, fork.Project, "feature", "Mine")
	edit(t, s, "templates/react", "Theirs", map[string]string{"go.sum": "1\nTHEIRS\n3\n"})
	if r := doUpdate(t, s, fork.Project, UpdateOptions{Branch: "feature"}); r.Outcome != MergeConflicted {
		t.Fatalf("update = %+v", r)
	}
	r := settle(t, s, fork.Project, UpdateOptions{Branch: "feature", TakeUpstream: []string{"go.sum"}})
	if r.Outcome != MergeResolved || r.Into != "feature" || readFile(t, filepath.Join(branch.Workspace, "go.sum")) != "1\nTHEIRS\n3\n" {
		t.Fatalf("settle = %+v", r)
	}
	done, err := s.Commit(ctx, projectOptions(), fork.Project, CommitOptions{Branch: "feature", Message: "Update from templates/react"})
	if err != nil || !done.Updated {
		t.Fatalf("finish = %+v, %v", done, err)
	}
}
