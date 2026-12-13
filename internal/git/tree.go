package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

type TreeEntry struct {
	Path, Mode, Type, SHA string
	Size                  int64 // Trees have size zero; display them as "-".
}

// TreeEntries takes a resolved commit/tree ID and an optional literal path.
// Full paths are relative to that tree, regardless of the process directory.
func (e *Executor) TreeEntries(ctx context.Context, tree, path string, recursive bool) ([]TreeEntry, error) {
	args := []string{"--literal-pathspecs", "ls-tree", "--full-tree", "-z", "-l"}
	if recursive {
		args = append(args, "-r")
	}
	args = append(args, tree, "--")
	if path != "" {
		args = append(args, path)
	}
	out, err := e.Run(ctx, args, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	return parseTreeEntries(out)
}

func parseTreeEntries(data []byte) ([]TreeEntry, error) {
	records, err := nulFields(data)
	if err != nil {
		return nil, err
	}
	entries := make([]TreeEntry, 0, len(records))
	for _, record := range records {
		header, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 || path == "" {
			return nil, fmt.Errorf("invalid ls-tree record")
		}
		entry := TreeEntry{Path: path, Mode: fields[0], Type: fields[1], SHA: fields[2]}
		if entry.Type == "tree" && entry.Mode == "040000" && fields[3] == "-" {
			entries = append(entries, entry)
			continue
		}
		if entry.Type != "blob" || (entry.Mode != "100644" && entry.Mode != "100755" && entry.Mode != "120000") {
			return nil, fmt.Errorf("unexpected ls-tree entry type")
		}
		entry.Size, err = strconv.ParseInt(fields[3], 10, 64)
		if err != nil || entry.Size < 0 {
			return nil, fmt.Errorf("invalid ls-tree size")
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Blob reads by object ID obtained from ls-tree, never by revision:path syntax.
func (e *Executor) Blob(ctx context.Context, oid string) ([]byte, error) {
	out, err := e.Run(ctx, []string{"cat-file", "blob", oid}, RunOptions{ReadOnly: true})
	return out, Failure(err)
}

// EmptyTree computes the object-format-specific empty tree without writing it.
func (e *Executor) EmptyTree(ctx context.Context) (string, error) {
	out, err := e.Run(ctx, []string{"hash-object", "-t", "tree", "--stdin"}, RunOptions{ReadOnly: true})
	if err != nil {
		return "", Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

// AddedPaths lists the files that exist in tree to but not in tree from.
func (e *Executor) AddedPaths(ctx context.Context, from, to string) ([]string, error) {
	out, err := e.Run(ctx, []string{"--literal-pathspecs", "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--no-commit-id", "--diff-filter=A", from, to, "--"}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var paths []string
	for _, path := range strings.Split(string(out), "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths, nil
}
