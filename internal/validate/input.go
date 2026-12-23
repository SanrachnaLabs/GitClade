// Package validate contains pure validators for caller-supplied input. Values
// are never silently cleaned; CommitMessage only trims trailing whitespace.
package validate

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// ExpectedHead accepts a complete SHA-1 ID; hexadecimal case is insignificant.
func ExpectedHead(value string) error {
	_, err := hex.DecodeString(value)
	if len(value) != 40 || err != nil {
		return invalid(clierr.InvalidArgument, "expected head (--expected-head)", "", "must be a full 40-hex SHA",
			"Use the full head SHA printed by clade status or clade info.")
	}
	return nil
}

var projectSegment = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func ProjectID(value string) error {
	reason := ""
	segments := strings.Split(value, "/")
	switch {
	case len(value) > 255:
		reason = "must be at most 255 bytes"
	case len(segments) > 8:
		reason = "must have 1–8 slash-separated segments"
	default:
		for i, segment := range segments {
			if !projectSegment.MatchString(segment) {
				reason = fmt.Sprintf("segment %d must contain 1–63 lowercase letters, digits or hyphens, starting and ending with a letter or digit", i+1)
				break
			}
		}
	}
	if reason == "" {
		return nil
	}
	return invalid(clierr.InvalidProjectID, "project ID", value, reason,
		"Use 1–8 /-separated segments of lowercase letters, digits or hyphens, for example apps/sales-dash.")
}

var branchPart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// BranchName accepts any name the user picks, limited only by what is safe:
// ASCII letters, digits, . _ and -, in any number of /-separated parts, at most
// 200 bytes, within git's ref-name rules. "main" is valid here; commands that
// create or delete branches reject it themselves, as they do names that clash
// with another branch.
func BranchName(value string) error {
	reason := ""
	parts := strings.Split(value, "/")
	switch {
	case value == "":
		reason = "must not be empty"
	case len(value) > 200:
		reason = "must be at most 200 bytes"
	case strings.HasPrefix(value, "-"):
		// Only the whole name is ever an argument of its own, so a later part
		// may start with -.
		reason = "must not start with - (it would be read as an option)"
	case strings.HasSuffix(value, "."):
		reason = "must not end with ."
	case strings.Contains(value, ".."):
		reason = "must not contain .."
	// A clone keeps the server's HEAD at refs/remotes/origin/HEAD, which is
	// the same file as origin/head on macOS and can't be a folder anywhere.
	case strings.EqualFold(parts[0], "HEAD"):
		reason = "must not be HEAD or start with HEAD/"
	default:
		for _, part := range parts {
			switch {
			case part == "":
				reason = "must not have an empty part between slashes"
			case strings.HasPrefix(part, "."):
				reason = "no part between slashes may start with ."
			// In any capitals: macOS would take a.LOCK for the lock file of a.
			case strings.HasSuffix(strings.ToLower(part), ".lock"):
				reason = "no part between slashes may end with .lock"
			case !branchPart.MatchString(part):
				reason = "may contain only ASCII letters, digits, . _ - and /"
			}
			if reason != "" {
				break
			}
		}
	}
	if reason == "" {
		return nil
	}
	return invalid(clierr.InvalidBranchName, "branch name", value, reason,
		"Use letters, digits, . _ or -, with / to group, for example release/v1.2, Feature_x or agent/run-12.")
}

// RemoteBranchName checks a UTF-8 branch name for clade push --as. It follows
// Git's ref-name grammar and rejects a leading dash, HEAD, @, and full ref
// names so the destination is unambiguous.
func RemoteBranchName(value string) error {
	reason := ""
	switch {
	case value == "":
		reason = "must not be empty"
	case !utf8.ValidString(value):
		reason = "must be valid UTF-8"
	case strings.HasPrefix(value, "-"):
		reason = "must not start with - (it would be read as an option)"
	case value == "HEAD" || value == "@":
		reason = "must not be HEAD or @"
	case strings.HasPrefix(value, "refs/"):
		reason = "must be a branch name, not a full refname: leave out the refs/ prefix"
	case strings.HasSuffix(value, "/"):
		reason = "must not end with /"
	case strings.HasSuffix(value, "."):
		reason = "must not end with ."
	case strings.Contains(value, ".."):
		reason = "must not contain .."
	case strings.Contains(value, "@{"):
		reason = "must not contain @{"
	default:
		for _, c := range value {
			if unicode.IsControl(c) || strings.ContainsRune(" ~^:?*[\\", c) {
				reason = fmt.Sprintf("must not contain %q", c)
				break
			}
		}
	}
	if reason == "" {
		for _, component := range strings.Split(value, "/") {
			switch {
			case component == "":
				reason = "must not have an empty part between slashes"
			case strings.HasPrefix(component, "."):
				reason = "no part between slashes may start with ."
			case strings.HasSuffix(component, ".lock"):
				reason = "no part between slashes may end with .lock"
			}
			if reason != "" {
				break
			}
		}
	}
	if reason == "" {
		return nil
	}
	return invalid(clierr.InvalidBranchName, "remote branch name (--as)", value, reason,
		"Use a plain git branch name such as main, release/v1.2 or feature/x-y_z: no spaces, no ~ ^ : ? * [ \\, no .., no leading - or /.")
}

