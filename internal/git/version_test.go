package git

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func TestParseVersion(t *testing.T) {
	for _, test := range []struct {
		input string
		want  Version
	}{
		{"git version 2.50.1 (Apple Git-155)\n", Version{2, 50, 1}},
		{"git version 2.45.0\n", Version{2, 45, 0}},
		{"git version 2.45", Version{2, 45, 0}},
		{"git version 2.45.0.rc1", Version{2, 45, 0}},
		{"git version 3.0.0", Version{3, 0, 0}},
	} {
		got, err := ParseVersion(test.input)
		if err != nil || got != test.want || got.String() != test.want.String() {
			t.Fatalf("ParseVersion(%q) = %v, %v; want %v", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"", "2.50.1", "git version nope", "git version 2", "git version 2.45garbage", "git version 999999999999999999999999.45.1"} {
		_, err := ParseVersion(input)
		if err == nil || clierr.From(err).Code != clierr.GitUnsupported {
			t.Fatalf("invalid version %q = %v", input, err)
		}
	}
}

func TestVersionCache(t *testing.T) {
	e := testExecutor(t)
	calls := 0
	ctx := WithInvocationObserver(context.Background(), func(args []string) {
		if len(args) != 1 || args[0] != "--version" {
			t.Fatalf("unexpected git call: %v", args)
		}
		calls++
	})
	check := func(want int) {
		t.Helper()
		calls = 0
		if err := e.CheckVersionCached(ctx); err != nil {
			t.Fatal(err)
		}
		if calls != want {
			t.Fatalf("version calls = %d; want %d", calls, want)
		}
	}
	check(1) // Missing cache.
	check(0) // Cache hit, including a fresh executor/process's view of the file.
	for _, field := range []string{"path", "size", "mtime", "version"} {
		t.Run(field, func(t *testing.T) {
			data, err := os.ReadFile(e.versionCachePath())
			if err != nil {
				t.Fatal(err)
			}
			var cached versionCache
			if err := json.Unmarshal(data, &cached); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "path":
				cached.Executable.Path += ".old"
			case "size":
				cached.Executable.Size++
			case "mtime":
				cached.Executable.Mtime++
			case "version":
				cached.Version = Version{2, 44, 0}
			}
			e.saveVersion(cached)
			check(1)
			check(0)
		})
	}
	for _, content := range []string{"corrupt", `{}`, `{"Executable":`, string(make([]byte, 8192))} {
		if err := os.WriteFile(e.versionCachePath(), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		check(1)
	}
	// An unreadable cache (a directory) and a failed cache replacement never
	// prevent a real check or turn a usable git into an error.
	if err := os.Remove(e.versionCachePath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.versionCachePath(), 0700); err != nil {
		t.Fatal(err)
	}
	check(1)
	check(1)
	if err := os.Remove(e.versionCachePath()); err != nil {
		t.Fatal(err)
	}
	check(1)
	calls = 0
	if err := e.CheckVersion(ctx); err != nil || calls != 1 {
		t.Fatalf("forced check = %v, %d calls", err, calls)
	}
	// Removing git from PATH invalidates even a previously good cache.
	t.Setenv("PATH", filepath.Join(t.TempDir(), "no-git"))
	if err := e.CheckVersionCached(ctx); err == nil || clierr.From(err).Code != clierr.GitUnsupported {
		t.Fatalf("missing executable with cache = %v", err)
	}
}

func TestVersionCacheExecutableChanges(t *testing.T) {
	e := testExecutor(t)
	path, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	path, err = filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	copyPath := filepath.Join(bin, "git")
	// Forward every argv to the installed git. In particular, --version is
	// real git output. Copying Apple's signed git binary is not executable
	// on macOS, so use a forwarding executable to test installation changes.
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(path, "'", "'\\''") + "' \"$@\"\n"
	if err := os.WriteFile(copyPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	calls := 0
	ctx := WithInvocationObserver(context.Background(), func([]string) { calls++ })
	if err := e.CheckVersionCached(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := e.CheckVersionCached(ctx); err != nil || calls != 2 {
		t.Fatalf("changed executable path: %d calls, %v", calls, err)
	}
	if err := e.CheckVersionCached(ctx); err != nil || calls != 2 {
		t.Fatalf("copied executable cache hit: %d calls, %v", calls, err)
	}
	stamp := time.Now().Add(time.Minute)
	if err := os.Chtimes(copyPath, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := e.CheckVersionCached(ctx); err != nil || calls != 3 {
		t.Fatalf("changed executable mtime: %d calls, %v", calls, err)
	}
	if err := os.WriteFile(copyPath, []byte(script+"# installation changed\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := e.CheckVersionCached(ctx); err != nil || calls != 4 {
		t.Fatalf("changed executable size: %d calls, %v", calls, err)
	}
}

func TestCheckVersion(t *testing.T) {
	for _, test := range []struct {
		version Version
		ok      bool
	}{
		{Version{1, 99, 9}, false}, {Version{2, 44, 99}, false},
		{Version{2, 45, 0}, true}, {Version{2, 50, 1}, true}, {Version{3, 0, 0}, true},
	} {
		err := CheckVersion(test.version)
		if (err == nil) != test.ok {
			t.Errorf("CheckVersion(%v) = %v", test.version, err)
		}
		if err != nil && clierr.From(err).Code != clierr.GitUnsupported {
			t.Errorf("wrong error: %v", err)
		}
	}
}

func TestActualVersion(t *testing.T) {
	executor := New(Config{Root: t.TempDir()})
	version, err := executor.Version(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckVersion(version); err != nil {
		t.Fatal(err)
	}
	if err := executor.CheckVersion(context.Background()); err != nil {
		t.Fatal(err)
	}
}
