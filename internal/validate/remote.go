package validate

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

// RemoteURL is a push target that passed RemoteTarget.
type RemoteURL struct {
	// URL is what git is given, and what is printed: it never has a password,
	// and https URLs never have a user either.
	URL string
	// Scheme is https, ssh, scp (user@host:path) or, in tests only, file.
	Scheme string
	// DroppedCredentials is true when the caller's URL carried a user or a
	// password that URL leaves out. A secret never travels on a command line.
	DroppedCredentials bool
}

const maxRemoteURL = 2048

var (
	// scp-style: an explicit user, a host that can't start with a dash, and a path.
	scpURL = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)@([A-Za-z0-9][A-Za-z0-9.-]*):([^:].*)$`)
	// Anything shaped like git's transport helpers: ext::, fd::, and the like.
	helperURL  = regexp.MustCompile(`^[A-Za-z0-9+.-]+::`)
	remoteUser = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	remoteHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$|^\[[0-9A-Fa-f:.]+\]$`)
)

// RemoteTarget accepts https://, ssh:// and scp-style user@host:path, and
// nothing else: not file://, local paths, http://, git://, transport helpers
// (ext::, fd::), a leading dash, or control characters. It runs before any
// process starts and never echoes the value, which may carry a secret.
// allowFile admits file:// URLs and exists for tests only.
func RemoteTarget(value string, allowFile bool) (RemoteURL, error) {
	switch {
	case value == "":
		return RemoteURL{}, badRemote("is empty")
	case len(value) > maxRemoteURL:
		return RemoteURL{}, badRemote("is longer than 2048 bytes")
	case strings.HasPrefix(value, "-"):
		return RemoteURL{}, badRemote("must not start with -")
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '\\' || r == unicode.ReplacementChar {
			return RemoteURL{}, badRemote("contains a space, control character or backslash")
		}
	}
	if helperURL.MatchString(value) {
		return RemoteURL{}, badRemote("uses a git transport helper (like ext:: or fd::), which is never allowed")
	}
	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "https://"):
		return parseRemote(value, "https", false)
	case strings.HasPrefix(lower, "ssh://"):
		return parseRemote(value, "ssh", false)
	case strings.HasPrefix(lower, "file://"):
		if allowFile {
			return parseRemote(value, "file", true)
		}
		return RemoteURL{}, badRemote("uses file://, which is never allowed")
	case strings.Contains(value, "://"):
		return RemoteURL{}, badRemote("uses a scheme other than https:// or ssh://")
	}
	if m := scpURL.FindStringSubmatch(value); m != nil {
		return RemoteURL{URL: value, Scheme: "scp"}, nil
	}
	return RemoteURL{}, badRemote("is not an https:// URL, an ssh:// URL or user@host:path (local paths are never allowed)")
}

func parseRemote(value, scheme string, file bool) (RemoteURL, error) {
	// A host that starts with a dash would be read by ssh as an option. Say so
	// before url.Parse, which may refuse such an authority for another reason
	// (an escape like %20) and would hide this one.
	if !file && authorityHostStartsWithDash(value[len(scheme)+len("://"):]) {
		return RemoteURL{}, badRemote("has no valid host")
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != scheme || u.Opaque != "" {
		return RemoteURL{}, badRemote("is not a valid " + scheme + ":// URL")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(value, "#") {
		return RemoteURL{}, badRemote("must not have a query or fragment")
	}
	if file {
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") || u.User != nil {
			return RemoteURL{}, badRemote("is not a valid file:///path URL")
		}
		return RemoteURL{URL: "file://" + u.EscapedPath(), Scheme: scheme}, nil
	}
	if host := u.Hostname(); !remoteHost.MatchString(host) {
		return RemoteURL{}, badRemote("has no valid host")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return RemoteURL{}, badRemote("has an invalid port")
		}
	}
	if u.Path == "" || u.Path == "/" {
		return RemoteURL{}, badRemote("has no repository path")
	}
	out := RemoteURL{Scheme: scheme}
	user := ""
	if u.User != nil {
		user = u.User.Username()
		if _, hasPassword := u.User.Password(); hasPassword || scheme == "https" {
			out.DroppedCredentials = true
		}
	}
	if scheme == "ssh" && user != "" {
		if !remoteUser.MatchString(user) {
			return RemoteURL{}, badRemote("has an invalid user")
		}
		u.User = url.User(user)
	} else {
		u.User = nil
	}
	out.URL = u.String()
	return out, nil
}

// authorityHostStartsWithDash reads the host out of what follows "scheme://"
// without parsing it: after the last @ of the authority, which ends at the
// first /, ? or #.
func authorityHostStartsWithDash(rest string) bool {
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	return strings.HasPrefix(rest, "-")
}

func badRemote(reason string) error {
	return &clierr.Error{
		Code: clierr.InvalidArgument, Message: "remote URL " + reason,
		Hints: []clierr.Hint{clierr.Say("Use https://host/path.git, ssh://git@host/path.git or git@host:path.git.")},
	}
}
