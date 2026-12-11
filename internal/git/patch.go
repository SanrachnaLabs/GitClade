package git

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
)

// TreePatches returns one complete patch per summary entry, in summary order.
// A mismatch is an internal error: never attach a guessed chunk to a path.
func (e *Executor) TreePatches(ctx context.Context, from, to string, paths []string, contextLines int, changes []FileChange) ([][]byte, error) {
	args := []string{"--literal-pathspecs", "diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--color=never", "--src-prefix=a/", "--dst-prefix=b/", "-U" + strconv.Itoa(contextLines), from, to, "--"}
	out, err := e.Run(ctx, append(args, paths...), RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	return splitPatches(out, changes)
}

func splitPatches(data []byte, changes []FileChange) ([][]byte, error) {
	var starts []int
	for pos := 0; pos < len(data); {
		if bytes.HasPrefix(data[pos:], []byte("diff --git ")) {
			starts = append(starts, pos)
		}
		next := bytes.IndexByte(data[pos:], '\n')
		if next < 0 {
			break
		}
		pos += next + 1
	}
	if len(starts) != len(changes) || (len(data) > 0 && (len(starts) == 0 || starts[0] != 0)) {
		return nil, fmt.Errorf("patch count disagrees with change summary")
	}
	patches := make([][]byte, 0, len(changes))
	starts = append(starts, len(data))
	for i, change := range changes {
		chunk := data[starts[i]:starts[i+1]]
		header := "diff --git " + patchPath("a/"+change.Path) + " " + patchPath("b/"+change.Path) + "\n"
		if !bytes.HasPrefix(chunk, []byte(header)) {
			return nil, fmt.Errorf("patch path disagrees with change summary at %q", change.Path)
		}
		patches = append(patches, chunk)
	}
	return patches, nil
}

// Git's C quoting with core.quotePath=false: UTF-8 bytes and spaces stay raw,
// but quotes, backslashes and ASCII control bytes require a quoted path.
func patchPath(path string) string {
	var b strings.Builder
	quoted := false
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch c {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
			quoted = true
		case '\a', '\b', '\t', '\n', '\v', '\f', '\r':
			b.WriteString(map[byte]string{'\a': `\a`, '\b': `\b`, '\t': `\t`, '\n': `\n`, '\v': `\v`, '\f': `\f`, '\r': `\r`}[c])
			quoted = true
		default:
			if c < 32 || c == 127 {
				fmt.Fprintf(&b, "\\%03o", c)
				quoted = true
			} else {
				b.WriteByte(c)
			}
		}
	}
	if quoted {
		return `"` + b.String() + `"`
	}
	return b.String()
}
