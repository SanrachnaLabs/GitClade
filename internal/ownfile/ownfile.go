// Package ownfile reads a project's .clade-own file (roadmap spec 23, used by
// spec 21): the paths that updates never change.
//
// The syntax is gitignore's, with one difference in meaning. In a .gitignore a
// file can't be re-included once a parent folder is ignored; here "the last
// line that matches wins", where a line that matches a folder also matches
// everything under it. So
//
//	src/config/
//	!src/config/shared.json
//
// owns the whole folder except shared.json, which is what the file says.
// .clade-own itself is always owned, whatever the file says.
package ownfile

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// FileName is the owned-paths file at the root of a project.
const FileName = ".clade-own"

// ParseError is a line that doesn't parse. Line counts from 1.
type ParseError struct {
	Line   int
	Text   string
	Reason string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("%s line %d: %s", FileName, e.Line, e.Reason)
}

// Matcher answers which paths of a project are owned.
type Matcher struct {
	rules []rule
}

type rule struct {
	line     int
	text     string
	negate   bool
	dirOnly  bool
	anchored bool
	segments []string // the glob split on "/"
}

// Parse reads the file's content. The error, if any, is a *ParseError naming
// the first bad line.
func Parse(data []byte) (*Matcher, error) {
	m := &Matcher{}
	for i, text := range strings.Split(string(data), "\n") {
		text = strings.TrimSuffix(text, "\r")
		r, ok, err := parseLine(i+1, text)
		if err != nil {
			return nil, err
		}
		if ok {
			m.rules = append(m.rules, r)
		}
	}
	return m, nil
}

func parseLine(number int, text string) (rule, bool, error) {
	fail := func(reason string) (rule, bool, error) {
		return rule{}, false, &ParseError{Line: number, Text: text, Reason: reason}
	}
	if strings.ContainsRune(text, 0) {
		return fail("a line must not contain NUL")
	}
	if !utf8.ValidString(text) {
		return fail("a line must be valid UTF-8")
	}
	line := trimTrailingSpaces(text)
	if line == "" || line[0] == '#' {
		return rule{}, false, nil
	}
	r := rule{line: number, text: text}
	if line[0] == '!' {
		r.negate, line = true, line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimRight(line, "/")
	}
	if strings.HasPrefix(line, "/") {
		r.anchored, line = true, strings.TrimLeft(line, "/")
	}
	if line == "" {
		return fail("the pattern is empty")
	}
	if strings.Contains(line, "//") {
		return fail("a path can't have an empty segment (//)")
	}
	if strings.Contains(line, "/") {
		r.anchored = true
	}
	r.segments = strings.Split(line, "/")
	for _, segment := range r.segments {
		if err := checkGlob(segment); err != "" {
			return fail(err)
		}
	}
	return r, true, nil
}

// trimTrailingSpaces drops unescaped trailing spaces, as git does.
func trimTrailingSpaces(line string) string {
	end := 0
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			i++
			end = i + 1
		} else if line[i] != ' ' {
			end = i + 1
		}
	}
	return line[:end]
}

// checkGlob reports what is malformed in one segment, or "".
func checkGlob(glob string) string {
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '\\':
			if i+1 == len(glob) {
				return "a backslash at the end of a pattern escapes nothing"
			}
			i++
		case '[':
			end := classEnd(glob, i)
			if end < 0 {
				return "unterminated [ in the pattern"
			}
			i = end
		}
	}
	return ""
}

// classEnd returns the index of the ] closing the class that opens at glob[open], or -1.
func classEnd(glob string, open int) int {
	i := open + 1
	if i < len(glob) && (glob[i] == '!' || glob[i] == '^') {
		i++
	}
	if i < len(glob) && glob[i] == ']' {
		i++ // a leading ] is a member
	}
	for ; i < len(glob); i++ {
		switch glob[i] {
		case '\\':
			i++
		case '[':
			if i+1 < len(glob) && glob[i+1] == ':' {
				if end := strings.Index(glob[i+2:], ":]"); end >= 0 {
					i += 2 + end + 1
				}
			}
		case ']':
			return i
		}
	}
	return -1
}

// Patterns lists the rules as written, without comments, for display.
func (m *Matcher) Patterns() []string {
	patterns := make([]string, len(m.rules))
	for i, r := range m.rules {
		patterns[i] = strings.TrimSpace(r.text)
	}
	return patterns
}

