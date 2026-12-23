package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// builds is a clone's build step that makes a .git folder and two entries.
func builds(t *testing.T, during func()) func(string) error {
	return func(dir string) error {
		putFile(t, filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
		putFile(t, filepath.Join(dir, "a.txt"), "a")
		putFile(t, filepath.Join(dir, "z", "file"), "z")
		during()
		return nil
	}
}

func TestBuildCloneUndoesWhatItMovedWhenANameIsTaken(t *testing.T) {
	target := filepath.Join(t.TempDir(), "work")
	// Another clone got there first: its .git stays as it is.
	err := BuildClone(context.Background(), target, builds(t, func() {
		putFile(t, filepath.Join(target, ".git", "HEAD"), "theirs")
	}))
	wantCode(t, err, clierr.CloneTargetExists)
	if data, _ := os.ReadFile(filepath.Join(target, ".git", "HEAD")); string(data) != "theirs" {
		t.Errorf("HEAD = %q", data)
	}
	if got := siblings(t, target); !reflect.DeepEqual(got, []string{".git"}) {
		t.Errorf("target = %v", got)
	}

	// The last name is taken, after .git and a.txt have moved.
	target = t.TempDir()
	err = BuildClone(context.Background(), target, builds(t, func() {
		putFile(t, filepath.Join(target, "z"), "mine")
	}))
	wantCode(t, err, clierr.CloneTargetExists)
	if data, _ := os.ReadFile(filepath.Join(target, "z")); string(data) != "mine" {
		t.Errorf("z = %q", data)
	}
	if got := siblings(t, target); !reflect.DeepEqual(got, []string{"z"}) {
		t.Errorf("target = %v", got)
	}
}

func TestBuildCloneCancelledAfterBuilding(t *testing.T) {
	target := filepath.Join(t.TempDir(), "work")
	ctx, cancel := context.WithCancel(context.Background())
	if err := BuildClone(ctx, target, builds(t, cancel)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("target was left: %v", err)
	}
}

func TestMoveNewNeverReplaces(t *testing.T) {
	kinds := map[string]func(t *testing.T, path, content string){
		"file": putFile,
		"folder": func(t *testing.T, path, content string) {
			putFile(t, filepath.Join(path, "in"), content)
		},
		"empty folder": func(t *testing.T, path, _ string) {
			if err := os.Mkdir(path, 0755); err != nil {
				t.Fatal(err)
			}
		},
		"link": func(t *testing.T, path, content string) {
			if err := os.Symlink("nowhere-"+content, path); err != nil {
				t.Fatal(err)
			}
		},
	}
	// describe says what is at path, without following a link.
	describe := func(path string) string {
		info, err := os.Lstat(path)
		if err != nil {
			return "nothing"
		}
		if info.Mode()&os.ModeSymlink != 0 {
			to, _ := os.Readlink(path)
			return "link " + to
		}
		if info.IsDir() {
			data, _ := os.ReadFile(filepath.Join(path, "in"))
			return "folder " + string(data)
		}
		data, _ := os.ReadFile(path)
		return "file " + string(data)
	}
	for from, make := range kinds {
		for onto, taken := range kinds {
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
			make(t, src, "ours")
			taken(t, dst, "theirs")
			want, theirs := describe(src), describe(dst)
			if err := moveNew(src, dst); err == nil {
				t.Errorf("%s replaced %s", from, onto)
			}
			if describe(src) != want || describe(dst) != theirs {
				t.Errorf("%s onto %s: %q, %q", from, onto, describe(src), describe(dst))
			}
		}
		dir := t.TempDir()
		src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
		make(t, src, "ours")
		want := describe(src)
		if err := moveNew(src, dst); err != nil || describe(dst) != want || describe(src) != "nothing" {
			t.Errorf("move of a %s: %v, %q", from, err, describe(dst))
		}
	}
}

func TestCopyNewFile(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst")
	ctx := context.Background()
	if err := copyNewFile(ctx, dst, strings.NewReader("content"), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dst)
	if data, _ := os.ReadFile(dst); err != nil || string(data) != "content" || info.Mode().Perm() != 0o755 {
		t.Fatalf("copy = %q, %v", data, err)
	}
	if err := copyNewFile(ctx, dst, strings.NewReader("other"), 0o644); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("onto an existing file: %v", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "content" {
		t.Fatalf("existing file = %q", data)
	}
	broken := errors.New("broken")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for want, in := range map[error]struct {
		ctx context.Context
		src io.Reader
	}{
		broken:           {ctx, io.MultiReader(strings.NewReader("half"), failingReader{broken})},
		context.Canceled: {cancelled, strings.NewReader("never")},
	} {
		partial := filepath.Join(dir, "partial")
		if err := copyNewFile(in.ctx, partial, in.src, 0o644); !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
		if _, err := os.Lstat(partial); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("partial file was left: %v", err)
		}
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }
