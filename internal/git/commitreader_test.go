package git

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestCommitReaderMatchesLogForRawCommits(t *testing.T) {
	e := testExecutor(t)
	ctx := context.Background()
	tree := mustRun(t, e, "mktree")
	parent := objectCommit(t, e, tree, "", "root")
	r, err := e.OpenCommitReader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, tc := range []struct{ name, headers, message string }{
		{"whitespace and NUL", "", "\n\nSubject\n\nClade-Op: emancipate\x00ignored"},
		{"declared encoding", "encoding ISO-8859-1\n", "Subject\n\nCaf\xe9\n\nClade-Op: emancipate\n"},
		{"extra header after committer", "parent " + parent + "\n", "Subject\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			commit := "tree " + tree + "\nparent " + parent + "\n" +
				"author  Author\t\r <author@example.com> 123 +0000\n" +
				"committer Committer <committer@example.com> 456 +0000\n" +
				tc.headers + "\n" + tc.message
			out, err := e.Run(ctx, []string{"hash-object", "-t", "commit", "-w", "--literally", "--stdin"}, RunOptions{Stdin: strings.NewReader(commit)})
			if err != nil {
				t.Fatal(err)
			}
			sha := strings.TrimSpace(string(out))
			want, err := e.ReadCommit(ctx, sha)
			if err != nil {
				t.Fatal(err)
			}
			got, ok, err := r.Read(ctx, sha)
			if err != nil || !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("read = %+v (%v, %v), git log = %+v", got, ok, err, want)
			}
		})
	}
}
