package serve

import (
	"strings"
	"testing"
)

// A refused fetch names the commits that were asked for and nothing else: the
// rest of another project's history is none of the token's business.
func TestRefusedFetchNamesOnlyWhatWasAsked(t *testing.T) {
	f := newFixture(t, nil)
	f.create("apps/mine", map[string]string{"m.txt": "m\n"})
	older := []string{f.create("apps/hidden", map[string]string{"h.txt": "0\n"})}
	older = append(older, f.commit("apps/hidden", "h.txt", "1\n"), f.commit("apps/hidden", "h.txt", "2\n"))
	tip := f.commit("apps/hidden", "h.txt", "3\n")
	tok := f.token("t", "agent:t", false, "apps/mine")

	r := f.fetch(tok, "apps/mine", []string{tip}, nil)
	if r.status != 400 || !strings.Contains(string(r.body), tip) {
		t.Fatalf("fetch of a hidden commit: %d %s", r.status, r.body)
	}
	for _, sha := range older {
		if strings.Contains(string(r.body), sha) {
			t.Errorf("the answer names %s, which nobody asked about: %s", sha, r.body)
		}
	}
}
