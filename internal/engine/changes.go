package engine

import (
	"context"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

type ChangeSummary struct {
	Changes              []git.FileChange
	Additions, Deletions int64
}

// CompareTrees takes resolved tree or commit IDs, and returns every changed
// path in lexical order with totals covering the entire comparison. Output
// limits belong to the caller and never affect these totals.
func (s *Store) CompareTrees(ctx context.Context, from, to string, paths ...string) (ChangeSummary, error) {
	changes, err := s.Executor().TreeChanges(ctx, from, to, paths...)
	if err != nil {
		return ChangeSummary{}, err
	}
	summary := ChangeSummary{Changes: changes}
	for _, change := range changes {
		summary.Additions += change.Additions
		summary.Deletions += change.Deletions
	}
	return summary, nil
}
