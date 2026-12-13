package engine

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func pathNotFound(project, path, revision string) error {
	return &clierr.Error{Code: clierr.PathNotFound, Message: fmt.Sprintf("path %q not found in project %s at %s", path, project, revision),
		Hints: []string{"clade ls " + project + " --rev " + revision}}
}

func (s *Store) treeEntry(ctx context.Context, project, sha, path, revision string) (git.TreeEntry, error) {
	entries, err := s.Executor().TreeEntries(ctx, sha, path, false)
	if err != nil {
		return git.TreeEntry{}, err
	}
	for _, entry := range entries {
		if entry.Path == path {
			return entry, nil
		}
	}
	return git.TreeEntry{}, pathNotFound(project, path, revision)
}

type CatOptions struct {
	Branch, Revision string
	Offset, MaxBytes int64
	Binary           bool
}

type CatResult struct {
	Data         []byte
	Size, End    int64
	BinaryNotice bool
	Truncated    bool
}

func (s *Store) Cat(ctx context.Context, project, path string, input CatOptions) (CatResult, error) {
	if err := validate.ProjectID(project); err != nil {
		return CatResult{}, err
	}
	if err := validate.WorkspacePath(path, false); err != nil {
		return CatResult{}, err
	}
	if input.Offset < 0 || input.MaxBytes < 1 || input.MaxBytes > 10485760 {
		return CatResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "cat offset must be non-negative and max-bytes in 1..10485760"}
	}
	sha, err := s.committedRevision(ctx, project, input.Branch, input.Revision)
	if err != nil {
		return CatResult{}, err
	}
	entry, err := s.treeEntry(ctx, project, sha, path, input.Revision)
	if err != nil {
		return CatResult{}, err
	}
	if entry.Type == "tree" {
		// Quote arbitrary path text as a single POSIX shell argument in hints.
		quoted := path
		if strings.IndexFunc(path, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/-", r))
		}) >= 0 {
			quoted = "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
		}
		hint := "clade ls " + project + " " + quoted + branchArgs(input.Branch) + " --rev " + input.Revision
		if strings.HasPrefix(path, "-") {
			hint = "clade ls " + project + branchArgs(input.Branch) + " --rev " + input.Revision + " -- " + quoted
		}
		return CatResult{}, &clierr.Error{Code: clierr.NotAFile, Message: fmt.Sprintf("path %q is a directory", path), Hints: []string{hint}}
	}
	if input.Offset > entry.Size {
		return CatResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("cat offset must be at most the file size (%d bytes)", entry.Size)}
	}
	data, err := s.Executor().Blob(ctx, entry.SHA)
	if err != nil {
		return CatResult{}, err
	}
	if int64(len(data)) != entry.Size {
		return CatResult{}, fmt.Errorf("blob size disagrees with tree entry")
	}
	binary := binaryStart(data)
	result := CatResult{Size: entry.Size, BinaryNotice: binary && !input.Binary}
	if result.BinaryNotice {
		return result, nil
	}
	if !binary && input.Offset < entry.Size && !utf8.RuneStart(data[input.Offset]) {
		return CatResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("cat offset %d is inside a UTF-8 character", input.Offset),
			Hints: []string{"Use the --offset value from the previous truncation note."}}
	}
	end := entry.Size
	if input.MaxBytes < entry.Size-input.Offset {
		end = input.Offset + input.MaxBytes
	}
	if !binary && end < entry.Size {
		for end > input.Offset && !utf8.RuneStart(data[end]) {
			end--
		}
	}
	result.Data = data[input.Offset:end]
	result.End, result.Truncated = end, end < entry.Size
	return result, nil
}

// Decode whole runes beginning within the probe, including a rune crossing
// byte 8192. Cutting the probe mid-rune must not classify valid text as binary.
func binaryStart(data []byte) bool {
	probe := data
	if len(probe) > 8192 {
		probe = probe[:8192]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return true
	}
	for pos := 0; pos < len(probe); {
		r, size := utf8.DecodeRune(data[pos:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		pos += size
	}
	return false
}

type LSOptions struct {
	Branch, Revision, Path, Cursor string
	Recursive                      bool
	Limit                          int
}

type LSPage struct {
	Entries    []git.TreeEntry
	NextCursor string
}

func (s *Store) LS(ctx context.Context, project string, input LSOptions) (LSPage, error) {
	if err := validate.ProjectID(project); err != nil {
		return LSPage{}, err
	}
	if err := validate.WorkspacePath(input.Path, true); err != nil {
		return LSPage{}, err
	}
	if input.Limit < 1 || input.Limit > 10000 {
		return LSPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "ls limit must be in 1..10000"}
	}
	after := ""
	if input.Cursor != "" {
		var err error
		after, err = decodeCursor(input.Cursor)
		if err != nil || validate.WorkspacePath(strings.TrimSuffix(after, "/"), false) != nil {
			return LSPage{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid ls cursor"}
		}
	}
	sha, err := s.committedRevision(ctx, project, input.Branch, input.Revision)
	if err != nil {
		return LSPage{}, err
	}
	var entries []git.TreeEntry
	tree, prefix := sha, ""
	if input.Path != "" {
		entry, err := s.treeEntry(ctx, project, sha, input.Path, input.Revision)
		if err != nil {
			return LSPage{}, err
		}
		if entry.Type == "tree" {
			tree, prefix = entry.SHA, input.Path+"/"
		} else {
			entries = []git.TreeEntry{entry}
		}
	}
	if entries == nil {
		entries, err = s.Executor().TreeEntries(ctx, tree, "", input.Recursive)
		if err != nil {
			return LSPage{}, err
		}
		for i := range entries {
			entries[i].Path = prefix + entries[i].Path
			if entries[i].Type == "tree" {
				entries[i].Path += "/"
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	page := LSPage{}
	for _, entry := range entries {
		if entry.Path <= after {
			continue
		}
		if len(page.Entries) == input.Limit {
			page.NextCursor = encodeCursor(page.Entries[len(page.Entries)-1].Path)
			break
		}
		page.Entries = append(page.Entries, entry)
	}
	return page, nil
}
