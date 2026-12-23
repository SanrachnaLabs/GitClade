package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type LogOptions struct {
	Branch, Revision, Path, Cursor string
	Limit                          int
	Stat                           bool
}

type LogEntry struct {
	Commit  git.Commit
	Summary ChangeSummary
	// PushedBy is the actor of the push that brought a pushed commit (one
	// without a Clade-Op) into the branch, when the branch's reflog still has
	// it. Roadmap spec 30.
	PushedBy string
}

type LogPage struct {
	Entries    []LogEntry
	NextCursor string
}

func (s *Store) committedRevision(ctx context.Context, project, branch, revision string) (string, error) {
	branch, err := selectBranch(branch)
	if err != nil {
		return "", err
	}
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return "", err
	}
	return s.resolve(ctx, project, head, revision)
}

func encodeCursor(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func decodeCursor(value string) (string, error) {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || encodeCursor(string(decoded)) != value || len(decoded) == 0 {
		return "", &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid continuation cursor"}
	}
	return string(decoded), nil
}

func (s *Store) Log(ctx context.Context, project string, input LogOptions) (LogPage, error) {
	if err := validate.ProjectID(project); err != nil {
		return LogPage{}, err
	}
	if err := validate.WorkspacePath(input.Path, true); err != nil {
		return LogPage{}, err
	}
	if input.Limit < 1 || input.Limit > 200 {
		return LogPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "log limit must be in 1..200"}
	}
	branch, err := selectBranch(input.Branch)
	if err != nil {
		return LogPage{}, err
	}
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return LogPage{}, err
	}
	heads, err := s.heads(ctx, project, head)
	if err != nil {
		return LogPage{}, err
	}
	start, err := s.Executor().ResolveRevision(ctx, project, heads, input.Revision)
	if err != nil {
		return LogPage{}, err
	}
	if input.Cursor != "" {
		cursor, err := decodeCursor(input.Cursor)
		if err != nil {
			return LogPage{}, err
		}
		rev, parseErr := git.ParseRevision(cursor, false)
		if parseErr != nil || rev.Kind != git.RevisionHex || len(cursor) != 40 {
			return LogPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid log cursor"}
		}
		start, err = s.Executor().ResolveRevision(ctx, project, heads, cursor)
		if err != nil {
			var classified *clierr.Error
			if errors.As(err, &classified) && classified.Code == clierr.RevisionNotFound {
				return LogPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "log cursor is not reachable in project " + project}
			}
			return LogPage{}, err
		}
	}
	commits, err := s.Executor().History(ctx, start, input.Path, input.Limit+1)
	if err != nil {
		return LogPage{}, err
	}
	page := LogPage{}
	if len(commits) > input.Limit {
		page.NextCursor = encodeCursor(commits[input.Limit].SHA)
		commits = commits[:input.Limit]
	}
	for _, commit := range commits {
		entry := LogEntry{Commit: commit}
		if input.Stat {
			parent := ""
			if len(commit.Parents) > 0 {
				parent = commit.Parents[0]
			} else {
				parent, err = s.Executor().EmptyTree(ctx)
				if err != nil {
					return LogPage{}, err
				}
			}
			entry.Summary, err = s.CompareTrees(ctx, parent, commit.SHA)
			if err != nil {
				return LogPage{}, err
			}
		}
		page.Entries = append(page.Entries, entry)
	}
	if err := s.attributePushes(ctx, project, branch, page.Entries); err != nil {
		return LogPage{}, err
	}
	return page, nil
}

// attributePushes sets PushedBy on the entries of commits that came through
// git (no Clade-Op): the branch's reflog says which push moved the branch over
// each of them. Without a reflog entry, nothing is claimed. The commits that
// came with the push that made the branch are in its creation record instead.
//
// Every reflog entry counts, and git runs once for all of them: it lists the
// parents, and the walk here goes through the entries oldest first, giving each
// the commits that no earlier one had reached.
func (s *Store) attributePushes(ctx context.Context, project, branch string, entries []LogEntry) error {
	want := map[string]int{}
	for i, entry := range entries {
		if entry.Commit.Op == "" {
			want[entry.Commit.SHA] = i
		}
	}
	if len(want) > 0 && branch != MainBranch {
		if err := s.attributeCreation(ctx, project, branch, entries, want); err != nil {
			return err
		}
	}
	if len(want) == 0 {
		return nil
	}
	ref := s.BranchRef(project, branch)
	reflogs, err := s.Executor().Reflogs(ctx, []string{ref})
	if err != nil {
		return err
	}
	log := reflogs[ref]
	var tips strings.Builder
	pushed := false
	for _, entry := range log {
		tips.WriteString(entry.SHA + "\n")
		pushed = pushed || strings.HasPrefix(entry.Message, "clade "+opReceive+" ")
	}
	if !pushed {
		return nil
	}
	// A reflog entry may name a commit that no longer exists.
	out, err := s.Executor().Run(ctx, []string{"rev-list", "--parents", "--ignore-missing", "--stdin"},
		git.RunOptions{ReadOnly: true, Stdin: strings.NewReader(tips.String())})
	if err != nil {
		return git.Failure(err)
	}
	// Each commit's parents; a commit leaves the map once it is reached.
	parents := map[string][]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			parents[fields[0]] = fields[1:]
		}
	}
	var queue []string
	for i := 0; i < len(log) && len(want) > 0; i++ {
		pusher, ok := strings.CutPrefix(log[i].Message, "clade "+opReceive+" ")
		// The first entry made the branch: it brought nothing new to it.
		claims := ok && i > 0
		for queue = append(queue[:0], log[i].SHA); len(queue) > 0; {
			sha := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			above, fresh := parents[sha]
			if !fresh {
				continue
			}
			delete(parents, sha)
			queue = append(queue, above...)
			if index, wanted := want[sha]; wanted {
				if claims {
					entries[index].PushedBy = pusher
				}
				delete(want, sha)
			}
		}
	}
	return nil
}

