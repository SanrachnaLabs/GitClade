package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func pathNotFound(project, path, revision string) error {
	return &clierr.Error{Code: clierr.PathNotFound, Message: fmt.Sprintf("path %q not found in project %s at %s", path, project, revision),
		Hints: []clierr.Hint{clierr.Command("", "ls", project, "--rev", revision)}}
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
		args := append([]string{"ls", project}, branchFlag(input.Branch)...)
		args = append(args, "--rev", input.Revision)
		if strings.HasPrefix(path, "-") {
			args = append(args, "--", path)
		} else {
			args = append(args[:2], append([]string{path}, args[2:]...)...)
		}
		return CatResult{}, &clierr.Error{Code: clierr.NotAFile, Message: fmt.Sprintf("path %q is a directory", path), Hints: []clierr.Hint{clierr.Command("", args...)}}
	}
	if input.Offset > entry.Size {
		return CatResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("cat offset must be at most the file size (%d bytes)", entry.Size)}
	}
	var result CatResult
	err = s.Executor().StreamBlob(ctx, entry.SHA, func(blob io.Reader) (err error) {
		result, err = catPage(blob, entry.Size, input)
		return err
	})
	if err != nil {
		return CatResult{}, err
	}
	return result, nil
}

var errBlobSize = errors.New("blob size disagrees with tree entry")

// catPage answers cat from a blob of size bytes as it streams by. It keeps the
// first 8 KiB, which tell text from binary, and the page, however big the blob
// is, and reads no further than the page.
func catPage(blob io.Reader, size int64, input CatOptions) (CatResult, error) {
	// binaryStart decodes whole characters, so it may look past its 8192 bytes.
	head := make([]byte, min(size, 8192+utf8.UTFMax-1))
	if err := readBlob(blob, head); err != nil {
		return CatResult{}, err
	}
	read := int64(len(head))
	binary := binaryStart(head)
	result := CatResult{Size: size, BinaryNotice: binary && !input.Binary}
	// The page is read with the three bytes before and after it, to see whether
	// its ends fall inside a character.
	var page []byte
	from := max(input.Offset-(utf8.UTFMax-1), 0)
	if !result.BinaryNotice {
		page = make([]byte, min(size, input.Offset+input.MaxBytes+utf8.UTFMax-1)-from)
		have := 0
		if from < read {
			have = copy(page, head[from:])
		} else if _, err := io.CopyN(io.Discard, blob, from-read); err == io.EOF {
			return CatResult{}, errBlobSize
		} else if err != nil {
			return CatResult{}, err
		}
		if err := readBlob(blob, page[have:]); err != nil {
			return CatResult{}, err
		}
		read = max(read, from+int64(len(page)))
	}
	if read == size {
		// Read to its end: the blob must stop where the tree says it does.
		if n, err := io.ReadFull(blob, make([]byte, 1)); n != 0 {
			return CatResult{}, errBlobSize
		} else if err != io.EOF {
			return CatResult{}, err
		}
	}
	if result.BinaryNotice {
		return result, nil
	}
	at := int(input.Offset - from)
	if !binary {
		if _, _, inside := runeAround(page, at); inside {
			return CatResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("cat offset %d is inside a UTF-8 character", input.Offset),
				Hints: []clierr.Hint{clierr.Say("Use the --offset value from the previous truncation note.")}}
		}
	}
	end := at + int(min(input.MaxBytes, size-input.Offset))
	if !binary {
		if start, after, inside := runeAround(page, end); inside {
			end = start
			// A page holds a whole character at least, even over max-bytes:
			// an empty one would send the client to the same offset for ever.
			if start == at {
				end = after
			}
		}
	}
	result.Data = page[at:end]
	result.End = from + int64(end)
	result.Truncated = result.End < size
	return result, nil
}

// runeAround finds the UTF-8 character that pos falls inside, after its first
// byte. A byte that is not valid UTF-8 belongs to none, so text can be cut on
// either side of it.
func runeAround(data []byte, pos int) (start, end int, inside bool) {
	for start = pos - 1; start >= 0 && start > pos-utf8.UTFMax; start-- {
		if utf8.RuneStart(data[start]) {
			_, size := utf8.DecodeRune(data[start:])
			return start, start + size, start+size > pos
		}
	}
	return 0, 0, false
}

// readBlob fills p from a blob that the tree says holds at least that much.
func readBlob(blob io.Reader, p []byte) error {
	_, err := io.ReadFull(blob, p)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return errBlobSize
	}
	return err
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
