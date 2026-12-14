package git

import (
	"context"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// RefDeletion moves one branch head to its deleted ref: the deleted ref is
// created at Tombstone and Ref is deleted, checked against Head.
type RefDeletion struct {
	Ref, Deleted, Tombstone, Head string
}

// DeleteProjectRefs atomically preserves the tombstone and removes main with
// an expected old value. All arguments are validated IDs or derived refs.
func (e *Executor) DeleteProjectRefs(ctx context.Context, main, deleted, tombstone, head, actor string) error {
	return e.DeleteRefs(ctx, []RefDeletion{{Ref: main, Deleted: deleted, Tombstone: tombstone, Head: head}}, actor)
}

// DeleteRefs applies every deletion in one ref transaction: all or nothing.
func (e *Executor) DeleteRefs(ctx context.Context, deletions []RefDeletion, actor string) error {
	var input strings.Builder
	for _, d := range deletions {
		input.WriteString("create " + d.Deleted + "\x00" + d.Tombstone + "\x00delete " + d.Ref + "\x00" + d.Head + "\x00")
	}
	_, err := e.Run(ctx, []string{"update-ref", "-m", "clade delete " + actor, "--stdin", "-z"}, RunOptions{
		Stdin: strings.NewReader(input.String()), ConfigOverrides: []string{"reftable.lockTimeout=30000"},
	})
	if err == nil {
		return nil
	}
	for _, d := range deletions {
		out, lookupErr := e.Run(ctx, []string{"rev-parse", "--verify", "--quiet", d.Ref}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
		if lookupErr == nil && strings.TrimSpace(string(out)) != d.Head {
			return &clierr.Error{Code: clierr.HeadMoved, Message: "branch head moved during delete", Retryable: true,
				Hints: []clierr.Hint{clierr.Say("Review the current head with clade info, then retry.")}, Cause: err}
		}
	}
	return Failure(err)
}
