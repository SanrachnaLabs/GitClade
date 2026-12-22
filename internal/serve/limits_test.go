package serve

// The size limits that bound a request, now that nothing bounds how many
// commits or refs it names.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

// oldSmallLimit is what a JSON body and a push header were held to, which some
// thousands of branches reach.
const oldSmallLimit = 1 << 20

func TestLargeListsAreBoundedBySizeNotCount(t *testing.T) {
	f := newFixture(t, nil)
	head := f.create("apps/x", map[string]string{"a.txt": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/x")

	haves := make([]string, 30000)
	for i := range haves {
		haves[i] = fmt.Sprintf("%040x", i)
	}
	if size := len(haves) * 43; size <= oldSmallLimit {
		t.Fatalf("the body is only %d bytes", size)
	}
	if r := f.fetch(tok, "apps/x", []string{head}, haves); r.status != 200 || !bytes.HasPrefix(r.body, []byte("PACK")) {
		t.Fatalf("fetch with a large body: %d %.200s", r.status, r.body)
	}

	// Tags are refused before git is asked anything, so many are quick.
	var updates []serveproto.Update
	for i := 0; i < 3000; i++ {
		updates = append(updates, serveproto.Update{Ref: fmt.Sprintf("refs/tags/%s%d", strings.Repeat("t", 400), i), New: head})
	}
	if results := f.push(tok, "apps/x", updates, nil).results(t); len(results) != len(updates) {
		t.Fatalf("%d results for %d refs", len(results), len(updates))
	}

	if r := f.fetch(tok, "apps/x", nil, nil); r.status != 400 || r.code(t) != "INVALID_ARGUMENT" {
		t.Errorf("fetch of nothing: %d %s", r.status, r.body)
	}
	if r := f.push(tok, "apps/x", nil, nil); r.status != 400 || r.code(t) != "INVALID_ARGUMENT" {
		t.Errorf("push of nothing: %d %s", r.status, r.body)
	}
}

// A push header over its limit is refused from the length alone, and only once
// the caller is known.
func TestPushHeaderOverTheLimit(t *testing.T) {
	f := newFixture(t, nil)
	f.create("apps/x", map[string]string{"a.txt": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/x")

	var header [4]byte
	binary.BigEndian.PutUint32(header[:], serveproto.MaxHeader+1)
	if r := f.do("POST", "/v1/projects/apps/x/push", tok, bytes.NewReader(header[:])); r.status != 400 || r.code(t) != "INVALID_ARGUMENT" {
		t.Errorf("push header over the limit: %d %.200s", r.status, r.body)
	}
	if r := f.do("POST", "/v1/projects/apps/x/push", "", bytes.NewReader(header[:])); r.status != 401 {
		t.Errorf("push without a token: %d %.200s", r.status, r.body)
	}
}
