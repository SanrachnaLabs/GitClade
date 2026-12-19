// Package engine owns command logic and the validated options passed by the CLI.
package engine

import (
	"regexp"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

type Actor struct {
	Kind string
	ID   string
}

func (a Actor) String() string {
	if a.Kind == "" && a.ID == "" {
		return ""
	}
	return a.Kind + ":" + a.ID
}

var identityID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// ParseActor accepts an absent actor; write commands must call RequireActor.
func ParseActor(value string) (Actor, error) {
	if value == "" {
		return Actor{}, nil
	}
	kind, id, found := strings.Cut(value, ":")
	if !found || (kind != "user" && kind != "agent" && kind != "system") || !identityID.MatchString(id) {
		return Actor{}, &clierr.Error{
			Code: clierr.InvalidArgument, Message: "actor must be kind:id with kind user, agent or system",
			Hints: []clierr.Hint{clierr.Say("Use --actor agent:builder-7; IDs contain 1–64 letters, digits, dots, underscores or hyphens.")},
		}
	}
	return Actor{Kind: kind, ID: id}, nil
}

func ValidateSession(value string) error {
	if value != "" && !identityID.MatchString(value) {
		return &clierr.Error{
			Code: clierr.InvalidArgument, Message: "session must contain 1–64 letters, digits, dots, underscores or hyphens",
		}
	}
	return nil
}

type Options struct {
	Root        string
	Actor       Actor
	Session     string
	LockTimeout time.Duration
	// Now optionally supplies the commit clock. Nil uses the wall clock.
	Now func() time.Time
	// RemoteTest substitutes pieces of push for tests. Only Go code can set it:
	// no flag or environment variable of the clade binary reaches it, so the
	// real binary never has it.
	RemoteTest *RemoteTestHooks
}

// RequireActor is shared by all commands that record an actor on a write.
func (o Options) RequireActor() error {
	if o.Actor.String() == "" {
		return &clierr.Error{
			Code: clierr.ActorRequired, Message: "an actor is required for this write",
			Hints: []clierr.Hint{clierr.Say("export CLADE_ACTOR=agent:<your-id>, or pass --actor agent:<your-id>.")},
		}
	}
	_, err := ParseActor(o.Actor.String())
	return err
}
