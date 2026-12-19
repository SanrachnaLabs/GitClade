package remotehelper

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// CloneOptions are the settings of a clone of a server's project.
type CloneOptions struct {
	// URL is what the user gave: clade+https://host:port/<project>.
	URL, Dir, Branch string
	// Actor is who the clone's commits are made as; without one, the actor of
	// the token is used (the server says it with the listing).
	Actor engine.Actor
	// HelperDir is where git-remote-clade is, as for a local clone.
	HelperDir string
	Getenv    func(string) string
}

// passEnv are the settings of the caller's environment that the git processes
// of a clone hand to git-remote-clade: the token, a private CA, and the
// proxy and certificate settings Go's HTTP client reads.
var passEnv = []string{serveproto.EnvToken, serveproto.EnvCAFile,
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// CloneRemote makes dir a git clone of a project of a server. Like a local
// clone it sets origin and, for a fork, a read-only upstream; unlike it, it has
// no alternates, so the first fetch downloads the project's history. The token
// is read from CLADE_TOKEN by the helper, and is never written to the clone.
func CloneRemote(ctx context.Context, in CloneOptions) (result engine.CloneResult, err error) {
	target, err := serveproto.Parse(strings.TrimPrefix(in.URL, "clade+"))
	if err != nil {
		return engine.CloneResult{}, err
	}
	project := target.Project
	if err := validate.ProjectID(project); err != nil {
		return engine.CloneResult{}, err
	}
	branch, err := engine.SelectBranch(in.Branch)
	if err != nil {
		return engine.CloneResult{}, err
	}
	if in.Dir == "" {
		return engine.CloneResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "clone needs a target folder"}
	}
	dir, err := filepath.Abs(in.Dir)
	if err != nil {
		return engine.CloneResult{}, &clierr.Error{Code: clierr.Internal, Message: "could not resolve " + in.Dir, Cause: err}
	}
	existed, err := engine.CheckCloneTarget(dir)
	if err != nil {
		return engine.CloneResult{}, err
	}
	client, err := NewClient(target, in.Getenv)
	if err != nil {
		return engine.CloneResult{}, err
	}
	refs, err := client.Refs(ctx, project, false)
	if err != nil {
		return engine.CloneResult{}, err
	}
	found := false
	for _, b := range refs.Branches {
		found = found || b.Name == branch
	}
	if !found {
		return engine.CloneResult{}, &clierr.Error{Code: clierr.BranchNotFound, Message: "branch " + branch + " of project " + project + " does not exist"}
	}
	helperDir, err := engine.FindHelper(in.HelperDir)
	if err != nil {
		return engine.CloneResult{}, err
	}
	actor := in.Actor
	if actor.String() == "" && refs.Actor != "" {
		actor, _ = engine.ParseActor(refs.Actor)
	}
	origin := engine.RemoteScheme + target.Base + "/" + project
	result = engine.CloneResult{Project: project, Dir: dir, Branch: branch, Origin: origin, Actor: actor.String()}
	if refs.Upstream != nil {
		result.Upstream = engine.RemoteScheme + target.Base + "/" + refs.Upstream.Project
	}

	created := !existed
	defer func() {
		if err != nil {
			engine.RemoveFailedClone(dir, created)
		}
	}()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return engine.CloneResult{}, &clierr.Error{Code: clierr.Internal, Message: "could not create " + dir, Cause: err}
	}
	var env []string
	for _, name := range passEnv {
		if value := in.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	plain := git.New(git.Config{})
	if _, err := plain.Run(ctx, []string{"init", "-q", "--initial-branch=" + branch, "--", dir}, git.RunOptions{}); err != nil {
		return engine.CloneResult{}, git.Failure(err)
	}
	repo := git.New(git.Config{GitDir: filepath.Join(dir, ".git"), WorkTree: dir, PathPrefix: helperDir, Env: env})
	settings := [][2]string{
		{"remote.origin.url", origin},
		{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
	}
	if refs.Upstream != nil {
		settings = append(settings,
			[2]string{"remote.upstream.url", result.Upstream},
			[2]string{"remote.upstream.fetch", "+refs/heads/" + refs.Upstream.Branch + ":refs/remotes/upstream/" + refs.Upstream.Branch})
	}
	settings = append(settings, [2]string{engine.ConfigProject, project})
	if actor.String() != "" {
		settings = append(settings, [2]string{"user.name", actor.String()}, [2]string{"user.email", actor.ID + "@" + actor.Kind + ".clade.invalid"})
	}
	for _, setting := range settings {
		if _, err := repo.Run(ctx, []string{"config", "--local", setting[0], setting[1]}, git.RunOptions{}); err != nil {
			return engine.CloneResult{}, git.Failure(err)
		}
	}
	remotes := []string{"origin"}
	if refs.Upstream != nil {
		remotes = append(remotes, "upstream")
	}
	for _, remote := range remotes {
		if _, err := repo.Run(ctx, []string{"fetch", "-q", remote}, git.RunOptions{}); err != nil {
			return engine.CloneResult{}, engine.CloneFetchFailure(err)
		}
	}
	if _, err := repo.Run(ctx, []string{"checkout", "-q", "-B", branch, "--track", "origin/" + branch}, git.RunOptions{}); err != nil {
		return engine.CloneResult{}, git.Failure(err)
	}
	return result, nil
}
