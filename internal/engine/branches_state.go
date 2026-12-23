package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// selectBranch validates -b, where "" means main.
// MergeSubject is the default message of a merge commit.
func MergeSubject(from, into string) string {
	return "Merge " + from + " into " + into
}

func selectBranch(branch string) (string, error) {
	if branch == "" {
		return MainBranch, nil
	}
	if err := validate.BranchName(branch); err != nil {
		return "", err
	}
	return branch, nil
}

// branchArgs renders "-b <branch>" for hints, or nothing for main, so hints
// stay exactly copy-pasteable.
// branchFlag is branchArgs as arguments: nil for main.
func branchFlag(branch string) []string {
	if branch == "" || branch == MainBranch {
		return nil
	}
	return []string{"-b", branch}
}

// branchCommand is the hint "<label>clade <verb> <project> [-b <branch>] <rest>".
func branchCommand(label, verb, project, branch string, rest ...string) clierr.Hint {
	args := append(append([]string{verb, project}, branchFlag(branch)...), rest...)
	return clierr.Command(label, args...)
}

func branchArgs(branch string) string {
	if branch == "" || branch == MainBranch {
		return ""
	}
	return " -b " + branch
}

// branchLabel names a project branch in messages: the project alone for main.
func branchLabel(project, branch string) string {
	if branch == MainBranch {
		return project
	}
	return project + "@" + branch
}

// workspaceLocks are the locks of a command that changes a branch or its
// workspace, or takes a snapshot of it. Every such command then reads the
// branch's head under them, which refuseSharedFolder checks.
func (s *Store) workspaceLocks(ctx context.Context, opts Options, project, branch string) (*lock.Group, error) {
	locks, err := lock.AcquireAll(ctx, opts.LockTimeout,
		lock.Request{Path: s.ProjectLockPath(project), Mode: lock.Shared},
		lock.Request{Path: s.branchLockPath(project, branch), Mode: lock.Exclusive})
	if err != nil {
		return nil, err
	}
	refuseSharedFolder(locks, project, branch)
	return locks, nil
}

// refuseSharedFolder makes reading the branch's head under locks fail while
// another branch of the project differs from it only in capitals. macOS keeps
// one folder, index and merge state for both, so a command on one would read
// or change the other's files. clade never makes such a pair, plain git can.
// The rule is the same on Linux, so that a store can move.
func refuseSharedFolder(locks *lock.Group, project, branch string) {
	locks.Mark(func(ctx context.Context) context.Context {
		return git.CheckBranchHead(ctx, project, branch, func(names []string) error {
			sort.Strings(names) // name the same one every time
			for _, other := range names {
				// git has no branch that is also a group, so a clash is capitals.
				if other != branch && branchNameClash(project, branch, other) != nil {
					return &clierr.Error{Code: clierr.BranchNameConflict,
						Message: "branch " + branch + " of project " + project + " can't be used while branch " + other +
							" is there: the names differ only in capitals, and macOS puts both in one folder",
						Hints: []clierr.Hint{clierr.Command("It says how to rename one: ", "verify")}}
				}
			}
			return nil
		})
	})
}

// heads snapshots every live branch head of a project, for revision lookups.
func (s *Store) heads(ctx context.Context, project, current string) (git.Heads, error) {
	branches, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return git.Heads{}, err
	}
	heads := git.Heads{Current: current, Branches: map[string]string{}}
	for _, branch := range branches {
		heads.Branches[branch.Name] = branch.Head
	}
	return heads, nil
}

func (s *Store) resolve(ctx context.Context, project, head, revision string) (string, error) {
	heads, err := s.heads(ctx, project, head)
	if err != nil {
		return "", err
	}
	return s.Executor().ResolveRevision(ctx, project, heads, revision)
}

// requireWorkspace checks the path without following workspace or ancestor
// symlinks, as create does. Never stage content outside the project's folder.
func (s *Store) requireWorkspace(project, branch string) error {
	path := s.Root
	for _, part := range strings.Split(s.workspaceRel(project, branch), "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || (err == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0) {
			return &clierr.Error{Code: clierr.WorkspaceMissing, Message: "workspace is missing for " + branchLabel(project, branch),
				Hints: []clierr.Hint{branchCommand("", "restore", project, branch, "--rev", "HEAD", "--discard")}}
		}
		if err != nil {
			return storeIOError("inspect workspace", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return contentError(clierr.SymlinkNotAllowed, "workspace path contains a symlink", []string{path}, "Replace the symlink with a directory.")
		}
	}
	return nil
}

