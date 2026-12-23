package serve

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/patterns"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Defaults of the limits (spec 31).
const (
	DefaultMaxBody       = 512 << 20
	DefaultMaxConcurrent = 32
	DefaultTimeout       = time.Hour
	DefaultShutdownGrace = 30 * time.Second
)

// maxSmallBody bounds the JSON bodies (a fetch's wants and haves). It is what
// the client accepts of an answer: room for some million commits.
const maxSmallBody = 64 << 20

// Config is everything a server is made from.
type Config struct {
	Store  *engine.Store
	Tokens *TokenFile
	// Listen is host:port. TLSCert and TLSKey are both set or both empty; TLS is
	// required unless Listen is a loopback address.
	Listen, TLSCert, TLSKey string
	// MaxBody bounds a push's body; MaxConcurrent the requests in flight.
	MaxBody       int64
	MaxConcurrent int
	// Timeout bounds one request, the whole transfer included (--request-timeout);
	// ShutdownGrace is how long running requests may finish after SIGTERM.
	Timeout, ShutdownGrace time.Duration
	// LockTimeout is how long an operation waits for a store lock.
	LockTimeout time.Duration
	// Log receives one JSON line per request and per server event.
	Log io.Writer
	// Now is the clock; nil means the wall clock.
	Now func() time.Time
	// AutoMaintain runs the store's automatic maintenance after a push moved a
	// ref (the CLADE_AUTO_MAINTAIN=0 switch turns it off, as for the CLI).
	AutoMaintain bool
}

// Server answers the API of spec 31.
type Server struct {
	cfg  Config
	sem  chan struct{}
	tls  *tls.Config
	base context.Context
	stop context.CancelFunc

	logMu sync.Mutex

	scopeMu    sync.Mutex
	scopeCache map[string]bool

	// maintain is the store's AutoMaintain; tests put their own here.
	maintain    func(context.Context) string
	maintenance maintenance
}

// ListenIsLoopback reports whether addr (host:port) binds only to this
// machine: 127.0.0.0/8, ::1 or localhost. An empty host means every interface.
func ListenIsLoopback(addr string) (bool, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("--listen %q is not host:port", addr),
			Hints: []clierr.Hint{clierr.Say("For example --listen 127.0.0.1:8417 or --listen 0.0.0.0:8417 with --tls-cert and --tls-key.")}, Cause: err}
	}
	return serveproto.IsLoopbackHost(host), nil
}

// New checks the settings and prepares a server; nothing is bound yet.
func New(cfg Config) (*Server, error) {
	if cfg.Store == nil || cfg.Tokens == nil {
		return nil, &clierr.Error{Code: clierr.Internal, Message: "a server needs a store and its tokens"}
	}
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = DefaultMaxBody
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultMaxConcurrent
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.ShutdownGrace <= 0 {
		cfg.ShutdownGrace = DefaultShutdownGrace
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	loopback, err := ListenIsLoopback(cfg.Listen)
	if err != nil {
		return nil, err
	}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "--tls-cert and --tls-key go together"}
	}
	s := &Server{cfg: cfg, sem: make(chan struct{}, cfg.MaxConcurrent), scopeCache: map[string]bool{}, maintain: cfg.Store.AutoMaintain}
	// Requests run on a context of their own, so that SIGTERM lets them finish;
	// it is cancelled when the grace period is over.
	s.base, s.stop = context.WithCancel(context.Background())
	if cfg.TLSCert != "" {
		pair, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "could not load the TLS certificate and key: " + err.Error(), Cause: err}
		}
		s.tls = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	} else if !loopback {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "--listen " + cfg.Listen + " is not a loopback address, and TLS is required there",
			Hints: []clierr.Hint{
				clierr.Say("Pass --tls-cert and --tls-key, or listen on 127.0.0.1 behind a TLS proxy."),
				clierr.Say("Tokens travel in every request; they must never cross a network unencrypted."),
			}}
	}
	return s, nil
}