// Owned reports whether updates leave path alone. The path is a file, relative
// to the project root, with "/" separators.
func (m *Matcher) Owned(path string) bool {
	if path == FileName {
		return true
	}
	segments := strings.Split(path, "/")
	owned := false
	for _, r := range m.rules {
		// A rule that matches a folder matches what is in it; a later rule
		// decides, so a re-include after a folder rule wins for its own path.
		for n := 1; n <= len(segments); n++ {
			if r.matches(segments[:n], n < len(segments)) {
				owned = !r.negate
				break
			}
		}
	}
	return owned
}

// matches reports whether the rule matches the path made of segments, which is
// a folder when dir is set.
func (r rule) matches(segments []string, dir bool) bool {
	if r.dirOnly && !dir {
		return false
	}
	if !r.anchored {
		return globSegment(r.segments[0], segments[len(segments)-1])
	}
	return matchSegments(r.segments, segments)
}

// matchSegments matches glob segments against path segments. "**" matches any
// number of whole segments, but at the end of a pattern at least one.
func matchSegments(glob, path []string) bool {
	if len(glob) == 0 {
		return len(path) == 0
	}
	if glob[0] == "**" {
		if len(glob) == 1 {
			return len(path) > 0
		}
		for skip := 0; skip <= len(path); skip++ {
			if matchSegments(glob[1:], path[skip:]) {
				return true
			}
		}
		return false
	}
	if len(path) == 0 || !globSegment(glob[0], path[0]) {
		return false
	}
	return matchSegments(glob[1:], path[1:])
}

// globSegment matches one path segment with * ? [...] and backslash escapes.
func globSegment(glob, name string) bool {
	g, n := []rune(glob), []rune(name)
	return globRunes(g, n)
}

func globRunes(g, n []rune) bool {
	for len(g) > 0 {
		switch g[0] {
		case '*':
			for len(g) > 0 && g[0] == '*' {
				g = g[1:]
			}
			if len(g) == 0 {
				return true
			}
			for i := 0; i <= len(n); i++ {
				if globRunes(g, n[i:]) {
					return true
				}
			}
			return false
		case '?':
			if len(n) == 0 {
				return false
			}
			g, n = g[1:], n[1:]
		case '[':
			if len(n) == 0 {
				return false
			}
			text := string(g)
			end := classEnd(text, 0) // a byte index into text
			if end < 0 {
				return false
			}
			if !classMatches(text[:end+1], n[0]) {
				return false
			}
			g, n = g[utf8.RuneCountInString(text[:end+1]):], n[1:]
		case '\\':
			if len(g) < 2 || len(n) == 0 || g[1] != n[0] {
				return false
			}
			g, n = g[2:], n[1:]
		default:
			if len(n) == 0 || g[0] != n[0] {
				return false
			}
			g, n = g[1:], n[1:]
		}
	}
	return len(n) == 0
}

// classMatches tests r against a bracket expression such as [!a-c[:digit:]].
func classMatches(class string, r rune) bool {
	body := []rune(class[1 : len(class)-1])
	negate := false
	if len(body) > 0 && (body[0] == '!' || body[0] == '^') {
		negate, body = true, body[1:]
	}
	matched := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '[' && i+1 < len(body) && body[i+1] == ':':
			if end := strings.Index(string(body[i+2:]), ":]"); end >= 0 {
				name := string(body[i+2:])[:end]
				if posixClass(name, r) {
					matched = true
				}
				i += 2 + len([]rune(name)) + 1
				continue
			}
		case c == '\\' && i+1 < len(body):
			i++
			c = body[i]
		}
		if i+2 < len(body) && body[i+1] == '-' {
			hi := body[i+2]
			if hi == '\\' && i+3 < len(body) {
				hi = body[i+3]
				i++
			}
			if c <= r && r <= hi {
				matched = true
			}
			i += 2
			continue
		}
		if c == r {
			matched = true
		}
	}
	return matched != negate
}

func posixClass(name string, r rune) bool {
	switch name {
	case "alpha":
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
	case "digit":
		return r >= '0' && r <= '9'
	case "alnum":
		return posixClass("alpha", r) || posixClass("digit", r)
	case "upper":
		return r >= 'A' && r <= 'Z'
	case "lower":
		return r >= 'a' && r <= 'z'
	case "space":
		return r == ' ' || (r >= '\t' && r <= '\r')
	case "punct":
		return r > ' ' && r < 0x7f && !posixClass("alnum", r)
	case "xdigit":
		return posixClass("digit", r) || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
	}
	return false
}
