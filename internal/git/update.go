package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// MergeBase returns a best common ancestor of two commits, or "" when they
// share no history.
func (e *Executor) MergeBase(ctx context.Context, a, b string) (string, error) {
	out, err := e.Run(ctx, []string{"merge-base", a, b}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
	if err != nil {
		return "", Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

// CommitsBetween lists the commits reachable from include and not from
// exclude, newest first, at most limit of them.
func (e *Executor) CommitsBetween(ctx context.Context, include, exclude string, limit int) ([]Commit, error) {
	out, err := e.Run(ctx, []string{"log", "--no-show-signature", "--format=" + commitFormat, "--max-count=" + strconv.Itoa(limit), include, "^" + exclude, "--"}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	return ParseCommits(out)
}

// TreeEdit sets one path of a tree to an entry, or removes it when Mode is "".
type TreeEdit struct {
	Path, Mode, SHA string
}

// EditTree returns tree with the edits applied. The executor must name a
// disposable IndexFile: it is overwritten, and the caller removes it.
func (e *Executor) EditTree(ctx context.Context, tree string, edits []TreeEdit) (string, error) {
	if len(edits) == 0 {
		return tree, nil
	}
	if _, err := e.Run(ctx, []string{"read-tree", tree}, RunOptions{}); err != nil {
		return "", Failure(err)
	}
	zero := strings.Repeat("0", len(tree))
	var input strings.Builder
	// Removals first, so a file replaced by a folder (or the reverse) is never
	// asked to coexist with its old self.
	for _, edit := range edits {
		if edit.Mode == "" {
			fmt.Fprintf(&input, "0 %s\t%s\x00", zero, edit.Path)
		}
	}
	for _, edit := range edits {
		if edit.Mode != "" {
			fmt.Fprintf(&input, "%s %s\t%s\x00", edit.Mode, edit.SHA, edit.Path)
		}
	}
	if _, err := e.Run(ctx, []string{"update-index", "-z", "--index-info"}, RunOptions{Stdin: strings.NewReader(input.String())}); err != nil {
		return "", Failure(err)
	}
	out, err := e.Run(ctx, []string{"write-tree"}, RunOptions{})
	if err != nil {
		return "", Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ChangedPaths lists the files that differ between two trees, sorted, with
// renames shown as a deletion and an addition.
func (e *Executor) ChangedPaths(ctx context.Context, from, to string) ([]string, error) {
	out, err := e.Run(ctx, []string{"--literal-pathspecs", "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--no-commit-id", from, to, "--"}, RunOptions{ReadOnly: true})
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
