package ownfile

import (
	"strings"
	"testing"
	"time"
)

// The server parses and matches .clade-own files that anyone who may push wrote,
// so no pattern may take long. The limit is far above what these need, so that a
// slow machine passes.
func TestHostilePatternsAreQuick(t *testing.T) {
	name := strings.Repeat("a", 255)
	deep := strings.Repeat("a/", 200) + "a"
	for _, test := range []struct {
		label, pattern, path string
		owned                bool
	}{
		{"30 stars", strings.Repeat("*a", 30) + "b", name, false},
		{"30 stars under a folder", "src/" + strings.Repeat("*a", 30) + "b", "src/" + name, false},
		{"30 stars that match", strings.Repeat("*a", 30) + "*", name, true},
		{"30 double stars", strings.Repeat("**/a/", 30) + "b", deep, false},
		{"30 double stars that match", strings.Repeat("**/a/", 30) + "**", deep, true},
		{"stars and double stars", strings.Repeat("**/*a*a*a*a*a*a*a*a/", 10) + "b", strings.Repeat(name+"/", 12) + "a", false},
		// Each "[:" looks ahead for a ":]" that never comes.
		{"one class full of [:", "[" + strings.Repeat("[:", 200_000) + "x]", "x", true},
		{"many classes with [:", strings.Repeat("[[:a]", 200_000), "a", false},
	} {
		t.Run(test.label, func(t *testing.T) {
			done := make(chan bool, 1)
			go func() {
				m, err := Parse([]byte(test.pattern + "\n"))
				if err != nil {
					t.Error(err)
					done <- test.owned
					return
				}
				done <- m.Owned(test.path)
			}()
			select {
			case owned := <-done:
				if owned != test.owned {
					t.Errorf("owned = %v, want %v", owned, test.owned)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("still matching after 2s")
			}
		})
	}
}