// Listen binds the address; a TLS server's listener already speaks TLS.
func (s *Server) Listen() (net.Listener, error) {
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return nil, &clierr.Error{Code: clierr.Internal, Message: "could not listen on " + s.cfg.Listen + ": " + err.Error(), Cause: err}
	}
	if s.tls != nil {
		ln = tls.NewListener(ln, s.tls)
	}
	return ln, nil
}

// Serve answers requests on ln until ctx is done. Then it stops accepting
// connections, lets running requests and maintenance finish for at most the
// grace period, and returns.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	defer s.stop()
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       s.cfg.Timeout,
		WriteTimeout:      s.cfg.Timeout + 30*time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		BaseContext:       func(net.Listener) context.Context { return s.base },
		ErrorLog:          nil,
	}
	s.event("listening", map[string]any{"addr": ln.Addr().String(), "tls": s.tls != nil, "tokens": s.cfg.Tokens.Count(),
		"max_body": s.cfg.MaxBody, "max_concurrent": s.cfg.MaxConcurrent, "request_timeout": s.cfg.Timeout.String()})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		grace, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownGrace)
		defer cancel()
		s.endMaintenance(grace)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return &clierr.Error{Code: clierr.Internal, Message: "the server stopped: " + err.Error(), Cause: err}
	case <-ctx.Done():
	}
	s.event("shutting_down", map[string]any{"grace_seconds": s.cfg.ShutdownGrace.Seconds()})
	grace, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownGrace)
	defer cancel()
	// A push that finishes while the server drains starts no maintenance.
	s.maintenance.close()
	err := srv.Shutdown(grace)
	if err != nil {
		// Out of time: stop what is left.
		s.stop()
		_ = srv.Close()
		s.drain()
		s.endMaintenance(grace)
		s.event("shutdown_forced", nil)
		return nil
	}
	s.endMaintenance(grace)
	s.event("stopped", nil)
	return nil
}

// drain returns once no request is running: it takes every slot. The requests
// have been cancelled, so they end at once, but for a push that is past its
// point of no return (04 §6): that one finishes, and mustn't be cut off by the
// process ending.
func (s *Server) drain() {
	for i := 0; i < cap(s.sem); i++ {
		s.sem <- struct{}{}
	}
}

// event logs something that happened to the server, not to a request.
func (s *Server) event(name string, fields map[string]any) {
	record := map[string]any{"time": s.cfg.Now().UTC().Format(time.RFC3339Nano), "event": name}
	for k, v := range fields {
		record[k] = v
	}
	s.writeLog(record)
}

func (s *Server) writeLog(record map[string]any) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	_ = clierr.WriteJSON(s.cfg.Log, record)
}

// request is what the log line of one request says.
type request struct {
	token, actor, project, op string
	code                      clierr.Code
	status                    int
	cause                     string
	wrote                     bool
}

