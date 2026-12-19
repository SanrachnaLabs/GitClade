package git

import (
	"io"
	"strings"
	"testing"
)

func TestObjectDirRemoved(t *testing.T) {
	if !objectDirRemoved(&CommandError{ExitCode: 1, Stderr: "error: unable to create temporary file: No such file or directory\nfatal: git-write-tree: error building trees"}) {
		t.Fatal("removed object directory not recognized")
	}
	if !objectDirRemoved(&CommandError{ExitCode: 1, Stderr: "error: unable to create temporary file: Invalid argument\nfatal: git-write-tree: error building trees"}) {
		t.Fatal("EINVAL from a removed object directory (macOS) not recognized")
	}
	if objectDirRemoved(&CommandError{ExitCode: 128, Stderr: "fatal: not a git repository"}) {
		t.Fatal("unrelated failure recognized")
	}
}

func TestRewindStdin(t *testing.T) {
	if !rewindStdin(nil) {
		t.Fatal("no stdin can be rerun")
	}
	if rewindStdin(io.MultiReader(strings.NewReader("x"))) {
		t.Fatal("a stream that cannot seek must not be rerun")
	}
	stdin := strings.NewReader("abc")
	if _, err := io.ReadAll(stdin); err != nil {
		t.Fatal(err)
	}
	if !rewindStdin(stdin) {
		t.Fatal("seekable stdin can be rerun")
	}
	if got, _ := io.ReadAll(stdin); string(got) != "abc" {
		t.Fatalf("stdin after rewind = %q", got)
	}
}
