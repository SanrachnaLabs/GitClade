package git

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// maxRemoteDetail bounds the git diagnostics shown for a remote failure. The
// runner captures more than this so a secret can be redacted before the cut.
const (
	maxRemoteDetail  = 2 * 1024
	maxRemoteCapture = 64 * 1024
)

// RemoteHooks are test-only substitutions. They are plain Go fields that no
// flag or environment variable can set: only code that builds them can.
type RemoteHooks struct {
	// AllowFile also admits file:// remotes, for tests served from a local
	// bare repository.
	AllowFile bool
	// Program replaces the git executable.
	Program string
	// Observe sees every command before it starts, with its final argv and
	// environment.
	Observe func(*exec.Cmd)
}

// RemoteAuth is everything the remote runner takes from the caller's
// environment. Nothing else is passed through.
type RemoteAuth struct {
	// Token is sent as an HTTP Basic header, set through GIT_CONFIG_COUNT so it
	// never shows on a command line. Leave it empty for ssh remotes.
	Token string
	// SSHAuthSock and SSHCommand are the caller's SSH_AUTH_SOCK and
	// GIT_SSH_COMMAND.
	SSHAuthSock, SSHCommand string
	// Network holds the caller's values of the names in RemoteEnv, to reach a
	// remote through a proxy or with a private certificate authority. Other
	// names are not passed on.
	Network map[string]string
}

// RemoteEnv names the settings a push takes from the caller's environment
// besides credentials: the proxy variables clade clone passes on, and those
// that name certificate authorities. Nothing that weakens the check of a
// certificate, such as GIT_SSL_NO_VERIFY, belongs here.
var RemoteEnv = append(append([]string(nil), proxyEnv...), "GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "SSL_CERT_FILE", "SSL_CERT_DIR")

// proxyEnv are the names in RemoteEnv whose values may hold a password.
var proxyEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

// Remote is the one runner that may talk to the network (spec 11). It starts
// from the hardened base of Executor, and relaxes exactly what a push needs:
// https and ssh transports, the caller's ssh agent, and an optional token.
type Remote struct {
	config Config
	auth   RemoteAuth
	hooks  *RemoteHooks
}

func NewRemote(config Config, auth RemoteAuth, hooks *RemoteHooks) *Remote {
	return &Remote{config: config, auth: auth, hooks: hooks}
}

// errRemoteTimeout is the cause of a context made by WithRemoteTimeout when its
// time ran out, as opposed to the caller cancelling.
var errRemoteTimeout = errors.New("remote timeout")

// WithRemoteTimeout bounds every Remote call made with the returned context,
// together. When it runs out the git process group is killed and the call
// reports REMOTE_UNREACHABLE.
func WithRemoteTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, d, errRemoteTimeout)
}

func (r *Remote) program() string {
	if r.hooks != nil && r.hooks.Program != "" {
		return r.hooks.Program
	}
	return "git"
}

// configArgs is the hardened -c list plus the relaxations for remote work.
func (r *Remote) configArgs() []string {
	args := New(r.config).configArgs()
	settings := []string{
		"protocol.allow=never",
		"protocol.https.allow=always",
		"protocol.ssh.allow=always",
		"credential.helper=",
		// A redirect would carry the token header to another host.
		"http.followRedirects=false",
	}
	if r.hooks != nil && r.hooks.AllowFile {
		settings = append(settings, "protocol.file.allow=always")
	}
	for _, setting := range settings {
		args = append(args, "-c", setting)
	}
	return args
}

func (r *Remote) environment() []string {
	env := New(r.config).environment(true)
	env = append(env,
		// An empty askpass is "set": git neither falls back to the config
		// value nor to SSH_ASKPASS, and with prompts off it fails at once.
		"GIT_ASKPASS=", "SSH_ASKPASS=", "SSH_ASKPASS_REQUIRE=never")
	if r.auth.SSHAuthSock != "" {
		env = append(env, "SSH_AUTH_SOCK="+r.auth.SSHAuthSock)
	}
	sshCommand := r.auth.SSHCommand
	if sshCommand == "" {
		sshCommand = "ssh -o BatchMode=yes"
	}
	env = append(env, "GIT_SSH_COMMAND="+sshCommand)
	for _, name := range RemoteEnv {
		if value := r.auth.Network[name]; value != "" {
			env = append(env, name+"="+value)
		}
	}
	if r.auth.Token != "" {
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basicCredentials(r.auth.Token))
	}
	return env
}

func basicCredentials(token string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
}

