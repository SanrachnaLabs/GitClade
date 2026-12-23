package remotehelper

// A JSON answer has a size limit, so that no server can fill the client's
// memory; a pack is a stream and has none.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

// answering is a client of a server that sends size bytes of valid JSON (spaces
// inside it) for a list or a push, and size bytes of pack for a fetch.
func answering(t *testing.T, size int, declared bool) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end := `{"schema":1,"results":[],`, `"branches":[]}`
		if strings.HasSuffix(r.URL.Path, "/fetch") {
			w.Header().Set("Content-Type", serveproto.PackType)
		}
		if declared {
			w.Header().Set("Content-Length", strconv.Itoa(size))
		}
		_, _ = io.WriteString(w, start)
		pad := strings.Repeat(" ", 1<<20)
		for left := size - len(start) - len(end); left > 0; left -= len(pad) {
			_, _ = io.WriteString(w, pad[:min(left, len(pad))])
		}
		_, _ = io.WriteString(w, end)
	}))
	t.Cleanup(server.Close)
	c, err := NewClient(target(t, server.URL+"/apps/x"), env(map[string]string{"CLADE_TOKEN": "t"}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAnAnswerOverTheLimitSaysSo(t *testing.T) {
	const limit, size = 64 << 20, 70 << 20
	for _, declared := range []bool{true, false} {
		_, err := answering(t, size, declared).Refs(context.Background(), "apps/x", false)
		e := clierr.From(err)
		want := "the server's answer is " + strconv.Itoa(size) + " bytes, larger than the " + strconv.Itoa(limit) + " bytes clade accepts"
		if e.Code != clierr.PayloadTooLarge || e.Message != want || e.Retryable {
			t.Errorf("declared %v: %v", declared, err)
		}
		if hints := strings.Join(e.HintTexts(), "\n"); !strings.Contains(hints, "branch") {
			t.Errorf("hints of the list: %q", hints)
		}
	}
	// The server had the push by then, so it may well have applied it.
	_, err := answering(t, size, false).Push(context.Background(), "apps/x", bytesBody([]byte("x")), 1, nil)
	e := clierr.From(err)
	if hints := strings.Join(e.HintTexts(), "\n"); e.Code != clierr.PayloadTooLarge || !strings.Contains(hints, "may have been applied") || !strings.Contains(hints, "git fetch") {
		t.Errorf("push: %v %v", err, e.HintTexts())
	}
}

func TestAnAnswerAtTheLimitAndALargerPackArrive(t *testing.T) {
	if _, err := answering(t, 64<<20, false).Refs(context.Background(), "apps/x", false); err != nil {
		t.Errorf("an answer of the limit: %v", err)
	}
	const size = 70 << 20
	body, err := answering(t, size, false).Fetch(context.Background(), "apps/x", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if n, err := io.Copy(io.Discard, body); err != nil || n != size {
		t.Errorf("pack: %d bytes, %v", n, err)
	}
}
