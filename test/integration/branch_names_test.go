package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Branch names with capitals, dots and underscores, and ones at the limit,
// through clone, push and fetch, against a store and against a server.
func TestBranchNamesThroughGit(t *testing.T) {
	t.Parallel()
	long := []string{strings.Repeat("L", 200), "aa/" + strings.Repeat("a/", 98) + "a"}
	for _, transport := range []string{"store", "server"} {
		transport := transport // go.mod is at 1.21
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			root := seeded(t)
			mustRun(t, root, "branch", "create", "apps/site", "Release/v1.2_x-y")
			mustRun(t, root, "branch", "create", "apps/site", "fix")
			var open func(args ...string) *clone
			if transport == "store" {
				open = func(args ...string) *clone { return cloneOf(t, root, "apps/site", args...) }
			} else {
				tok := token(t, root, "builder-7", "agent:builder-7", "--project", "apps/*")
				s := startServer(t, root)
				open = func(args ...string) *clone { return s.mustClone(t, tok, "apps/site", args...) }
			}
			c := open("-b", "Release/v1.2_x-y")
			c.mustGit("config", "user.name", "agent:jane")
			if got := c.mustGit("rev-parse", "--abbrev-ref", "HEAD"); got != "Release/v1.2_x-y" {
				t.Fatalf("checked out %s", got)
			}
			other := open()

			// An existing branch, then new ones, as an ordinary git user would.
			c.commit("release.txt", "1\n", "Release")
			c.mustPush("origin", "Release/v1.2_x-y")
			for _, name := range append([]string{"release/v2.0", "Feature_x", "fix_a.b/_b", "a.index/b"}, long...) {
				if name == "release/v2.0" {
					name = "Release/v2.0" // the folder is already Release
				}
				c.mustPush("origin", "HEAD:refs/heads/"+name)
				if got, want := gitRun(t, root, "rev-parse", "refs/heads/projects/apps/site/_b/"+name), c.mustGit("rev-parse", "HEAD"); got != want {
					t.Fatalf("%s = %s, want %s", name, got, want)
				}
			}
			other.mustGit("fetch", "-q", "origin")
			remote := other.mustGit("for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes/origin")
			mustContain(t, remote, append([]string{"Release/v1.2_x-y", "Release/v2.0", "Feature_x", "fix_a.b/_b"}, long...)...)

			// A push can't make a name that differs only in capitals, or delete
			// a branch under other capitals than its own.
			before := refSnapshot(t, root)
			for _, name := range []string{"Fix", "feature_x", "release/v3", "Main"} {
				r := c.git("push", "origin", "HEAD:refs/heads/"+name)
				if r.code == 0 || !strings.Contains(r.stderr, "BRANCH_NAME_CONFLICT") {
					t.Errorf("push of %s: %d\n%s", name, r.code, r.stderr)
				}
			}
			if r := c.git("push", "origin", ":refs/heads/Fix"); r.code == 0 {
				t.Errorf("deleted Fix:\n%s", r.stderr)
			}
			if after := refSnapshot(t, root); after != before {
				t.Errorf("a refused push changed the refs:\n%s", after)
			}
			c.mustPush("origin", ":refs/heads/Feature_x")
			for _, name := range long {
				c.mustPush("origin", ":refs/heads/"+name)
			}
			if _, err := os.Stat(filepath.Join(root, ".store", "branches", "apps", "site", "_b", "Release", "v1.2_x-y", "release.txt")); err != nil {
				t.Error(err)
			}
			if out := mustRun(t, root, "verify").stdout; !strings.Contains(out, "0 errors, 0 warnings") {
				t.Errorf("verify:\n%s", out)
			}
		})
	}
}
