package git

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// Heads is an immutable snapshot of a project's branch heads. Current is the
// head HEAD refers to (the branch selected with -b); Branches maps every live
// branch name, main included, to its head.
type Heads struct {
	Current  string
	Branches map[string]string
}

// ResolveRevision takes an immutable heads snapshot; no source workspace or
// lock is needed. A resolved commit must be reachable from at least one live
// branch head of the project (01 §4), so one project can't read another's.
func (e *Executor) ResolveRevision(ctx context.Context, project string, heads Heads, value string) (string, error) {
	rev, err := ParseRevision(value, false)
	if err != nil {
		return "", err
	}
	var candidates []string
	start := heads.Current
	switch rev.Kind {
	case RevisionHead:
		candidates = []string{heads.Current}
	case RevisionBranch:
		branchHead, ok := heads.Branches[rev.Branch]
		if !ok {
			return "", &clierr.Error{Code: clierr.BranchNotFound, Message: fmt.Sprintf("branch %s of project %s does not exist", rev.Branch, project),
				Hints: []clierr.Hint{clierr.Command("", "branch", "list", project)}}
		}
		start = branchHead
		if rev.N == 0 {
			candidates = []string{branchHead}
			break
		}
		fallthrough
	case RevisionAncestor:
		out, err := e.Run(ctx, []string{"rev-parse", "--verify", "--quiet", start + "~" + strconv.Itoa(rev.N)}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
		if err != nil {
			return "", Failure(err)
		}
		candidates = strings.Fields(string(out))
	case RevisionHex:
		out, err := e.Run(ctx, []string{"rev-parse", "--disambiguate=" + rev.Hex}, RunOptions{ReadOnly: true})
		if err != nil {
			return "", Failure(err)
		}
		candidates = strings.Fields(string(out))
	}
	return e.resolveCandidates(ctx, project, heads, value, candidates)
}

// Kept separate so ambiguity filtering can be exercised with real objects
// without needing to generate a seven-hex collision in every test run.
func (e *Executor) resolveCandidates(ctx context.Context, project string, heads Heads, value string, candidates []string) (string, error) {
	reachable, err := e.reachableCandidates(ctx, heads, candidates)
	if err != nil {
		return "", err
	}
	switch len(reachable) {
	case 0:
		return "", &clierr.Error{Code: clierr.RevisionNotFound, Message: fmt.Sprintf("revision %q is not reachable in project %s", value, project), Hints: []clierr.Hint{clierr.Command("", "log", project)}}
	case 1:
		return reachable[0], nil
	default:
		return "", &clierr.Error{Code: clierr.AmbiguousRevision, Message: fmt.Sprintf("revision %q matches several commits in project %s", value, project), Details: reachable, Data: map[string]any{"candidates": reachable}, Hints: []clierr.Hint{clierr.Say("Use more characters of the SHA.")}}
	}
}

// tips lists the branch heads, the selected branch first: almost every lookup
// is answered there. The rest are in branch-name order.
func (h Heads) tips() []string {
	tips := []string{h.Current}
	names := make([]string, 0, len(h.Branches))
	for name := range h.Branches {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if head := h.Branches[name]; head != h.Current {
			tips = append(tips, head)
		}
	}
	return tips
}

// ReachableInProject reports whether sha is a commit reachable from a live
// branch head of the project (01 §4). A commit that only exists in the shared
// object store, because another project or a deleted one holds it, is not.
func (e *Executor) ReachableInProject(ctx context.Context, heads Heads, sha string) (bool, error) {
	exists, err := e.HasCommit(ctx, sha)
	if err != nil || !exists {
		return false, err
	}
	return e.reachableFrom(ctx, sha, heads.tips())
}

func (e *Executor) reachableCandidates(ctx context.Context, heads Heads, candidates []string) ([]string, error) {
	tips := heads.tips()
	var reachable []string
	seen := map[string]bool{}
	for _, sha := range candidates {
		if seen[sha] {
			continue
		}
		seen[sha] = true
		typeOut, err := e.Run(ctx, []string{"cat-file", "-t", sha}, RunOptions{ReadOnly: true})
		if err != nil {
			return nil, Failure(err)
		}
		if strings.TrimSpace(string(typeOut)) != "commit" {
			continue
		}
		found, err := e.reachableFrom(ctx, sha, tips)
		if err != nil {
			return nil, err
		}
		if found {
			reachable = append(reachable, sha)
		}
	}
	sort.Strings(reachable)
	return reachable, nil
}

// reachableFrom reports whether sha is reachable from any of tips. The
// selected branch is checked alone first, since almost every lookup is
// answered there; the rest take one git call however many branches exist:
// `rev-list -1 sha --not tips...` prints nothing exactly when a tip reaches
// sha (then every ancestor of sha is excluded too).
func (e *Executor) reachableFrom(ctx context.Context, sha string, tips []string) (bool, error) {
	var rest []string
	for i, tip := range tips {
		if tip == "" {
			continue
		}
		if i == 0 {
			found, err := e.IsAncestor(ctx, sha, tip)
			if err != nil || found {
				return found, err
			}
			continue
		}
		rest = append(rest, tip)
	}
	if len(rest) == 0 {
		return false, nil
	}
	var input strings.Builder
	input.WriteString(sha + "\n--not\n")
	for _, tip := range rest {
		input.WriteString(tip + "\n")
	}
	out, err := e.Run(ctx, []string{"rev-list", "--max-count=1", "--stdin"}, RunOptions{ReadOnly: true, Stdin: strings.NewReader(input.String())})
	if err != nil {
		return false, Failure(err)
	}
	return len(strings.TrimSpace(string(out))) == 0, nil
}

// IsAncestor reports whether ancestor is reachable from descendant (a commit
// is its own ancestor).
func (e *Executor) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := e.Run(ctx, []string{"merge-base", "--is-ancestor", ancestor, descendant}, RunOptions{ReadOnly: true})
	var commandErr *CommandError
	if errors.As(err, &commandErr) && commandErr.ExitCode == 1 {
		return false, nil
	}
	if err != nil {
		return false, Failure(err)
	}
	return true, nil
}
