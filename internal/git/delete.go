package git

import (
	"context"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// DeleteProjectRefs atomically preserves the tombstone and removes main with
// an expected old value. All arguments are validated IDs or derived refs.
func (e *Executor) DeleteProjectRefs(ctx context.Context, main, deleted, tombstone, head, actor string) error {
	input := "create " + deleted + "\x00" + tombstone + "\x00delete " + main + "\x00" + head + "\x00"
	_, err := e.Run(ctx, []string{"update-ref", "-m", "clade delete " + actor, "--stdin", "-z"}, RunOptions{
		Stdin: strings.NewReader(input), ConfigOverrides: []string{"reftable.lockTimeout=30000"},
	})
	if err == nil {
		return nil
	}
	out, lookupErr := e.Run(ctx, []string{"rev-parse", "--verify", "--quiet", main}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
	if lookupErr == nil && strings.TrimSpace(string(out)) != head {
		return &clierr.Error{Code: clierr.HeadMoved, Message: "project head moved during delete", Retryable: true,
			Hints: []string{"Review the current head with clade info, then retry."}, Cause: err}
	}
	return Failure(err)
}