func WorkspacePath(value string, allowRoot bool) error {
	if value == "" && allowRoot {
		return nil
	}
	reason := ""
	switch {
	case value == "":
		reason = "must not be empty here"
	case len(value) > 4096:
		reason = "must be at most 4096 bytes"
	case strings.HasPrefix(value, "/"):
		reason = "must be relative, without a leading slash"
	case strings.HasSuffix(value, "/"):
		reason = "must not have a trailing slash"
	case strings.ContainsAny(value, "\x00\\\n\t"):
		reason = "must not contain NUL, backslash, newline or tab"
	default:
		for i, segment := range strings.Split(value, "/") {
			switch {
			case segment == "" || segment == "." || segment == "..":
				reason = fmt.Sprintf("segment %d must not be empty, . or ..", i+1)
			case strings.EqualFold(segment, ".git"):
				reason = fmt.Sprintf("segment %d must not be .git (case-insensitive)", i+1)
			case len(segment) > 255:
				reason = fmt.Sprintf("segment %d must be at most 255 bytes", i+1)
			}
			if reason != "" {
				break
			}
		}
	}
	if reason == "" {
		return nil
	}
	return invalid(clierr.InvalidPath, "path", value, reason,
		"Use a relative path such as src/app.tsx with no .. segments.")
}

var auditTrailer = regexp.MustCompile(`(?i)^Clade-[^:]*:`)

// ReservedTrailerLines returns the 1-based numbers of the lines of a message
// that look like a reserved Clade-* trailer (01 §5).
func ReservedTrailerLines(message string) []int {
	var lines []int
	for i, line := range strings.Split(strings.TrimRightFunc(message, unicode.IsSpace), "\n") {
		if auditTrailer.MatchString(line) {
			lines = append(lines, i+1)
		}
	}
	return lines
}

func CommitMessage(value string) (string, error) {
	trimmed, reason := messageProblem(value)
	if reason == "" {
		if lines := ReservedTrailerLines(value); len(lines) > 0 {
			reason = fmt.Sprintf("line %d contains a reserved Clade-* trailer", lines[0])
		}
	}
	if reason != "" {
		return "", invalid(clierr.InvalidArgument, "message (-m)", "", reason,
			"-m needs a non-empty subject line; use 1–16 KiB of UTF-8 with no NUL or Clade-* trailers.")
	}
	return trimmed, nil
}

// PushedMessageProblem checks a commit message that arrived through git (spec
// 30) against the message rules of 01 §4, except the Clade-* rule, which a
// push reports on its own (TRAILER_NOT_ALLOWED). It returns what is wrong, or
// "" when the message is fine.
func PushedMessageProblem(value string) string {
	_, reason := messageProblem(value)
	return reason
}

func messageProblem(value string) (trimmed, reason string) {
	trimmed = strings.TrimRightFunc(value, unicode.IsSpace)
	subject, _, _ := strings.Cut(trimmed, "\n")
	switch {
	case !utf8.ValidString(value):
		reason = "must be valid UTF-8"
	case len(value) < 1 || len(value) > 16*1024:
		reason = "must contain 1–16384 bytes"
	case strings.ContainsRune(value, 0):
		reason = "must not contain NUL"
	case strings.TrimSpace(subject) == "":
		reason = "subject line must not be empty or whitespace-only"
	}
	return trimmed, reason
}

type MetadataEntry struct {
	Key   string
	Value string
}

var metadataKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)

// ParseMetadata splits only the first = and preserves entry order and values.
func ParseMetadata(values []string) ([]MetadataEntry, error) {
	entries := make([]MetadataEntry, 0, len(values))
	for i, value := range values {
		key, content, found := strings.Cut(value, "=")
		if !found {
			return nil, invalid(clierr.InvalidArgument, fmt.Sprintf("metadata (--meta entry %d)", i+1), "", "must have key=value form", metadataHint)
		}
		entries = append(entries, MetadataEntry{Key: key, Value: content})
	}
	if err := Metadata(entries); err != nil {
		return nil, err
	}
	return entries, nil
}

const metadataHint = "Use --meta key=value with unique letter-led keys (letters, digits or hyphens, at most 64 characters) and single-line UTF-8 values of at most 1 KiB; at most 32 entries."

func Metadata(entries []MetadataEntry) error {
	if len(entries) > 32 {
		return invalid(clierr.InvalidArgument, "metadata (--meta)", "", "must have at most 32 entries", metadataHint)
	}
	seen := make(map[string]bool, len(entries))
	for i, entry := range entries {
		reason := ""
		switch {
		case !metadataKey.MatchString(entry.Key):
			reason = "key must start with a letter and contain at most 64 letters, digits or hyphens"
		case seen[entry.Key]:
			reason = "key must be unique"
		case !utf8.ValidString(entry.Value):
			reason = "value must be valid UTF-8"
		case strings.ContainsAny(entry.Value, "\x00\r\n"):
			reason = "value must be single-line with no NUL"
		case len(entry.Value) > 1024:
			reason = "value must be at most 1024 bytes"
		}
		if reason != "" {
			return invalid(clierr.InvalidArgument, fmt.Sprintf("metadata (--meta entry %d, key %q)", i+1, entry.Key), "", reason, metadataHint)
		}
		seen[entry.Key] = true
	}
	return nil
}

func invalid(code clierr.Code, field, value, reason, hint string) error {
	if value != "" {
		field += fmt.Sprintf(" %q", value)
	}
	return &clierr.Error{
		Code: code, Message: field + ": " + reason,
		Hints: []clierr.Hint{clierr.Say(hint)},
	}
}
