package integration

// The forms of a server's address that `clade clone` is given.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cloneNoStore runs clade clone as on a machine with no store.
func cloneNoStore(t *testing.T, env []string, args ...string) result {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"clone"}, args...)...)
	cmd.Env = append(env, "CLADE_ROOT=")
	return collect(cmd)
}

func TestCloneNamesTheFormForAPlainURL(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "my work")
	for _, test := range []struct {
		url, command string
		args         []string
	}{
		{url: "https://clade.internal:8417/apps/site", command: "clade clone clade+https://clade.internal:8417/apps/site '" + dir + "'"},
		{url: "http://127.0.0.1:8417/apps/site/", command: "clade clone clade+http://127.0.0.1:8417/apps/site '" + dir + "'"},
		// Plain http is only for this machine, so the command asks for TLS.
		{url: "http://192.0.2.7:8417/apps/site", command: "clade clone clade+https://192.0.2.7:8417/apps/site '" + dir + "'"},
		{url: "https://clade.internal/apps/site", args: []string{"-b", "agent/fix"},
			command: "clade clone clade+https://clade.internal/apps/site '" + dir + "' -b agent/fix"},
		// A user name or password is never shown back.
		{url: "https://someuser:hunter2@clade.internal/apps/site", command: "clade clone clade+https://clade.internal/apps/site '" + dir + "'"},
		{url: "https://someuser:hun@ter2@clade.internal/apps/site", command: "clade clone clade+https://clade.internal/apps/site '" + dir + "'"},
		{url: "https://clade.internal/apps/site?token=hunter2", command: "clade clone clade+https://clade.internal/apps/site '" + dir + "'"},
		// Where it is unclear which part of the URL is secret, none of it is shown.
		{url: "https://someuser:12/hunter2@clade.internal/apps/site", command: "clade clone clade+https://<host>:<port>/<project> '" + dir + "'"},
		{url: "https://someuser:hunter2%zz@clade.internal/apps/site", command: "clade clone clade+https://<host>:<port>/<project> '" + dir + "'"},
		// Not a project of a clade server.
		{url: "https://github.com/Someone/Repo.git", command: "clade clone clade+https://<host>:<port>/<project> '" + dir + "'"},
	} {
		r := cloneNoStore(t, gitEnv(t), append([]string{test.url, dir}, test.args...)...)
		if r.code != 1 || r.stdout != "" {
			t.Errorf("%s: exit %d, stdout %q", test.url, r.code, r.stdout)
		}
		mustContain(t, r.stderr, "INVALID_ARGUMENT", test.command, "`git clone`")
		for _, secret := range []string{"someuser", "hunter2", "hun@", "ter2", "STORE_NOT_FOUND"} {
			if strings.Contains(r.stderr, secret) {
				t.Errorf("%s: %q is in:\n%s", test.url, secret, r.stderr)
			}
		}
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the folder was made")
	}
}

// `git remote -v` in a clone shows the clade:: form, so clone takes it too.
func TestCloneTakesTheFormGitShows(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	s := startServer(t, root)
	dir := filepath.Join(t.TempDir(), "work")
	address := "clade::http://" + s.addr + "/apps/site"
	r := cloneNoStore(t, s.clientEnv(t, tok), address, dir)
	if r.code != 0 {
		t.Fatalf("clone %s: exit %d\n%s", address, r.code, r.stderr)
	}
	mustContain(t, r.stdout, "origin "+address+"\n")

	// The same rules as for clade+http://.
	r = cloneNoStore(t, s.clientEnv(t, tok), "clade::http://192.0.2.7:8417/apps/site", filepath.Join(t.TempDir(), "x"))
	if r.code != 1 {
		t.Errorf("plain http to another host: exit %d\n%s", r.code, r.stderr)
	}
	mustContain(t, r.stderr, "INVALID_ARGUMENT", "plain http")
	r = cloneNoStore(t, gitEnv(t), "clade::https://clade.invalid/apps/site", filepath.Join(t.TempDir(), "y"))
	mustContain(t, r.stderr, "UNAUTHENTICATED", "CLADE_TOKEN")
}

// A password that is not escaped as a URL wants it must not show either.
func TestCloneNeverShowsAPasswordOfAServerURL(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"clade+https://someuser:hun@ter2%zz@clade.internal/apps/site",
		"clade::https://someuser:hun@ter2%zz@clade.internal/apps/site",
		"clade+https://someuser:12/hunter2@clade.internal/apps/site",
	} {
		r := cloneNoStore(t, gitEnv(t), url, filepath.Join(t.TempDir(), "x"))
		mustContain(t, r.stderr, "INVALID_")
		for _, secret := range []string{"someuser", "hun", "ter2"} {
			if strings.Contains(r.stderr, secret) {
				t.Errorf("%s: %q is in:\n%s", url, secret, r.stderr)
			}
		}
	}
}
