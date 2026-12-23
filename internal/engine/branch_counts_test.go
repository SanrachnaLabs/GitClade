package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// Branches counts every branch against main in one git process, and must give
// what two rev-list runs per branch gave.
func TestBranchCountsAgainstMain(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	ctx := context.Background()
	p := createProject(t, s, "apps/counts", map[string]string{"a.txt": "a\n"})
	ref := func(name string) string { return s.BranchRef(p.Project, name) }
	var stream strings.Builder
	stamp := 1800000000 // one each, or equal commits would be one commit
	commits := func(branch, from string, n int) {
		for i := 0; i < n; i++ {
			stamp++
			fmt.Fprintf(&stream, "commit %s\ncommitter a <a@b> %d +0000\ndata 2\nc\n", ref(branch), stamp)
			if i == 0 && from != "" {
				fmt.Fprintf(&stream, "from %s\n", from)
			}
			stream.WriteString("\n")
		}
	}
	// main: 1,200 commits after the first one, marks to branch off on the way.
	createBranch(t, s, p.Project, "none-yet", "")
	commits("main", p.Head, 100)
	commits("both", ref("main"), 7)
	commits("main", "", 1100)
	commits("ahead", ref("main"), 3)
	commits("far-ahead", ref("main"), 1005)
	commits("unrelated", "", 2)
	fmt.Fprintf(&stream, "reset %s\nfrom %s\n\n", ref("same"), ref("main"))
	if _, err := s.Executor().Run(ctx, []string{"fast-import", "--quiet"}, git.RunOptions{Stdin: strings.NewReader(stream.String())}); err != nil {
		t.Fatal(git.Failure(err))
	}

	processes := func() ([]BranchInfo, int) {
		count := 0
		branches, err := s.Branches(git.WithInvocationObserver(ctx, func([]string) { count++ }), p.Project)
		if err != nil {
			t.Fatal(err)
		}
		return branches, count
	}
	branches, few := processes()
	main := branches[0].Head
	got := map[string]string{}
	for _, b := range branches[1:] {
		ahead, err := s.Executor().CountCommits(ctx, b.Head, main, aheadBehindCap)
		if err != nil {
			t.Fatal(err)
		}
		behind, err := s.Executor().CountCommits(ctx, main, b.Head, aheadBehindCap)
		if err != nil {
			t.Fatal(err)
		}
		if b.Ahead != ahead || b.Behind != behind {
			t.Errorf("%s: ahead %d behind %d, rev-list says %d and %d", b.Name, b.Ahead, b.Behind, ahead, behind)
		}
		got[b.Name] = fmt.Sprintf("%d/%d", b.Ahead, b.Behind)
	}
	want := map[string]string{"none-yet": "0/1001", "both": "7/1001", "ahead": "3/0", "far-ahead": "1001/0", "same": "0/0", "unrelated": "2/1001"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("counts = %v, want %v", got, want)
	}

	for i := 0; i < 20; i++ {
		createBranch(t, s, p.Project, fmt.Sprintf("more-%d", i), "")
	}
	if _, many := processes(); many != few {
		t.Errorf("git processes: %d for %d branches, %d for 20 more", few, len(branches), many)
	}
}
