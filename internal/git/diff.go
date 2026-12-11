package git

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type FileChange struct {
	Path, Status         string
	Additions, Deletions int64
	Binary               bool
}

// TreeChanges compares resolved tree/commit object IDs. Renames are always
// represented as deletion and addition. Paths stay verbatim behind NULs.
func (e *Executor) TreeChanges(ctx context.Context, from, to string, paths ...string) ([]FileChange, error) {
	args := []string{"--literal-pathspecs", "diff-tree", "-r", "-z", "--no-renames", "--no-commit-id", "--no-ext-diff", "--no-textconv", "--raw", "--numstat", from, to, "--"}
	out, err := e.Run(ctx, append(args, paths...), RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	return parseCombinedTreeChanges(out)
}

func parseCombinedTreeChanges(data []byte) ([]FileChange, error) {
	fields, err := nulFields(data)
	if err != nil {
		return nil, err
	}
	// Raw headers and paths alternate, followed immediately by numstat
	// records. Consume paths with their headers even when they start with ':'.
	boundary, offset := 0, 0
	for boundary < len(fields) && strings.HasPrefix(fields[boundary], ":") {
		if boundary+1 == len(fields) {
			return nil, fmt.Errorf("incomplete combined raw diff")
		}
		offset += len(fields[boundary]) + len(fields[boundary+1]) + 2
		boundary += 2
	}
	return parseTreeChanges(data[:offset], data[offset:])
}

func parseTreeChanges(raw, numstat []byte) ([]FileChange, error) {
	rawFields, err := nulFields(raw)
	if err != nil || len(rawFields)%2 != 0 {
		return nil, fmt.Errorf("invalid raw diff records")
	}
	changes := make(map[string]FileChange, len(rawFields)/2)
	for i := 0; i < len(rawFields); i += 2 {
		fields := strings.Fields(rawFields[i])
		path := rawFields[i+1]
		if len(fields) != 5 || !strings.HasPrefix(fields[0], ":") || path == "" {
			return nil, fmt.Errorf("invalid raw diff record")
		}
		status := fields[4]
		switch status {
		case "A", "M", "D":
		case "T": // File type changes are modifications, like mode changes.
			status = "M"
		default:
			return nil, fmt.Errorf("unexpected diff status %q", status)
		}
		if _, exists := changes[path]; exists {
			return nil, fmt.Errorf("duplicate raw diff path")
		}
		changes[path] = FileChange{Path: path, Status: status}
	}
	statFields, err := nulFields(numstat)
	if err != nil || len(statFields) != len(changes) {
		return nil, fmt.Errorf("incomplete numstat records")
	}
	result := make([]FileChange, 0, len(changes))
	for _, record := range statFields {
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid numstat record")
		}
		change, exists := changes[fields[2]]
		if !exists {
			return nil, fmt.Errorf("numstat path absent from raw diff")
		}
		delete(changes, fields[2])
		if fields[0] == "-" && fields[1] == "-" {
			change.Binary = true
		} else {
			change.Additions, err = strconv.ParseInt(fields[0], 10, 64)
			if err != nil || change.Additions < 0 {
				return nil, fmt.Errorf("invalid addition count")
			}
			change.Deletions, err = strconv.ParseInt(fields[1], 10, 64)
			if err != nil || change.Deletions < 0 {
				return nil, fmt.Errorf("invalid deletion count")
			}
		}
		result = append(result, change)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, nil
}

func nulFields(data []byte) ([]string, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != 0 {
		return nil, fmt.Errorf("record missing NUL")
	}
	return strings.Split(string(data[:len(data)-1]), "\x00"), nil
}

// CommitTree accepts a resolved commit ID, never a caller-supplied revision.
func (e *Executor) CommitTree(ctx context.Context, sha string) (string, error) {
	out, err := e.Run(ctx, []string{"rev-parse", "--verify", sha + "^{tree}"}, RunOptions{ReadOnly: true})
	if err != nil {
		return "", Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}
