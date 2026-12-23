package git

import (
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func TestParseRevision(t *testing.T) {
	for _, tc := range []struct {
		value          string
		allowWorkspace bool
		want           Revision
	}{
		{"HEAD", false, Revision{Kind: RevisionHead}},
		{"HEAD~1", false, Revision{Kind: RevisionAncestor, N: 1}},
		{"HEAD~10000", false, Revision{Kind: RevisionAncestor, N: 10000}},
		{"123abcd", false, Revision{Kind: RevisionHex, Hex: "123abcd"}},
		{strings.Repeat("f", 64), false, Revision{Kind: RevisionHex, Hex: strings.Repeat("f", 64)}},
		{"WORKSPACE", true, Revision{Kind: RevisionWorkspace}},
		{"WORKSPACE", false, Revision{}},
		{"", false, Revision{}}, {"HEAD~0", false, Revision{}}, {"HEAD~01", false, Revision{}},
		{"HEAD~10001", false, Revision{}}, {"HEAD~999999999999999999999", false, Revision{}},
		{"HEAD~", false, Revision{}}, {"HEAD~-1", false, Revision{}}, {"HEAD~+1", false, Revision{}},
		{"HEAD~1\n", false, Revision{}}, {"123abc", false, Revision{}},
		{strings.Repeat("a", 65), false, Revision{}}, {"123ABCD", false, Revision{}},
		{"abcdexf", false, Revision{}}, {"--output=x", false, Revision{}}, {"@{-1}", false, Revision{}},
		{"@main", false, Revision{Kind: RevisionBranch, Branch: "main"}},
		{"@main~1", false, Revision{Kind: RevisionBranch, Branch: "main", N: 1}},
		{"@agent/run-7~10000", false, Revision{Kind: RevisionBranch, Branch: "agent/run-7", N: 10000}},
		{"main", false, Revision{}}, {"@", false, Revision{}},
		{"@Release/v1.2_x-y~2", false, Revision{Kind: RevisionBranch, Branch: "Release/v1.2_x-y", N: 2}}, {"@main~0", false, Revision{}},
		{"@main~", false, Revision{}}, {"@main~10001", false, Revision{}}, {"@main~1~2", false, Revision{}},
		{"@a//b", false, Revision{}}, {"@-x", false, Revision{}}, {"@main^", false, Revision{}}, {"@a..b", false, Revision{}}, {"@a@b", false, Revision{}},
		{"HEAD^{tree}", false, Revision{}}, {"HEAD^", false, Revision{}}, {"HEAD~1~2", false, Revision{}},
		{" HEAD", false, Revision{}}, {"HEAD ", false, Revision{}}, {"head", false, Revision{}},
	} {
		t.Run(tc.value, func(t *testing.T) {
			got, err := ParseRevision(tc.value, tc.allowWorkspace)
			if tc.want.Kind == 0 {
				if err == nil {
					t.Fatal("invalid revision accepted")
				}
				e := clierr.From(err)
				if e.Code != clierr.InvalidRevision || !strings.Contains(e.Message, "revision") || len(e.Details) != 0 || len(e.Hints) == 0 || !strings.Contains(e.Hints[0].Text, "@<branch>") {
					t.Fatalf("error = %+v", e)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("revision = %+v, want %+v", got, tc.want)
			}
		})
	}
}
