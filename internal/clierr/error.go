// Package clierr defines the stable errors and exit codes shared by clade commands.
package clierr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type Code string

const (
	InvalidArgument       Code = "INVALID_ARGUMENT"
	ActorRequired         Code = "ACTOR_REQUIRED"
	InvalidProjectID      Code = "INVALID_PROJECT_ID"
	InvalidPath           Code = "INVALID_PATH"
	InvalidRevision       Code = "INVALID_REVISION"
	InvalidBranchName     Code = "INVALID_BRANCH_NAME"
	ConfirmationRequired  Code = "CONFIRMATION_REQUIRED"
	ProjectPathNotAllowed Code = "PROJECT_PATH_NOT_ALLOWED"
	ProjectNested         Code = "PROJECT_NESTED"
	InvalidPatternFile    Code = "INVALID_PATTERN_FILE"
	ProjectNotFound       Code = "PROJECT_NOT_FOUND"
	ProjectExists         Code = "PROJECT_EXISTS"
	WorkspaceExists       Code = "WORKSPACE_EXISTS"
	BranchNotFound        Code = "BRANCH_NOT_FOUND"
	BranchExists          Code = "BRANCH_EXISTS"
	BranchNameConflict    Code = "BRANCH_NAME_CONFLICT"
	CannotDeleteMain      Code = "CANNOT_DELETE_MAIN"
	DeletionNotFound      Code = "DELETION_NOT_FOUND"
	AmbiguousDeletion     Code = "AMBIGUOUS_DELETION"
	MergeInProgress       Code = "MERGE_IN_PROGRESS"
	UnresolvedConflicts   Code = "UNRESOLVED_CONFLICTS"
	IgnoredFilesInTheWay  Code = "IGNORED_FILES_IN_THE_WAY"
	// MergeConflict is not a failure: merge stopped and left conflicts for the
	// caller to resolve. It exits 4 and prints only its hints (05 §3).
	MergeConflict     Code = "MERGE_CONFLICT"
	WorkspaceMissing  Code = "WORKSPACE_MISSING"
	RevisionNotFound  Code = "REVISION_NOT_FOUND"
	AmbiguousRevision Code = "AMBIGUOUS_REVISION"
	PathNotFound      Code = "PATH_NOT_FOUND"
	NotAFile          Code = "NOT_A_FILE"
	HeadMoved         Code = "HEAD_MOVED"
	DirtyWorkspace    Code = "DIRTY_WORKSPACE"
	NestedRepository  Code = "NESTED_REPOSITORY"
	SymlinkNotAllowed Code = "SYMLINK_NOT_ALLOWED"
	FileTooLarge      Code = "FILE_TOO_LARGE"
	Locked            Code = "LOCKED"
	Interrupted       Code = "INTERRUPTED"
	StoreNotFound     Code = "STORE_NOT_FOUND"
	StoreExists       Code = "STORE_EXISTS"
	UnsupportedFormat Code = "UNSUPPORTED_FORMAT"
	GitUnsupported    Code = "GIT_UNSUPPORTED"
	GitFailed         Code = "GIT_FAILED"
	// StoreUnhealthy is verify finding at least one error-severity issue.
	StoreUnhealthy Code = "STORE_UNHEALTHY"
	Internal       Code = "INTERNAL"

	// ExportTargetExists is export refusing to write over an existing path.
	ExportTargetExists Code = "EXPORT_TARGET_EXISTS"

	// CursorExpired is changes given a cursor whose snapshot is gone.
	CursorExpired Code = "CURSOR_EXPIRED"

	// NoUpstream and Emancipated are update (spec 21) finding nothing to
	// follow: the project isn't a fork, or it stopped following its parent.
	// InvalidOwnFile is a .clade-own that doesn't parse (spec 23).
	NoUpstream     Code = "NO_UPSTREAM"
	Emancipated    Code = "EMANCIPATED"
	InvalidOwnFile Code = "INVALID_OWN_FILE"

	// RolloutIncomplete is a rollout (spec 22) that skipped some projects. It
	// is retryable only when every skip was LOCKED.
	RolloutIncomplete Code = "ROLLOUT_INCOMPLETE"

	// The remote codes are push (spec 11) failing at the other end. Only an
	// unreachable remote is worth retrying unchanged.
	RemoteRejected    Code = "REMOTE_REJECTED"
	RemoteAuthFailed  Code = "REMOTE_AUTH_FAILED"
	RemoteUnreachable Code = "REMOTE_UNREACHABLE"

	// The git-native view (spec 30): clone refusing a target, and the refusals
	// of a push made through git (the clade:: remote). OwnedPathChanged is a
	// pushed upstream merge that changed owned paths (spec 23).
	CloneTargetExists     Code = "CLONE_TARGET_EXISTS"
	CloneTargetNotAllowed Code = "CLONE_TARGET_NOT_ALLOWED"
	NonFastForward        Code = "NON_FAST_FORWARD"
	UpstreamReadOnly      Code = "UPSTREAM_READ_ONLY"
	RefNotAllowed         Code = "REF_NOT_ALLOWED"
	CrossProjectHistory   Code = "CROSS_PROJECT_HISTORY"
	InvalidAuthor         Code = "INVALID_AUTHOR"
	TrailerNotAllowed     Code = "TRAILER_NOT_ALLOWED"
	IgnoredFilePushed     Code = "IGNORED_FILE_PUSHED"
	OwnedPathChanged      Code = "OWNED_PATH_CHANGED"

	// InvalidConfig is a .store/config that can't be read, or says something
	// clade doesn't know.
	InvalidConfig Code = "INVALID_CONFIG"

	// The network view (spec 31): what clade serve answers a client it won't
	// serve. ServerBusy is the only one worth retrying unchanged.
	Unauthenticated Code = "UNAUTHENTICATED"
	ReadOnlyToken   Code = "READ_ONLY_TOKEN"
	PayloadTooLarge Code = "PAYLOAD_TOO_LARGE"
	ServerBusy      Code = "SERVER_BUSY"
)

