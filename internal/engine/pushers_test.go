package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// However many pushes came after it, log says who pushed a commit, with the
// same number of git processes.
func TestLogFindsThePusherOfOldPushes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := projectStore(t)
	p := createProject(t, s, "apps/x", map[string]string{"file": "x\n"})
	const pushes = 520
	var stream strings.Builder
	for i := 0; i < pushes; i++ {
		message := fmt.Sprintf("push %d\n", i)
		fmt.Fprintf(&stream, "commit refs/heads/made\nmark :%d\ncommitter Jane Doe <jane@example.com> %d +0000\ndata %d\n%s", i+1, 1800000000+i, len(message), message)
		if i == 0 {
			fmt.Fprintf(&stream, "from %s\n", p.Head)
		}
	}
	if _, err := s.Executor().Run(ctx, []string{"fast-import", "--quiet"}, git.RunOptions{Stdin: strings.NewReader(stream.String())}); err != nil {
		t.Fatal(git.Failure(err))
	}
	commits := strings.Fields(runGit(t, s.Executor(), "rev-list", "--reverse", p.Head+"..refs/heads/made"))
	for i, sha := range commits {
		actor := "user:first"
		if i > 0 {
			actor = "agent:later"
		}
		runGit(t, s.Executor(), "update-ref", "-m", "clade "+opReceive+" "+actor, s.MainRef(p.Project), sha)
	}
	logged := func(revision string) (LogEntry, int) {
		t.Helper()
		processes := 0
		observed := git.WithInvocationObserver(ctx, func([]string) { processes++ })
		page, err := s.Log(observed, p.Project, LogOptions{Revision: revision, Limit: 1})
		if err != nil || len(page.Entries) != 1 {
			t.Fatal(page, err)
		}
		return page.Entries[0], processes
	}
	newest, atHead := logged(commits[len(commits)-1])
	oldest, atFirst := logged(commits[0])
	if newest.PushedBy != "agent:later" || oldest.PushedBy != "user:first" {
		t.Errorf("pushed by %q (newest), %q (%d pushes back)", newest.PushedBy, oldest.PushedBy, pushes)
	}
	if atHead != atFirst {
		t.Errorf("git processes: %d for the newest push, %d for the oldest", atHead, atFirst)
	}
}