// ServeHTTP is the whole API. Everything before the operation (who is asking,
// whether the project exists for them, whether they may write) is the same for
// the three endpoints and happens before the store is touched.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	rec := &request{status: 200}
	w = &statusWriter{ResponseWriter: w, rec: rec}
	defer func() {
		panicked := recover()
		code := string(rec.code)
		if code == "" {
			code = "ok"
		}
		line := map[string]any{"time": started.UTC().Format(time.RFC3339Nano), "token": rec.token, "actor": rec.actor,
			"project": rec.project, "op": rec.op, "method": r.Method, "status": rec.status, "code": code,
			"duration_ms": time.Since(started).Milliseconds(), "remote": remoteIP(r)}
		if rec.cause != "" {
			line["cause"] = rec.cause
		}
		if panicked != nil {
			line["code"] = "ABORTED"
		}
		s.writeLog(line)
		if panicked != nil {
			panic(panicked)
		}
	}()

	token, err := s.authenticate(r)
	if err != nil {
		s.fail(w, rec, "", err)
		return
	}
	rec.token, rec.actor = token.ID, token.Actor

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		w.Header().Set("Retry-After", "1")
		s.fail(w, rec, "", &clierr.Error{Code: clierr.ServerBusy, Message: "the server is busy: too many requests in flight", Retryable: true,
			Hints: []clierr.Hint{clierr.Say("Try again in a moment.")}})
		return
	}

	project, op, ok := route(r.URL)
	if !ok {
		s.fail(w, rec, "", &clierr.Error{Code: clierr.InvalidArgument, Message: "unknown endpoint"})
		return
	}
	rec.op = op
	if err := validate.ProjectID(project); err != nil {
		s.fail(w, rec, "", err)
		return
	}
	rec.project = project
	wantMethod := http.MethodPost
	if op == serveproto.OpRefs {
		wantMethod = http.MethodGet
	}
	if r.Method != wantMethod {
		w.Header().Set("Allow", wantMethod)
		s.fail(w, rec, project, &clierr.Error{Code: clierr.InvalidArgument, Message: op + " takes " + wantMethod})
		return
	}
	// A project the token can't see doesn't exist for it. The store isn't
	// touched for it, so a hidden project and a missing one take the same path
	// and give the same answer.
	allowed, err := s.allowed(r.Context(), token, project)
	if err != nil {
		s.fail(w, rec, project, err)
		return
	}
	if !allowed {
		s.fail(w, rec, project, notFound(project))
		return
	}
	if op == serveproto.OpPush && !token.Write {
		s.fail(w, rec, project, &clierr.Error{Code: clierr.ReadOnlyToken, Message: "this token can clone and fetch, not push",
			Hints: []clierr.Hint{clierr.Say("Ask the operator for a token that can write.")}})
		return
	}

	ctx, cancel := context.WithTimeout(s.base, s.cfg.Timeout)
	defer cancel()
	if op != serveproto.OpPush {
		// A reader that went away is no reason to keep reading; a push that is
		// being applied is finished whatever the connection does.
		stop := context.AfterFunc(r.Context(), cancel)
		defer stop()
	}
	switch op {
	case serveproto.OpRefs:
		s.refs(ctx, w, rec, r, token, project)
	case serveproto.OpFetch:
		s.fetch(ctx, w, rec, r, project)
	case serveproto.OpPush:
		s.push(ctx, w, rec, r, token, project)
	}
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// route reads /v1/projects/<project>/<op>. The project is whatever lies between;
// its grammar is checked by the caller.
func route(u interface{ EscapedPath() string }) (project, op string, ok bool) {
	path := u.EscapedPath()
	rest, found := strings.CutPrefix(path, "/v1/projects/")
	if !found || strings.ContainsAny(rest, "%\\") {
		return "", "", false
	}
	i := strings.LastIndex(rest, "/")
	if i <= 0 {
		return "", "", false
	}
	project, op = rest[:i], rest[i+1:]
	switch op {
	case serveproto.OpRefs, serveproto.OpFetch, serveproto.OpPush:
		return project, op, true
	}
	return "", "", false
}

// authenticate reads the bearer token. A missing, malformed, unknown or expired
// token all give the same answer.
func (s *Server) authenticate(r *http.Request) (*Token, error) {
	denied := &clierr.Error{Code: clierr.Unauthenticated, Message: "a valid token is required",
		Hints: []clierr.Hint{clierr.Say("Set CLADE_TOKEN to a token issued by the operator (clade serve token add).")}}
	header := r.Header.Get("Authorization")
	secret, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || secret == "" || len(secret) > 512 {
		return nil, denied
	}
	token, err := s.cfg.Tokens.Lookup(secret, s.cfg.Now())
	if err != nil {
		// A token file that can't be read or parsed serves nobody.
		s.event("token_file_error", map[string]any{"error": err.Error()})
		return nil, &clierr.Error{Code: clierr.Internal, Message: "the server's token file is unusable", Cause: err}
	}
	if token == nil {
		return nil, denied
	}
	return token, nil
}