// Error is safe to print. Cause is retained for errors.Is/As, never printed.
// Details should contain individual lines; Print also bounds embedded newlines.
// Data holds the same facts as Details in machine-readable form, for --json:
// keys are snake_case and values encode as JSON.
type Error struct {
	Code      Code
	Message   string
	Hints     []Hint
	Details   []string
	Data      map[string]any
	Retryable bool
	Cause     error
	// Final marks an error that says what was left behind: it is the answer
	// even when the command was also interrupted.
	Final bool
}

// Hint is one next step. Text is the line printed after "hint: ". Argv, when
// set, is the clade command that carries the hint out, starting with "clade"
// and without global flags. An argument in angle brackets, like <message>, is
// a placeholder for the caller to fill in.
type Hint struct {
	Text string
	Argv []string
}

// Say is a hint with no command to run.
func Say(text string) Hint { return Hint{Text: text} }

// Command is a hint that runs clade with args. Its text is label followed by
// the command line, as in "to abort: clade restore apps/a --rev HEAD --discard".
func Command(label string, args ...string) Hint {
	argv := append([]string{"clade"}, args...)
	return Hint{Text: label + CommandLine(argv...), Argv: argv}
}

// CommandLine joins argv for a shell, quoting what needs it. Placeholders
// like <message> stay bare, as they do in usage lines.
func CommandLine(argv ...string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = Quote(arg)
	}
	return strings.Join(quoted, " ")
}

// Quote returns arg as one shell word: bare when it is only letters, digits
// and ._/-=@:~,+ characters (no leading ~) or a <placeholder>, and
// single-quoted otherwise.
func Quote(arg string) string {
	if isPlaceholder(arg) {
		return arg
	}
	if arg != "" && arg[0] != '~' && strings.IndexFunc(arg, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/-=@:~,+", r))
	}) < 0 {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'"'"'`) + "'"
}

func isPlaceholder(arg string) bool {
	return len(arg) > 2 && arg[0] == '<' && arg[len(arg)-1] == '>' && !strings.ContainsAny(arg[1:len(arg)-1], "<> '\"\n")
}

// HintTexts returns the text of each hint, in order.
func (e *Error) HintTexts() []string {
	texts := make([]string, len(e.Hints))
	for i, hint := range e.Hints {
		texts[i] = hint.Text
	}
	return texts
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }
func (e *Error) Unwrap() error { return e.Cause }

// UsageError distinguishes malformed command syntax from invalid input values.
type UsageError struct{ Cause error }

func (e *UsageError) Error() string { return e.Cause.Error() }
func (e *UsageError) Unwrap() error { return e.Cause }

