package git

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseMergeTree(t *testing.T) {
	tree := strings.Repeat("a", 40)
	// Captured from git 2.50 (merge-tree --write-tree -z --name-only --messages).
	raw := tree + "\x00add.txt\x00b.bin\x00del.txt\x00f.txt\x00fd~side\x00\x00" +
		"1\x00add.txt\x00Auto-merging\x00Auto-merging add.txt\n\x00" +
		"1\x00add.txt\x00CONFLICT (contents)\x00CONFLICT (add/add): Merge conflict in add.txt\n\x00" +
		"1\x00b.bin\x00CONFLICT (binary)\x00warning: Cannot merge binary files: b.bin (HEAD vs. side)\n\x00" +
		"1\x00b.bin\x00CONFLICT (contents)\x00CONFLICT (content): Merge conflict in b.bin\n\x00" +
		"1\x00del.txt\x00CONFLICT (modify/delete)\x00CONFLICT (modify/delete): del.txt deleted in HEAD and modified in side.\n\x00" +
		"1\x00f.txt\x00CONFLICT (contents)\x00CONFLICT (content): Merge conflict in f.txt\n\x00" +
		"2\x00fd~side\x00fd\x00CONFLICT (file/directory)\x00CONFLICT (file/directory): directory in the way of fd from side; moving it to fd~side instead.\n\x00" +
		"1\x00x\x00CONFLICT (rename/delete)\x00CONFLICT (rename/delete): x renamed\n\x00\x00"
	got, err := parseMergeTree([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, c := range got.Conflicts {
		kinds[c.Path] = c.Kind
	}
	want := map[string]string{"add.txt": ConflictAddAdd, "b.bin": ConflictBinary, "del.txt": ConflictModifyDelete, "f.txt": ConflictContent, "fd~side": ConflictFileDirectory}
	if got.Tree != tree || got.Clean || !reflect.DeepEqual(kinds, want) {
		t.Fatalf("parsed = %+v", got)
	}
	clean, err := parseMergeTree([]byte(tree + "\x00\x00"))
	if err != nil || !clean.Clean || clean.Tree != tree {
		t.Fatalf("clean = %+v, %v", clean, err)
	}
	for _, bad := range []string{"", "nothex\x00", tree + "\x00\x00x\x00", tree + "\x00\x005\x00a\x00"} {
		if _, err := parseMergeTree([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
