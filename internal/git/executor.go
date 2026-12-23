// Package git is the only boundary through which GitClade invokes git.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

const maxStderrBytes = 2 * 1024

// Config names trusted store paths. GitDir may be empty for init and version;
// WorkTree and IndexFile are set only when the operation needs them.
type Config struct {
	Root      string
	GitDir    string
	WorkTree  string
	IndexFile string
	// PathPrefix is put in front of PATH for the git process, so that git
	// finds the git-remote-clade helper next to the running clade binary.
	PathPrefix string
	// ObjectDir is GIT_OBJECT_DIRECTORY: where new objects are written, and the
	// first place they are read from. With Alternates, it makes a quarantine
	// (spec 31): the store's objects can be read, and nothing reaches the store.
	ObjectDir string
	// Alternates is GIT_ALTERNATE_OBJECT_DIRECTORIES, read-only object folders.
	Alternates []string
	// Env is extra KEY=VALUE entries for the process, set by trusted code only:
	// the settings the remote helper's git processes need to reach a server
	// (CLADE_TOKEN, CLADE_CA_FILE, proxy variables), and
	// GIT_NO_REPLACE_OBJECTS for reading a clone a push comes from. No other
	// code sets it.
	Env []string
}

type Executor struct{ config Config }

func New(config Config) *Executor { return &Executor{config: config} }

type RunOptions struct {
	// Stdin should be finite or implement io.Closer. On cancellation a closer
	// is closed to unblock stdin copying (for example, an io.PipeReader).
	Stdin            io.Reader
	ReadOnly         bool
	AllowedExitCodes []int
	// ConfigOverrides are trusted per-call key=value settings. They follow the
	// hardened defaults, so a private matcher can select its own excludes file.
	// Never pass unvalidated caller-supplied config keys or values here.
	ConfigOverrides []string
	// Identity is the only additional environment accepted by the executor.
	// It sets exactly the six author/committer variables, never arbitrary env.
	Identity *CommitIdentity
}

type CommitIdentity struct {
	AuthorName, AuthorEmail, CommitterName, CommitterEmail string
	Time                                                   time.Time
}

// CommandError retains bounded git diagnostics without exposing them in Error.
// A caller can classify expected failures with errors.As, or opt into specific
// exit codes with RunOptions. Diagnostics belong only in a GIT_FAILED detail.
type CommandError struct {
	ExitCode int
	Stderr   string
	Cause    error
}

func (e *CommandError) Error() string { return fmt.Sprintf("git exited with code %d", e.ExitCode) }
func (e *CommandError) Unwrap() error { return e.Cause }

// Failure converts an unexpected git exit into the user-facing error contract.
func Failure(err error) error {
	var commandErr *CommandError
	if !errors.As(err, &commandErr) {
		return err
	}
	result := &clierr.Error{Code: clierr.GitFailed, Message: commandErr.Error(), Cause: err}
	if detail := strings.TrimRight(commandErr.Stderr, "\r\n"); detail != "" {
		result.Details = strings.Split(detail, "\n")
	}
	return result
}

// Run passes argv directly to git. Callers must validate user-derived refs and
// revisions, and put user-derived paths after --. No shell is involved.
func (e *Executor) Run(ctx context.Context, args []string, opts RunOptions) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		out, err := e.run(ctx, args, opts)
		if !repeatable(attempt, err) || !rewindStdin(opts.Stdin) {
			return out, err
		}
		if err := pauseBeforeRepeat(ctx, attempt); err != nil {
			return out, err
		}
	}
}

// repeatable reports whether err, of try number attempt, is the lost race of
// objectDirRemoved and there is a try left.
func repeatable(attempt int, err error) bool {
	var commandErr *CommandError
	return attempt < objectDirRetries && errors.As(err, &commandErr) && objectDirRemoved(commandErr)
}