func Usage(message string) error {
	return &UsageError{Cause: &Error{Code: InvalidArgument, Message: message}}
}

func IsUsage(err error) bool {
	var usage *UsageError
	return errors.As(err, &usage)
}

// Final marks err as one that says what was left behind (Error.Final).
func Final(err error) error {
	result := *From(err)
	result.Final = true
	return &result
}

// IsFinal reports whether err must be shown even after an interrupt.
func IsFinal(err error) bool {
	var result *Error
	return errors.As(err, &result) && result.Final
}

// From hides unexpected implementation errors and raw subprocess diagnostics.
func From(err error) *Error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: Interrupted, Message: "command interrupted", Retryable: true, Cause: err}
	}
	var result *Error
	if errors.As(err, &result) {
		return result
	}
	return &Error{Code: Internal, Message: "unexpected internal error", Cause: err}
}

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if IsUsage(err) {
		return 2
	}
	e := From(err)
	if e.Code == Interrupted {
		return 130
	}
	if e.Code == MergeConflict {
		return 4
	}
	if e.Retryable || e.Code == Locked || e.Code == HeadMoved || e.Code == RemoteUnreachable {
		return 3
	}
	return 1
}

// Print writes the stderr contract. It never prints the wrapped cause.
func Print(w io.Writer, err error) {
	if err == nil {
		return
	}
	e := From(err)
	if e.Code != MergeConflict {
		fmt.Fprintf(w, "error: %s: %s\n", e.Code, singleLine(e.Message))
	}
	var details []string
	for _, detail := range e.Details {
		details = append(details, strings.Split(detail, "\n")...)
	}
	for i, detail := range details {
		if i == 50 {
			fmt.Fprintf(w, "  … and %d more\n", len(details)-i)
			break
		}
		fmt.Fprintf(w, "  %s\n", strings.TrimSuffix(detail, "\r"))
	}
	for _, hint := range e.Hints {
		for _, line := range strings.Split(hint.Text, "\n") {
			fmt.Fprintf(w, "hint: %s\n", strings.TrimSuffix(line, "\r"))
		}
	}
}

func singleLine(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

// MaxJSONDetails bounds the details list of a JSON error, like the 50 lines
// of the text form but larger, since a program reads it.
const MaxJSONDetails = 1000

// JSONError is the error object of --json output: one line on stderr,
// {"schema":1,"error":{...}}. Fields of Data join code, message and the rest;
// they never replace them.
func JSONError(err error, extra map[string]any) any {
	return jsonErrorLine{Schema: 1, Error: ErrorObject(err, extra)}
}

// ErrorObject is the object inside JSONError's "error" field.
func ErrorObject(err error, extra map[string]any) map[string]any {
	e := From(err)
	object := map[string]any{}
	for key, value := range e.Data {
		object[key] = value
	}
	for key, value := range extra {
		object[key] = value
	}
	object["code"] = e.Code
	object["message"] = singleLine(e.Message)
	object["retryable"] = ExitCode(err) == 3 || e.Code == Interrupted
	object["exit_code"] = ExitCode(err)
	var details []string
	for _, detail := range e.Details {
		for _, line := range strings.Split(detail, "\n") {
			details = append(details, strings.TrimSuffix(line, "\r"))
		}
	}
	if len(details) > MaxJSONDetails {
		object["details_omitted"] = len(details) - MaxJSONDetails
		details = details[:MaxJSONDetails]
	}
	if len(details) > 0 {
		object["details"] = details
	}
	hints := make([]jsonHint, len(e.Hints))
	for i, hint := range e.Hints {
		hints[i] = jsonHint{Text: hint.Text, Argv: hint.Argv}
	}
	object["hints"] = hints
	return object
}

type jsonHint struct {
	Text string   `json:"text"`
	Argv []string `json:"argv,omitempty"`
}

type jsonErrorLine struct {
	Schema int            `json:"schema"`
	Error  map[string]any `json:"error"`
}

// PrintJSON writes JSONError(err, extra) as one line.
func PrintJSON(w io.Writer, err error, extra map[string]any) {
	if err == nil {
		return
	}
	_ = WriteJSON(w, JSONError(err, extra))
}

// WriteJSON writes value as one line of JSON, leaving <, > and & unescaped
// so placeholders and paths read as they are.
func WriteJSON(w io.Writer, value any) error {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}
