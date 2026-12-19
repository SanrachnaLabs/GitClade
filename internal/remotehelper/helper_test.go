package remotehelper

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func serve(t *testing.T, input string, args ...string) (int, string, string) {
	t.Helper()
	var out, errs bytes.Buffer
	code := Run(context.Background(), args, Env{In: strings.NewReader(input), Out: &out, Err: &errs, Getenv: func(string) string { return "" }})
	return code, out.String(), errs.String()
}

func TestCapabilitiesAndOptions(t *testing.T) {
	code, out, errs := serve(t, "capabilities\noption verbosity 2\noption progress false\noption followtags true\noption dry-run true\noption depth 1\n\n", "origin", "clade::apps/x")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	want := "fetch\npush\noption\n\nok\nok\nunsupported\nok\nunsupported\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}

func TestUnknownCommandAndUsage(t *testing.T) {
	if code, _, errs := serve(t, "import refs/heads/main\n", "origin", "clade::apps/x"); code == 0 || !strings.Contains(errs, "unknown remote-helper command") {
		t.Errorf("unknown command: %d, %q", code, errs)
	}
	if code, _, _ := serve(t, "", "origin"); code != 2 {
		t.Errorf("one argument: exit %d", code)
	}
}

func TestListWithoutRootFails(t *testing.T) {
	code, out, errs := serve(t, "list\n", "origin", "clade::apps/x")
	if code == 0 || out != "" || !strings.Contains(errs, "STORE_NOT_FOUND") {
		t.Errorf("list without a root: %d, %q, %q", code, out, errs)
	}
}
