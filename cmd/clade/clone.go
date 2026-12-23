package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/remotehelper"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

func runClone(ctx context.Context, inv invocation) error {
	v := inv.flags
	dir := inv.helperDir
	if dir == "" {
		dir = binaryDir()
	}
	var result engine.CloneResult
	var err error
	if serveproto.IsServerURL(inv.args[0]) {
		return notACladeAddress(inv.args[0], inv.args[1], v.branch)
	}
	if serveproto.IsUserURL(inv.args[0]) {
		// A project of a server (spec 31): no store here, the server has it.
		result, err = remotehelper.CloneRemote(ctx, remotehelper.CloneOptions{
			URL: inv.args[0], Dir: inv.args[1], Branch: v.branch, Actor: inv.options.Actor, HelperDir: dir, Getenv: inv.getenv})
	} else {
		result, err = inv.store.Clone(ctx, inv.options, inv.args[0], inv.args[1], engine.CloneOptions{Branch: v.branch, HelperDir: dir})
	}
	if err != nil {
		return err
	}
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	if inv.output.json {
		return inv.output.JSON(cloneJSON{Schema: schemaVersion, Project: result.Project, Dir: result.Dir, Branch: result.Branch,
			Origin: result.Origin, Upstream: result.Upstream, Actor: result.Actor})
	}
	inv.output.Result("cloned %s@%s into %s\n", result.Project, result.Branch, result.Dir)
	inv.output.Result("origin %s\n", result.Origin)
	if result.Upstream != "" {
		inv.output.Result("upstream %s\n", result.Upstream)
	}
	if result.Actor == "" {
		inv.output.Note("no actor given: to push from %s, set CLADE_ACTOR=agent:<your-id>, which records who pushed", result.Dir)
	}
	return nil
}

// notACladeAddress answers clade clone of a bare http(s):// URL: it may be a
// clade serve written without its clade+ prefix, or a plain git repository.
func notACladeAddress(raw, dir, branch string) error {
	e := &clierr.Error{Code: clierr.InvalidArgument,
		Message: "clade clone takes the address of a clade serve as clade+https://…, not https:// or http://"}
	scheme, host, project := showable(raw)
	// Plain http is only for this machine; anywhere else it takes TLS.
	if u, err := url.Parse(scheme + host); err != nil || !serveproto.IsLoopbackHost(u.Hostname()) {
		scheme = "https://"
	}
	var more []string
	if branch != "main" {
		more = []string{"-b", branch}
	}
	const label = "for a project of a clade serve: "
	if host == "" {
		// Placeholders make no command a program could run.
		line := "clade clone clade+" + scheme + "<host>:<port>/<project> " + clierr.CommandLine(append([]string{dir}, more...)...)
		e.Hints = append(e.Hints, clierr.Say(label+line))
	} else {
		e.Hints = append(e.Hints, clierr.Command(label, append([]string{"clone", "clade+" + scheme + host + "/" + project, dir}, more...)...))
	}
	e.Hints = append(e.Hints, clierr.Say("A plain git repository is cloned with `git clone`."))
	return e
}

// showable is what of a URL may be printed: its scheme, and its host and
// project, never a user name, password or query. host is "" when the URL names
// no project of a clade serve, or when it is unclear which part of it is secret
// (an "@" that isn't read as the end of a user name, as with an unescaped slash
// in a password).
func showable(raw string) (scheme, host, project string) {
	scheme = "https://"
	if strings.HasPrefix(raw, "http://") {
		scheme = "http://"
	}
	u, err := url.Parse(raw)
	if err != nil || (u.User == nil && strings.Contains(raw, "@")) {
		return scheme, "", ""
	}
	project = strings.Trim(u.Path, "/")
	if u.Host == "" || validate.ProjectID(project) != nil {
		return scheme, "", ""
	}
	return scheme, u.Host, project
}

// binaryDir is the folder of the running clade, where git-remote-clade sits.
// When clade was started through a link, the folder of the link is tried before
// the folder of what it links to. On Linux only the second is known.
func binaryDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	for _, candidate := range []string{exe, evalLink(exe)} {
		if candidate == "" {
			continue
		}
		dir := filepath.Dir(candidate)
		if _, err := os.Stat(filepath.Join(dir, engine.HelperName)); err == nil {
			return dir
		}
	}
	return ""
}

func evalLink(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return resolved
}
