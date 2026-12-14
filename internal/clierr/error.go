// Package clierr defines the stable errors and exit codes shared by clade commands.
package clierr

import (
	"context"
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
	TooManyFiles      Code = "TOO_MANY_FILES"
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
)

// Error is safe to print. Cause is retained for errors.Is/As, never printed.
// Details should contain individual lines; Print also bounds embedded newlines.
type Error struct {
	Code      Code
	Message   string
	Hints     []string
	Details   []string
	Retryable bool
	Cause     error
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
	if e.Retryable || e.Code == Locked || e.Code == HeadMoved {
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
		for _, line := range strings.Split(hint, "\n") {
			fmt.Fprintf(w, "hint: %s\n", strings.TrimSuffix(line, "\r"))
		}
	}
}

func singleLine(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}
