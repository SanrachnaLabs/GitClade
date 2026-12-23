package serve

// The helper stops an interrupted push at once while its request is still being
// sent, and says that nothing was changed. That rests on the server applying
// nothing of a request it did not get whole, even one whose list of refs is all
// there.

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

func TestACutOffPushChangesNothing(t *testing.T) {
	f := newFixture(t, nil)
	head := f.create("apps/x", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/x")
	if r := f.push(tok, "apps/x", update("refs/heads/b1", "", head), nil).results(t); !r[0].OK {
		t.Fatalf("create: %+v", r)
	}
	s := f.scratch()
	tip := s.commitOn(head, map[string]string{"new": "new\n"}, "Add new")
	updates := append(update("refs/heads/b1", head, ""), update("refs/heads/b2", "", tip)...)
	header := pushBody(t, updates, nil)
	body := pushBody(t, updates, s.honestPack(tip, head))

	for _, test := range []struct {
		name string
		sent int
	}{
		{"the list of refs and no pack", len(header)},
		{"all but the last byte", len(body) - 1},
		{"part of the list of refs", len(header) - 1},
	} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(f.ts.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		fmt.Fprintf(conn, "POST /v1/projects/apps/x/push HTTP/1.1\r\nHost: clade\r\nAuthorization: Bearer %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n", tok, serveproto.PushType, len(body))
		if _, err := conn.Write(body[:test.sent]); err != nil {
			t.Fatal(err)
		}
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if resp.StatusCode == http.StatusOK {
			t.Errorf("%s: the server answered as for a whole push", test.name)
		}
		_ = resp.Body.Close()
		_ = conn.Close()
		branches := f.refs(tok, "apps/x")
		if !strings.Contains(string(branches.body), `"b1"`) || strings.Contains(string(branches.body), `"b2"`) {
			t.Errorf("%s: branches: %s", test.name, branches.body)
		}
	}
	f.noQuarantine()
}
