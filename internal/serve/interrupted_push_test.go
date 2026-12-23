package serve

// A push that runs out of --request-timeout after some of its refs: the client
// is told which ones moved, the operator that the time ran out, and the store is
// maintained as after any push that moved a ref.

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/lock"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

func TestRequestTimeoutBetweenTwoRefs(t *testing.T) {
	m := newBlockedMaintenance()
	m.free()
	f, head, tok := maintained(t, m.run, func(c *Config) { c.Timeout = 3 * time.Second })
	url := serving(t, f)

	// The push waits at the second branch for longer than the request may take.
	held, err := lock.AcquireAll(context.Background(), 0, lock.Request{Path: lock.BranchPath(f.root, "apps/x", "b2"), Mode: lock.Exclusive})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	var updates []serveproto.Update
	for _, name := range []string{"b1", "b2", "b3"} {
		updates = append(updates, update("refs/heads/"+name, "", head)...)
	}
	resp := call(t, "POST", url+"/v1/projects/apps/x/push", tok, bytes.NewReader(pushBody(t, updates, nil)))
	var answer reply
	answer.status, answer.header = resp.StatusCode, resp.Header
	var body bytes.Buffer
	if _, err := body.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	answer.body = body.Bytes()
	if answer.status != 200 {
		t.Fatalf("answer: %d %s", answer.status, answer.body)
	}
	results := answer.results(t)
	if len(results) != 3 || !results[0].OK || results[0].Outcome != "created" {
		t.Fatalf("results: %s", answer.body)
	}
	for _, r := range results[1:] {
		message, _ := r.Error["message"].(string)
		if r.OK || r.Error["code"] != "INTERRUPTED" || !strings.Contains(message, "time limit of 3s") || !strings.Contains(message, r.Ref+" was not changed") {
			t.Errorf("%s: %+v", r.Ref, r)
		}
	}
	line := f.logLine(serveproto.OpPush)
	if cause, _ := line["cause"].(string); line["code"] != "INTERRUPTED" || !strings.Contains(cause, "--request-timeout (3s)") {
		t.Errorf("log line: %v", line)
	}
	await(t, m.started, "maintenance")
}
