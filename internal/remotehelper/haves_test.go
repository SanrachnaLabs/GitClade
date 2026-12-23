package remotehelper

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// Only so many haves are sent: the ones most likely to help come first.
func TestHavesStartWithWhatTheWantedBranchesWere(t *testing.T) {
	dir := t.TempDir()
	testGit(t, dir, "init", "-q", "--initial-branch=local")
	// One commit for each ref, the later the newer.
	at := map[string]string{}
	for i, ref := range []string{"refs/remotes/origin/moved", "refs/remotes/origin/older", "refs/remotes/upstream/main", "refs/remotes/origin/newer", "refs/heads/local"} {
		t.Setenv("GIT_COMMITTER_DATE", strconv.Itoa(1700000000+i)+" +0000")
		tree := testGit(t, dir, "mktree")
		at[ref] = testGit(t, dir, "commit-tree", tree, "-m", ref)
		testGit(t, dir, "update-ref", ref, at[ref])
	}
	old := maxHaves
	t.Cleanup(func() { maxHaves = old })
	h := &helper{ctx: context.Background(), name: "origin", gitDir: filepath.Join(dir, ".git")}

	want := []string{at["refs/remotes/origin/moved"], at["refs/remotes/origin/newer"], at["refs/remotes/origin/older"],
		at["refs/heads/local"], at["refs/remotes/upstream/main"]}
	for _, limit := range []int{len(want), 3} {
		maxHaves = limit
		got, err := h.haves([]string{"2222222222222222222222222222222222222222"}, []string{"moved"})
		if err != nil || !slices.Equal(got, want[:limit]) {
			t.Errorf("%d haves: %v, %v; want %v", limit, got, err, want[:limit])
		}
	}
}
