package ownfile

import (
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

// The matcher this package had first, which tried every split for every "*"
// and "**". Its time explodes, but it says plainly what a pattern means: the
// one in use must give the same answers. It shares only posixClass.

type oldRule struct {
	dirOnly, anchored bool
	segments          []string
}

// oldOwns is what Owned did for one rule: the path or one of its folders.
func oldOwns(r oldRule, segments []string) bool {
	for n := 1; n <= len(segments); n++ {
		if oldMatches(r, segments[:n], n < len(segments)) {
			return true
		}
	}
	return false
}

// oldCheckGlob reports what is malformed in one segment, or "".
func oldCheckGlob(glob string) string {
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '\\':
			if i+1 == len(glob) {
				return "a backslash at the end of a pattern escapes nothing"
			}
			i++
		case '[':
			end := oldClassEnd(glob, i)
			if end < 0 {
				return "unterminated [ in the pattern"
			}
			i = end
		}
	}
	return ""
}

// oldClassEnd returns the index of the ] closing the class that opens at glob[open], or -1.
func oldClassEnd(glob string, open int) int {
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

// matches reports whether the rule matches the path made of segments, which is
// a folder when dir is set.
func oldMatches(r oldRule, segments []string, dir bool) bool {
	if r.dirOnly && !dir {
		return false
	}
	if !r.anchored {
		return oldGlobSegment(r.segments[0], segments[len(segments)-1])
	}
	return oldMatchSegments(r.segments, segments)
}

// oldMatchSegments matches glob segments against path segments. "**" matches any
// number of whole segments, but at the end of a pattern at least one.
func oldMatchSegments(glob, path []string) bool {
	if len(glob) == 0 {
		return len(path) == 0
	}
	if glob[0] == "**" {
		if len(glob) == 1 {
			return len(path) > 0
		}
		for skip := 0; skip <= len(path); skip++ {
			if oldMatchSegments(glob[1:], path[skip:]) {
				return true
			}
		}
		return false
	}
	if len(path) == 0 || !oldGlobSegment(glob[0], path[0]) {
		return false
	}
	return oldMatchSegments(glob[1:], path[1:])
}

// oldGlobSegment matches one path segment with * ? [...] and backslash escapes.
func oldGlobSegment(glob, name string) bool {
	g, n := []rune(glob), []rune(name)
	return oldGlobRunes(g, n)
}

func oldGlobRunes(g, n []rune) bool {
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
				if oldGlobRunes(g, n[i:]) {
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
			end := oldClassEnd(text, 0) // a byte index into text
			if end < 0 {
				return false
			}
			if !oldClassMatches(text[:end+1], n[0]) {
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

// oldClassMatches tests r against a bracket expression such as [!a-c[:digit:]].
func oldClassMatches(class string, r rune) bool {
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

// compare checks one pattern and path in every way a rule can use them: each
// segment alone, then the whole, anchored or not, for folders only or not.
func compare(t *testing.T, pattern, path string) {
	t.Helper()
	globs, segments := strings.Split(pattern, "/"), strings.Split(path, "/")
	compiled := make([]segment, len(globs))
	var names [][]rune
	for _, name := range segments {
		names = append(names, []rune(name))
	}
	for i, glob := range globs {
		if got, want := checkGlob(glob), oldCheckGlob(glob); got != want {
			t.Fatalf("checkGlob(%q) = %q, was %q", glob, got, want)
		}
		compiled[i] = compileSegment(glob)
		for j, name := range segments {
			if got, want := matchElements(compiled[i].elements, names[j]), oldGlobSegment(glob, name); got != want {
				t.Fatalf("segment %q against %q = %v, was %v", glob, name, got, want)
			}
		}
	}
	for _, dirOnly := range []bool{false, true} {
		for _, anchored := range []bool{false, true} {
			if !anchored && len(globs) > 1 {
				continue // a pattern with a slash is anchored
			}
			got := rule{dirOnly: dirOnly, anchored: anchored, segments: compiled}.matches(names)
			want := oldOwns(oldRule{dirOnly, anchored, globs}, segments)
			if got != want {
				t.Fatalf("%q against %q (dirOnly %v, anchored %v) = %v, was %v", pattern, path, dirOnly, anchored, got, want)
			}
		}
	}
}

func TestMatchesLikeTheFirstMatcher(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	// Bits that make classes, escapes and "**" likely to turn up.
	bits := []string{"a", "a", "b", "c", "1", " ", "é", "*", "*", "**", "?", "[", "]", "!", "^", "-", "\\", "/", "/", ":", "[:", ":]", "alpha", "digit", "punct"}
	chars := []string{"a", "a", "b", "c", "1", " ", "é", "\xff", "*", "?", "[", "]", "!", "^", "-", "\\", "/", "/", ":"}
	join := func(from []string, most int) string {
		var out strings.Builder
		for n := random.Intn(most + 1); n > 0; n-- {
			out.WriteString(from[random.Intn(len(from))])
		}
		return out.String()
	}
	for i := 0; i < 200_000; i++ {
		var pattern string
		switch i % 4 {
		case 0: // anything
			pattern = join(bits, 9)
		case 1: // a class among other things
			pattern = join(bits, 2) + "[" + join(bits, 5) + "]" + join(bits, 2)
		default: // whole segments, so that matches are common
			parts := make([]string, 1+random.Intn(5))
			for j := range parts {
				parts[j] = []string{"**", "**", "*", "a", "b", "?", "a*", "*b", "*a*", "[ab]", "[!a]", "[]a]", "\\*", ""}[random.Intn(14)]
			}
			pattern = strings.Join(parts, "/")
		}
		path := join(chars, 10)
		if i%4 >= 2 {
			path = join([]string{"a", "b", "a", "ab", "ba", "c", "*", "/", "/", "/"}, 10)
		}
		compare(t, pattern, path)
	}
}

func FuzzMatchesLikeTheFirstMatcher(f *testing.F) {
	for _, seed := range [][2]string{
		{"*a*b", "aaab"}, {"**/a/**", "x/a/y"}, {"a/**/**/b", "a/b/c"}, {"[]a]", "]"}, {"[!a]", "b"}, {"[^]-a]", "_"},
		{"[[:alpha:][:nope:]]", "q"}, {"[[:a]b:]", "a"}, {"[[:]:]]", ":"}, {"[\\]-z]", "a"}, {"[a-\\z]", "m"}, {"[z-a]", "m"},
		{"\\*?", "*x"}, {"a***b", "ab"}, {"é?[é-ë]", "éxê"}, {"[", "["}, {"a\\", "a"},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, pattern, path string) {
		// The first matcher can't take long or starry input, and Parse refuses a
		// line that isn't UTF-8.
		if len(pattern) > 40 || len(path) > 40 || strings.Count(pattern, "*") > 8 || !utf8.ValidString(pattern) {
			t.Skip()
		}
		compare(t, pattern, path)
	})
}
