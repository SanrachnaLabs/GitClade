package git

import "testing"

func TestParseCheckIgnore(t *testing.T) {
	data := []byte("/rules\x002\x00apps/*/\x00apps/a/\x00\x00\x00\x00other/\x00/rules\x003\x00!apps/b/\x00apps/b/\x00")
	got, err := ParseCheckIgnore(data)
	if err != nil || len(got) != 3 {
		t.Fatalf("parse = %+v, %v", got, err)
	}
	if got[0] != (IgnoreMatch{Source: "/rules", Line: 2, Pattern: "apps/*/", Path: "apps/a/"}) || got[1] != (IgnoreMatch{Path: "other/"}) || got[2].Line != 3 || got[2].Pattern != "!apps/b/" {
		t.Fatalf("records = %+v", got)
	}
	for _, value := range []string{
		"not terminated", "source\x00", "s\x000\x00p\x00path\x00", "s\x00x\x00p\x00path\x00",
		"s\x001\x00\x00path\x00", "\x001\x00p\x00path\x00",
	} {
		if _, err := ParseCheckIgnore([]byte(value)); err == nil {
			t.Errorf("malformed record accepted: %q", value)
		}
	}
	if got, err := ParseCheckIgnore(nil); err != nil || len(got) != 0 {
		t.Fatalf("empty parse = %+v, %v", got, err)
	}
}
