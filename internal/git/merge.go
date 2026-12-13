package git

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Conflict kinds reported by merge (02, `clade merge`).
const (
	ConflictContent       = "content"
	ConflictAddAdd        = "add_add"
	ConflictModifyDelete  = "modify_delete"
	ConflictFileDirectory = "file_directory"
	ConflictBinary        = "binary"
	ConflictOther         = "other"
)

type Conflict struct {
	Path, Kind, Message string
}

type MergeTreeResult struct {
	Tree      string
	Clean     bool
	Conflicts []Conflict
}

// MergeTree runs git's ort merge of theirs into ours without touching any
// workspace or index. A conflicted result still has a tree: conflicted files
// contain diff3-style markers. Rename detection stays on, as git defaults.
func (e *Executor) MergeTree(ctx context.Context, ours, theirs string) (MergeTreeResult, error) {
	out, err := e.Run(ctx, []string{"merge-tree", "--write-tree", "-z", "--name-only", "--messages", ours, theirs}, RunOptions{
		AllowedExitCodes: []int{1}, ConfigOverrides: []string{"merge.conflictStyle=diff3"},
	})
	if err != nil {
		return MergeTreeResult{}, Failure(err)
	}
	return parseMergeTree(out)
}

// parseMergeTree reads `merge-tree --write-tree -z --name-only --messages`:
// the tree, NUL, conflicted paths each followed by NUL, an empty field, then
// messages as <count> NUL <path>... NUL <type> NUL <text> NUL.
func parseMergeTree(data []byte) (MergeTreeResult, error) {
	fields := strings.Split(string(data), "\x00")
	if len(fields) < 2 || !revisionHex.MatchString(fields[0]) {
		return MergeTreeResult{}, fmt.Errorf("invalid merge-tree output")
	}
	result := MergeTreeResult{Tree: fields[0]}
	i := 1
	var paths []string
	seen := map[string]bool{}
	for ; i < len(fields) && fields[i] != ""; i++ {
		if !seen[fields[i]] {
			seen[fields[i]] = true
			paths = append(paths, fields[i])
		}
	}
	i++ // the empty field ending the conflicted-path section
	kinds := map[string]string{}
	messages := map[string]string{}
	for i < len(fields) && fields[i] != "" {
		count, err := strconv.Atoi(fields[i])
		if err != nil || count < 0 || i+count+2 >= len(fields) {
			return MergeTreeResult{}, fmt.Errorf("invalid merge-tree message record")
		}
		mentioned := fields[i+1 : i+1+count]
		kind := conflictKind(fields[i+1+count], fields[i+2+count])
		text := strings.TrimSpace(fields[i+2+count])
		i += count + 3
		if kind == "" {
			continue
		}
		for _, path := range mentioned {
			if rank(kind) > rank(kinds[path]) {
				kinds[path], messages[path] = kind, text
			}
		}
	}
	for _, path := range paths {
		kind := kinds[path]
		if kind == "" {
			kind = ConflictOther
		}
		result.Conflicts = append(result.Conflicts, Conflict{Path: path, Kind: kind, Message: messages[path]})
	}
	sort.Slice(result.Conflicts, func(a, b int) bool { return result.Conflicts[a].Path < result.Conflicts[b].Path })
	result.Clean = len(result.Conflicts) == 0
	return result, nil
}

// conflictKind maps git's stable conflict type strings. Informational
// messages such as "Auto-merging" give "".
func conflictKind(kind, text string) string {
	switch {
	case !strings.HasPrefix(kind, "CONFLICT"):
		return ""
	case kind == "CONFLICT (binary)":
		return ConflictBinary
	case kind == "CONFLICT (modify/delete)":
		return ConflictModifyDelete
	case kind == "CONFLICT (file/directory)":
		return ConflictFileDirectory
	case kind == "CONFLICT (contents)" && strings.Contains(text, "(add/add)"):
		return ConflictAddAdd
	case kind == "CONFLICT (contents)":
		return ConflictContent
	}
	return ConflictOther
}

// rank prefers the most specific kind when git reports several for one path
// (a binary file also gets a "contents" message).
func rank(kind string) int {
	switch kind {
	case "":
		return 0
	case ConflictOther:
		return 1
	case ConflictContent:
		return 2
	}
	return 3
}

// CreateBranchRef creates ref at head; it fails if ref already exists.
// Callers hold the project lock in shared mode, so the project can't be
// deleted meanwhile, and main may move freely.
func (e *Executor) CreateBranchRef(ctx context.Context, ref, head, actor string) error {
	input := "create " + ref + "\x00" + head + "\x00"
	_, err := e.Run(ctx, []string{"update-ref", "-m", "clade branch-create " + actor, "--stdin", "-z"}, RunOptions{
		Stdin: strings.NewReader(input), ConfigOverrides: []string{"reftable.lockTimeout=30000"},
	})
	return Failure(err)
}

// CountCommits counts commits reachable from include but not from exclude,
// stopping at limit+1 so callers can print "limit+" cheaply.
func (e *Executor) CountCommits(ctx context.Context, include, exclude string, limit int) (int, error) {
	out, err := e.Run(ctx, []string{"rev-list", "--count", "--max-count=" + strconv.Itoa(limit+1), include, "^" + exclude, "--"}, RunOptions{ReadOnly: true})
	if err != nil {
		return 0, Failure(err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}
