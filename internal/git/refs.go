package git

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// Every ref update goes through writeRefs: it is the commit point of a write
// (04 §6), so the caller has to know for sure whether it happened.

// ErrRefStateUnknown is in the chain of a failed ref update whose refs
// couldn't be read back. It may or may not have happened, so the caller must
// not undo or delete anything.
var ErrRefStateUnknown = errors.New("the ref update may or may not have happened")

// refUpdateTimeout bounds one update-ref. It is above the 30 s git waits for
// the reftable lock (reftable.lockTimeout), so git gives up first.
const refUpdateTimeout = time.Minute

// refReadTimeout bounds reading the refs back after a failed update.
const refReadTimeout = 30 * time.Second

// refChange is one ref of an update: from Old to New, "" meaning no ref.
type refChange struct{ Ref, Old, New string }

// writeRefs runs one update-ref. It doesn't start when ctx is already done,
// and once started it isn't cancelled: killing it can leave the reftable lock
// behind, which blocks the whole store.
//
// When git reports a failure, the refs decide: with every ref at its new value
// it is a success. Otherwise err is git's, and current holds the values read.
// When they can't be read, err wraps ErrRefStateUnknown.
func (e *Executor) writeRefs(ctx context.Context, args []string, input string, changes []refChange) (current map[string]string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	update, cancel := context.WithTimeout(context.WithoutCancel(ctx), refUpdateTimeout)
	defer cancel()
	// Reftable serializes only its brief tables.list update. Git's 100 ms
	// default can expire under parallel commits to unrelated projects (with
	// fsync enabled); let Git wait up to 30 s.
	opts := RunOptions{ConfigOverrides: []string{"reftable.lockTimeout=30000"}}
	if input != "" {
		opts.Stdin = strings.NewReader(input)
	}
	_, err = e.Run(update, args, opts)
	if err == nil {
		return nil, nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		// Not an interrupt, so it mustn't read as one.
		err = &clierr.Error{Code: clierr.GitFailed, Message: "git did not finish the ref update within " + refUpdateTimeout.String()}
	}
	read, stop := context.WithTimeout(context.WithoutCancel(ctx), refReadTimeout)
	defer stop()
	current = make(map[string]string, len(changes))
	moved := true
	for _, change := range changes {
		value, readErr := e.refValue(read, change.Ref)
		if readErr != nil {
			return nil, refStateUnknown(Failure(err), readErr)
		}
		current[change.Ref] = value
		moved = moved && value == change.New
	}
	if moved {
		return nil, nil
	}
	return current, err
}

func refStateUnknown(update, read error) error {
	details := []string{"update: " + update.Error()}
	var failure *clierr.Error
	if errors.As(update, &failure) {
		details = append(details, failure.Details...)
	}
	// Only the text of the read's error: a timeout in the chain would turn
	// the whole answer into "interrupted".
	details = append(details, "reading the refs: "+read.Error())
	return &clierr.Error{Code: clierr.GitFailed, Final: true,
		Message: "the ref update failed, and clade can't read the refs to see whether it happened",
		Details: details,
		Hints:   []clierr.Hint{clierr.Command("Nothing was undone or deleted. Check the store first: ", "verify")},
		Cause:   ErrRefStateUnknown}
}
