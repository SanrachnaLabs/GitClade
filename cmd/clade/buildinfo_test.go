package main

import (
	"context"
	"strings"
	"testing"
)

func TestFormatVersion(t *testing.T) {
	for _, tc := range []struct{ version, commit, date, want string }{
		{"0.1.0", "abc1234def5678", "2026-12-12T10:11:12Z", "clade 0.1.0 (commit abc1234, built 2026-12-12)"},
		{"v0.2.0-rc.1", "", "", "clade 0.2.0-rc.1"},
		{"", "", "", "clade dev"},
		{"", "abc1234", "", "clade dev (commit abc1234)"},
		{"1.0.0", "", "2026-12-12", "clade 1.0.0 (built 2026-12-12)"},
	} {
		if got := formatVersion(tc.version, tc.commit, tc.date); got != tc.want {
			t.Errorf("formatVersion(%q, %q, %q) = %q; want %q", tc.version, tc.commit, tc.date, got, tc.want)
		}
	}
}

func TestVersionCommand(t *testing.T) {
	version, commit, date = "0.1.0", "abc1234def", "2026-12-12T00:00:00Z"
	t.Cleanup(func() { version, commit, date = "", "", "" })
	want := "clade 0.1.0 (commit abc1234, built 2026-12-12)\n"
	// No root, actor or git is needed, and --version works anywhere a global flag does.
	for _, args := range [][]string{{"version"}, {"--version"}, {"-version"}, {"commit", "apps/x", "--version"}, {"--root", "/nonexistent", "version"}} {
		code, stdout, stderr := runCLI(context.Background(), args, nil)
		if code != 0 || stdout != want || stderr != "" {
			t.Errorf("%v = %d, %q, %q", args, code, stdout, stderr)
		}
	}
	code, stdout, stderr := runCLI(context.Background(), []string{"version", "extra"}, nil)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "usage: clade version") {
		t.Errorf("version extra = %d, %q, %q", code, stdout, stderr)
	}
}
