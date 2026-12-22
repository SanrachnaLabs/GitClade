package engine

// The archive export where the file system can't make hard links.

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func noLinks(string, string) error {
	return &os.LinkError{Op: "link", Err: syscall.ENOTSUP}
}

// failAfter reads n bytes of r and then calls fail.
type failAfter struct {
	r    io.Reader
	n    int
	fail func() error
}

func (f *failAfter) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, f.fail()
	}
	n, err := f.r.Read(p[:min(len(p), f.n)])
	f.n -= n
	return n, err
}

func TestExportArchiveWithoutHardLinks(t *testing.T) {
	s := projectStore(t)
	p := exportFixture(t, s, "apps/nolink")
	ctx := context.Background()
	dir := t.TempDir()
	for _, format := range []string{"tar", "tgz"} {
		s.linkArchive, s.archiveFallback = nil, nil
		linked := filepath.Join(dir, "linked."+format)
		if _, err := s.Export(ctx, p.Project, ExportOptions{To: linked, Format: format}, nil); err != nil {
			t.Fatal(err)
		}
		s.linkArchive = noLinks
		copied := filepath.Join(dir, "copied."+format)
		if _, err := s.Export(ctx, p.Project, ExportOptions{To: copied, Format: format}, nil); err != nil {
			t.Fatal(err)
		}
		want, _ := os.ReadFile(linked)
		got, _ := os.ReadFile(copied)
		info, err := os.Stat(copied)
		if err != nil || len(want) == 0 || !reflect.DeepEqual(got, want) || info.Mode().Perm() != 0o644 {
			t.Fatalf("%s: %d bytes, want %d, %v", format, len(got), len(want), err)
		}
	}
	if got := siblings(t, dir); !reflect.DeepEqual(got, []string{"copied.tar", "copied.tgz", "linked.tar", "linked.tgz"}) {
		t.Fatalf("leftovers: %v", got)
	}
}

func TestExportArchiveWithoutHardLinksKeepsOtherFiles(t *testing.T) {
	s := projectStore(t)
	p := exportFixture(t, s, "apps/nolinkrace")
	dir := t.TempDir()
	target := filepath.Join(dir, "a.tar")
	s.linkArchive = noLinks
	// The target appears after every check, just before clade writes it.
	s.archiveFallback = func(r io.Reader) io.Reader {
		putFile(t, target, "precious")
		return r
	}
	_, err := s.Export(context.Background(), p.Project, ExportOptions{To: target, Format: "tar"}, nil)
	if data, _ := os.ReadFile(target); string(data) != "precious" {
		t.Fatalf("the other file was overwritten: %d bytes, err %v", len(data), err)
	}
	wantCode(t, err, clierr.ExportTargetExists)
	if got := siblings(t, dir); !reflect.DeepEqual(got, []string{"a.tar"}) {
		t.Fatalf("leftovers: %v", got)
	}
}

func TestExportArchiveWithoutHardLinksLeavesNoPartialFile(t *testing.T) {
	s := projectStore(t)
	p := exportFixture(t, s, "apps/nolinkfail")
	dir := t.TempDir()
	target := filepath.Join(dir, "a.tar")
	s.linkArchive = noLinks
	broken := errors.New("broken disk")
	ctx, cancel := context.WithCancel(context.Background())
	for _, c := range []struct {
		fail func() error
		want error
	}{
		{func() error { return broken }, broken},
		{func() error { cancel(); return nil }, context.Canceled},
	} {
		halfway := false
		s.archiveFallback = func(r io.Reader) io.Reader {
			return &failAfter{r: r, n: 512, fail: func() error {
				info, err := os.Stat(target)
				halfway = err == nil && info.Size() == 512
				return c.fail()
			}}
		}
		_, err := s.Export(ctx, p.Project, ExportOptions{To: target, Format: "tar"}, nil)
		if !halfway || !errors.Is(err, c.want) {
			t.Fatalf("halfway %v, err %v, want %v", halfway, err, c.want)
		}
		if got := siblings(t, dir); len(got) != 0 {
			t.Fatalf("left behind: %v", got)
		}
	}
	// A full disk is not a missing feature: no copy is tried.
	s.linkArchive = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.ENOSPC} }
	s.archiveFallback = func(r io.Reader) io.Reader { t.Error("copied after a full disk"); return r }
	_, err := s.Export(context.Background(), p.Project, ExportOptions{To: target, Format: "tar"}, nil)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("target was left: %v", err)
	}
}
