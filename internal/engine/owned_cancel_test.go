package engine

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// errAfter is a context that only Err reports as cancelled, once set: git
// commands still run to the end, as one that is already done would.
type errAfter struct {
	context.Context
	cancelled *atomic.Bool
}

func (c errAfter) Err() error {
	if c.cancelled.Load() {
		return context.Canceled
	}
	return nil
}

// Matching a large .clade-own against a large push takes a while, so the loop
// stops for a request that is over.
func TestOwnedPathCheckStopsWhenCancelled(t *testing.T) {
	s := projectStore(t)
	ctx := context.Background()
	template := createProject(t, s, "apps/template", map[string]string{".clade-own": "brand.txt\n", "brand.txt": "one\n", "other.txt": "one\n"})
	if _, err := s.Fork(ctx, projectOptions(), template.Project, "apps/fork", ForkOptions{}); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(template.Workspace, "other.txt"), "two\n")
	upstream, err := s.Commit(ctx, projectOptions(), template.Project, CommitOptions{Message: "Change"})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := s.Update(ctx, projectOptions(), "apps/fork", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	commits := []git.PushedCommit{{SHA: merged.Head, Parents: []string{merged.Previous, upstream.Head}}}
	check := pushCheck{Project: "apps/fork", UpstreamHead: upstream.Head}
	cancelled := &atomic.Bool{}
	observed := git.WithInvocationObserver(errAfter{ctx, cancelled}, func(args []string) {
		for _, arg := range args {
			if arg == "diff-tree" { // the last git call before the paths are matched
				cancelled.Store(true)
			}
		}
	})
	_, err = s.checkUpstreamMerges(observed, s.Executor(), check, commits, map[string]bool{merged.Head: true})
	if !cancelled.Load() || !errors.Is(err, context.Canceled) {
		t.Fatalf("diff-tree seen %v, error = %v", cancelled.Load(), err)
	}
}
