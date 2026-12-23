package remotehelper

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

// The client of clade serve (spec 31): the helper's side of the API. It sends
// the token in the Authorization header only, never in a URL, and never
// follows a redirect, which would carry the header to another host.

// Client talks to one server.
type Client struct {
	target serveproto.Target
	token  string
	http   *http.Client
	// Sleep waits between tries of a busy server; tests shorten it.
	sleep func(time.Duration)
}

// NewClient prepares the client of a server URL. The token comes from
// CLADE_TOKEN; certificates are checked against the system roots, or against
// the CAs of the file named by CLADE_CA_FILE when it is set (a private CA, or a
// self-signed server in a test). There is no way to skip the check. Plain
// http is only for a server on this machine: a token never crosses a network
// unencrypted.
func NewClient(target serveproto.Target, getenv func(string) string) (*Client, error) {
	if target.Plain && !serveproto.IsLoopbackHost(target.Host) {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "refusing to send a token over plain http to " + target.Host,
			Hints: []clierr.Hint{clierr.Say("Use an https:// server URL; plain http is only for localhost.")}}
	}
	token := getenv(serveproto.EnvToken)
	if token == "" {
		return nil, &clierr.Error{Code: clierr.Unauthenticated, Message: "no token: " + serveproto.EnvToken + " is not set",
			Hints: []clierr.Hint{clierr.Say("export CLADE_TOKEN=<the token the operator issued with clade serve token add>")}}
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if file := getenv(serveproto.EnvCAFile); file != "" {
		pem, err := os.ReadFile(file)
		if err != nil {
			return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "could not read " + serveproto.EnvCAFile + " " + file, Cause: err}
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: file + " holds no PEM certificate"}
		}
		tlsConfig.RootCAs = pool
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSClientConfig:       tlsConfig,
		TLSHandshakeTimeout:   30 * time.Second,
		ExpectContinueTimeout: 10 * time.Second,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
	}
	return &Client{target: target, token: token, sleep: time.Sleep, http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// busyTries is how often a busy server is asked, with a growing pause.
const busyTries = 4

// body makes a fresh reader of a request's body for each try.
type body func() (io.Reader, error)

func bytesBody(data []byte) body {
	return func() (io.Reader, error) { return bytes.NewReader(data), nil }
}

// do sends a request, a busy server up to tries times, and returns its response
// when it succeeded. A failed request is the server's error object, rebuilt as
// an error.
func (c *Client) do(ctx context.Context, method, project, op, query, contentType string, length int64, open body, tries int) (*http.Response, error) {
	url := c.target.Base + "/v1/projects/" + project + "/" + op
	if query != "" {
		url += "?" + query
	}
	for attempt := 1; ; attempt++ {
		var reader io.Reader
		if open != nil {
			var err error
			if reader, err = open(); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, url, reader)
		if err != nil {
			return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid server URL", Cause: err}
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("User-Agent", "git-remote-clade")
		if open != nil {
			req.ContentLength = length
			req.Header.Set("Content-Type", contentType)
			// Let the server refuse (no token, too large, busy) before the
			// body is sent.
			req.Header.Set("Expect", "100-continue")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, unreachable(c.target.Base, err)
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		failure := decodeFailure(resp)
		_ = resp.Body.Close()
		if clierr.From(failure).Code == clierr.ServerBusy && attempt < tries {
			c.sleep(time.Duration(attempt) * time.Second)
			continue
		}
		return nil, failure
	}
}

func unreachable(base string, err error) error {
	e := &clierr.Error{Code: clierr.RemoteUnreachable, Message: "could not reach " + base, Retryable: true, Cause: err,
		Hints: []clierr.Hint{clierr.Say("Check the URL and network, then retry.")}}
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var hostname x509.HostnameError
	if errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &hostname) {
		e.Retryable = false
		e.Message = "could not verify the certificate of " + base
		e.Hints = []clierr.Hint{clierr.Say("A private CA's certificate file goes in " + serveproto.EnvCAFile + ". Certificates are always checked.")}
	}
	return e
}

// decodeFailure turns a non-200 response into the server's error.
func decodeFailure(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, serveproto.MaxHeader))
	var line serveproto.ErrorLine
	if err := json.Unmarshal(data, &line); err == nil && line.Error != nil {
		return serveproto.Decode(line.Error)
	}
	return &clierr.Error{Code: clierr.RemoteUnreachable, Message: fmt.Sprintf("the server answered HTTP %d, which is not a clade answer", resp.StatusCode),
		Retryable: resp.StatusCode >= 500,
		Hints:     []clierr.Hint{clierr.Say("Check the URL; something between you and the server (a proxy?) may have answered.")}}
}