// notFound is the one answer for a project that doesn't exist or isn't
// visible: the same words either way.
func notFound(project string) *clierr.Error {
	return &clierr.Error{Code: clierr.ProjectNotFound, Message: "project " + project + " does not exist",
		Data:  map[string]any{"project": project},
		Hints: []clierr.Hint{clierr.Say("Check the project name; a token sees only the projects it was issued for.")}}
}

// allowed says whether the token's patterns select project. The answer depends
// on the patterns and the name only, never on the store.
func (s *Server) allowed(ctx context.Context, token *Token, project string) (bool, error) {
	key := token.ID + "\x00" + strings.Join(token.Projects, "\x01") + "\x00" + project
	s.scopeMu.Lock()
	if answer, ok := s.scopeCache[key]; ok {
		s.scopeMu.Unlock()
		return answer, nil
	}
	s.scopeMu.Unlock()
	selected, err := patterns.Select(ctx, s.cfg.Store, token.Projects, []string{project})
	if err != nil {
		return false, err
	}
	s.scopeMu.Lock()
	if len(s.scopeCache) > 4096 {
		s.scopeCache = map[string]bool{}
	}
	s.scopeCache[key] = selected[0]
	s.scopeMu.Unlock()
	return selected[0], nil
}

func (s *Server) options(token *Token) engine.Options {
	actor, _ := engine.ParseActor(token.Actor)
	return engine.Options{Root: s.cfg.Store.Root, Actor: actor, LockTimeout: s.cfg.LockTimeout, Now: s.cfg.Now}
}

// statusWriter notes the status a request was answered with.
type statusWriter struct {
	http.ResponseWriter
	rec *request
}

func (w *statusWriter) WriteHeader(status int) {
	w.rec.status = status
	w.rec.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	w.rec.wrote = true
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ranOutOfTime says whether err is the request's time limit: its context's
// deadline, or the connection's while the body was still arriving.
func ranOutOfTime(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)
}

// timeoutCause is what the log says of a request that ran out of time.
func (s *Server) timeoutCause() string {
	return fmt.Sprintf("the request ran out of --request-timeout (%s)", s.cfg.Timeout)
}

