package engine

import (
	"strings"
	"testing"
)

func TestMessageLineKeepsWholeCharacters(t *testing.T) {
	line := "x" + strings.Repeat("é", 60)
	if got, want := messageLine("subject\n\n"+line, 3), "x"+strings.Repeat("é", 39)+"…"; got != want {
		t.Errorf("messageLine = %q, want %q", got, want)
	}
}
