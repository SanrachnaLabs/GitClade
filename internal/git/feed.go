package git

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// FeedRef is one ref the change feed watches: a branch head under
// refs/heads/projects/ or a tombstone under refs/clade/deleted/ (01 §3).
type FeedRef struct{ Name, SHA string }

// FeedRefs lists every watched ref in one git process. The order is git's.
func (e *Executor) FeedRefs(ctx context.Context) ([]FeedRef, error) {
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/projects/", deletedRefPrefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var refs []FeedRef
	for _, line := range strings.Split(string(out), "\n") {
		name, sha, found := strings.Cut(line, " ")
		if found && name != "" && sha != "" {
			refs = append(refs, FeedRef{Name: name, SHA: sha})
		}
	}
	return refs, nil
}

// ReflogEntry is one reflog line: the value the ref got, when, and the
// message given to update-ref (empty when the writer gave none).
type ReflogEntry struct {
	Time    time.Time
	SHA     string
	Message string
}

// reflogChunk bounds how many refs one git process reads.
const reflogChunk = 200

// Reflogs reads the reflog of each named ref, oldest entry first. A ref
// without entries (or one that vanished meanwhile) maps to nothing. Refs
// must be full ref names from FeedRefs. The entries of one ref keep git's
// order within a combined walk, so a single process serves many refs.
func (e *Executor) Reflogs(ctx context.Context, refs []string) (map[string][]ReflogEntry, error) {
	result := map[string][]ReflogEntry{}
	for start := 0; start < len(refs); start += reflogChunk {
		chunk := refs[start:min(start+reflogChunk, len(refs))]
		entries, err := e.reflogWalk(ctx, chunk)
		var commandErr *CommandError
		if errors.As(err, &commandErr) && len(chunk) > 1 {
			// One ref may have vanished; find it by asking one at a time.
			entries = map[string][]ReflogEntry{}
			for _, ref := range chunk {
				one, oneErr := e.reflogWalk(ctx, []string{ref})
				if errors.As(oneErr, &commandErr) {
					continue
				}
				if oneErr != nil {
					return nil, oneErr
				}
				for name, list := range one {
					entries[name] = list
				}
			}
			err = nil
		} else if errors.As(err, &commandErr) {
			err = nil
		}
		if err != nil {
			return nil, err
		}
		for name, list := range entries {
			result[name] = list
		}
	}
	return result, nil
}

func (e *Executor) reflogWalk(ctx context.Context, refs []string) (map[string][]ReflogEntry, error) {
	args := append([]string{"log", "-g", "--date=unix", "--format=%gD%x1f%H%x1f%gs"}, refs...)
	out, err := e.Run(ctx, append(args, "--"), RunOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	result := map[string][]ReflogEntry{}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.SplitN(line, "\x1f", 3)
		if len(fields) != 3 {
			continue
		}
		at := strings.LastIndex(fields[0], "@{")
		if at < 0 || !strings.HasSuffix(fields[0], "}") {
			continue
		}
		unix, err := strconv.ParseInt(fields[0][at+2:len(fields[0])-1], 10, 64)
		if err != nil {
			continue
		}
		name := fields[0][:at]
		result[name] = append(result[name], ReflogEntry{Time: time.Unix(unix, 0).UTC(), SHA: fields[1], Message: fields[2]})
	}
	// git prints newest first; callers want the order things happened in.
	for _, list := range result {
		for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
			list[i], list[j] = list[j], list[i]
		}
	}
	return result, nil
}