// workspaceMissing only accepts absent directories. Existing non-directories
// and symlinks retain requireWorkspace's error rather than being overwritten.
func (s *Store) workspaceMissing(project, branch string) (bool, error) {
	err := s.requireWorkspace(project, branch)
	if err == nil {
		return false, nil
	}
	if clierr.From(err).Code == clierr.WorkspaceMissing {
		if _, statErr := os.Lstat(s.BranchWorkspace(project, branch)); errors.Is(statErr, os.ErrNotExist) {
			return true, nil
		}
	}
	return false, err
}

// MergeState is the merge-in-progress file (01 §6). An update (roadmap spec
// 21) is a merge whose Op is "update": From then names the upstream project
// (with @branch unless main) and Source says where the commit came from.
type MergeState struct {
	From       string          `json:"from"`
	FromCommit string          `json:"fromCommit"`
	Base       string          `json:"base"`
	Op         string          `json:"op,omitempty"`
	Source     *MergeSource    `json:"source,omitempty"`
	Conflicts  []MergeConflict `json:"conflicts"`
	// Incoming are the files the merge brought in that Base doesn't have.
	// Staging tracks them like the head's own files (01 §7).
	Incoming []string `json:"incoming,omitempty"`
	// FilesPending is set until the merge's files are in the workspace. If it
	// is still there afterwards, the command was killed: the files hold no
	// conflict markers, and a commit would record the merge without them.
	FilesPending bool   `json:"filesPending,omitempty"`
	StartedAt    string `json:"startedAt"`
	Actor        struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

// MergeSource is the project and branch an update merges from.
type MergeSource struct {
	Project string `json:"project"`
	Branch  string `json:"branch"`
}

// opUpdate is the merge state op, and commit op, of an update.
const opUpdate = "update"

// IsUpdate reports whether the merge in progress is an update from the
// project's upstream.
func (m MergeState) IsUpdate() bool { return m.Op == opUpdate }

// Display names what is being merged: the branch, or "update from <upstream>".
func (m MergeState) Display() string {
	if m.IsUpdate() {
		return "update from " + m.From
	}
	return m.From
}

// CommitSubject is the message the hints suggest for finishing the merge.
func (m MergeState) CommitSubject(into string) string {
	if m.IsUpdate() {
		return UpdateSubject(m.From)
	}
	return MergeSubject(m.From, into)
}

type MergeConflict struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

func (s *Store) readMergeState(project, branch string) (*MergeState, error) {
	path := s.MergeStatePath(project, branch)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, storeIOError("read merge state", path, err)
	}
	var state MergeState
	if err := json.Unmarshal(data, &state); err != nil || state.From == "" || state.FromCommit == "" || state.Base == "" || !state.validOp() {
		return nil, &clierr.Error{Code: clierr.Internal, Message: "merge state file is corrupt: " + path,
			Hints: []clierr.Hint{branchCommand("Abort the merge: ", "restore", project, branch, "--rev", "HEAD", "--discard")}, Cause: err}
	}
	return &state, nil
}

// validOp checks the optional update fields: an update names its source.
func (m MergeState) validOp() bool {
	switch m.Op {
	case "":
		return m.Source == nil
	case opUpdate:
		return m.Source != nil && validate.ProjectID(m.Source.Project) == nil && validate.BranchName(m.Source.Branch) == nil
	}
	return false
}

