package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func TestOnlySHA1ObjectNames(t *testing.T) {
	sha1, sha256 := strings.Repeat("a", 40), strings.Repeat("a", 64)
	for _, test := range []struct {
		name  string
		valid func(string) bool
	}{
		{"served object name", git.ValidObjectName},
		{"change feed", validFeedSHA},
		{"fork trailer", func(sha string) bool {
			_, ok := parseForkedFrom("apps/x@main@" + sha)
			return ok
		}},
		{"revision", func(rev string) bool {
			_, err := git.ParseRevision(rev, false)
			return err == nil
		}},
	} {
		if !test.valid(sha1) || test.valid(sha256) {
			t.Errorf("%s: 40 characters %v, 64 characters %v", test.name, test.valid(sha1), test.valid(sha256))
		}
	}
}

// Someone made the store's repository anew, or converted it, with plain git.
func TestSHA256StoreIsRefused(t *testing.T) {
	store := initStore(t, t.TempDir(), nil)
	if err := os.RemoveAll(store.GitDir); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", "--object-format=sha256", "--ref-format=reftable", store.GitDir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	var calls [][]string
	ctx := git.WithInvocationObserver(context.Background(), func(args []string) { calls = append(calls, args) })
	_, err := OpenStore(ctx, Options{Root: store.Root})
	wantCode(t, err, clierr.UnsupportedFormat)
	if len(calls) != 0 {
		t.Errorf("refusing it ran git: %v", calls)
	}
}

// git takes the object format of a new repository from the environment or the
// user's config unless it is told.
func TestInitMakesSHA1Store(t *testing.T) {
	home := t.TempDir()
	putFile(t, filepath.Join(home, ".gitconfig"), "[init]\n\tdefaultObjectFormat = sha256\n")
	t.Setenv("HOME", home)
	t.Setenv("GIT_DEFAULT_HASH", "sha256")
	var args []string
	ctx := git.WithInvocationObserver(context.Background(), func(call []string) {
		if call[0] == "init" {
			args = call
		}
	})
	store, err := Init(ctx, Options{Root: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, store.Executor(), "rev-parse", "--show-object-format"); got != "sha1" {
		t.Fatalf("object format = %s", got)
	}
	// Git 3 makes SHA-256 repositories unless asked, whatever the environment.
	if !strings.Contains(strings.Join(args, " "), "--object-format=sha1") {
		t.Errorf("git init %v doesn't name the format", args)
	}
	if _, err := OpenStore(context.Background(), Options{Root: store.Root}); err != nil {
		t.Fatal(err)
	}
}
