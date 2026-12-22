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
	"slices"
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
	segments []segment // the glob split on "/"
}

// segment is one part of a pattern between slashes, ready to match.
type segment struct {
	deep     bool // the part is "**"
	elements []element
}

// element is "*", or something that takes exactly one character: "?", a class
// or a given character.
type element struct {
	kind  byte   // '*', '?', '[', or 0 for the character r
	r     rune   // for kind 0
	class *class // for kind '['
}

// class is a bracket expression such as [!a-c[:digit:]], read once.
type class struct {
	negate bool
	ranges [][2]rune // a single character is a range of one
	posix  []string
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
	for _, glob := range strings.Split(line, "/") {
		if err := checkGlob(glob); err != "" {
			return fail(err)
		}
		r.segments = append(r.segments, compileSegment(glob))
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
	found := 0
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '\\':
			if i+1 == len(glob) {
				return "a backslash at the end of a pattern escapes nothing"
			}
			i++
		case '[':
			end := classEnd(glob, i, &found)
			if end < 0 {
				return "unterminated [ in the pattern"
			}
			i = end
		}
	}
	return ""
}

// classEnd returns the index of the ] closing the class that opens at glob[open], or -1.
// found is nextColon's, shared by the calls for one glob.
func classEnd(glob string, open int, found *int) int {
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
				if end := nextColon(glob, i+2, found); end < len(glob) {
					i = end + 1
				}
			}
		case ']':
			return i
		}
	}
	return -1
}

// nextColon returns where the first ":]" at or after from starts, or len(glob).
// found holds the last answer, so that for rising from the glob is read once,
// however many "[:" it has.
func nextColon(glob string, from int, found *int) int {
	if *found < from {
		if at := strings.Index(glob[from:], ":]"); at >= 0 {
			*found = from + at
		} else {
			*found = len(glob)
		}
	}
	return *found
}

// compileSegment reads one segment's * ? [...] and backslash escapes. A broken
// class or escape, which checkGlob refuses, becomes a class that matches nothing.
func compileSegment(glob string) segment {
	s := segment{deep: glob == "**"}
	never := element{kind: '[', class: &class{}}
	found := 0
	for i := 0; i < len(glob); {
		var e element
		switch glob[i] {
		case '*':
			i++
			// Stars in a row mean what one does.
			if n := len(s.elements); n > 0 && s.elements[n-1].kind == '*' {
				continue
			}
			e.kind = '*'
		case '?':
			i++
			e.kind = '?'
		case '[':
			end := classEnd(glob, i, &found)
			if end < 0 {
				s.elements = append(s.elements, never)
				return s
			}
			e = element{kind: '[', class: compileClass(glob[i : end+1])}
			i = end + 1
		default:
			if glob[i] == '\\' {
				if i++; i == len(glob) {
					s.elements = append(s.elements, never)
					return s
				}
			}
			r, size := utf8.DecodeRuneInString(glob[i:])
			e.r = r
			i += size
		}
		s.elements = append(s.elements, e)
	}
	return s
}

// compileClass reads a bracket expression, brackets included.
func compileClass(text string) *class {
	body := []rune(text[1 : len(text)-1])
	c := &class{}
	if len(body) > 0 && (body[0] == '!' || body[0] == '^') {
		c.negate, body = true, body[1:]
	}
	colon := 0 // where the next ":]" was last found; len(body) once there is none
	for i := 0; i < len(body); i++ {
		r := body[i]
		switch {
		case r == '[' && i+1 < len(body) && body[i+1] == ':':
			if colon < i+2 {
				for colon = i + 2; colon < len(body); colon++ {
					if body[colon] == ':' && colon+1 < len(body) && body[colon+1] == ']' {
						break
					}
				}
			}
			if colon < len(body) {
				name := string(body[i+2 : colon])
				if slices.Contains(posixNames, name) && !slices.Contains(c.posix, name) {
					c.posix = append(c.posix, name)
				}
				i = colon + 1
				continue
			}
		case r == '\\' && i+1 < len(body):
			i++
			r = body[i]
		}
		hi := r
		if i+2 < len(body) && body[i+1] == '-' {
			hi = body[i+2]
			if hi == '\\' && i+3 < len(body) {
				hi = body[i+3]
				i++
			}
			i += 2
		}
		c.ranges = append(c.ranges, [2]rune{r, hi})
	}
	return c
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
	var names [][]rune
	for _, name := range strings.Split(path, "/") {
		names = append(names, []rune(name))
	}
	owned := false
	for _, r := range m.rules {
		// A rule that matches a folder matches what is in it; a later rule
		// decides, so a re-include after a folder rule wins for its own path.
		if r.matches(names) {
			owned = !r.negate
		}
	}
	return owned
}

// matches reports whether the rule matches the file made of names, or one of
// the folders it is in.
func (r rule) matches(names [][]rune) bool {
	if r.dirOnly {
		names = names[:len(names)-1] // the folders only
	}
	if !r.anchored {
		return slices.ContainsFunc(names, func(name []rune) bool { return matchElements(r.segments[0].elements, name) })
	}
	return matchPrefix(r.segments, names)
}

// matchPrefix reports whether glob segments match the first one or more path
// segments. "**" matches any number of whole segments, but at the end of a
// pattern at least one.
//
// Only the last "**" is ever gone back to: what stands between two of them
// takes a fixed number of segments, so its earliest place is the best one. That
// keeps the time from growing with the number of "**".
func matchPrefix(glob []segment, path [][]rune) bool {
	g, p := 0, 0
	deep, from := -1, 0 // the last "**", and where what follows it was tried
	for p < len(path) {
		switch {
		case g == len(glob):
			return true
		case glob[g].deep:
			if g == len(glob)-1 {
				return true
			}
			deep, from = g, p
			g++
		case matchElements(glob[g].elements, path[p]):
			g++
			p++
		case deep >= 0:
			from++
			g, p = deep+1, from
		default:
			return false
		}
	}
	return g == len(glob) && len(path) > 0
}

// matchElements matches one path segment. Everything but "*" takes exactly one
// character, so going back to the last "*" alone finds any match there is, in
// time bounded by the name's length squared plus the pattern's.
func matchElements(glob []element, name []rune) bool {
	g, n := 0, 0
	star, from := -1, 0 // the last "*", and where what follows it was tried
	for n < len(name) {
		switch {
		case g < len(glob) && glob[g].kind == '*':
			star, from = g, n
			g++
		case g < len(glob) && glob[g].takes(name[n]):
			g++
			n++
		case star >= 0:
			from++
			g, n = star+1, from
		default:
			return false
		}
	}
	for g < len(glob) && glob[g].kind == '*' {
		g++
	}
	return g == len(glob)
}

// takes reports whether an element other than "*" matches r.
func (e element) takes(r rune) bool {
	switch e.kind {
	case '?':
		return true
	case '[':
		return e.class.has(r)
	}
	return e.r == r
}

func (c *class) has(r rune) bool {
	for _, b := range c.ranges {
		if b[0] <= r && r <= b[1] {
			return !c.negate
		}
	}
	for _, name := range c.posix {
		if posixClass(name, r) {
			return !c.negate
		}
	}
	return c.negate
}

var posixNames = []string{"alpha", "digit", "alnum", "upper", "lower", "space", "punct", "xdigit"}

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
