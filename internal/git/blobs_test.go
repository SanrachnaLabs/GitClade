package git

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func writeBlob(t *testing.T, e *Executor, content string) string {
	t.Helper()
	out, err := e.Run(context.Background(), []string{"hash-object", "-w", "--stdin"}, RunOptions{Stdin: strings.NewReader(content)})
	if err != nil {
		t.Fatal(Failure(err))
	}
	return strings.TrimSpace(string(out))
}

func TestOpenBlobReaderMissingGit(t *testing.T) {
	e := testExecutor(t)
	t.Setenv("PATH", t.TempDir())
	reader, err := e.OpenBlobReader(context.Background())
	if err == nil {
		_ = reader.Close()
		t.Fatal("OpenBlobReader succeeded without git")
	}
	if got := clierr.From(err); got.Code != clierr.GitUnsupported || got.Message != "git is unavailable" || len(got.Hints) != 1 {
		t.Fatalf("missing git = %#v", got)
	}
}

func TestBlobReaderStreamsManyBlobs(t *testing.T) {
	e := testExecutor(t)
	ctx := context.Background()
	big := strings.Repeat("x\n", 300000)
	contents := []string{"", "a", "line\nwith newline\n", big, "\x00\xff binary"}
	oids := make([]string, len(contents))
	for i, content := range contents {
		oids[i] = writeBlob(t, e, content)
	}
	reader, err := e.OpenBlobReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, content := range contents {
		var out bytes.Buffer
		if err := reader.Copy(ctx, oids[i], int64(len(content)), &out); err != nil || out.String() != content {
			t.Fatalf("blob %d: %v (%d bytes)", i, err, out.Len())
		}
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBlobReaderRejectsWrongSizeAndMissingObjects(t *testing.T) {
	e := testExecutor(t)
	ctx := context.Background()
	oid := writeBlob(t, e, "hello")
	for name, run := range map[string]func(*BlobReader, *bytes.Buffer) error{
		"size":    func(r *BlobReader, out *bytes.Buffer) error { return r.Copy(ctx, oid, 4, out) },
		"missing": func(r *BlobReader, out *bytes.Buffer) error { return r.Copy(ctx, strings.Repeat("1", 40), 5, out) },
		"tree": func(r *BlobReader, out *bytes.Buffer) error {
			return r.Copy(ctx, mustRun(t, e, "mktree"), 0, out)
		},
	} {
		reader, err := e.OpenBlobReader(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := run(reader, &out); err == nil || out.Len() != 0 {
			t.Fatalf("%s: error %v, wrote %d bytes", name, err, out.Len())
		}
		if err := reader.Copy(ctx, oid, 5, &out); err == nil {
			t.Fatalf("%s: a failed reader must stay unusable", name)
		}
		_ = reader.Close()
	}
}

func TestBlobReaderCancellation(t *testing.T) {
	e := testExecutor(t)
	oid := writeBlob(t, e, "hello")
	ctx, cancel := context.WithCancel(context.Background())
	reader, err := e.OpenBlobReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	var out bytes.Buffer
	if err := reader.Copy(ctx, oid, 5, &out); err != context.Canceled {
		t.Fatalf("cancelled copy = %v", err)
	}
	_ = reader.Close()
}
