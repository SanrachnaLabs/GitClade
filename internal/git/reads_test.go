package git

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestPatchParserRejectsDisagreement(t *testing.T) {
	for _, tc := range []struct {
		patch   string
		changes []FileChange
	}{
		{"diff --git a/a b/a\n", nil},
		{"", []FileChange{{Path: "a"}}},
		{"preamble\ndiff --git a/a b/a\n", []FileChange{{Path: "a"}}},
		{"diff --git a/b b/b\n", []FileChange{{Path: "a"}}},
		{"diff --git a/b b/b\ndiff --git a/a b/a\n", []FileChange{{Path: "a"}, {Path: "b"}}},
	} {
		if _, err := splitPatches([]byte(tc.patch), tc.changes); err == nil {
			t.Errorf("accepted disagreement: %+v", tc)
		}
	}
	data := []byte("diff --git a/a b/a\n@@ -0,0 +1 @@\n+diff --git a/b b/b\ndiff --git a/b b/b\n")
	chunks, err := splitPatches(data, []FileChange{{Path: "a"}, {Path: "b"}})
	if err != nil || len(chunks) != 2 || !bytes.Equal(bytes.Join(chunks, nil), data) {
		t.Fatalf("split corrupted patch: %q, %v", chunks, err)
	}
}

func TestTreeParser(t *testing.T) {
	entries, err := parseTreeEntries([]byte("100755 blob abc     12\tfile with spaces\x00040000 tree def      -\tdir\x00"))
	if err != nil || len(entries) != 2 || entries[0].Path != "file with spaces" || entries[0].Size != 12 || entries[1].Type != "tree" {
		t.Fatalf("tree: %+v, %v", entries, err)
	}
	for _, data := range []string{"unterminated", "bad\x00", "100644 blob abc -1\tfile\x00", "100644 blob abc no\tfile\x00", "160000 commit abc -\tsubmodule\x00", "040000 tree def 0\tdir\x00"} {
		if _, err := parseTreeEntries([]byte(data)); err == nil {
			t.Errorf("accepted tree %q", data)
		}
	}
}

func TestCommitRecordsPreserveSubjectAndAuthor(t *testing.T) {
	e := testExecutor(t)
	tree := mustRun(t, e, "mktree")
	root := objectCommit(t, e, tree, "", "Root\t日本語\n\nBody")
	head := objectCommit(t, e, tree, root, "Next\tUnicode €\n\nClade-Actor: agent:test\nClade-Session: sess\nClade-Op: commit\nClade-Branch: main\nClade-Meta-ticket: 123")
	commits, err := e.History(context.Background(), head, "", 20)
	if err != nil || len(commits) != 2 {
		t.Fatalf("history: %+v, %v", commits, err)
	}
	if commits[0].Subject != "Next\tUnicode €" || commits[0].Actor != "agent:test" || commits[0].Session != "sess" || commits[0].Metadata["ticket"] != "123" || commits[0].Body != "" || commits[1].Subject != "Root\t日本語" || commits[1].Body != "Body" || commits[1].Author != "test" {
		t.Fatalf("fields corrupted: %+v", commits)
	}
	if strings.Contains(commits[0].Body, "Clade-") {
		t.Fatal("audit fields leaked into body")
	}
}