// command builds the git process without starting it.
func (r *Remote) command(ctx context.Context, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, r.program(), append(r.configArgs(), args...)...)
	cmd.Env = r.environment()
	cmd.Dir = r.config.Root
	// Own process group, so the timeout kills git and the ssh or https helper
	// it started, and nothing can keep the output pipes open.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	if r.hooks != nil && r.hooks.Observe != nil {
		r.hooks.Observe(cmd)
	}
	return cmd
}

// Run runs git with the remote relaxations. A failed exit is a *CommandError
// whose Stderr is redacted and cut to 2 KiB; use RemoteFailure to classify it.
// ctx should come from WithRemoteTimeout.
func (r *Remote) Run(ctx context.Context, args []string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, r.contextError(ctx)
	}
	cmd := r.command(ctx, args)
	var stdout bytes.Buffer
	stderr := &limitedBuffer{limit: maxRemoteCapture}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, r.contextError(ctx)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.Bytes(), &CommandError{ExitCode: exitErr.ExitCode(), Stderr: r.redact(stderr.String()), Cause: err}
	}
	if unavailable := gitUnavailable(err); unavailable != nil {
		return nil, unavailable
	}
	return nil, &clierr.Error{Code: clierr.GitFailed, Message: "could not run git", Cause: err}
}

// contextError turns our own deadline into REMOTE_UNREACHABLE and leaves the
// caller's cancellation as it is.
func (r *Remote) contextError(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), errRemoteTimeout) {
		return &clierr.Error{
			Code: clierr.RemoteUnreachable, Message: "the remote did not finish within the timeout", Retryable: true,
			Hints: []clierr.Hint{clierr.Say(unreachableHint)},
			// No Cause: clierr.From would read a deadline in it as an interruption.
		}
	}
	return ctx.Err()
}

var (
	authorizationValue = regexp.MustCompile(`(?i)(authorization:\s*(?:basic|bearer|token)\s+)\S+`)
	urlPassword        = regexp.MustCompile(`(://)[^/@\s:]*:[^/@\s]*@`)
)

