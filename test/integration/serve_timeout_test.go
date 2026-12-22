package integration

// clade serve --request-timeout.

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestServeRequestTimeoutFlag(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	for flags, want := range map[string]string{"": "1h0m0s", "--request-timeout=90m": "1h30m0s"} {
		s := startServer(t, root, strings.Fields(flags)...)
		mustContain(t, s.stderr.String(), `"request_timeout":"`+want+`"`)
		s.stop()
	}
	// Zero and negative are usage errors; what isn't a duration is refused like
	// any other flag value.
	for bad, code := range map[string]int{"0": 2, "0s": 2, "-1m": 2, "soon": 1, "60": 1} {
		r := run(root, "serve", "--listen", "127.0.0.1:0", "--request-timeout", bad)
		if r.code != code || !strings.Contains(r.stderr, "request-timeout") {
			t.Errorf("--request-timeout %s: exit %d\n%s", bad, r.code, r.stderr)
		}
	}

	// A push that stops arriving is ended when the time is up.
	s := startServer(t, root, "--request-timeout", "1s")
	body, send := io.Pipe()
	defer send.Close()
	req, err := http.NewRequest("POST", "http://"+s.addr+"/v1/projects/apps/site/push", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	mustContain(t, string(answer), `"INTERRUPTED"`, "time limit of 1s", "--request-timeout")
	waitFor(t, "the request's log line", func() bool { return strings.Contains(s.stderr.String(), `"op":"push"`) })
	mustContain(t, s.stderr.String(), "--request-timeout (1s)")
}
