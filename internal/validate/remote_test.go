package validate

import (
	"fmt"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func TestRemoteTargetAccepts(t *testing.T) {
	for _, test := range []struct {
		in, url, scheme string
		dropped         bool
	}{
		{"https://github.com/acme/sales-dash.git", "https://github.com/acme/sales-dash.git", "https", false},
		{"HTTPS://github.com/acme/x", "https://github.com/acme/x", "https", false},
		{"https://x-access-token:s3cret@github.com/acme/x.git", "https://github.com/acme/x.git", "https", true},
		{"https://bob@git.example.com:8443/a/b", "https://git.example.com:8443/a/b", "https", true},
		{"ssh://git@git.example.com/acme/x.git", "ssh://git@git.example.com/acme/x.git", "ssh", false},
		{"ssh://git:hunter2@git.example.com:2222/acme/x.git", "ssh://git@git.example.com:2222/acme/x.git", "ssh", true},
		{"ssh://git.example.com/acme/x.git", "ssh://git.example.com/acme/x.git", "ssh", false},
		{"git@github.com:acme/sales-dash.git", "git@github.com:acme/sales-dash.git", "scp", false},
		{"deploy@10.0.0.5:/srv/git/x.git", "deploy@10.0.0.5:/srv/git/x.git", "scp", false},
	} {
		got, err := RemoteTarget(test.in, false)
		if err != nil || got.URL != test.url || got.Scheme != test.scheme || got.DroppedCredentials != test.dropped {
			t.Errorf("RemoteTarget(%q) = %+v, %v; want %q %s dropped=%v", test.in, got, err, test.url, test.scheme, test.dropped)
		}
		if strings.Contains(got.URL, "s3cret") || strings.Contains(got.URL, "hunter2") {
			t.Errorf("password survived in %q", got.URL)
		}
	}
}

func TestRemoteTargetRejects(t *testing.T) {
	for _, in := range []string{
		"", "file:///tmp/x.git", "FILE:///tmp/x.git", "file://localhost/tmp/x", "/tmp/x.git", "./x.git", "../x", "~/x.git", "x.git",
		"ext::sh -c touch /tmp/pwned", "ext::sh", "fd::3", "foo::bar", "http://github.com/acme/x", "git://github.com/acme/x",
		"ftp://example.com/x", "-oProxyCommand=touch /tmp/p", "-o", "--upload-pack=x", "ssh://-oProxyCommand=x@host/p",
		"ssh://git@-oProxyCommand=x/p", "git@-oProxyCommand=x:path", "-git@host:path", "ssh://-x@host/path",
		"https://github.com/a/b\n", "https://github.com/a/b\x00", "https://github.com/a b", "https://github.com/a\tb", "git@host:path\r",
		"https://", "https:///x", "https://host", "https://host/", "ssh://host", "https://host/p?x=1", "https://host/p#f",
		"user@host", "host:path", "c:\\repo", "https://host\\@evil/p", "git@host::x", "https://[::1/x", "ssh://host:99999/p",
		"git@host:", "@host:path", "git@:path", strings.Repeat("a", 2049),
	} {
		_, err := RemoteTarget(in, false)
		var e *clierr.Error
		if err == nil || !asError(err, &e) || e.Code != clierr.InvalidArgument {
			t.Errorf("RemoteTarget(%q) = %v; want INVALID_ARGUMENT", in, err)
			continue
		}
	}
}

func TestRemoteTargetSaysWhatIsWrongWithAURL(t *testing.T) {
	const (
		notValid = "remote URL is not a valid %s:// URL"
		query    = "remote URL must not have a query or fragment"
		host     = "remote URL has no valid host"
	)
	for _, test := range []struct{ in, message string }{
		// The host starts with a dash: ssh would read it as an option.
		{"ssh://-oProxyCommand=touch%20pwn/x", host},
		{"ssh://-oProxyCommand=touch/x", host},
		{"ssh://git@-oProxyCommand=x/p", host},
		{"https://-evil.example.com/p", host},
		{"ssh://git@host%20x/p", fmt.Sprintf(notValid, "ssh")},
		{"https://host/p%zz", fmt.Sprintf(notValid, "https")},
		{"https://[::1/x", fmt.Sprintf(notValid, "https")},
		{"https://host/p?x=1", query},
		{"https://host/p?", query},
		{"https://host/p#frag", query},
		{"https://host/p#", query},
		{"ssh://git@host/p.git?x", query},
		{"ssh://host:99999/p", "remote URL has an invalid port"},
		{"ssh://host", "remote URL has no repository path"},
		{"ssh://-x@host/path", "remote URL has an invalid user"},
	} {
		_, err := RemoteTarget(test.in, false)
		if err == nil {
			t.Errorf("RemoteTarget(%q) accepted", test.in)
			continue
		}
		if got := clierr.From(err).Message; got != test.message {
			t.Errorf("RemoteTarget(%q) message = %q; want %q", test.in, got, test.message)
		}
	}
}

func TestRemoteTargetErrorsNeverEchoSecrets(t *testing.T) {
	for _, in := range []string{"http://user:s3cret@host/x", "ftp://user:s3cret@host/x", "ssh://user:s3cret@host", "https://user:s3cret@host\n/x", "ext::sh -c s3cret"} {
		_, err := RemoteTarget(in, false)
		if err == nil {
			t.Fatalf("%q accepted", in)
		}
		e := clierr.From(err)
		if strings.Contains(e.Message+strings.Join(e.HintTexts(), "")+strings.Join(e.Details, ""), "s3cret") {
			t.Errorf("error for %q echoes the secret: %+v", in, e)
		}
	}
}

func TestRemoteTargetFileOnlyForTests(t *testing.T) {
	got, err := RemoteTarget("file:///tmp/remote.git", true)
	if err != nil || got.URL != "file:///tmp/remote.git" || got.Scheme != "file" {
		t.Fatalf("file with allowFile = %+v, %v", got, err)
	}
	for _, in := range []string{"file://host/tmp/x", "/tmp/x", "ext::sh", "file://user@/tmp/x"} {
		if _, err := RemoteTarget(in, true); err == nil {
			t.Errorf("RemoteTarget(%q, true) accepted", in)
		}
	}
	if _, err := RemoteTarget("file:///tmp/remote.git", false); err == nil {
		t.Fatal("file:// accepted without the test switch")
	}
}

func asError(err error, target **clierr.Error) bool {
	e := clierr.From(err)
	*target = e
	return e.Code != clierr.Internal
}
