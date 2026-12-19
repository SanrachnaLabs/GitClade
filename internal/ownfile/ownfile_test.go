package ownfile

import (
	"errors"
	"testing"
)

func mustParse(t *testing.T, text string) *Matcher {
	t.Helper()
	m, err := Parse([]byte(text))
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	return m
}

func TestOwned(t *testing.T) {
	tests := []struct {
		name, file string
		owned      []string
		free       []string
	}{
		{"plain file", "src/theme.css\n", []string{"src/theme.css"}, []string{"theme.css", "src/theme.css.map", "other/src/theme.css"}},
		{"folder", "src/config/\n", []string{"src/config/a.json", "src/config/deep/b.json"}, []string{"src/config", "src/configx/a.json", "src/other.json"}},
		{"unanchored name matches at any depth", "theme.css\n", []string{"theme.css", "a/b/theme.css"}, []string{"a/theme.css.map"}},
		{"unanchored name matches a folder of that name", "dist\n", []string{"dist/a.js", "x/dist/a.js"}, []string{"distant/a.js"}},
		{"leading slash anchors", "/theme.css\n", []string{"theme.css"}, []string{"src/theme.css"}},
		{"star does not cross slashes", "src/*.css\n", []string{"src/a.css"}, []string{"src/deep/a.css", "a.css"}},
		{"double star", "src/**/*.css\n**/gen/\nout/**\n", []string{"src/a.css", "src/x/y/a.css", "a/b/gen/f.txt", "gen/f.txt", "out/f"}, []string{"src/a.txt", "out"}},
		{"question mark and class", "v?.txt\nfile[0-9].md\nx[!a-c].md\n", []string{"v1.txt", "file7.md", "xd.md"}, []string{"v12.txt", "filea.md", "xb.md"}},
		{"posix class", "n[[:digit:]]\n", []string{"n5"}, []string{"na"}},
		{"re-include after a folder", "src/config/\n!src/config/shared.json\n", []string{"src/config/a.json"}, []string{"src/config/shared.json"}},
		{"re-include of a nested folder", "src/\n!src/keep/\n", []string{"src/a.ts", "src/other/b.ts"}, []string{"src/keep/c.ts"}},
		{"a later rule wins over a re-include", "!a.txt\na.txt\n", []string{"a.txt"}, nil},
		{"comments and blanks", "# note\n\n  \n#not-a-rule\nreal.txt   \n", []string{"real.txt"}, []string{"note", "#not-a-rule"}},
		{"escaped hash and bang", "\\#hash\n\\!bang\n", []string{"#hash", "!bang"}, nil},
		{"windows line endings", "a.txt\r\nb/\r\n", []string{"a.txt", "b/c"}, []string{"c"}},
		{"empty file", "", nil, []string{"a.txt", "src/b"}},
		{"unicode", "données/*.csv\n", []string{"données/été.csv"}, []string{"données/x.txt"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mustParse(t, tt.file)
			for _, path := range tt.owned {
				if !m.Owned(path) {
					t.Errorf("%q: %s should be owned", tt.file, path)
				}
			}
			for _, path := range tt.free {
				if m.Owned(path) {
					t.Errorf("%q: %s should not be owned", tt.file, path)
				}
			}
		})
	}
}

func TestOwnFileIsAlwaysOwned(t *testing.T) {
	for _, text := range []string{"", "other\n", "!.clade-own\n", "*\n!*\n"} {
		if !mustParse(t, text).Owned(FileName) {
			t.Errorf("%q: .clade-own should always be owned", text)
		}
	}
	if mustParse(t, "").Owned("sub/.clade-own") {
		t.Error("only the root .clade-own is special")
	}
}

func TestParseErrorsNameTheLine(t *testing.T) {
	tests := []struct {
		file string
		line int
	}{
		{"ok\nbad[\n", 2},
		{"# c\n\n!\n", 3},
		{"a//b\n", 1},
		{"x\\\n", 1},
		{"fine\nnul\x00here\n", 2},
		{"/\n", 1},
		{"[]\n", 1},
		{"a[b-\n", 1},
	}
	for _, tt := range tests {
		_, err := Parse([]byte(tt.file))
		var parseErr *ParseError
		if !errors.As(err, &parseErr) || parseErr.Line != tt.line {
			t.Errorf("Parse(%q) error = %v, want a ParseError on line %d", tt.file, err, tt.line)
		}
	}
	if _, err := Parse([]byte("a[]b]\n[]]\n[!]]x\n")); err != nil {
		t.Errorf("a leading ] is a class member: %v", err)
	}
}

func TestPatterns(t *testing.T) {
	m := mustParse(t, "# c\nsrc/theme.css\n\n!src/keep.css  \n")
	got := m.Patterns()
	if len(got) != 2 || got[0] != "src/theme.css" || got[1] != "!src/keep.css" {
		t.Fatalf("patterns = %q", got)
	}
}
