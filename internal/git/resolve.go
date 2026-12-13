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

// ResolveRevision takes an immutable head snapshot; no source workspace or
// lock is needed. All candidates are commits reachable from that snapshot.
func (e *Executor) ResolveRevision(ctx context.Context, project, head, value string) (string, error) {
	rev, err := ParseRevision(value, false)
	if err != nil {
		return "", err
	}
	var candidates []string
	switch rev.Kind {
	case RevisionHead:
		candidates = []string{head}
	case RevisionAncestor:
		out, err := e.Run(ctx, []string{"rev-parse", "--verify", "--quiet", head + "~" + strconv.Itoa(rev.N)}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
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
	return e.resolveCandidates(ctx, project, head, value, candidates)
}

// Kept separate so ambiguity filtering can be exercised with real objects
// without needing to generate a seven-hex collision in every test run.
func (e *Executor) resolveCandidates(ctx context.Context, project, head, value string, candidates []string) (string, error) {
	reachable, err := e.reachableCandidates(ctx, head, candidates)
	if err != nil {
		return "", err
	}
	switch len(reachable) {
	case 0:
		return "", &clierr.Error{Code: clierr.RevisionNotFound, Message: fmt.Sprintf("revision %q is not reachable in project %s", value, project), Hints: []string{"clade log " + project}}
	case 1:
		return reachable[0], nil
	default:
		return "", &clierr.Error{Code: clierr.AmbiguousRevision, Message: fmt.Sprintf("revision %q matches several commits in project %s", value, project), Details: reachable, Hints: []string{"Use more characters of the SHA."}}
	}
}

func (e *Executor) reachableCandidates(ctx context.Context, head string, candidates []string) ([]string, error) {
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
		_, err = e.Run(ctx, []string{"merge-base", "--is-ancestor", sha, head}, RunOptions{ReadOnly: true})
		var commandErr *CommandError
		if errors.As(err, &commandErr) && commandErr.ExitCode == 1 {
			continue
		}
		if err != nil {
			return nil, Failure(err)
		}
		reachable = append(reachable, sha)
	}
	sort.Strings(reachable)
	return reachable, nil
}
