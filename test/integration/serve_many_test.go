package integration

// Clone and push name every branch in one request, so neither may have a limit
// on the number of branches.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitInput runs git with stdin and requires success.
func gitInput(t *testing.T, dir string, env []string, stdin string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
	if r := collect(cmd); r.code != 0 {
		t.Fatalf("git %v: exit %d\n%s\n%s", args, r.code, r.stdout, r.stderr)
	}
}

func countRefs(listing string) int { return len(strings.Fields(listing)) }

// TestServeClonesMoreThan1024Branches: every branch is on a commit of its own,
// and the fetch of a clone names them all.
func TestServeClonesMoreThan1024Branches(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	storeDir := filepath.Join(root, ".store", "repo.git")

	// With main, 1,101 branches: one git process for the commits and one for
	// the refs.
	const count = 1100
	base := gitRun(t, root, "rev-parse", mainRef("apps/site"))
	var commits bytes.Buffer
	for i := 1; i <= count; i++ {
		text := fmt.Sprintf("branch %d", i)
		fmt.Fprintf(&commits, "commit refs/tmp/many\nmark :%d\ncommitter agent:t <t@agent.clade.invalid> 1700000000 +0000\ndata %d\n%s\nfrom %s\n\n", i, len(text), text, base)
	}
	marks := filepath.Join(t.TempDir(), "marks")
	gitInput(t, storeDir, gitEnv(t), commits.String(), "fast-import", "--quiet", "--force", "--export-marks="+marks)
	data, err := os.ReadFile(marks)
	if err != nil {
		t.Fatal(err)
	}
	refs := "delete refs/tmp/many\n"
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		_, sha, _ := strings.Cut(line, " ")
		refs += fmt.Sprintf("create refs/heads/projects/apps/site/_b/b%d %s\n", i, sha)
	}
	gitInput(t, storeDir, gitEnv(t), refs, "update-ref", "--stdin")

	s := startServer(t, root)
	c := s.mustClone(t, tok, "apps/site")
	if n := countRefs(c.mustGit("for-each-ref", "--format=%(refname)", "refs/remotes/origin/b*")); n != count {
		t.Fatalf("the clone has %d of %d branches", n, count)
	}
}

// TestServePushesMoreThan100Branches: a push names all its refs in one request.
func TestServePushesMoreThan100Branches(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	s := startServer(t, root)
	c := s.mustClone(t, tok, "apps/site")
	// The branches share one new commit: the count of refs is what matters here.
	c.commit("many.txt", "many\n", "Many branches")
	head := c.mustGit("rev-parse", "HEAD")
	var refs string
	for i := 0; i < 101; i++ {
		refs += fmt.Sprintf("create refs/heads/p%d %s\n", i, head)
	}
	gitInput(t, c.dir, c.env, refs, "update-ref", "--stdin")
	c.mustPush("-q", "origin", "refs/heads/p*:refs/heads/p*")
	got := gitRun(t, root, "for-each-ref", "--format=%(objectname)", "refs/heads/projects/apps/site/_b/p*")
	if got != strings.TrimSpace(strings.Repeat(head+"\n", 101)) {
		t.Fatalf("the store has %d of 101 pushed branches at the pushed commit", countRefs(got))
	}
}
