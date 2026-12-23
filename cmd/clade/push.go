package main

import (
	"context"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

func runPush(ctx context.Context, inv invocation) error {
	v := inv.flags
	if v.timeout <= 0 {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "--timeout must be a positive duration",
			Hints: []clierr.Hint{clierr.Say("Use --timeout 2m (the default), or a shorter or longer time.")}}
	}
	// The token, the ssh settings, the proxy variables and the certificate
	// authorities are the only parts of the caller's environment that reach git.
	network := map[string]string{}
	for _, name := range git.RemoteEnv {
		network[name] = inv.getenv(name)
	}
	result, err := inv.store.Push(ctx, inv.options, inv.args[0], engine.PushOptions{
		Branch: v.branch, As: v.as, Remote: v.remote, Timeout: v.timeout,
		Auth: git.RemoteAuth{Token: inv.getenv("CLADE_REMOTE_TOKEN"), SSHAuthSock: inv.getenv("SSH_AUTH_SOCK"), SSHCommand: inv.getenv("GIT_SSH_COMMAND"),
			Network: network},
	})
	if err != nil {
		return err
	}
	if result.CredentialsIgnored {
		inv.output.Note("credentials in the remote URL were ignored. For HTTPS set CLADE_REMOTE_TOKEN; for SSH load a key into ssh-agent.")
	}
	if inv.output.json {
		return inv.output.JSON(pushJSON{Schema: schemaVersion, Project: result.Project, Branch: result.Branch, Remote: result.Remote, As: result.As,
			Outcome: result.Outcome, Head: result.Head, PreviousRemoteHead: nullable(result.PreviousRemoteHead), CommitsSent: result.CommitsSent, Actor: result.Actor})
	}
	short := result.Head[:12]
	if result.Outcome == engine.PushUpToDate {
		inv.output.Result("already up to date: %s@%s (%s) is at %s %s\nactor: %s\n", result.Project, result.Branch, short, result.Remote, result.As, result.Actor)
		return nil
	}
	since := "first push"
	if !result.FirstPush {
		since = "since " + result.PreviousRemoteHead[:12]
	}
	inv.output.Result("pushed %s@%s (%s) to %s %s\nnew on remote: %d %s (%s)\nactor: %s\n", result.Project, result.Branch, short, result.Remote, result.As,
		result.CommitsSent, plural(result.CommitsSent, "commit", "commits"), since, result.Actor)
	return nil
}
