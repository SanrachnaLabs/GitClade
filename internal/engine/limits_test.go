package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// fastImport feeds one git fast-import in the clone, so that a test with tens
// of thousands of files or commits starts no process per item.
func (c *cloneFixture) fastImport(stream string) {
	c.t.Helper()
	cmd := exec.Command("git", "fast-import", "--quiet")
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdin = strings.NewReader(stream)
	if out, err := cmd.CombinedOutput(); err != nil {
		c.t.Fatalf("git fast-import: %v\n%s", err, out)
	}
}

// Clade has no limit on the number of files of a project, nor on the new
// commits of a push.
func TestNoLimitOnFiles(t *testing.T) {
	s := projectStore(t)
	workspace := s.WorkspacePath("apps/site")
	if err := os.MkdirAll(workspace, 0755); err != nil {
		t.Fatal(err)
	}
	const files = 20001
	for i := 0; i < files; i++ {
		if err := os.WriteFile(filepath.Join(workspace, fmt.Sprintf("f%05d", i)), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if _, err := s.Create(ctx, projectOptions(), "apps/site", CreateOptions{Message: "Create project", Adopt: true}); err != nil {
		t.Fatal(err)
	}
	c := newCloneFixture(t, s, "apps/site")
	old := branchHead(t, s, "apps/site", MainBranch)
	tip := c.commit("one-more", "x\n", "Add one more")
	if _, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", tip, old)); err != nil {
		t.Fatal(err)
	}
}

func TestNoLimitOnPushedCommits(t *testing.T) {
	s := projectStore(t)
	createProject(t, s, "apps/site", map[string]string{"a.txt": "a\n"})
	c := newCloneFixture(t, s, "apps/site")
	old := branchHead(t, s, "apps/site", MainBranch)
	const commits = 50001
	var stream strings.Builder
	for i := 0; i < commits; i++ {
		stream.WriteString("commit refs/heads/main\ncommitter agent:builder-7 <b@agent.clade.invalid> 1800000000 +0000\ndata 2\nc\n")
		if i == 0 {
			stream.WriteString("from " + old + "\n")
		}
	}
	c.fastImport(stream.String())
	tip := c.git("rev-parse", "main")
	result, err := s.Receive(context.Background(), projectOptions(), c.request("apps/site", "refs/heads/main", tip, old))
	if err != nil {
		t.Fatal(err)
	}
	if result.Commits != commits || branchHead(t, s, "apps/site", MainBranch) != tip {
		t.Errorf("result = %+v", result)
	}
}

// A fork that follows its parent has its merges checked against the upstream.
// That costs no git process per merge: a long history would take minutes.
func TestPushedMergesCostNoProcessEach(t *testing.T) {
	processes := func(merges int) int {
		s := projectStore(t)
		createProject(t, s, "apps/template", map[string]string{"a.txt": "a\n"})
		if _, err := s.Fork(context.Background(), projectOptions(), "apps/template", "apps/site", ForkOptions{}); err != nil {
			t.Fatal(err)
		}
		c := newCloneFixture(t, s, "apps/site")
		old := branchHead(t, s, "apps/site", MainBranch)
		head := old
		var stream strings.Builder
		const who = "committer agent:builder-7 <b@agent.clade.invalid> 1800000000 +0000\ndata 2\nc\n"
		for i := 0; i < merges; i++ {
			fmt.Fprintf(&stream, "commit refs/heads/side\nmark :%d\n%sfrom %s\n\n", 2*i+1, who, head)
			fmt.Fprintf(&stream, "commit refs/heads/main\nmark :%d\n%sfrom %s\nmerge :%d\n\n", 2*i+2, who, head, 2*i+1)
			head = fmt.Sprintf(":%d", 2*i+2)
		}
		c.fastImport(stream.String())
		count := 0
		ctx := git.WithInvocationObserver(context.Background(), func([]string) { count++ })
		result, err := s.Receive(ctx, projectOptions(), c.request("apps/site", "refs/heads/main", c.git("rev-parse", "main"), old))
		if err != nil {
			t.Fatal(err)
		}
		if result.Commits != 2*merges {
			t.Errorf("commits = %d", result.Commits)
		}
		return count
	}
	if few, many := processes(2), processes(30); few != many {
		t.Errorf("git processes: %d for 2 merges, %d for 30", few, many)
	}
}
