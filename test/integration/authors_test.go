package integration

// A commit made with git may have any author name (spec 30): clade records who
// pushed it separately.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// as commits everything in the clone under another author name.
func (c *clone) as(author, name, content, message string) {
	c.t.Helper()
	c.write(name, content)
	c.mustGit("add", "-A")
	c.mustGit("commit", "-q", "-m", message, "--author", author+" <someone@example.com>")
}

func TestAnyAuthorNameIsPushed(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"local", "server"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			root := seeded(t)
			pusher := "agent:integration"
			var c *clone
			if mode == "local" {
				c = cloneOf(t, root, "apps/site")
			} else {
				pusher = "agent:served"
				tok := token(t, root, "t", pusher, "--project", "apps/*")
				c = startServer(t, root).mustClone(t, tok, "apps/site")
			}
			cursor := jsonLines(t, mustRun(t, root, "--json", "changes").stdout)
			c.as("Jane Doe", "a.txt", "a\n", "By Jane")
			c.as("Zoë Łukasz-Ångström", "b.txt", "b\n", "By Zoë")
			c.mustPush("origin", "main")

			lines := strings.Split(mustRun(t, root, "log", "apps/site").stdout, "\n")
			mustContain(t, lines[0], "Zoë Łukasz-Ångström", "By Zoë (pushed by "+pusher+")")
			mustContain(t, lines[1], "Jane Doe", "By Jane (pushed by "+pusher+")")
			mustContain(t, mustRun(t, root, "log", "apps/site", "--full", "--limit", "1").stdout,
				"actor: Zoë Łukasz-Ångström", "pushed by: "+pusher)
			entries := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--limit", "2").stdout)
			for i, author := range []string{"Zoë Łukasz-Ångström", "Jane Doe"} {
				if e := entries[i]; e["actor"] != author || e["pushed_by"] != pusher || e["pushed"] != true || e["op"] != "commit" {
					t.Errorf("log --json = %v", e)
				}
			}
			since := cursor[len(cursor)-1]["cursor"].(string)
			changes := mustRun(t, root, "changes", "--since", since).stdout
			mustContain(t, changes, "apps/site", "push", pusher)
			mustRun(t, root, "info", "apps/site")
			mustRun(t, root, "status", "apps/site")
			mustRun(t, root, "verify")
			fsck(t, root)
		})
	}
}

// A name may hold anything a commit header can. Printed text shows control
// characters escaped, so that they can't drive the terminal; JSON has the name
// as it is.
func TestAuthorNameIsSafeForTheTerminal(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	c := cloneOf(t, root, "apps/site")
	name := "Eve\x1b[2J\r\u202egnp\u009bm"
	c.as(name, "a.txt", "a\n", "Odd name")
	c.mustPush("origin", "main")
	shown := `Eve\x1b[2J\r\u202egnp\u009bm`
	for _, args := range [][]string{{"log", "apps/site"}, {"log", "apps/site", "--full"}} {
		out := mustRun(t, root, args...).stdout
		mustContain(t, out, shown)
		for _, raw := range []string{"\x1b", "\r", "\u202e", "\u009b"} {
			if strings.Contains(out, raw) {
				t.Errorf("clade %v printed %q", args, raw)
			}
		}
	}
	if got := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--limit", "1").stdout)[0]["actor"]; got != name {
		t.Errorf("actor = %q, want %q", got, name)
	}
}

func TestExistingRepositoryIsBroughtIn(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	old := &clone{t: t, dir: t.TempDir(), env: gitEnv(t, "GIT_AUTHOR_NAME=Ada Lovelace", "GIT_AUTHOR_EMAIL=ada@example.com")}
	old.mustGit("init", "-q", "--initial-branch=main")
	old.commit("engine.txt", "1\n", "Start the engine")
	old.as("José Núñez", "engine.txt", "2\n", "Tune the engine")
	imported := old.mustGit("rev-parse", "HEAD")

	c := cloneOf(t, root, "apps/site")
	c.mustGit("fetch", "-q", old.dir, "main")
	c.mustGit("merge", "-q", "--allow-unrelated-histories", "--no-edit", "FETCH_HEAD")
	c.mustPush("origin", "main")

	entries := jsonLines(t, mustRun(t, root, "--json", "log", "apps/site", "--rev", imported).stdout)
	if len(entries) != 2 || entries[0]["actor"] != "José Núñez" || entries[1]["actor"] != "Ada Lovelace" ||
		entries[0]["pushed_by"] != "agent:integration" || entries[1]["pushed_by"] != "agent:integration" {
		t.Errorf("imported history = %v", entries)
	}
	if data, err := os.ReadFile(filepath.Join(root, "apps", "site", "engine.txt")); err != nil || string(data) != "2\n" {
		t.Errorf("workspace: %q, %v", data, err)
	}
	fsck(t, root)
}

func TestEmptyAuthorNameIsRefused(t *testing.T) {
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
			// git commit refuses an empty name, so the object is written by hand.
			raw := "tree " + c.mustGit("rev-parse", "HEAD^{tree}") + "\nparent " + c.mustGit("rev-parse", "HEAD") +
				"\nauthor  <nobody@example.com> 1800000000 +0000\ncommitter c <c@example.com> 1800000000 +0000\n\nNameless\n"
			file := filepath.Join(t.TempDir(), "commit")
			if err := os.WriteFile(file, []byte(raw), 0644); err != nil {
				t.Fatal(err)
			}
			c.mustGit("update-ref", "refs/heads/main", c.mustGit("hash-object", "-t", "commit", "-w", file))
			before := refSnapshot(t, root)
			r := c.git("push", "origin", "main")
			if r.code == 0 {
				t.Fatal("the push was accepted")
			}
			mustContain(t, r.stderr, "INVALID_AUTHOR", "no author name", "git commit --amend --reset-author")
			if refSnapshot(t, root) != before {
				t.Error("a refused push changed the store")
			}
		})
	}
}