// attributeCreation names the pusher of the commits that came with the push
// that made the branch, and takes them out of want. The reflog doesn't say
// which commits were new then, and a restored branch has lost it; the creation
// record says both and stays. An unreadable record, or one without them,
// claims nothing.
func (s *Store) attributeCreation(ctx context.Context, project, branch string, entries []LogEntry, want map[string]int) error {
	record, err := s.readBranchCreation(project, branch)
	if err != nil || record == nil || record.Push == nil {
		return nil
	}
	var revisions strings.Builder
	for i, sha := range append([]string{record.FromCommit}, record.Push.BuiltOn...) {
		// These are read by git, which takes options there too.
		if !hexSHA.MatchString(sha) {
			return nil
		}
		if i > 0 {
			revisions.WriteString("^")
		}
		revisions.WriteString(sha + "\n")
	}
	// Nothing is listed when FromCommit is gone; BuiltOn are its ancestors.
	out, err := s.Executor().Run(ctx, []string{"rev-list", "--ignore-missing", "--stdin"},
		git.RunOptions{ReadOnly: true, Stdin: strings.NewReader(revisions.String())})
	if err != nil {
		return git.Failure(err)
	}
	for _, sha := range strings.Fields(string(out)) {
		if index, wanted := want[sha]; wanted {
			entries[index].PushedBy = record.Actor
			delete(want, sha)
		}
	}
	return nil
}

type DiffOptions struct {
	Branch   string
	From, To string
	Paths    []string
	Patch    bool
	Context  int
	MaxBytes int64
}

type DiffResult struct {
	From, To string
	Summary  ChangeSummary
	Patch    []byte
	Omitted  []string
}

func (s *Store) Diff(ctx context.Context, opts Options, project string, input DiffOptions) (DiffResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return DiffResult{}, err
	}
	branch, err := selectBranch(input.Branch)
	if err != nil {
		return DiffResult{}, err
	}
	if input.Context < 0 || input.Context > 20 || input.MaxBytes < 1024 || input.MaxBytes > 1048576 {
		return DiffResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "diff context must be in 0..20 and max-bytes in 1024..1048576"}
	}
	if len(input.Paths) > 100 {
		return DiffResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "diff accepts at most 100 paths"}
	}
	rootPath := false
	for _, path := range input.Paths {
		if err := validate.WorkspacePath(path, true); err != nil {
			return DiffResult{}, err
		}
		rootPath = rootPath || path == ""
	}
	if rootPath {
		input.Paths = nil
	}
	if input.From == "WORKSPACE" {
		return DiffResult{}, &clierr.Error{Code: clierr.InvalidRevision, Message: "WORKSPACE is only allowed for --to; --from must be a committed revision"}
	}
	// Validate both revisions before taking a lock or staging the workspace.
	if _, err := git.ParseRevision(input.From, false); err != nil {
		return DiffResult{}, err
	}
	if _, err := git.ParseRevision(input.To, true); err != nil {
		return DiffResult{}, err
	}
	if input.To == "WORKSPACE" {
		locks, err := s.workspaceLocks(ctx, opts, project, branch)
		if err != nil {
			return DiffResult{}, err
		}
		defer locks.Release()
		ctx = locks.Context(ctx)
	}
	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return DiffResult{}, err
	}
	heads, err := s.heads(ctx, project, head)
	if err != nil {
		return DiffResult{}, err
	}
	from, err := s.Executor().ResolveRevision(ctx, project, heads, input.From)
	if err != nil {
		return DiffResult{}, err
	}
	var to string
	if input.To == "WORKSPACE" {
		if err := s.requireWorkspace(project, branch); err != nil {
			return DiffResult{}, err
		}
		to, err = s.stage(ctx, project, branch, head)
	} else {
		to, err = s.Executor().ResolveRevision(ctx, project, heads, input.To)
	}
	if err != nil {
		return DiffResult{}, err
	}
	result := DiffResult{From: from, To: to}
	if input.To == "WORKSPACE" {
		result.To = "WORKSPACE"
	}
	result.Summary, err = s.CompareTrees(ctx, from, to, input.Paths...)
	if err != nil {
		return DiffResult{}, err
	}
	if input.Patch {
		patches, err := s.Executor().TreePatches(ctx, from, to, input.Paths, input.Context, result.Summary.Changes)
		if err != nil {
			return DiffResult{}, err
		}
		for i, patch := range patches {
			if int64(len(result.Patch))+int64(len(patch)) > input.MaxBytes {
				result.Omitted = append(result.Omitted, result.Summary.Changes[i].Path)
			} else {
				result.Patch = append(result.Patch, patch...)
			}
		}
	}
	return result, nil
}
