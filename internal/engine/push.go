package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// DefaultPushTimeout bounds a whole push: the ls-remote and the push together.
const DefaultPushTimeout = 2 * time.Minute

// RemoteTestHooks lets tests serve a push from a local bare repository, watch
// the git commands, and move the remote between the steps of a push. It is
// reachable only through Options.RemoteTest, which nothing in the clade
// binary sets.
type RemoteTestHooks struct {
	git.RemoteHooks
	// AfterListRemote runs between the ls-remote and the push.
	AfterListRemote func()
}

type PushOptions struct {
	Branch string
	// As is the branch name on the remote; it defaults to Branch.
	As string
	// Remote is the URL to push to.
	Remote string
	// Timeout bounds the whole push; zero means DefaultPushTimeout.
	Timeout time.Duration
	// Auth is what push takes from the caller's environment.
	Auth git.RemoteAuth
}

const (
	PushUpToDate = "up_to_date"
	PushPushed   = "pushed"
)

type PushResult struct {
	Project, Branch, As, Outcome string
	// Remote is the URL as shown: without a password, and for https without a user.
	Remote string
	Actor  string
	// Head is the pushed commit; PreviousRemoteHead is where the remote branch
	// was ("" for a first push).
	Head, PreviousRemoteHead string
	// CommitsSent counts the commits that were new to the remote, from the
	// store's own history.
	CommitsSent int
	FirstPush   bool
	// CredentialsIgnored is true when the URL carried a user or password that
	// was left out of what git was given.
	CredentialsIgnored bool
}

// Push copies the committed head of one branch to refs/heads/<As> of an outside
// git repository, fast-forward only. It takes no lock and changes nothing in
// the store: it reads committed objects, and an actor is required because it
// writes to the outside world.
func (s *Store) Push(ctx context.Context, opts Options, project string, in PushOptions) (PushResult, error) {
	hooks := opts.RemoteTest
	if err := opts.RequireActor(); err != nil {
		return PushResult{}, err
	}
	// Everything a caller can get wrong is checked before git runs at all.
	if err := validate.ProjectID(project); err != nil {
		return PushResult{}, err
	}
	branch, err := selectBranch(in.Branch)
	if err != nil {
		return PushResult{}, err
	}
	as := in.As
	if as == "" {
		as = branch
	} else if err := validate.RemoteBranchName(as); err != nil {
		return PushResult{}, err
	}
	allowFile := hooks != nil && hooks.AllowFile
	target, err := validate.RemoteTarget(in.Remote, allowFile)
	if err != nil {
		return PushResult{}, err
	}
	timeout := in.Timeout
	if timeout == 0 {
		timeout = DefaultPushTimeout
	}
	if timeout < 0 {
		return PushResult{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "--timeout must be a positive duration",
			Hints: []clierr.Hint{clierr.Say("Use --timeout 2m (the default), or a shorter or longer time.")}}
	}
	auth := in.Auth
	if err := checkRemoteAuth(auth); err != nil {
		return PushResult{}, err
	}
	if target.Scheme != "https" {
		// The token is for HTTPS only; it must not leave on any other transport.
		auth.Token = ""
	}

	head, err := s.Executor().BranchHead(ctx, project, branch)
	if err != nil {
		return PushResult{}, err
	}
	var remoteHooks *git.RemoteHooks
	if hooks != nil {
		remoteHooks = &hooks.RemoteHooks
	}
	runner := git.NewRemote(git.Config{Root: s.Root, GitDir: s.GitDir}, auth, remoteHooks)
	ctx, cancel := git.WithRemoteTimeout(ctx, timeout)
	defer cancel()

	result := PushResult{Project: project, Branch: branch, As: as, Remote: target.URL, Actor: opts.Actor.String(),
		Head: head, CredentialsIgnored: target.DroppedCredentials}
	remoteHead, err := runner.ListRemoteBranch(ctx, target.URL, as)
	if err != nil {
		return PushResult{}, git.RemoteFailure(err)
	}
	if hooks != nil && hooks.AfterListRemote != nil {
		hooks.AfterListRemote()
	}
	result.PreviousRemoteHead = remoteHead
	result.FirstPush = remoteHead == ""
	if remoteHead == head {
		result.Outcome = PushUpToDate
		return result, nil
	}

	executor := s.Executor()
	base := ""
	if remoteHead != "" {
		// The remote's head must be in this branch's history, or the push would
		// drop its commits. A commit that is not may still belong to the project
		// (an unmerged branch); one that is not reachable from the project's
		// own branches is "never seen", whatever else the shared store holds.
		exists, err := executor.HasCommit(ctx, remoteHead)
		if err != nil {
			return PushResult{}, err
		}
		ancestor := false
		if exists {
			if ancestor, err = executor.IsAncestor(ctx, remoteHead, head); err != nil {
				return PushResult{}, err
			}
		}
		if !ancestor {
			known := false
			heads, err := s.heads(ctx, project, head)
			if err != nil {
				return PushResult{}, err
			}
			if known, err = executor.ReachableInProject(ctx, heads, remoteHead); err != nil {
				return PushResult{}, err
			}
			return PushResult{}, rejectedByHistory(project, as, target.URL, remoteHead, head, known)
		}
		base = remoteHead
	}
	if result.CommitsSent, err = executor.CountSince(ctx, head, base); err != nil {
		return PushResult{}, err
	}
	if err := runner.PushHead(ctx, target.URL, head, as, remoteHead); err != nil {
		return PushResult{}, git.RemoteFailure(err)
	}
	result.Outcome = PushPushed
	return result, nil
}

// rejectedByHistory is REMOTE_REJECTED found by comparing heads, before any
// push is attempted.
func rejectedByHistory(project, as, url, remoteHead, head string, known bool) error {
	hint := git.RejectedHint
	if !known {
		hint = "The remote has work the project has never seen (its " + as + " is at " + remoteHead[:12] + "). Push to a new branch with --as <name>, or bring that work into the project first."
	}
	return &clierr.Error{
		Code: clierr.RemoteRejected, Message: "the remote branch " + as + " has commits that " + project + " doesn't",
		Details: []string{fmt.Sprintf("remote %s is at %s; this branch is at %s", as, remoteHead, head)},
		Data:    map[string]any{"remote_head": remoteHead, "head": head, "known_in_project": known},
		Hints: []clierr.Hint{
			clierr.Say(hint),
			clierr.Command("to push to a new branch: ", "push", project, "--remote", url, "--as", "<name>"),
		},
	}
}

// checkRemoteAuth refuses a token or ssh setting git couldn't carry safely.
// It never repeats the value.
func checkRemoteAuth(auth git.RemoteAuth) error {
	for _, value := range []string{auth.Token, auth.SSHAuthSock, auth.SSHCommand} {
		if strings.ContainsAny(value, "\x00\r\n") {
			return &clierr.Error{Code: clierr.InvalidArgument, Message: "CLADE_REMOTE_TOKEN, SSH_AUTH_SOCK and GIT_SSH_COMMAND must not contain line breaks or NUL"}
		}
	}
	return nil
}
