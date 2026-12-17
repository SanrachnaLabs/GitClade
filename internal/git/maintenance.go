package git

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type ObjectStats struct {
	Loose, Packs int64
	// InPack counts packed objects; Loose + InPack is every object.
	InPack int64
	// Bytes is LooseBytes + PackBytes.
	Bytes, LooseBytes, PackBytes int64
}

func (e *Executor) ObjectStats(ctx context.Context) (ObjectStats, error) {
	out, err := e.Run(ctx, []string{"count-objects", "-v"}, RunOptions{ReadOnly: true})
	if err != nil {
		return ObjectStats{}, Failure(err)
	}
	values := map[string]int64{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			return ObjectStats{}, fmt.Errorf("invalid object statistics")
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 0 {
			return ObjectStats{}, fmt.Errorf("invalid object statistic %s", key)
		}
		values[key] = n
	}
	for _, key := range []string{"count", "in-pack", "packs", "size", "size-pack"} {
		if _, ok := values[key]; !ok {
			return ObjectStats{}, fmt.Errorf("missing object statistic %s", key)
		}
	}
	return ObjectStats{Loose: values["count"], InPack: values["in-pack"], Packs: values["packs"],
		LooseBytes: values["size"] * 1024, PackBytes: values["size-pack"] * 1024,
		Bytes: (values["size"] + values["size-pack"]) * 1024}, nil
}

func (e *Executor) Maintain(ctx context.Context, full bool) error {
	args := []string{"repack", "-d", "--geometric=2", "--write-midx"}
	if full {
		// Plain -a -d can drop young unreachable objects from existing packs
		// (including trees packed by geometric repack). Preserve their mtimes
		// in a cruft pack, expiring only objects beyond the two-week grace.
		args = []string{"repack", "-a", "-d", "-f", "--window=250", "--depth=50", "--cruft", "--cruft-expiration=2.weeks.ago"}
	}
	if _, err := e.Run(ctx, args, RunOptions{}); err != nil {
		return Failure(err)
	}
	if err := e.packRefs(ctx); err != nil {
		return err
	}
	_, err := e.Run(ctx, []string{"prune", "--expire=2.weeks.ago"}, RunOptions{})
	return Failure(err)
}

func (e *Executor) packRefs(ctx context.Context) error {
	// Reftable compaction in Git 2.45 attempts its internal locks without
	// waiting, even though ordinary ref transactions retry. Writers may also
	// be auto-compacting tables. Retry this specific benign contention rather
	// than taking any clade writer locks or hiding other git failures.
	deadline := time.Now().Add(30 * time.Second)
	backoff := 10 * time.Millisecond
	for {
		_, err := e.Run(ctx, []string{"pack-refs", "--all"}, RunOptions{})
		var commandErr *CommandError
		if !errors.As(err, &commandErr) || !reftableContention(commandErr) || !time.Now().Before(deadline) {
			return Failure(err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < 250*time.Millisecond {
			backoff *= 2
			if backoff > 250*time.Millisecond {
				backoff = 250 * time.Millisecond
			}
		}
	}
}

func reftableContention(err *CommandError) bool {
	// pack-refs reports compaction errors as exit 255 with diagnostics, but
	// returns stack-clean errors directly, without diagnostics. Git's reftable
	// error codes -5 (locked) and -12 (outdated snapshot) become 251 and 244 at
	// the process boundary. Both are safe to retry with a fresh table snapshot.
	return err.ExitCode == 251 || err.ExitCode == 244 ||
		strings.Contains(err.Stderr, "error: unable to compact stack: data is locked") ||
		strings.Contains(err.Stderr, "error: unable to compact stack: outdated reftable stack") ||
		// Newer Git words the outdated-snapshot error this way.
		strings.Contains(err.Stderr, "error: unable to compact stack: data concurrently modified")
}
