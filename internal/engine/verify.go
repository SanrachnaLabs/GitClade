package engine

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/patterns"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Issue severities, most serious first.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Issue kinds (02, clade verify).
const (
	IssueMissingWorkspace   = "missing_workspace"
	IssueOrphanWorkspace    = "orphan_workspace"
	IssueOrphanProjectDir   = "orphan_project_dir"
	IssueStaleMergeState    = "stale_merge_state"
	IssueCorruptIndex       = "corrupt_index"
	IssueBadSnapshot        = "bad_snapshot"
	IssueStaleRefLock       = "stale_ref_lock"
	IssueNestedProjects     = "nested_projects"
	IssueProjectExcluded    = "project_excluded"
	IssueUntrackedCandidate = "untracked_candidate"
	IssueStaleLineage       = "stale_lineage"
	IssueInvalidPatternFile = "invalid_pattern_file"
	IssueUnknownFile        = "unknown_file"
	IssueBadRef             = "bad_ref"
	IssueFsck               = "fsck"
)

var issueSeverity = map[string]string{
	IssueMissingWorkspace: SeverityError, IssueStaleRefLock: SeverityError, IssueNestedProjects: SeverityError,
	IssueInvalidPatternFile: SeverityError, IssueFsck: SeverityError, IssueBadRef: SeverityError,
	IssueOrphanWorkspace: SeverityWarning, IssueOrphanProjectDir: SeverityWarning,
	IssueStaleMergeState: SeverityWarning, IssueCorruptIndex: SeverityWarning, IssueBadSnapshot: SeverityWarning,
	IssueUnknownFile:     SeverityWarning,
	IssueProjectExcluded: SeverityInfo, IssueUntrackedCandidate: SeverityInfo, IssueStaleLineage: SeverityInfo,
}

// Kinds listed at most this many times; the rest are only counted.
var issueListLimit = map[string]int{IssueUntrackedCandidate: 100, IssueFsck: 50}

// staleLockAge is when a reftable lock file counts as left by a dead process.
const staleLockAge = 10 * time.Minute

// Issue is one finding. Subject is a project, project@branch or store path;
// Detail says what is wrong, with any path relative to the store root.
type Issue struct {
	Severity, Kind, Subject, Detail string
}

type VerifyResult struct {
	// Issues are sorted by severity, then kind, then subject.
	Issues                  []Issue
	Errors, Warnings, Infos int
	// Omitted counts issues of a kind past its listing limit, by kind. They
	// are included in the totals.
	Omitted map[string]int
}

type verifier struct {
	s      *Store
	result VerifyResult
	listed map[string]int
}

func (v *verifier) add(kind, subject, detail string) {
	severity := issueSeverity[kind]
	switch severity {
	case SeverityError:
		v.result.Errors++
	case SeverityWarning:
		v.result.Warnings++
	default:
		v.result.Infos++
	}
	if limit, ok := issueListLimit[kind]; ok && v.listed[kind] >= limit {
		v.result.Omitted[kind]++
		return
	}
	v.listed[kind]++
	v.result.Issues = append(v.result.Issues, Issue{Severity: severity, Kind: kind, Subject: subject, Detail: detail})
}

