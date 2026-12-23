package git

import (
	"strings"
	"testing"
)

// Shortened text never ends in part of a character.
func TestCutsKeepWholeCharacters(t *testing.T) {
	// One byte in front puts every limit in the middle of a two-byte "é".
	long := "x" + strings.Repeat("é", maxStderrBytes)
	problem := packProblem(long).(*PackProblem).Message
	if want := "x" + strings.Repeat("é", 99) + "…"; problem != want {
		t.Errorf("pack problem = %q", problem)
	}
	buffer := &limitedBuffer{limit: maxStderrBytes}
	for _, part := range []string{long[:7], long[7:]} {
		if n, err := buffer.Write([]byte(part)); n != len(part) || err != nil {
			t.Fatal(n, err)
		}
	}
	if got, want := buffer.String(), long[:maxStderrBytes-1]; got != want {
		t.Errorf("stderr: %d bytes ending %q, want %d", len(got), got[len(got)-3:], len(want))
	}
}
