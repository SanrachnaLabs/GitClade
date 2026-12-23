package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// blobRepo is a bare repository holding one blob of content.
func blobRepo(t *testing.T, content []byte) (e *Executor, gitDir, oid string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	gitDir = filepath.Join(root, "repo.git")
	if _, err := New(Config{Root: root}).Run(ctx, []string{"init", "--bare", gitDir}, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	e = New(Config{Root: root, GitDir: gitDir})
	out, err := e.Run(ctx, []string{"hash-object", "-w", "--stdin"}, RunOptions{Stdin: bytes.NewReader(content)})
	if err != nil {
		t.Fatal(err)
	}
	return e, gitDir, strings.TrimSpace(string(out))
}

func readAll(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }

func TestStreamBlob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	content := bytes.Repeat([]byte("0123456789"), 1<<20)
	e, gitDir, oid := blobRepo(t, content)

	var whole bytes.Buffer
	err := e.StreamBlob(ctx, oid, func(r io.Reader) error { _, err := io.Copy(&whole, r); return err })
	if err != nil || !bytes.Equal(whole.Bytes(), content) {
		t.Fatalf("whole blob: %d bytes, %v", whole.Len(), err)
	}
	// Leaving most of it unread is no failure.
	part := make([]byte, 10)
	err = e.StreamBlob(ctx, oid, func(r io.Reader) error { _, err := io.ReadFull(r, part); return err })
	if err != nil || string(part) != "0123456789" {
		t.Fatalf("first bytes: %q, %v", part, err)
	}
	// The reader's own error comes back.
	own := errors.New("own")
	if err := e.StreamBlob(ctx, oid, func(io.Reader) error { return own }); !errors.Is(err, own) {
		t.Fatalf("reader error: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	err = e.StreamBlob(cancelled, oid, func(io.Reader) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}

	missing := strings.Repeat("1", 40)
	if err := e.StreamBlob(ctx, missing, readAll); err == nil || !strings.Contains(Failure(err).Error(), "git exited") {
		t.Fatalf("missing object: %v", err)
	}
	// Half of the object's file: git fails after it has started to write.
	object := filepath.Join(gitDir, "objects", oid[:2], oid[2:])
	data, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(object, 0600); err != nil {
		t.Fatal(err)
	}
	for _, broken := range [][]byte{data[:len(data)/2], []byte("not an object")} {
		if err := os.WriteFile(object, broken, 0600); err != nil {
			t.Fatal(err)
		}
		// The caller's own complaint about what it got doesn't hide git's.
		err := e.StreamBlob(ctx, oid, func(r io.Reader) error {
			if err := readAll(r); err != nil {
				return err
			}
			return own
		})
		if err == nil || errors.Is(err, own) {
			t.Fatalf("corrupt object of %d bytes: %v", len(broken), err)
		}
	}
}

// A git that would write for ever is killed, with its whole process group, and
// waited for.
func TestStreamBlobStopsGit(t *testing.T) {
	bin := t.TempDir()
	pidFile := filepath.Join(bin, "pid")
	script := "#!/bin/sh\necho $$ > '" + pidFile + "'\nexec yes\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := New(Config{Root: t.TempDir()}).StreamBlob(context.Background(), "x", func(r io.Reader) error {
		_, err := io.CopyN(io.Discard, r, 1<<20)
		return err
	})
	if err != nil {
		t.Fatalf("stopping git early: %v", err)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	// A process that was not waited for still takes signal 0.
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("git process %d is left behind: %v", pid, err)
	}
}