// fail answers a request with the error object of 05 §7.
func (s *Server) fail(w http.ResponseWriter, rec *request, project string, err error) {
	e := clierr.From(err)
	if ranOutOfTime(err) {
		rec.cause = s.timeoutCause()
		e = &clierr.Error{Code: clierr.Interrupted, Message: fmt.Sprintf("the request did not finish within the server's time limit of %s", s.cfg.Timeout), Retryable: true,
			Hints: []clierr.Hint{clierr.Say("Ask the operator to raise --request-timeout.")}}
	}
	// One answer for a project that is not there, however it was found missing.
	if e.Code == clierr.ProjectNotFound && project != "" {
		e = notFound(project)
	}
	rec.code = e.Code
	if e.Code == clierr.Internal || e.Code == clierr.GitFailed {
		if e.Cause != nil {
			rec.cause = e.Cause.Error()
		}
	}
	if e.Code == clierr.Unauthenticated {
		w.Header().Set("WWW-Authenticate", `Bearer realm="clade"`)
	}
	status := serveproto.Status(e.Code)
	if e.Retryable && status == 400 {
		status = 503
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if status == 413 || status == 401 || status == 403 {
		// The body of a request that was refused is not read: close the
		// connection so the client can't keep sending it.
		w.Header().Set("Connection", "close")
	}
	w.WriteHeader(status)
	_ = clierr.WriteJSON(w, serveproto.ErrorLine{Schema: serveproto.Schema, Error: clierr.ErrorObject(e, nil)})
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = clierr.WriteJSON(w, value)
}

func (s *Server) refs(ctx context.Context, w http.ResponseWriter, rec *request, r *http.Request, token *Token, project string) {
	var refs engine.ServeRefs
	var err error
	upstream := r.URL.Query().Get("upstream") == "1"
	if upstream {
		refs, err = s.cfg.Store.ServeUpstreamRefs(ctx, project)
	} else {
		refs, err = s.cfg.Store.ServeRefs(ctx, project)
	}
	if err != nil {
		s.fail(w, rec, project, err)
		return
	}
	out := serveproto.Refs{Schema: serveproto.Schema, Project: refs.Project, Head: refs.Head, Write: token.Write, Actor: token.Actor, Branches: []serveproto.Branch{}}
	for _, b := range refs.Branches {
		out.Branches = append(out.Branches, serveproto.Branch{Name: b.Name, SHA: b.SHA})
	}
	if upstream {
		out.UpstreamOf = project
		out.Head = refs.Head
	} else if refs.Upstream != nil {
		out.Upstream = &serveproto.Upstream{Project: refs.Upstream.Project, Branch: refs.Upstream.Branch, SHA: refs.Upstream.SHA}
	}
	writeJSON(w, out)
}

// readSmallBody reads a JSON body of a request that carries no pack.
func readSmallBody(w http.ResponseWriter, r *http.Request, into any) error {
	body := http.MaxBytesReader(w, r.Body, maxSmallBody)
	data, err := io.ReadAll(body)
	if err != nil {
		return bodyError(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "the request body is not valid JSON", Cause: err}
	}
	return nil
}

func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &clierr.Error{Code: clierr.PayloadTooLarge, Message: fmt.Sprintf("the request is larger than the limit of %d bytes", tooLarge.Limit),
			Data: map[string]any{"limit": tooLarge.Limit}}
	}
	return &clierr.Error{Code: clierr.InvalidArgument, Message: "the request body could not be read", Cause: err}
}

// packWriter starts the response (200, a pack) at the first byte of the pack,
// so an error that comes before it can still be an error response.
type packWriter struct {
	w       http.ResponseWriter
	started bool
}

func (p *packWriter) Write(b []byte) (int, error) {
	if !p.started {
		p.started = true
		p.w.Header().Set("Content-Type", serveproto.PackType)
		p.w.Header().Set("X-Content-Type-Options", "nosniff")
		p.w.WriteHeader(http.StatusOK)
	}
	return p.w.Write(b)
}

func (s *Server) fetch(ctx context.Context, w http.ResponseWriter, rec *request, r *http.Request, project string) {
	var req serveproto.FetchRequest
	if err := readSmallBody(w, r, &req); err != nil {
		s.fail(w, rec, project, err)
		return
	}
	out := &packWriter{w: w}
	_, err := s.cfg.Store.ServeFetch(ctx, project, req.Wants, req.Haves, out)
	if err == nil {
		if !out.started {
			out.Write(nil)
		}
		return
	}
	if !out.started {
		s.fail(w, rec, project, err)
		return
	}
	// Half a pack has been sent: the only honest answer is to cut the
	// connection, which the client sees as a truncated body.
	rec.code = clierr.From(err).Code
	if ranOutOfTime(err) {
		rec.cause = s.timeoutCause()
	}
	panic(http.ErrAbortHandler)
}