// Verify reports problems in the store; it never repairs anything and takes
// no lock. A write running at the same time can look like a problem for a
// moment, so every finding about a ref or a workspace is checked twice.
func (s *Store) Verify(ctx context.Context, full bool) (VerifyResult, error) {
	v := &verifier{s: s, result: VerifyResult{Omitted: map[string]int{}}, listed: map[string]int{}}
	branches, err := s.Executor().AllBranches(ctx)
	if err != nil {
		return VerifyResult{}, err
	}
	live := map[string]string{} // project@branch -> head
	projects := map[string]bool{}
	for _, b := range branches {
		live[b.Project+"@"+b.Branch] = b.Head
		if b.Branch == MainBranch {
			projects[b.Project] = true
		}
	}
	steps := []func(context.Context, map[string]string, map[string]bool) error{
		v.badRefs, v.nestedProjects, v.workspaces, v.orphanWorkspaces, v.layout, v.mergeStates, v.branchRecords, v.indexes, v.snapshots, v.refLocks, v.lineage,
	}
	for _, step := range steps {
		if err := step(ctx, live, projects); err != nil {
			return VerifyResult{}, err
		}
	}
	if full {
		problems, err := s.Executor().Fsck(ctx)
		if err != nil {
			return VerifyResult{}, err
		}
		for _, problem := range problems {
			v.add(IssueFsck, ".store/repo.git", problem)
		}
	}
	rank := map[string]int{SeverityError: 0, SeverityWarning: 1, SeverityInfo: 2}
	sort.SliceStable(v.result.Issues, func(i, j int) bool {
		a, b := v.result.Issues[i], v.result.Issues[j]
		if a.Severity != b.Severity {
			return rank[a.Severity] < rank[b.Severity]
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Subject < b.Subject
	})
	return v.result, nil
}

// recheck re-reads the refs, so a finding caused by a write in flight (a
// workspace moved before its ref transaction) is dropped.
func (v *verifier) recheck(ctx context.Context) (map[string]string, error) {
	branches, err := v.s.Executor().AllBranches(ctx)
	if err != nil {
		return nil, err
	}
	live := map[string]string{}
	for _, b := range branches {
		live[b.Project+"@"+b.Branch] = b.Head
	}
	return live, nil
}

func splitKey(key string) (project, branch string) {
	project, branch, _ = strings.Cut(key, "@")
	return project, branch
}

// badRefs reports the refs that only plain git can have made: names clade
// can't read, which every listing leaves out, and branches that differ only in
// capitals.
func (v *verifier) badRefs(ctx context.Context, live map[string]string, _ map[string]bool) error {
	bad, err := v.s.Executor().BadRefs(ctx)
	if err != nil {
		return err
	}
	git := "git --git-dir " + clierr.Quote(v.s.GitDir) + " update-ref "
	for _, ref := range bad {
		remove := git + "-d " + clierr.Quote(ref.Ref)
		detail := "clade ignores it: " + ref.Problem + ". It points at " + ref.SHA + ". "
		if ref.Deleted {
			detail += "Once nothing in it is needed, remove it: " + remove
		} else {
			detail += "To keep its commits, first name them as clade does: " + git + "refs/heads/projects/<project>/_b/<branch> " + ref.SHA +
				", then clade restore <project> -b <branch> --rev HEAD --discard. Then remove it: " + remove
		}
		v.add(IssueBadRef, ref.Ref, detail)
	}
	names := map[string][]string{}
	for key := range live {
		project, branch := splitKey(key)
		names[project] = append(names[project], branch)
	}
	for project, branches := range names {
		for _, pair := range capitalClashes(branches) {
			other, branch := pair[0], pair[1]
			if branch == MainBranch {
				other, branch = branch, other
			}
			ref := v.s.BranchRef(project, branch)
			v.add(IssueBadRef, ref, "differs only in capitals from "+v.s.BranchRef(project, other)+
				", and macOS puts both in one folder, so a command on one can change the other's files. Give one of them another name with "+git)
		}
	}
	return nil
}

func (v *verifier) nestedProjects(_ context.Context, _ map[string]string, projects map[string]bool) error {
	for project := range projects {
		segments := strings.Split(project, "/")
		for i := 1; i < len(segments); i++ {
			if outer := strings.Join(segments[:i], "/"); projects[outer] {
				v.add(IssueNestedProjects, project, "inside project "+outer)
			}
		}
	}
	return nil
}

func (v *verifier) workspaces(ctx context.Context, live map[string]string, _ map[string]bool) error {
	var missing []string
	for key := range live {
		project, branch := splitKey(key)
		if err := v.s.requireWorkspace(project, branch); err != nil {
			code := clierr.From(err).Code
			if code != clierr.WorkspaceMissing && code != clierr.SymlinkNotAllowed {
				return err
			}
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	now, err := v.recheck(ctx)
	if err != nil {
		return err
	}
	for _, key := range missing {
		project, branch := splitKey(key)
		if _, ok := now[key]; !ok {
			continue
		}
		err := v.s.requireWorkspace(project, branch)
		if err == nil {
			continue
		}
		detail := v.s.workspaceRel(project, branch)
		if clierr.From(err).Code == clierr.SymlinkNotAllowed {
			detail += " (path contains a symlink)"
		}
		detail += "; recreate it: clade restore " + project + branchArgs(branch) + " --rev HEAD --discard"
		v.add(IssueMissingWorkspace, branchLabel(project, branch), detail)
	}
	return nil
}

// orphanWorkspaces finds folders under .store/branches/<project>/_b/ that are
// neither a live branch's workspace nor a group of live branches.
func (v *verifier) orphanWorkspaces(ctx context.Context, live map[string]string, _ map[string]bool) error {
	type orphan struct{ project, branch string }
	var orphans []orphan
	subdirs := func(dir string) ([]string, error) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, storeIOError("read branch workspaces", dir, err)
		}
		var names []string
		for _, entry := range entries {
			if entry.IsDir() {
				names = append(names, entry.Name())
			}
		}
		return names, ctx.Err()
	}
	isGroup := func(project, prefix string) bool {
		for key := range live {
			if p, b := splitKey(key); p == project && strings.HasPrefix(b, prefix+"/") {
				return true
			}
		}
		return false
	}
	var walkBranches func(dir, project, prefix string) error
	walkBranches = func(dir, project, prefix string) error {
		names, err := subdirs(dir)
		if err != nil {
			return err
		}
		for _, name := range names {
			branch := v.branchCase(live, filepath.Join(dir, name), project, strings.TrimPrefix(prefix+"/"+name, "/"), "")
			switch {
			case live[project+"@"+branch] != "":
			case isGroup(project, branch):
				if err := walkBranches(filepath.Join(dir, name), project, branch); err != nil {
					return err
				}
			default:
				orphans = append(orphans, orphan{project, branch})
			}
		}
		return nil
	}
	var walkProjects func(dir, project string) error
	walkProjects = func(dir, project string) error {
		names, err := subdirs(dir)
		if err != nil {
			return err
		}
		for _, name := range names {
			path := filepath.Join(dir, name)
			if name == "_b" && project != "" {
				err = walkBranches(path, project, "")
			} else {
				err = walkProjects(path, strings.TrimPrefix(project+"/"+name, "/"))
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := walkProjects(filepath.Join(v.s.Root, ".store", "branches"), ""); err != nil {
		return err
	}
	if len(orphans) == 0 {
		return nil
	}
	now, err := v.recheck(ctx)
	if err != nil {
		return err
	}
	for _, o := range orphans {
		if _, ok := now[o.project+"@"+o.branch]; ok {
			continue
		}
		if _, err := os.Lstat(filepath.Join(v.s.Root, filepath.FromSlash(".store/branches/"+o.project+"/_b/"+o.branch))); err != nil {
			continue
		}
		v.add(IssueOrphanWorkspace, o.project+"@"+o.branch, ".store/branches/"+o.project+"/_b/"+o.branch+" has no branch")
	}
	return nil
}

// branchCase gives a name read from folders the capitals of the live branch, or
// group, that is there: a file system that ignores case, as on macOS, reuses a
// folder left behind under the capitals it was first made with. path is what
// was read, the name's parts and then suffix; on other systems the other
// spelling is a different path and name stays.
func (v *verifier) branchCase(live map[string]string, path, project, name, suffix string) string {
	if live[project+"@"+name] != "" {
		return name
	}
	parts := strings.Count(name, "/") + 1
	for key := range live {
		p, branch := splitKey(key)
		split := strings.Split(branch, "/")
		if p != project || len(split) < parts {
			continue
		}
		head := strings.Join(split[:parts], "/")
		if head != name && strings.EqualFold(head, name) && sameFile(path, parts, head+suffix) {
			return head
		}
	}
	return name
}

// sameFile says whether path is also reached with its last n parts spelled as
// the slash path want.
func sameFile(path string, n int, want string) bool {
	other := path
	for i := 0; i < n; i++ {
		other = filepath.Dir(other)
	}
	other = filepath.Join(other, filepath.FromSlash(want))
	a, errA := os.Stat(path)
	b, errB := os.Stat(other)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// layout walks the project area top-down (01 §2, Discovery): leftover
// .clade-pending folders, eligible folders that aren't projects, and projects
// the pattern file no longer allows.
func (v *verifier) layout(ctx context.Context, _ map[string]string, projects map[string]bool) error {
	_, patternErr := patterns.Read(v.s.PatternFile)
	if patternErr != nil {
		v.add(IssueInvalidPatternFile, ".cladeprojects", clierr.From(patternErr).Message)
	}
	containsProject := func(dir string) bool {
		for project := range projects {
			if strings.HasPrefix(project, dir+"/") {
				return true
			}
		}
		return false
	}
	var level []string
	if err := v.childDirs("", &level); err != nil {
		return err
	}
	for depth := 1; depth <= 8 && len(level) > 0; depth++ {
		var candidates []string
		for _, dir := range level {
			if projects[dir] {
				continue // a workspace: never walked
			}
			if _, err := os.Lstat(filepath.Join(v.s.Root, filepath.FromSlash(dir), ".clade-pending")); err == nil {
				v.add(IssueOrphanProjectDir, dir, "has .clade-pending, left by an interrupted create or fork")
				continue
			}
			candidates = append(candidates, dir)
		}
		var results []patterns.Result
		if patternErr == nil && len(candidates) > 0 {
			var err error
			if results, err = patterns.EligibleAll(ctx, v.s, candidates); err != nil {
				return err
			}
		}
		var next []string
		for i, dir := range candidates {
			inner := containsProject(dir)
			if results != nil {
				r := results[i]
				if r.Eligible && !inner {
					v.add(IssueUntrackedCandidate, dir, fmt.Sprintf("eligible by folder (line %d %q)", r.Rule.Line, strings.TrimSpace(r.Rule.Text)))
					continue
				}
				if r.Blocked != nil && !inner {
					continue // nothing below an excluded folder can be eligible
				}
			}
			if depth < 8 {
				if err := v.childDirs(dir, &next); err != nil {
					return err
				}
			}
		}
		level = next
	}
	if patternErr != nil || len(projects) == 0 {
		return nil
	}
	ids := make([]string, 0, len(projects))
	for project := range projects {
		ids = append(ids, project)
	}
	sort.Strings(ids)
	results, err := patterns.EligibleAll(ctx, v.s, ids)
	if err != nil {
		return err
	}
	for i, r := range results {
		if r.Eligible {
			continue
		}
		detail := "no pattern in .cladeprojects matches it any more"
		if r.Blocked != nil {
			detail = fmt.Sprintf("excluded by %q (line %d) on %s", strings.TrimSpace(r.Blocked.Rule.Text), r.Blocked.Rule.Line, r.Blocked.Path)
		} else if r.Rule != nil {
			detail = fmt.Sprintf("deciding rule %q (line %d)", strings.TrimSpace(r.Rule.Text), r.Rule.Line)
		}
		v.add(IssueProjectExcluded, ids[i], detail+"; it keeps working")
	}
	return nil
}

// childDirs appends the real (not symlinked) subfolders of dir whose names
// are valid project ID segments, so .store, dot-folders, _-folders and
// node_modules are never walked.
func (v *verifier) childDirs(dir string, out *[]string) error {
	path := filepath.Join(v.s.Root, filepath.FromSlash(dir))
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return storeIOError("read folder", path, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child := entry.Name()
		if dir != "" {
			child = dir + "/" + child
		}
		if validate.ProjectID(child) == nil {
			*out = append(*out, child)
		}
	}
	return nil
}

// branchFiles walks .store/<kind>/<project>/_b/<branch><suffix> files,
// skipping temporary and lock files. stray, when set, gets every other file,
// by its path below the store root.
func (v *verifier) branchFiles(kind, suffix string, visit func(path, project, branch string) error, stray func(rel string)) error {
	root := filepath.Join(v.s.Root, ".store", kind)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil // removed meanwhile, or no such folder yet
		}
		if err != nil {
			return err
		}
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name, hasSuffix := strings.CutSuffix(filepath.ToSlash(rel), suffix)
		project, branch, found := strings.Cut(name, "/_b/")
		if !hasSuffix || !found || validate.ProjectID(project) != nil || validate.BranchName(branch) != nil {
			if stray != nil {
				stray(".store/" + kind + "/" + filepath.ToSlash(rel))
			}
			return nil
		}
		return visit(path, project, branch)
	})
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var cliErr *clierr.Error
	if errors.As(err, &cliErr) || errors.Is(err, context.Canceled) {
		return err
	}
	return storeIOError("walk "+kind, root, err)
}

func (v *verifier) mergeStates(ctx context.Context, live map[string]string, _ map[string]bool) error {
	type stale struct{ project, branch, detail string }
	var found []stale
	err := v.branchFiles("merges", stateSuffix, func(path, project, branch string) error {
		branch = v.branchCase(live, path, project, branch, stateSuffix)
		head, ok := live[project+"@"+branch]
		if !ok {
			found = append(found, stale{project, branch, "merge state for a branch that does not exist"})
			return nil
		}
		state, err := v.s.readMergeState(project, branch)
		if err != nil {
			found = append(found, stale{project, branch, "merge state file can't be read"})
			return nil
		}
		if state == nil || state.Base == head {
			return nil
		}
		commit, err := v.s.Executor().ReadCommit(ctx, head)
		if err != nil {
			return err
		}
		if len(commit.Parents) == 2 && commit.Parents[0] == state.Base && commit.Parents[1] == state.FromCommit {
			return nil // committed; the next command on the branch removes it
		}
		found = append(found, stale{project, branch, fmt.Sprintf("head %s is neither the merge base %s nor its merge commit", short(head), short(state.Base))})
		return nil
	}, v.unknownFile)
	if err != nil || len(found) == 0 {
		return err
	}
	now, err := v.recheck(ctx)
	if err != nil {
		return err
	}
	for _, f := range found {
		if _, err := os.Lstat(v.s.MergeStatePath(f.project, f.branch)); err != nil {
			continue // finished or aborted meanwhile
		}
		if head, ok := now[f.project+"@"+f.branch]; ok && head != live[f.project+"@"+f.branch] {
			continue // the branch moved meanwhile; judge it on the next run
		}
		v.add(IssueStaleMergeState, branchLabel(f.project, f.branch), f.detail+"; abort with: clade restore "+f.project+branchArgs(f.branch)+" --rev HEAD --discard")
	}
	return nil
}

// branchRecords only looks for unknown files among the creation records.
func (v *verifier) branchRecords(context.Context, map[string]string, map[string]bool) error {
	return v.branchFiles("branch-created", stateSuffix, func(string, string, string) error { return nil }, v.unknownFile)
}

// unknownFile is a merge state or creation record that clade can't have
// written under this name. It is reported so that none is lost without a word.
func (v *verifier) unknownFile(rel string) {
	v.add(IssueUnknownFile, rel, "clade doesn't read this file; it may hold a merge in progress or the record of who created a branch. Look at it, then remove it")
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// indexes checks each live branch's index cache: signature, version and
// trailing checksum. A broken cache is rebuilt on next use, so it's a warning.
func (v *verifier) indexes(ctx context.Context, live map[string]string, _ map[string]bool) error {
	format, err := v.s.Executor().ObjectFormat(ctx)
	if err != nil {
		return err
	}
	return v.branchFiles("indexes", indexSuffix, func(path, project, branch string) error {
		branch = v.branchCase(live, path, project, branch, indexSuffix)
		if _, ok := live[project+"@"+branch]; !ok {
			return nil // a cache without a branch is harmless
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			v.add(IssueCorruptIndex, branchLabel(project, branch), "index cache can't be read")
			return nil
		}
		if problem := indexProblem(data, format); problem != "" {
			v.add(IssueCorruptIndex, branchLabel(project, branch), problem+"; it is rebuilt on next use")
		}
		return nil
	}, nil) // an index is only a cache: a stray one holds nothing
}

func indexProblem(data []byte, format string) string {
	size := sha1.Size
	if format == "sha256" {
		size = sha256.Size
	}
	if len(data) < 12+size || string(data[:4]) != "DIRC" {
		return "index cache has no index header"
	}
	if version := binary.BigEndian.Uint32(data[4:8]); version < 2 || version > 4 {
		return fmt.Sprintf("index cache has unknown version %d", version)
	}
	body, sum := data[:len(data)-size], data[len(data)-size:]
	if bytes.Equal(sum, make([]byte, size)) {
		return "" // index.skipHash
	}
	var want []byte
	if format == "sha256" {
		h := sha256.Sum256(body)
		want = h[:]
	} else {
		h := sha1.Sum(body)
		want = h[:]
	}
	if !bytes.Equal(sum, want) {
		return "index cache checksum does not match"
	}
	return ""
}

// snapshots checks the change feed's cursors: each .snap file must parse and
// match its name, and a delta must have its base and rebuild to its name. A
// bad one only costs its consumers a CURSOR_EXPIRED.
func (v *verifier) snapshots(ctx context.Context, _ map[string]string, _ map[string]bool) error {
	nodes, _, err := v.s.scanSnapshots(ctx)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		subject := ".store/changes/" + id + snapshotSuffix
		if !cursorPattern.MatchString(id) {
			v.add(IssueBadSnapshot, subject, "the name is not a 64-character cursor")
			continue
		}
		if _, err := v.s.loadSnapshot(id); err != nil {
			var bad *snapshotError
			if !errors.As(err, &bad) {
				return err
			}
			if bad.gone {
				if _, err := os.Stat(v.s.snapshotPath(id)); errors.Is(err, os.ErrNotExist) {
					continue // maintain removed the cursor during verification
				}
			}
			v.add(IssueBadSnapshot, subject, bad.msg+"; the cursor "+id+" will report CURSOR_EXPIRED")
		}
	}
	return nil
}

func (v *verifier) refLocks(context.Context, map[string]string, map[string]bool) error {
	dir := filepath.Join(v.s.GitDir, "reftable")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return storeIOError("read ref database", dir, err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue // removed meanwhile
		}
		if age := time.Since(info.ModTime()); age > staleLockAge {
			v.add(IssueStaleRefLock, ".store/repo.git/reftable/"+entry.Name(),
				fmt.Sprintf("left %s ago; if no git process is running, remove it", age.Round(time.Minute)))
		}
	}
	return nil
}