// pauseBeforeRepeat waits before the next try, longer each time.
func pauseBeforeRepeat(ctx context.Context, attempt int) error {
	timer := time.NewTimer(time.Duration(attempt+1) * 5 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// objectDirRetries bounds how often Run repeats a command that lost the race
// described at objectDirRemoved.
const objectDirRetries = 10

// objectDirRemoved reports git failing to create a loose object because
// maintenance (repack -d, prune-packed, prune) removed the empty objects/xx
// directory in the instant after git created it (git retries the mkdir only
// once). The open of the temporary file then fails with ENOENT, or, on macOS,
// with EINVAL. The failing object has not been written. Any loose objects
// already written by the command are content-addressed, and Git releases the
// failed index or ref transaction's locks before the retry.
func objectDirRemoved(err *CommandError) bool {
	return strings.Contains(err.Stderr, "unable to create temporary file: No such file or directory") ||
		strings.Contains(err.Stderr, "unable to create temporary file: Invalid argument")
}

// rewindStdin makes stdin readable again from the start, and reports whether
// the command can be run twice. No stdin, or one that can seek, can.
func rewindStdin(stdin io.Reader) bool {
	if stdin == nil {
		return true
	}
	seeker, ok := stdin.(io.Seeker)
	if !ok {
		return false
	}
	_, err := seeker.Seek(0, io.SeekStart)
	return err == nil
}

func (e *Executor) run(ctx context.Context, args []string, opts RunOptions) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := e.command(ctx, args, opts)
	cmd.Stdin = opts.Stdin
	var stdout bytes.Buffer
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	err := cmd.Run()
	// A git process that exited 0 finished its work, even if an interrupt
	// arrived meanwhile. Reporting that as a failure would make callers roll
	// back state (a workspace, a trash rename) that the committed ref needs.
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return stdout.Bytes(), ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		for _, allowed := range opts.AllowedExitCodes {
			if code == allowed {
				return stdout.Bytes(), nil
			}
		}
		return stdout.Bytes(), &CommandError{ExitCode: code, Stderr: stderr.String(), Cause: err}
	}
	if unavailable := gitUnavailable(err); unavailable != nil {
		return stdout.Bytes(), unavailable
	}
	return stdout.Bytes(), &clierr.Error{Code: clierr.GitFailed, Message: "could not run git", Cause: err}
}

// gitUnavailable reports a missing git executable as GIT_UNSUPPORTED. It
// returns nil for any other error.
func gitUnavailable(err error) error {
	var executableErr *exec.Error
	if !errors.As(err, &executableErr) {
		return nil
	}
	return &clierr.Error{
		Code: clierr.GitUnsupported, Message: "git is unavailable",
		Hints: []clierr.Hint{clierr.Say("Install git 2.45 or newer and put it on PATH.")}, Cause: err,
	}
}

// command builds a hardened git process without starting it. The caller
// attaches stdin, stdout and stderr. Cancelling ctx kills the whole process
// group.
func (e *Executor) command(ctx context.Context, args []string, opts RunOptions) *exec.Cmd {
	if observe, ok := ctx.Value(invocationObserverKey{}).(func([]string)); ok {
		observe(append([]string(nil), args...))
	}
	argv := e.configArgs()
	for _, setting := range opts.ConfigOverrides {
		argv = append(argv, "-c", setting)
	}
	cmd := exec.CommandContext(ctx, "git", append(argv, args...)...)
	// Retain the caller's flocks if clade is SIGKILLed while git is still
	// writing. The next writer can safely remove index.lock only after git exits.
	cmd.ExtraFiles = lock.InheritedFiles(ctx)
	cmd.Env = e.environment(opts.ReadOnly)
	if identity := opts.Identity; identity != nil {
		date := identity.Time.UTC().Format(time.RFC3339)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME="+identity.AuthorName,
			"GIT_AUTHOR_EMAIL="+identity.AuthorEmail, "GIT_AUTHOR_DATE="+date,
			"GIT_COMMITTER_NAME="+identity.CommitterName,
			"GIT_COMMITTER_EMAIL="+identity.CommitterEmail, "GIT_COMMITTER_DATE="+date)
	}
	if e.config.WorkTree != "" {
		cmd.Dir = e.config.WorkTree
	}
	// Git's helpers inherit its process group. Kill the whole group so a helper
	// cannot outlive an interrupted operation or keep its output pipes open.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if stdin, ok := opts.Stdin.(io.Closer); ok {
			_ = stdin.Close()
		}
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	return cmd
}

