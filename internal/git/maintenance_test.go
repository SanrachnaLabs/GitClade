package git

import "testing"

func TestReftableContention(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  CommandError
		want bool
	}{
		{"locked exit code", CommandError{ExitCode: 251}, true},
		{"outdated exit code", CommandError{ExitCode: 244}, true},
		{"locked message", CommandError{ExitCode: 255, Stderr: "error: unable to compact stack: data is locked\n"}, true},
		{"older outdated message", CommandError{ExitCode: 255, Stderr: "error: unable to compact stack: outdated reftable stack\n"}, true},
		{"newer outdated message", CommandError{ExitCode: 255, Stderr: "error: unable to compact stack: data concurrently modified\n"}, true},
		{"other failure", CommandError{ExitCode: 255, Stderr: "fatal: not a git repository\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reftableContention(&tc.err); got != tc.want {
				t.Fatalf("reftableContention = %v, want %v", got, tc.want)
			}
		})
	}
}
