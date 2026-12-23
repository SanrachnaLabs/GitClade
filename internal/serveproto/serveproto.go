// Package serveproto is what clade serve and the remote helper say to each
// other (roadmap spec 31): the versioned endpoints, their JSON, the framing of
// a push, and the error object, which is the one of 05 §7.
package serveproto

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// Schema is the version of every JSON object of the API; later versions only
// add fields.
const Schema = 1

// Paths of the API, below /v1/projects/<project>/.
const (
	OpRefs  = "refs"
	OpFetch = "fetch"
	OpPush  = "push"
)

// Content types of the two binary bodies.
const (
	PackType = "application/vnd.clade.pack"
	PushType = "application/vnd.clade.push.v1"
)

// Environment the helper and clone read.
const (
	EnvToken  = "CLADE_TOKEN"
	EnvCAFile = "CLADE_CA_FILE"
)

// Branch is a branch of a project and the commit it points to.
type Branch struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// Upstream is the branch a project follows.
type Upstream struct {
	Project string `json:"project"`
	Branch  string `json:"branch"`
	SHA     string `json:"sha"`
}

// Refs answers GET refs.
type Refs struct {
	Schema   int      `json:"schema"`
	Project  string   `json:"project"`
	Head     string   `json:"head,omitempty"`
	Branches []Branch `json:"branches"`
	// Upstream is the branch the project follows, when its token can read it
	// (it always can). With ?upstream=1, Project is the parent and UpstreamOf
	// the project that was asked about, and Branches is that one branch.
	Upstream   *Upstream `json:"upstream,omitempty"`
	UpstreamOf string    `json:"upstream_of,omitempty"`
	// Write is whether the token may push; Actor is who it acts as.
	Write bool   `json:"write"`
	Actor string `json:"actor"`
}

// FetchRequest is the body of POST fetch; the response is a pack.
type FetchRequest struct {
	Schema int      `json:"schema"`
	Wants  []string `json:"wants"`
	Haves  []string `json:"haves,omitempty"`
}

// Update is one ref of a push.
type Update struct {
	Ref string `json:"ref"`
	Old string `json:"old,omitempty"`
	New string `json:"new,omitempty"`
}

// PushHeader starts the body of POST push, which continues with the pack.
type PushHeader struct {
	Schema  int      `json:"schema"`
	Updates []Update `json:"updates"`
	DryRun  bool     `json:"dry_run,omitempty"`
}

// MaxHeader bounds a push's JSON header, and what the client reads of an error.
const MaxHeader = 64 << 20