type invocationObserverKey struct{}

// WithInvocationObserver instruments real executor calls in tests without
// substituting git. The observer must be safe for concurrent use of ctx.
func WithInvocationObserver(ctx context.Context, observe func([]string)) context.Context {
	return context.WithValue(ctx, invocationObserverKey{}, observe)
}

func (e *Executor) environment(readOnly bool) []string {
	path := os.Getenv("PATH")
	if e.config.PathPrefix != "" {
		path = e.config.PathPrefix + string(os.PathListSeparator) + path
	}
	home := filepath.Join(e.config.Root, ".store", "tmp")
	if e.config.Root == "" {
		home = os.TempDir()
	}
	env := []string{
		"PATH=" + path,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
		"HOME=" + home,
	}
	if e.config.GitDir != "" {
		env = append(env, "GIT_DIR="+e.config.GitDir)
	}
	if e.config.WorkTree != "" {
		env = append(env, "GIT_WORK_TREE="+e.config.WorkTree)
	}
	if e.config.IndexFile != "" {
		env = append(env, "GIT_INDEX_FILE="+e.config.IndexFile)
	}
	if e.config.ObjectDir != "" {
		env = append(env, "GIT_OBJECT_DIRECTORY="+e.config.ObjectDir)
	}
	if len(e.config.Alternates) > 0 {
		env = append(env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+alternatesList(e.config.Alternates))
	}
	env = append(env, e.config.Env...)
	if readOnly {
		env = append(env, "GIT_OPTIONAL_LOCKS=0")
	}
	return env
}

// alternatesList joins folders as git reads them: a path that holds the
// separator, or starts as a quoted one does, is quoted (git help git,
// GIT_ALTERNATE_OBJECT_DIRECTORIES).
func alternatesList(folders []string) string {
	list := make([]string, len(folders))
	for i, folder := range folders {
		if strings.HasPrefix(folder, `"`) || strings.ContainsAny(folder, string(os.PathListSeparator)+"\n") {
			folder = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(folder) + `"`
		}
		list[i] = folder
	}
	return strings.Join(list, string(os.PathListSeparator))
}

func (e *Executor) configArgs() []string {
	settings := []string{
		"core.hooksPath=/dev/null",
		"core.fsmonitor=false",
		"core.autocrlf=false",
		"core.safecrlf=false",
		"core.quotePath=false",
		"core.excludesFile=" + filepath.Join(e.config.Root, ".store", "ignore"),
		"gc.auto=0",
		"maintenance.auto=false",
		// Bounds what pack-objects holds while it looks for deltas: without
		// it a few large files take gigabytes. It still compares each with the
		// one before, so they are still stored as deltas. Set here and not in
		// the store's config, because a push packs in the user's clone.
		"pack.windowMemory=100m",
		"advice.detachedHead=false",
	}
	args := make([]string, 0, 2*len(settings))
	for _, setting := range settings {
		args = append(args, "-c", setting)
	}
	return args
}

// limitedBuffer drains stderr while retaining at most limit bytes. Do not embed
// bytes.Buffer: its promoted ReadFrom method would let io.Copy bypass Write.
type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) String() string { return clierr.Prefix(b.buffer.String(), b.limit) }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	// One byte more than the limit tells String whether it cuts a character.
	if remaining := b.limit + 1 - b.buffer.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.buffer.Write(p)
	}
	return n, nil
}
