package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/remotehelper"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

func runClone(ctx context.Context, inv invocation) error {
	v := inv.flags
	dir := inv.helperDir
	if dir == "" {
		dir = binaryDir()
	}
	var result engine.CloneResult
	var err error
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

// binaryDir is the folder of the running clade, where git-remote-clade sits.
// The folder of the link is tried before the folder of what it links to.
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