// redact removes every form of the token and of a proxy's password from git's
// diagnostics, then cuts them to 2 KiB. Redacting first means a secret can't survive by straddling
// the cut.
func (r *Remote) redact(text string) string {
	if token := r.auth.Token; token != "" {
		forms := []string{basicCredentials(token), base64.StdEncoding.EncodeToString([]byte(token)), token}
		for _, form := range forms {
			text = strings.ReplaceAll(text, form, "***")
		}
	}
	for _, name := range proxyEnv {
		for _, secret := range proxySecrets(r.auth.Network[name]) {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	text = authorizationValue.ReplaceAllString(text, "${1}***")
	text = urlPassword.ReplaceAllString(text, "${1}")
	if len(text) > maxRemoteDetail {
		text = text[:maxRemoteDetail]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

// proxySecrets lists the forms in which the password of a proxy setting could
// show, longest first; none when it has no user. A user without a password is
// taken for a secret too, as it may be a token.
func proxySecrets(proxy string) []string {
	rest := proxy
	if _, after, found := strings.Cut(proxy, "://"); found {
		rest = after
	}
	// The last @, since a password may hold one that was not escaped.
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return nil
	}
	userinfo := rest[:at]
	user, password, found := strings.Cut(userinfo, ":")
	secrets := []string{proxy, userinfo + "@"}
	if found {
		plainUser, _ := url.PathUnescape(user)
		plain, _ := url.PathUnescape(password)
		secrets = append(secrets, userinfo, base64.StdEncoding.EncodeToString([]byte(plainUser+":"+plain)))
	} else {
		password = user
	}
	plain, _ := url.PathUnescape(password)
	if password != "" {
		secrets = append(secrets, password+"@")
	}
	for _, form := range []string{password, plain} {
		// On its own, a very short one would blot out words that hold it.
		if len(form) >= 4 {
			secrets = append(secrets, form)
		}
	}
	return secrets
}

// ListRemoteBranch asks the remote for the head of refs/heads/<branch>, and
// returns "" when it has no such branch.
func (r *Remote) ListRemoteBranch(ctx context.Context, url, branch string) (string, error) {
	ref := "refs/heads/" + branch
	out, err := r.Run(ctx, []string{"ls-remote", "--", url, ref})
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		sha, name, found := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		// ls-remote patterns match any ref ending in the name, so pick ours.
		if !found || name != ref {
			continue
		}
		if len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" {
			return "", &clierr.Error{Code: clierr.GitFailed, Message: "the remote sent a head that is not a SHA-1"}
		}
		return sha, nil
	}
	return "", nil
}

// PushHead pushes head to refs/heads/<branch> without ever forcing past
// expected, the remote head seen a moment ago ("" means the branch must not
// exist). Hooks are off, and the lease fails the push if the remote moved.
func (r *Remote) PushHead(ctx context.Context, url, head, branch, expected string) error {
	ref := "refs/heads/" + branch
	_, err := r.Run(ctx, []string{"push", "--no-verify", "--force-with-lease=" + ref + ":" + expected, "--", url, head + ":" + ref})
	return err
}

// HasCommit reports whether sha names a commit anywhere in the shared object
// store. That includes other projects' commits, so never let the answer reach
// a caller; use ReachableInProject for that.
func (e *Executor) HasCommit(ctx context.Context, sha string) (bool, error) {
	_, err := e.Run(ctx, []string{"rev-parse", "--verify", "--quiet", sha + "^{commit}"}, RunOptions{ReadOnly: true})
	var commandErr *CommandError
	if errors.As(err, &commandErr) && commandErr.ExitCode == 1 {
		return false, nil
	}
	if err != nil {
		return false, Failure(err)
	}
	return true, nil
}

// CountSince counts the commits reachable from head but not from base; with no
// base, every commit reachable from head.
func (e *Executor) CountSince(ctx context.Context, head, base string) (int, error) {
	args := []string{"rev-list", "--count", head}
	if base != "" {
		args = append(args, "^"+base)
	}
	out, err := e.Run(ctx, append(args, "--"), RunOptions{ReadOnly: true})
	if err != nil {
		return 0, Failure(err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

const unreachableHint = "Check the URL and network, then retry."

// RemoteFailure turns a failed remote git call into the user-facing error:
// REMOTE_AUTH_FAILED, REMOTE_REJECTED or REMOTE_UNREACHABLE when git's
// diagnostics say so, otherwise GIT_FAILED. Details are git's own (redacted)
// lines. Errors that are not a git exit pass through.
func RemoteFailure(err error) error {
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		return err
	}
	code := ClassifyRemote(commandErr.Stderr)
	if code == "" {
		return Failure(err)
	}
	result := &clierr.Error{Code: code, Cause: err}
	switch code {
	case clierr.RemoteAuthFailed:
		result.Message = "the remote refused our credentials"
		result.Hints = []clierr.Hint{clierr.Say("For SSH, load a key into ssh-agent. For HTTPS, set CLADE_REMOTE_TOKEN.")}
	case clierr.RemoteRejected:
		result.Message = "the remote rejected the push"
		result.Hints = []clierr.Hint{clierr.Say(RejectedHint)}
	case clierr.RemoteUnreachable:
		result.Message = "could not reach the remote"
		result.Retryable = true
		result.Hints = []clierr.Hint{clierr.Say(unreachableHint)}
	}
	if detail := strings.TrimRight(commandErr.Stderr, "\r\n"); detail != "" {
		result.Details = strings.Split(detail, "\n")
	}
	return result
}

// RejectedHint is the hint of REMOTE_REJECTED.
const RejectedHint = "The remote has commits the store doesn't. Push to a new branch with --as <name>, or bring those commits into the store first."

var httpStatus = regexp.MustCompile(`returned error: (\d{3})`)

// ClassifyRemote reads git's stderr, and returns the remote error code it
// shows, or "" when it shows none. Authentication is checked first, because a
// refused login also says "unable to access"; a rejected ref second.
func ClassifyRemote(stderr string) clierr.Code {
	text := strings.ToLower(stderr)
	has := func(needles ...string) bool {
		for _, needle := range needles {
			if strings.Contains(text, needle) {
				return true
			}
		}
		return false
	}
	status := 0
	if m := httpStatus.FindStringSubmatch(text); m != nil {
		status, _ = strconv.Atoi(m[1])
	}
	switch {
	case status == 401 || status == 403 || has("authentication failed", "could not read username", "could not read password",
		"permission denied (", "terminal prompts disabled", "invalid username or password", "no supported authentication methods"):
		return clierr.RemoteAuthFailed
	case has("non-fast-forward", "stale info", "fetch first", "rejected"):
		return clierr.RemoteRejected
	case status == 408 || status == 429 || status >= 500:
		return clierr.RemoteUnreachable
	case status != 0:
		// A 404 or another 4xx means the URL or the repository is wrong,
		// which retrying won't fix.
		return ""
	case has("could not resolve host", "could not resolve hostname", "connection refused", "timed out", "network is unreachable",
		"no route to host", "connection reset", "connection closed by", "failed to connect", "unable to access",
		"remote end hung up unexpectedly"):
		return clierr.RemoteUnreachable
	}
	return ""
}
