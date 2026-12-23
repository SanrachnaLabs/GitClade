package integration

// <root>/.store/config as clade, a clone and a running server use it.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func storeConfig(t *testing.T, root, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".store", "config"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// A push is held to the store's limit, and a server that is already running
// picks up an edit of the file.
func TestPushUsesTheConfiguredFileSize(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"local", "server"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			root := seeded(t)
			var c *clone
			if mode == "local" {
				c = cloneOf(t, root, "apps/site")
			} else {
				tok := token(t, root, "t", "agent:served", "--project", "apps/*")
				c = startServer(t, root).mustClone(t, tok, "apps/site")
			}
			refused := func(code string, want ...string) {
				t.Helper()
				before := refSnapshot(t, root)
				r := c.git("push", "origin", "main")
				if r.code == 0 {
					t.Fatal("the push was accepted")
				}
				mustContain(t, r.stderr, append(want, code)...)
				if strings.Contains(r.stderr, root) && mode == "server" {
					t.Errorf("a client was told the store's path:\n%s", r.stderr)
				}
				if refSnapshot(t, root) != before {
					t.Error("a refused push changed the store")
				}
			}
			c.commit("big.bin", strings.Repeat("x", 3000), "Add a file of 3000 bytes")
			storeConfig(t, root, "[limits]\n\tmaxFileSize = 2k\n")
			refused("FILE_TOO_LARGE", "files over the 2 KiB limit", "big.bin (3000 bytes)", "limits.maxFileSize", ".gitignore")
			storeConfig(t, root, "[limits]\n\tmaxFileSise = 4k\n")
			refused("INVALID_CONFIG", ".store/config", "limits.maxfilesise", "limits.maxFileSize", "trash.keepDays")
			storeConfig(t, root, "[limits]\n\tmaxFileSize = 4k\n")
			c.mustPush("origin", "main")
			mustRun(t, root, "verify")
		})
	}
}

func TestConfigInTheCommandLine(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	workspace := filepath.Join(root, "apps", "site")
	storeConfig(t, root, "[limits]\nmaxFileSize = 1m\n[trash]\nkeepDays = 0\n")
	if err := os.WriteFile(filepath.Join(workspace, "big.bin"), make([]byte, 1<<20+1), 0644); err != nil {
		t.Fatal(err)
	}
	r := run(root, "commit", "apps/site", "-m", "big")
	if r.code != 1 {
		t.Fatalf("commit: %d %s", r.code, r.stderr)
	}
	mustContain(t, r.stderr, "FILE_TOO_LARGE: files are over the 1 MiB limit", "big.bin", "limits.maxFileSize")
	if err := os.Remove(filepath.Join(workspace, "big.bin")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, root, "delete", "apps/site", "--confirm", "apps/site")
	mustContain(t, mustRun(t, root, "maintain").stdout, "trash removed: 1")
	mustRun(t, root, "undelete", "apps/site")
	mustRun(t, root, "verify")
	mustRun(t, root, "stats")

	storeConfig(t, root, "[trash]\nkeepDays = soon\n")
	r = run(root, "--json", "maintain")
	if r.code != 1 {
		t.Fatalf("maintain: %d %s", r.code, r.stderr)
	}
	mustContain(t, r.stderr, `"code":"INVALID_CONFIG"`, "trash.keepDays", ".store/config")
	// Reading is not held up by a file it doesn't need.
	mustRun(t, root, "log", "apps/site")
	mustRun(t, root, "list")
	mustRun(t, root, "verify")
	// A server doesn't start with it.
	serve := command(root, "serve", "--listen", "127.0.0.1:0")
	// Stops the test from hanging if the server starts after all.
	stop := time.AfterFunc(30*time.Second, func() { _ = serve.Process.Kill() })
	defer stop.Stop()
	r = collect(serve)
	if r.code != 1 {
		t.Fatalf("serve: %d %s", r.code, r.stderr)
	}
	mustContain(t, r.stderr, "INVALID_CONFIG")
}
