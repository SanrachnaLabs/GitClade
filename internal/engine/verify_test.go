package engine

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func verifyStore(t *testing.T, s *Store, full bool) VerifyResult {
	t.Helper()
	result, err := s.Verify(context.Background(), full)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// issues renders findings as "kind subject" lines for comparison.
func issues(result VerifyResult) []string {
	var lines []string
	for _, issue := range result.Issues {
		lines = append(lines, issue.Kind+" "+issue.Subject)
	}
	return lines
}

func wantIssues(t *testing.T, result VerifyResult, want ...string) {
	t.Helper()
	if got := issues(result); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("issues:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestVerifyCleanStore(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/clean", map[string]string{"file": "x\n"})
	createBranch(t, s, p.Project, "agent/run-1", "")
	createBranch(t, s, p.Project, "review", "")
	if _, err := s.Fork(context.Background(), projectOptions(), p.Project, "apps/clean-fork", ForkOptions{}); err != nil {
		t.Fatal(err)
	}
	// Staging builds the index caches that verify checks.
	if _, err := s.Status(context.Background(), projectOptions(), p.Project); err != nil {
		t.Fatal(err)
	}
	result := verifyStore(t, s, true)
	wantIssues(t, result)
	if result.Errors+result.Warnings+result.Infos != 0 {
		t.Fatalf("totals = %+v", result)
	}
}

func TestVerifyWorkspacesAndOrphans(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/one", nil)
	b := createBranch(t, s, p.Project, "agent/x", "")
	createBranch(t, s, p.Project, "kept", "")
	gone := createProject(t, s, "apps/gone", nil)
	if err := os.RemoveAll(gone.Workspace); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(b.Workspace); err != nil {
		t.Fatal(err)
	}
	// Orphans: a sibling of a live group member, a whole orphan group, and a
	// project with no refs at all.
	for _, dir := range []string{"apps/one/_b/agent/y", "apps/one/_b/old/run", "apps/never/_b/main"} {
		if err := os.MkdirAll(filepath.Join(s.Root, ".store/branches", dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	putFile(t, filepath.Join(s.Root, "apps/pending/.clade-pending"), "")
	result := verifyStore(t, s, false)
	wantIssues(t, result,
		"missing_workspace apps/gone",
		"missing_workspace apps/one@agent/x",
		"orphan_project_dir apps/pending",
		"orphan_workspace apps/never@main",
		"orphan_workspace apps/one@agent/y",
		"orphan_workspace apps/one@old",
	)
	if result.Errors != 2 || result.Warnings != 4 || result.Infos != 0 {
		t.Fatalf("totals = %+v", result)
	}
	if detail := result.Issues[1].Detail; !strings.Contains(detail, ".store/branches/apps/one/_b/agent/x") || !strings.Contains(detail, "clade restore apps/one -b agent/x --rev HEAD --discard") {
		t.Fatalf("missing workspace detail = %q", detail)
	}
}

func TestVerifyMergeStatesIndexesAndLocks(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p, _, _, _ := setupConflict(t, s)
	other := createProject(t, s, "apps/other", map[string]string{"file": "x\n"})
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	// A merge in progress is not a problem; one for a missing branch is, and
	// so is one whose head moved under it.
	if _, err := s.Status(ctx, projectOptions(), other.Project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StatusBranch(ctx, projectOptions(), p.Project, "agent/fix"); err != nil {
		t.Fatal(err)
	}
	wantIssues(t, verifyStore(t, s, false))
	if err := s.writeMergeState(p.Project, "ghost", MergeState{From: "x", FromCommit: other.Head, Base: other.Head}); err != nil {
		t.Fatal(err)
	}
	if err := s.writeMergeState(other.Project, MainBranch, MergeState{From: "x", FromCommit: p.Head, Base: p.Head}); err != nil {
		t.Fatal(err)
	}
	// Index caches: one garbage, one with a flipped checksum byte.
	data, err := os.ReadFile(s.IndexPath(other.Project))
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(s.IndexPath(other.Project), data, 0644); err != nil {
		t.Fatal(err)
	}
	putFile(t, s.BranchIndexPath(p.Project, "agent/fix"), "not an index")
	// A ref lock left by a dead process, and a fresh one that is still fine.
	stale := filepath.Join(s.GitDir, "reftable", "tables.list.lock")
	putFile(t, stale, "")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(s.GitDir, "reftable", "fresh.lock")
	putFile(t, fresh, "")
	result := verifyStore(t, s, false)
	if err := os.Remove(fresh); err != nil {
		t.Fatal(err)
	}
	wantIssues(t, result,
		"stale_ref_lock .store/repo.git/reftable/tables.list.lock",
		"corrupt_index apps/conflict@agent/fix",
		"corrupt_index apps/other",
		"stale_merge_state apps/conflict@ghost",
		"stale_merge_state apps/other",
	)
	for _, issue := range result.Issues {
		if issue.Kind == IssueCorruptIndex && issue.Subject == "apps/other" && !strings.Contains(issue.Detail, "checksum") {
			t.Fatalf("checksum detail = %q", issue.Detail)
		}
	}
	// Corrupt caches really are rebuilt on next use.
	if err := os.Remove(stale); err != nil {
		t.Fatal(err)
	}
	if err := s.removeMergeState(other.Project, MainBranch); err != nil {
		t.Fatal(err)
	}
	if err := s.removeMergeState(p.Project, "ghost"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.IndexPath(other.Project)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.BranchIndexPath(p.Project, "agent/fix")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Status(ctx, projectOptions(), other.Project); err != nil {
		t.Fatal(err)
	}
	wantIssues(t, verifyStore(t, s, false))
}

func TestVerifyLayout(t *testing.T) {
	s := projectStore(t) // patterns: apps/**/, templates/*/, f1/**/
	createProject(t, s, "apps/team/inner", nil)
	createProject(t, s, "templates/react", nil)
	for _, dir := range []string{
		"apps/new-app/src",          // candidate: apps/new-app, not its src
		"apps/team/sibling",         // candidate next to a project
		"apps/node_modules/x",       // invalid segment: never walked
		"apps/.hidden/x",            // dot-folder: never walked
		"apps/team/inner/sub",       // inside a workspace: never walked
		"other/thing",               // no pattern matches
		"templates/vue/deep/nested", // candidate templates/vue
	} {
		if err := os.MkdirAll(filepath.Join(s.Root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	result := verifyStore(t, s, false)
	wantIssues(t, result,
		"untracked_candidate apps/new-app",
		"untracked_candidate apps/team/sibling",
		"untracked_candidate templates/vue",
	)
	if result.Errors != 0 || !strings.Contains(result.Issues[0].Detail, `"apps/**/"`) {
		t.Fatalf("result = %+v", result)
	}
	// Rules change: excluded projects keep working and are reported as info;
	// nothing below an excluded folder is a candidate.
	putFile(t, s.PatternFile, "apps/**/\n!apps/team/\n")
	result = verifyStore(t, s, false)
	wantIssues(t, result,
		"project_excluded apps/team/inner",
		"project_excluded templates/react",
		"untracked_candidate apps/new-app",
	)
	if !strings.Contains(result.Issues[0].Detail, `excluded by "!apps/team/" (line 2) on apps/team`) {
		t.Fatalf("excluded detail = %q", result.Issues[0].Detail)
	}
	// An unreadable pattern file is an error; the rest of the walk still runs.
	putFile(t, s.PatternFile, "apps/**/\nmarker.json\n")
	putFile(t, filepath.Join(s.Root, "apps/pending/.clade-pending"), "")
	result = verifyStore(t, s, false)
	wantIssues(t, result, "invalid_pattern_file .cladeprojects", "orphan_project_dir apps/pending")
	if result.Errors != 1 {
		t.Fatalf("totals = %+v", result)
	}
}

func TestVerifyCandidateLimitAndNesting(t *testing.T) {
	s := projectStore(t)
	for i := 0; i < 105; i++ {
		if err := os.MkdirAll(filepath.Join(s.Root, "apps", "c"+strconv.Itoa(i)), 0755); err != nil {
			t.Fatal(err)
		}
	}
	p := createProject(t, s, "f1/outer", nil)
	// Nesting can only come from refs edited by hand.
	runGit(t, s.Executor(), "update-ref", "refs/heads/projects/f1/outer/inner/_b/main", p.Head)
	if err := os.MkdirAll(filepath.Join(p.Workspace, "inner"), 0755); err != nil {
		t.Fatal(err)
	}
	result := verifyStore(t, s, false)
	if result.Infos != 105 || result.Omitted[IssueUntrackedCandidate] != 5 || result.Errors != 1 {
		t.Fatalf("totals = %d errors, %d info, omitted %v", result.Errors, result.Infos, result.Omitted)
	}
	if first := result.Issues[0]; first.Kind != IssueNestedProjects || first.Subject != "f1/outer/inner" || first.Detail != "inside project f1/outer" {
		t.Fatalf("nesting = %+v", first)
	}
	if len(result.Issues) != 101 {
		t.Fatalf("listed %d issues", len(result.Issues))
	}
}

func TestVerifyFullRunsFsck(t *testing.T) {
	s := projectStore(t)
	p := createProject(t, s, "apps/fsck", map[string]string{"file": "unique content for fsck\n"})
	wantIssues(t, verifyStore(t, s, true))
	blob := runGit(t, s.Executor(), "rev-parse", p.Head+":file")
	object := filepath.Join(s.GitDir, "objects", blob[:2], blob[2:])
	if err := os.Chmod(object, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	if fast := verifyStore(t, s, false); fast.Errors != 0 {
		t.Fatalf("fsck ran without --full: %+v", fast)
	}
	result := verifyStore(t, s, true)
	if result.Errors == 0 || result.Issues[0].Kind != IssueFsck || !strings.Contains(strings.Join(issueDetails(result), "\n"), blob) {
		t.Fatalf("fsck = %+v", result)
	}
}

func issueDetails(result VerifyResult) []string {
	var details []string
	for _, issue := range result.Issues {
		details = append(details, issue.Detail)
	}
	return details
}

func TestStats(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	p, _, _, _ := setupConflict(t, s) // app.txt 14 B and gone.txt 9 B on main
	if _, err := s.Merge(ctx, projectOptions(), p.Project, "agent/fix", MergeOptions{}); err != nil {
		t.Fatal(err)
	}
	gone := createProject(t, s, "apps/gone", map[string]string{"big": strings.Repeat("x", 2048)})
	createBranch(t, s, gone.Project, "extra", "")
	if _, err := s.Delete(ctx, projectOptions(), gone.Project, DeleteOptions{Confirm: gone.Project}); err != nil {
		t.Fatal(err)
	}
	stats, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Projects != 1 || stats.Branches != 2 || stats.DeletedProjects != 1 || stats.DeletedBranches != 2 || stats.MergesInProgress != 1 {
		t.Fatalf("counts = %+v", stats)
	}
	// main: app.txt + gone.txt; agent/fix: app.txt only.
	files, bytes := int64(0), int64(0)
	for _, branch := range []string{MainBranch, "agent/fix"} {
		f, b, err := s.Executor().TreeSize(ctx, branchHead(t, s, p.Project, branch))
		if err != nil {
			t.Fatal(err)
		}
		files, bytes = files+f, bytes+b
	}
	if stats.WorkspaceFiles != 3 || stats.WorkspaceFiles != files || stats.WorkspaceBytes != bytes {
		t.Fatalf("workspaces = %d files, %d bytes; want %d, %d", stats.WorkspaceFiles, stats.WorkspaceBytes, files, bytes)
	}
	if stats.TrashEntries != 1 || stats.TrashBytes < 4096 {
		t.Fatalf("trash = %d entries, %d bytes", stats.TrashEntries, stats.TrashBytes)
	}
	if stats.Objects.Loose+stats.Objects.InPack == 0 || stats.Objects.Bytes != stats.Objects.LooseBytes+stats.Objects.PackBytes || len(stats.Notes) != 0 {
		t.Fatalf("objects = %+v, notes %v", stats.Objects, stats.Notes)
	}
	if _, err := s.Maintain(ctx, false); err != nil {
		t.Fatal(err)
	}
	packed, err := s.Stats(ctx)
	if err != nil || packed.Objects.Packs == 0 || packed.Objects.InPack == 0 {
		t.Fatalf("after maintain = %+v, %v", packed.Objects, err)
	}
}
