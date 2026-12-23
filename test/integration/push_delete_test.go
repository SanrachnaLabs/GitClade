package integration

// A branch delete pushed through git carries the head git listed. Somebody who
// commits between that listing and the delete must not lose the branch. git
// lists again on every push, so a pre-push hook, which git runs between the two,
// is where the somebody works.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// beforePush makes command run between git's listing and its push.
func (c *clone) beforePush(command string) {
	c.t.Helper()
	c.write(".git/hooks/pre-push", "#!/bin/sh\nunset GIT_DIR\n"+command+" >/dev/null\n")
	if err := os.Chmod(filepath.Join(c.dir, ".git", "hooks", "pre-push"), 0755); err != nil {
		c.t.Fatal(err)
	}
}

func TestPushStaleBranchDelete(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"local", "server"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			root := seeded(t)
			mustRun(t, root, "branch", "create", "apps/site", "agent/fix")
			var c *clone
			if mode == "local" {
				c = cloneOf(t, root, "apps/site")
			} else {
				tok := token(t, root, "t", "agent:integration", "--project", "apps/*")
				c = startServer(t, root).mustClone(t, tok, "apps/site")
			}
			clade := "'" + binary + "' --root '" + root + "' --actor agent:colleague "
			workspace := filepath.Join(root, ".store", "branches", "apps", "site", "_b", "agent", "fix")
			c.beforePush("echo more >>'" + workspace + "/theirs.txt' && " + clade + "commit apps/site -b agent/fix -m Theirs")
			head := func() string {
				return gitRun(t, root, "for-each-ref", "--format=%(objectname)", "refs/heads/projects/apps/site/_b/agent/fix")
			}
			for _, args := range [][]string{
				{"push", "--dry-run", "origin", "--delete", "agent/fix"},
				{"push", "origin", "--delete", "agent/fix"},
				{"push", "--force", "origin", ":agent/fix"},
			} {
				before := head()
				r := c.git(args...)
				if r.code == 0 {
					t.Fatalf("%v: a stale delete was accepted:\n%s", args, r.stderr)
				}
				mustContain(t, r.stderr, "[remote rejected]", "HEAD_MOVED", "git pull --no-rebase")
				if after := head(); after == "" || after == before {
					t.Fatalf("%v: head %q, was %q (the colleague's commit must be there)", args, after, before)
				}
				if got := gitRun(t, root, "for-each-ref", "refs/clade/deleted/"); got != "" {
					t.Errorf("%v: deleted refs: %s", args, got)
				}
				if _, err := os.Stat(filepath.Join(workspace, "theirs.txt")); err != nil {
					t.Errorf("%v: workspace: %v", args, err)
				}
				if entries, err := os.ReadDir(filepath.Join(root, ".store", "trash")); err != nil || len(entries) != 0 {
					t.Errorf("%v: trash = %v, %v", args, entries, err)
				}
			}
			// The next push lists again, sees the new head and may delete it.
			if err := os.Remove(filepath.Join(c.dir, ".git", "hooks", "pre-push")); err != nil {
				t.Fatal(err)
			}
			c.mustPush("origin", "--delete", "agent/fix")
			if got := head(); got != "" {
				t.Errorf("branch left at %s", got)
			}

			// git sends a delete of a full ref name it never saw listed. That means
			// "no such branch", so one made since stays.
			c.beforePush(clade + "branch create apps/site agent/late")
			for _, args := range [][]string{
				{"push", "--dry-run", "origin", ":refs/heads/agent/late"},
				{"push", "origin", ":refs/heads/agent/late"},
			} {
				if args[1] != "--dry-run" {
					// The hook makes it again, after git has listed.
					mustRun(t, root, "branch", "delete", "apps/site", "agent/late", "--confirm", "agent/late")
				}
				r := c.git(args...)
				if r.code == 0 || !strings.Contains(r.stderr, "HEAD_MOVED") {
					t.Fatalf("%v: a delete of an unlisted branch: %d\n%s", args, r.code, r.stderr)
				}
				mustContain(t, mustRun(t, root, "branch", "list", "apps/site").stdout, "agent/late")
			}
			fsck(t, root)
		})
	}
}
