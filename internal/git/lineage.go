package git

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FirstParentLog lists the first-parent chain from include down to, but not
// including, exclude (empty: down to the root), newest first, at most limit
// commits. ok is false when git can't walk it (an object is missing, for
// example): a lineage cache naming such a commit is simply invalid.
func (e *Executor) FirstParentLog(ctx context.Context, include, exclude string, limit int) (commits []Commit, ok bool, err error) {
	args := []string{"log", "--first-parent", "--no-show-signature", "--format=" + commitFormat, "--max-count=" + strconv.Itoa(limit), include}
	if exclude != "" {
		args = append(args, "^"+exclude)
	}
	out, err := e.Run(ctx, append(args, "--"), RunOptions{ReadOnly: true})
	var commandErr *CommandError
	if errors.As(err, &commandErr) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	commits, err = ParseCommits(out)
	return commits, err == nil, err
}

// FirstParentWithOp lists the first-parent commits from include down to (not
// including) exclude whose Clade-Op trailer is op. The --grep only narrows the
// walk's output; every result is checked against the parsed trailer.
func (e *Executor) FirstParentWithOp(ctx context.Context, include, exclude, op string) ([]Commit, error) {
	args := []string{"log", "--first-parent", "--no-show-signature", "--format=" + commitFormat, "--grep=^Clade-Op: " + op + "$", include}
	if exclude != "" {
		args = append(args, "^"+exclude)
	}
	out, err := e.Run(ctx, append(args, "--"), RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	commits, err := ParseCommits(out)
	if err != nil {
		return nil, err
	}
	var result []Commit
	for _, c := range commits {
		if c.Op == op {
			result = append(result, c)
		}
	}
	return result, nil
}

// refChunk bounds how many ref names one for-each-ref gets on its command line.
const refChunk = 400

// AheadBehind counts, for each named ref, the commits it has that base lacks
// (ahead) and the commits base has that it lacks (behind), in one git process
// per refChunk refs. Counts are exact; callers cap them. A ref that vanished
// is left out of the result.
func (e *Executor) AheadBehind(ctx context.Context, base string, refs []string) (map[string][2]int, error) {
	result := make(map[string][2]int, len(refs))
	for start := 0; start < len(refs); start += refChunk {
		chunk := refs[start:min(start+refChunk, len(refs))]
		args := append([]string{"for-each-ref", "--format=%(refname) %(ahead-behind:" + base + ")"}, chunk...)
		out, err := e.Run(ctx, args, RunOptions{ReadOnly: true})
		if err != nil {
			return nil, Failure(err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 {
				continue
			}
			ahead, err1 := strconv.Atoi(fields[1])
			behind, err2 := strconv.Atoi(fields[2])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("invalid ahead-behind record %q", line)
			}
			result[fields[0]] = [2]int{ahead, behind}
		}
	}
	return result, nil
}

// RefsContaining reports which of the named refs have rev in their history
// (rev is a commit; a commit contains itself), in one git process per
// refChunk refs.
func (e *Executor) RefsContaining(ctx context.Context, rev string, refs []string) (map[string]bool, error) {
	result := make(map[string]bool, len(refs))
	for start := 0; start < len(refs); start += refChunk {
		chunk := refs[start:min(start+refChunk, len(refs))]
		args := append([]string{"for-each-ref", "--contains=" + rev, "--format=%(refname)"}, chunk...)
		out, err := e.Run(ctx, args, RunOptions{ReadOnly: true})
		if err != nil {
			return nil, Failure(err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if line != "" {
				result[line] = true
			}
		}
	}
	return result, nil
}

// Tombstone is one deleted branch's tombstone ref (01 §3).
type Tombstone struct {
	Ref, SHA string
	Time     time.Time
}

// Tombstones lists every ref under refs/clade/deleted/ with the commit time
// of its tombstone, in one git process.
func (e *Executor) Tombstones(ctx context.Context) ([]Tombstone, error) {
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname) %(objectname) %(committerdate:unix)", deletedRefPrefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var result []Tombstone
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		unix, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid tombstone date: %w", err)
		}
		result = append(result, Tombstone{Ref: fields[0], SHA: fields[1], Time: time.Unix(unix, 0).UTC()})
	}
	return result, nil
}