// maxAnswer bounds a JSON answer, so that a broken or hostile server can't
// fill the client's memory. It is room for the list of some 250,000 branches
// with names of the longest kind. A pack is a stream and has no such limit.
const maxAnswer = 64 << 20

// errAnswerTooLarge is the cause of the error for an answer over maxAnswer.
var errAnswerTooLarge = errors.New("the answer is over the limit")

func decodeJSON(resp *http.Response, into any) error {
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return &clierr.Error{Code: clierr.RemoteUnreachable, Message: "the server's answer was cut off", Retryable: true, Cause: err}
	}
	if len(data) > maxAnswer {
		return answerTooLarge(resp, int64(len(data)))
	}
	if err := json.Unmarshal(data, into); err != nil {
		return &clierr.Error{Code: clierr.RemoteUnreachable, Message: "the server's answer is not valid JSON", Cause: err}
	}
	return nil
}

// answerTooLarge says how large the answer is, of which read bytes have been
// read: the rest is counted and thrown away, up to a point.
func answerTooLarge(resp *http.Response, read int64) error {
	const counted = 1 << 30
	size, over := resp.ContentLength, ""
	if size < 0 {
		rest, err := io.Copy(io.Discard, io.LimitReader(resp.Body, counted))
		size = read + rest
		if err != nil || rest == counted {
			over = "over "
		}
	}
	return &clierr.Error{Code: clierr.PayloadTooLarge, Message: fmt.Sprintf("the server's answer is %s%d bytes, larger than the %d bytes clade accepts", over, size, maxAnswer),
		Data: map[string]any{"limit": maxAnswer, "size": size}, Cause: errAnswerTooLarge}
}

// withHints adds hints to the error of an answer that is too large, and leaves
// any other as it is.
func withHints(err error, hints ...string) error {
	if errors.Is(err, errAnswerTooLarge) {
		e := clierr.From(err)
		for _, hint := range hints {
			e.Hints = append(e.Hints, clierr.Say(hint))
		}
	}
	return err
}

// Refs lists a project, or with upstream the one branch it follows.
func (c *Client) Refs(ctx context.Context, project string, upstream bool) (serveproto.Refs, error) {
	query := ""
	if upstream {
		query = "upstream=1"
	}
	resp, err := c.do(ctx, http.MethodGet, project, serveproto.OpRefs, query, "", 0, nil, busyTries)
	if err != nil {
		return serveproto.Refs{}, err
	}
	var refs serveproto.Refs
	if err := decodeJSON(resp, &refs); err != nil {
		return serveproto.Refs{}, withHints(err, "The project's list of branches is too long: delete branches that are no longer needed, on the server.")
	}
	return refs, nil
}

// Fetch asks for a pack; the caller reads and closes the body.
func (c *Client) Fetch(ctx context.Context, project string, wants, haves []string) (io.ReadCloser, error) {
	data, err := json.Marshal(serveproto.FetchRequest{Schema: serveproto.Schema, Wants: wants, Haves: haves})
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodPost, project, serveproto.OpFetch, "", "application/json", int64(len(data)), bytesBody(data), busyTries)
	if err != nil {
		return nil, err
	}
	if resp.Header.Get("Content-Type") != serveproto.PackType {
		_ = resp.Body.Close()
		return nil, &clierr.Error{Code: clierr.RemoteUnreachable, Message: "the server did not answer with a pack",
			Hints: []clierr.Hint{clierr.Say("Check the URL; something between you and the server (a proxy?) may have answered.")}}
	}
	return resp.Body, nil
}

// Push sends a prepared body (header, then pack) of the given length. An
// interrupt before the server has all of it ends it with errPushNotSent; one
// after that waits for the answer, else errPushUnanswered (see pushOnce).
func (c *Client) Push(ctx context.Context, project string, open body, length int64, waiting func()) (serveproto.PushResponse, error) {
	for attempt := 1; ; attempt++ {
		answer, err := c.pushOnce(ctx, project, open, length, waiting)
		if err == nil || clierr.From(err).Code != clierr.ServerBusy || attempt == busyTries {
			return answer, err
		}
		if c.pause(ctx, attempt) != nil {
			return answer, errPushNotSent
		}
	}
}