// loadMergeState runs after taking the branch lock (04 §6). A state file whose
// merge was already committed (head parents are exactly [base, fromCommit])
// is removed. Any other mismatch can't be trusted: strict callers fail with
// INTERNAL, while restore (lenient) still returns it so it can be discarded.
func (s *Store) loadMergeState(ctx context.Context, project, branch, head string, lenient bool) (*MergeState, error) {
	state, err := s.readMergeState(project, branch)
	if err != nil {
		if lenient && clierr.From(err).Code == clierr.Internal {
			return &MergeState{From: "(unknown)"}, nil
		}
		return nil, err
	}
	if state == nil || state.Base == head {
		return state, nil
	}
	commit, err := s.Executor().ReadCommit(ctx, head)
	if err != nil {
		return nil, err
	}
	if len(commit.Parents) == 2 && commit.Parents[0] == state.Base && commit.Parents[1] == state.FromCommit {
		if err := s.removeMergeState(project, branch); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if lenient {
		return state, nil
	}
	return nil, &clierr.Error{Code: clierr.Internal, Message: "merge state for " + branchLabel(project, branch) + " does not match its head",
		Details: []string{"merge base: " + state.Base, "head: " + head},
		Data:    map[string]any{"merge_base": state.Base, "head": head},
		Hints:   []clierr.Hint{branchCommand("Abort the merge: ", "restore", project, branch, "--rev", "HEAD", "--discard")}}
}

// writeMergeState is atomic: temp file, fsync, rename.
func (s *Store) writeMergeState(project, branch string, state MergeState) error {
	return writeJSONFile(s.MergeStatePath(project, branch), state, "merge state")
}

// writeJSONFile replaces path atomically: temp file, fsync, rename.
func writeJSONFile(path string, value any, label string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return storeIOError("create "+label+" directory", path, err)
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return storeIOError("write "+label, path, err)
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		return storeIOError("write "+label, path, err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return storeIOError("sync "+label, path, err)
	}
	if err := file.Close(); err != nil {
		return storeIOError("write "+label, path, err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return storeIOError("install "+label, path, err)
	}
	return nil
}

// BranchCreation records who created a branch, from what, and why
// (--meta). It lives beside the ref, so names stay free of such details.
type BranchCreation struct {
	CreatedAt  time.Time    `json:"createdAt"`
	Actor      string       `json:"actor"`
	Session    string       `json:"session,omitempty"`
	From       string       `json:"from"`
	FromCommit string       `json:"fromCommit"`
	Meta       []BranchMeta `json:"meta,omitempty"`
	// Push is set when a push made the branch and brought commits the store
	// didn't have.
	Push *CreationPush `json:"push,omitempty"`
}

// CreationPush says which commits came with the push that made a branch: those
// reachable from FromCommit and from none of BuiltOn. History doesn't change,
// so log can name Actor for exactly these at any later time.
type CreationPush struct {
	BuiltOn []string `json:"builtOn,omitempty"`
}

// maxPushBoundary is the most commits BuiltOn keeps. A push that builds on
// more gets no CreationPush: log then names nobody rather than guess.
const maxPushBoundary = 100

type BranchMeta struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// readBranchCreation returns nil when there is no record (main, or a branch
// created before records existed).
func (s *Store) readBranchCreation(project, branch string) (*BranchCreation, error) {
	data, err := os.ReadFile(s.BranchCreationPath(project, branch))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record BranchCreation
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	return &record, nil
}

func (s *Store) removeMergeState(project, branch string) error {
	path := s.MergeStatePath(project, branch)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return storeIOError("remove merge state", path, err)
	}
	return nil
}

func newMergeState(opts Options, from, fromCommit, base string, conflicts []git.Conflict) MergeState {
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	state := MergeState{From: from, FromCommit: fromCommit, Base: base, StartedAt: now.UTC().Format(time.RFC3339)}
	state.Actor.Kind, state.Actor.ID = opts.Actor.Kind, opts.Actor.ID
	for _, conflict := range conflicts {
		state.Conflicts = append(state.Conflicts, MergeConflict{Path: conflict.Path, Kind: conflict.Kind})
	}
	return state
}

// unresolvedFiles lists conflicted files that still contain a conflict marker
// line. Missing files (a deleted modify/delete side) count as resolved.
func (s *Store) unresolvedFiles(project, branch string, state *MergeState) ([]string, error) {
	var unresolved []string
	root := s.BranchWorkspace(project, branch)
	for _, conflict := range state.Conflicts {
		path := filepath.Join(root, filepath.FromSlash(conflict.Path))
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || (err == nil && !info.Mode().IsRegular()) {
			continue
		}
		if err != nil {
			return nil, storeIOError("inspect conflicted file", path, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, storeIOError("read conflicted file", path, err)
		}
		if hasConflictMarkers(data) {
			unresolved = append(unresolved, conflict.Path)
		}
	}
	return unresolved, nil
}

// hasConflictMarkers looks for the labelled marker lines git writes:
// "<<<<<<< ", "||||||| " and ">>>>>>> ". A bare "=======" line is not checked
// on its own: it is common real content (a Markdown or reST heading
// underline), and every real conflict block also has the labelled lines.
func hasConflictMarkers(data []byte) bool {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), len(data)+1)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if strings.HasPrefix(line, "<<<<<<< ") || strings.HasPrefix(line, "||||||| ") ||
			strings.HasPrefix(line, ">>>>>>> ") {
			return true
		}
	}
	return false
}
