package remotehelper

// Ctrl-C during a push to a server. A server changes nothing before it has the
// whole request: a body that is cut off is refused. So until the last byte is
// taken from here an interrupt ends the push at once, and after that the answer
// is waited for, a short while, to say what became of the refs.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

// answerWait is how long an interrupted push waits for the answer to a request
// the server already has; tests shorten it.
var answerWait = 10 * time.Second

var (
	// errPushNotSent: interrupted before the server had the whole request.
	errPushNotSent = errors.New("interrupted before the push was sent")
	// errPushUnanswered: interrupted after that, and no answer came.
	errPushUnanswered = errors.New("interrupted, and the server did not answer")
)

// upload hands the body of a push to the transport and knows whether all of it
// has been taken.
type upload struct {
	mu      sync.Mutex
	body    io.Reader
	left    int64
	stopped bool
}

func (u *upload) Read(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.stopped {
		return 0, errPushNotSent
	}
	n, err := u.body.Read(p)
	u.left -= int64(n)
	return n, err
}

// stop withholds the rest of the body and reports true, unless all of it has
// been taken already and always is false.
func (u *upload) stop(always bool) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.left <= 0 && !always {
		return false
	}
	u.stopped = true
	return true
}

// pushOnce sends a push one time. ctx is the user's interrupt, so the request
// does not run on it. waiting is called when the interrupt finds the request
// sent; it is nil for a push that changes nothing, which is never waited for.
func (c *Client) pushOnce(ctx context.Context, project string, open body, length int64, waiting func()) (answer serveproto.PushResponse, err error) {
	if ctx.Err() != nil {
		return answer, errPushNotSent
	}
	request, drop := context.WithCancel(context.WithoutCancel(ctx))
	defer drop()
	sending := &upload{left: length}
	answered := make(chan struct{})
	stopped := make(chan bool, 1) // whether the interrupt kept the request from the server
	go func() {
		kept := false
		defer func() { stopped <- kept }()
		select {
		case <-answered:
			return
		case <-ctx.Done():
		}
		if kept = sending.stop(waiting == nil); kept {
			drop()
			return
		}
		waiting()
		select {
		case <-answered:
		case <-time.After(answerWait):
			drop()
		}
	}()
	resp, err := c.do(request, http.MethodPost, project, serveproto.OpPush, "", serveproto.PushType, length, func() (io.Reader, error) {
		var err error
		sending.body, err = open()
		return sending, err
	}, 1)
	if err == nil {
		// The server had the whole request, whatever its answer is like.
		err = withHints(decodeJSON(resp, &answer), "The push may have been applied: `git fetch` shows the result.", "Push fewer branches at a time.")
	}
	close(answered)
	switch {
	case <-stopped:
		return answer, errPushNotSent
	case err != nil && ctx.Err() != nil && (engine.Interrupted(err) || errors.Is(err, errAnswerTooLarge) || clierr.From(err).Code == clierr.RemoteUnreachable):
		// Anything but the server's own error leaves the outcome open.
		return answer, errPushUnanswered
	}
	return answer, err
}

// pause waits before the next try of a busy server, and gives up on an
// interrupt: a busy server took nothing.
func (c *Client) pause(ctx context.Context, attempt int) error {
	done := make(chan struct{})
	go func() {
		c.sleep(time.Duration(attempt) * time.Second)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func pushNotSent(ref string) error {
	return &clierr.Error{Code: clierr.Interrupted, Message: "the push was interrupted before the server had all of it; " + ref + " was not changed", Retryable: true,
		Hints: []clierr.Hint{clierr.Say("Push it again.")}}
}

func pushUnanswered(ref string) error {
	return &clierr.Error{Code: clierr.Interrupted, Message: "the push was interrupted and the server did not answer; " + ref + " may or may not have been pushed", Retryable: true,
		Hints: []clierr.Hint{clierr.Say("`git fetch` shows what the server did.")}}
}