func (s *Server) push(ctx context.Context, w http.ResponseWriter, rec *request, r *http.Request, token *Token, project string) {
	if r.ContentLength > s.cfg.MaxBody {
		s.fail(w, rec, project, &clierr.Error{Code: clierr.PayloadTooLarge, Message: fmt.Sprintf("the push is %d bytes, over the server's limit of %d", r.ContentLength, s.cfg.MaxBody),
			Data:  map[string]any{"limit": s.cfg.MaxBody},
			Hints: []clierr.Hint{clierr.Say("Push fewer commits at a time, or ask the operator to raise --max-body.")}})
		return
	}
	body := bufio.NewReaderSize(http.MaxBytesReader(w, r.Body, s.cfg.MaxBody), 64<<10)
	header, err := serveproto.ReadPushHeader(body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			err = bodyError(err)
		} else {
			err = &clierr.Error{Code: clierr.InvalidArgument, Message: "the push body is malformed: " + err.Error(), Cause: err}
		}
		s.fail(w, rec, project, err)
		return
	}
	updates := make([]engine.PushUpdate, len(header.Updates))
	for i, u := range header.Updates {
		updates[i] = engine.PushUpdate{Ref: u.Ref, Old: u.Old, New: u.New}
	}
	var pack io.Reader
	if _, err := body.Peek(1); err == nil {
		pack = body
	} else if !errors.Is(err, io.EOF) {
		s.fail(w, rec, project, bodyError(err))
		return
	}
	outcomes, err := s.cfg.Store.ServePush(ctx, s.options(token), project, updates, pack, header.DryRun)
	if err != nil {
		s.fail(w, rec, project, err)
		return
	}
	response := serveproto.PushResponse{Schema: serveproto.Schema}
	moved, timedOut := false, false
	for _, o := range outcomes {
		result := serveproto.Result{Ref: o.Update.Ref}
		if o.Err != nil && ranOutOfTime(ctx.Err()) && clierr.From(o.Err).Code == clierr.Interrupted {
			timedOut = true
			o.Err = &clierr.Error{Code: clierr.Interrupted, Message: fmt.Sprintf("the request did not finish within the server's time limit of %s; %s was not changed", s.cfg.Timeout, o.Update.Ref), Retryable: true,
				Hints: []clierr.Hint{clierr.Say("Ask the operator to raise --request-timeout.")}}
		}
		if o.Err != nil {
			result.Error = clierr.ErrorObject(o.Err, nil)
			if e := clierr.From(o.Err); e.Code == clierr.ProjectNotFound {
				result.Error = clierr.ErrorObject(notFound(project), nil)
			}
			if rec.code == "" {
				rec.code = clierr.From(o.Err).Code
			}
		} else {
			result.OK = true
			result.Outcome = o.Result.Outcome
			result.Commits = o.Result.Commits
			moved = moved || o.Result.Changed()
		}
		response.Results = append(response.Results, result)
	}
	if timedOut {
		// Over the code of an earlier refusal: the log is where the operator
		// sees that --request-timeout is too short.
		rec.code, rec.cause = clierr.Interrupted, s.timeoutCause()
	}
	writeJSON(w, response)
	if moved && s.cfg.AutoMaintain {
		// Outside the request, which sends the answer as soon as it returns:
		// whatever maintenance finds can't change the push.
		s.startMaintenance()
	}
}

// ParseSize reads a byte count such as 512MiB, 1GiB, 64KiB or 1000000.
func ParseSize(value string) (int64, error) {
	bad := &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("invalid size %q", value),
		Hints: []clierr.Hint{clierr.Say("Use bytes or a unit: 100MiB, 1GiB, 512KiB (also KB, MB, GB for 1000s).")}}
	units := []struct {
		suffix string
		size   int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}, {"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000}, {"B", 1}}
	number, size := value, int64(1)
	for _, unit := range units {
		if n, ok := strings.CutSuffix(value, unit.suffix); ok {
			number, size = strings.TrimSpace(n), unit.size
			break
		}
	}
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)/size {
		return 0, bad
	}
	return n * size, nil
}

// WarnTokenFileMode returns a warning when the token file can be read by
// others than its owner ("" when it can't, or isn't there).
func WarnTokenFileMode(root string) string {
	info, err := os.Stat(TokenPath(root))
	if err != nil || info.Mode().Perm()&0077 == 0 {
		return ""
	}
	return fmt.Sprintf("%s has mode %04o; tokens are hashed, but only the operator should read it: chmod 600", TokenPath(root), info.Mode().Perm())
}