// WritePush writes the header of a push in front of its pack: a 4-byte
// big-endian length, then the JSON.
func WritePushHeader(w io.Writer, h PushHeader) error {
	h.Schema = Schema
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(data)))
	if _, err := w.Write(size[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// ReadPushHeader reads what WritePushHeader wrote.
func ReadPushHeader(r io.Reader) (PushHeader, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return PushHeader{}, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n == 0 || n > MaxHeader {
		return PushHeader{}, fmt.Errorf("push header of %d bytes", n)
	}
	// The length is only the client's word so far: the buffer grows with what
	// arrives.
	data, err := io.ReadAll(io.LimitReader(r, int64(n)))
	if err != nil {
		return PushHeader{}, err
	}
	if len(data) < int(n) {
		return PushHeader{}, io.ErrUnexpectedEOF
	}
	var h PushHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return PushHeader{}, err
	}
	if h.Schema != Schema {
		return PushHeader{}, fmt.Errorf("unsupported push schema %d", h.Schema)
	}
	return h, nil
}

// Result is what became of one pushed ref: ok, or the error object.
type Result struct {
	Ref     string         `json:"ref"`
	OK      bool           `json:"ok"`
	Outcome string         `json:"outcome,omitempty"`
	Commits int            `json:"commits,omitempty"`
	Error   map[string]any `json:"error,omitempty"`
}

// PushResponse answers POST push.
type PushResponse struct {
	Schema  int      `json:"schema"`
	Results []Result `json:"results"`
}

// ErrorLine is the body of every failed request: {"schema":1,"error":{…}}.
type ErrorLine struct {
	Schema int            `json:"schema"`
	Error  map[string]any `json:"error"`
}

// Status is the HTTP status a failed request is answered with.
func Status(code clierr.Code) int {
	switch code {
	case clierr.Unauthenticated:
		return 401
	case clierr.ReadOnlyToken:
		return 403
	case clierr.ProjectNotFound, clierr.BranchNotFound:
		return 404
	case clierr.PayloadTooLarge:
		return 413
	case clierr.ServerBusy:
		return 503
	case clierr.Locked, clierr.HeadMoved:
		return 409
	case clierr.Internal, clierr.GitFailed, clierr.GitUnsupported, clierr.StoreNotFound, clierr.UnsupportedFormat, clierr.InvalidConfig:
		return 500
	case clierr.Interrupted:
		return 503
	default:
		return 400
	}
}

// Decode rebuilds an error from the error object a server sent.
func Decode(object map[string]any) *clierr.Error {
	e := &clierr.Error{Code: clierr.Internal, Message: "the server sent an error without a message"}
	data := map[string]any{}
	for key, value := range object {
		switch key {
		case "code":
			if s, ok := value.(string); ok && s != "" {
				e.Code = clierr.Code(s)
			}
		case "message":
			if s, ok := value.(string); ok {
				e.Message = s
			}
		case "retryable":
			e.Retryable, _ = value.(bool)
		case "exit_code", "details_omitted":
		case "details":
			if list, ok := value.([]any); ok {
				for _, item := range list {
					if s, ok := item.(string); ok {
						e.Details = append(e.Details, s)
					}
				}
			}
		case "hints":
			if list, ok := value.([]any); ok {
				for _, item := range list {
					hint, ok := item.(map[string]any)
					if !ok {
						continue
					}
					text, _ := hint["text"].(string)
					h := clierr.Hint{Text: text}
					if argv, ok := hint["argv"].([]any); ok {
						for _, a := range argv {
							if s, ok := a.(string); ok {
								h.Argv = append(h.Argv, s)
							}
						}
					}
					e.Hints = append(e.Hints, h)
				}
			}
		default:
			data[key] = value
		}
	}
	if len(data) > 0 {
		e.Data = data
	}
	return e
}

// Target is where a clade:: URL with an address leads.
type Target struct {
	// Base is the scheme and host of the server, without a path.
	Base string
	// Project is the project the URL names.
	Project string
	// Host is the host name without its port.
	Host string
	// Plain is true for http.
	Plain bool
}

// Remote URLs. The user writes clade+https://host:port/<project>; clone stores
// clade::https://host:port/<project> in the clone, because git runs
// git-remote-clade for a clade:: URL. (git would look for a program called
// git-remote-clade+https for the first form.)
const (
	UserSchemeHTTPS = "clade+https://"
	UserSchemeHTTP  = "clade+http://"
	HelperScheme    = "clade::"
)

// IsUserURL reports whether s is an address of a server's project, as given to
// clade clone: clade+http(s)://…, or the clade::http(s)://… that git remote -v
// shows in a clone.
func IsUserURL(s string) bool {
	if rest, ok := strings.CutPrefix(s, HelperScheme); ok {
		return IsServerURL(rest)
	}
	return strings.HasPrefix(s, UserSchemeHTTPS) || strings.HasPrefix(s, UserSchemeHTTP)
}

// Address is the http(s):// part of an address IsUserURL accepts.
func Address(userURL string) string {
	return strings.TrimPrefix(strings.TrimPrefix(userURL, "clade+"), HelperScheme)
}

// HelperURL turns a clade+https:// URL into the clade:: URL git is given.
func HelperURL(userURL string) string {
	return HelperScheme + strings.TrimPrefix(userURL, "clade+")
}

// IsServerURL reports whether the part of a clade:: URL after the scheme is a
// server address rather than a project of a local store.
func IsServerURL(rest string) bool {
	return strings.HasPrefix(rest, "https://") || strings.HasPrefix(rest, "http://")
}

// Parse reads "https://host:port/<project>". The project's grammar is not
// checked here.
func Parse(rest string) (Target, error) {
	u, err := url.Parse(rest)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return Target{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "not a server URL: " + redact(rest),
			Hints: []clierr.Hint{clierr.Say("Use clade+https://<host>:<port>/<project>.")}}
	}
	// No host or project has an "@": one that is left is part of a password with
	// an unescaped "/", which the rest of the URL would show.
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(rest, "@") {
		return Target{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "a server URL has no credentials, query or fragment",
			Hints: []clierr.Hint{clierr.Say("The token comes from CLADE_TOKEN, never from the URL.")}}
	}
	project := strings.Trim(u.Path, "/")
	host := u.Hostname()
	return Target{Base: u.Scheme + "://" + u.Host, Project: project, Host: host, Plain: u.Scheme == "http"}, nil
}

func redact(s string) string {
	// The last one: a password may hold an "@" of its own.
	if i := strings.LastIndex(s, "@"); i >= 0 {
		return "…" + s[i:]
	}
	return s
}

// IsLoopbackHost reports whether host is localhost or a loopback address.
func IsLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
