package clierr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestPrint(t *testing.T) {
	cause := errors.New("private implementation diagnostic")
	err := &Error{
		Code: DirtyWorkspace, Message: "apps/demo has uncommitted changes",
		Details: []string{"M src/app.go", "A src/new.go"},
		Hints:   []Hint{Command("", "commit", "apps/demo", "-m", "<message>"), Command("", "restore", "apps/demo", "--rev", "HEAD", "--discard")},
		Cause:   cause,
	}
	var out bytes.Buffer
	Print(&out, fmt.Errorf("wrapped: %w", err))
	want := "error: DIRTY_WORKSPACE: apps/demo has uncommitted changes\n" +
		"  M src/app.go\n  A src/new.go\n" +
		"hint: clade commit apps/demo -m <message>\n" +
		"hint: clade restore apps/demo --rev HEAD --discard\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("wrapped cause was lost")
	}
}

func TestDetailLimit(t *testing.T) {
	for _, count := range []int{0, 49, 50, 51, 55} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var details []string
			for i := 0; i < count; i++ {
				details = append(details, fmt.Sprintf("file-%d", i))
			}
			var out bytes.Buffer
			Print(&out, &Error{Code: InvalidPath, Message: "invalid paths", Details: details, Hints: []Hint{Say("fix them")}})
			wantLines := count
			if wantLines > 50 {
				wantLines = 51
			}
			if got := strings.Count(out.String(), "\n"); got != wantLines+2 {
				t.Fatalf("got %d lines, want %d", got, wantLines+2)
			}
			if count > 50 && !strings.Contains(out.String(), fmt.Sprintf("  … and %d more\nhint: fix them\n", count-50)) {
				t.Fatalf("bad truncation: %s", out.String())
			}
		})
	}
}

func TestEmbeddedLinesAreBounded(t *testing.T) {
	var out bytes.Buffer
	Print(&out, &Error{Code: GitFailed, Message: "git failed\nspoof", Details: []string{strings.Repeat("line\n", 55)}})
	if !strings.HasPrefix(out.String(), "error: GIT_FAILED: git failed spoof\n") || !strings.HasSuffix(out.String(), "  … and 6 more\n") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestExitCode(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{"success", nil, 0},
		{"ordinary", &Error{Code: InvalidArgument}, 1},
		{"usage", fmt.Errorf("wrapped: %w", Usage("missing project")), 2},
		{"locked", &Error{Code: Locked}, 3},
		{"head moved", fmt.Errorf("wrapped: %w", &Error{Code: HeadMoved}), 3},
		{"remote unreachable", &Error{Code: RemoteUnreachable}, 3},
		{"remote rejected", &Error{Code: RemoteRejected}, 1},
		{"remote auth failed", &Error{Code: RemoteAuthFailed}, 1},
		{"retryable flag", &Error{Code: Internal, Retryable: true}, 3},
		{"cancelled", context.Canceled, 130},
		{"deadline", context.DeadlineExceeded, 130},
		{"interrupted code", &Error{Code: Interrupted, Retryable: true}, 130},
		{"unexpected", errors.New("private diagnostic"), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ExitCode(test.err); got != test.want {
				t.Fatalf("ExitCode = %d, want %d", got, test.want)
			}
		})
	}
}

func TestMergeConflictPrintsOnlyHints(t *testing.T) {
	err := &Error{Code: MergeConflict, Message: "unused", Hints: []Hint{Say("resolve, then commit")}}
	var out strings.Builder
	Print(&out, err)
	if out.String() != "hint: resolve, then commit\n" || ExitCode(err) != 4 {
		t.Fatalf("print = %q, exit %d", out.String(), ExitCode(err))
	}
}

func TestPrintUnknownAndCancellation(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{errors.New("secret diagnostic"), "error: INTERNAL: unexpected internal error\n"},
		{fmt.Errorf("wrapped: %w", context.Canceled), "error: INTERRUPTED: command interrupted\n"},
		{nil, ""},
	} {
		var out bytes.Buffer
		Print(&out, test.err)
		if out.String() != test.want {
			t.Fatalf("got %q, want %q", out.String(), test.want)
		}
	}
}

func TestInterruptedIsRetryable(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		err := From(fmt.Errorf("operation: %w", cause))
		if err.Code != Interrupted || !err.Retryable || !errors.Is(err, cause) {
			t.Fatalf("interruption lost retryability or cause: %+v", err)
		}
	}
}
