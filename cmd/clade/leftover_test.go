package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Creating a branch says where it put a leftover folder.
func TestBranchCreateNamesTheLeftover(t *testing.T) {
	t.Parallel()
	root, run := projectCLI(t)
	cliFile(t, root, "apps/a/a.txt", "a\n")
	if code, _, stderr := run("create", "apps/a", "--adopt"); code != 0 {
		t.Fatalf("fixture: %s", stderr)
	}
	cliFile(t, root, ".store/branches/apps/a/_b/text/work.txt", "unsaved\n")
	cliFile(t, root, ".store/branches/apps/a/_b/json/work.txt", "unsaved\n")

	code, _, stderr := run("branch", "create", "apps/a", "text")
	if code != 0 || !strings.Contains(stderr, "note: ") || !strings.Contains(stderr, filepath.Join(root, ".store", "trash")) {
		t.Errorf("text = %d, %q", code, stderr)
	}
	code, out, stderr := run("branch", "create", "apps/a", "json", "--json")
	var result struct {
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || code != 0 || len(result.Notes) != 1 {
		t.Fatalf("json = %d, %q, %q, %v", code, out, stderr, err)
	}
	_, path, _ := strings.Cut(result.Notes[0], "trash: ")
	if data, err := os.ReadFile(filepath.Join(path, "work.txt")); err != nil || string(data) != "unsaved\n" {
		t.Errorf("the noted folder %q: %q, %v", path, data, err)
	}
	code, out, _ = run("branch", "create", "apps/a", "plain", "--json")
	if code != 0 || strings.Contains(out, "notes") {
		t.Errorf("without a leftover = %d, %q", code, out)
	}
}
