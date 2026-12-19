package main

import (
	"context"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

// emancipateJSON is the result of emancipate (roadmap spec 23). Outcome is
// emancipated or already; since, actor and reason are the emancipation's own,
// also when it was already there.
type emancipateJSON struct {
	Schema  int            `json:"schema"`
	Project string         `json:"project"`
	Outcome string         `json:"outcome"`
	Head    string         `json:"head"`
	Parent  forkParentJSON `json:"parent"`
	Reason  string         `json:"reason"`
	Since   string         `json:"since"`
	Actor   string         `json:"actor"`
	Notes   []string       `json:"notes,omitempty"`
}

// rejoinJSON is the result of rejoin. Outcome is rejoined or already; behind
// is how many commits of the parent the project lacks (capped like forks'),
// and absent when the parent's branch no longer exists.
type rejoinJSON struct {
	Schema       int            `json:"schema"`
	Project      string         `json:"project"`
	Outcome      string         `json:"outcome"`
	Head         string         `json:"head"`
	Parent       forkParentJSON `json:"parent"`
	Behind       *int           `json:"behind,omitempty"`
	BehindCapped bool           `json:"behind_capped,omitempty"`
	Notes        []string       `json:"notes,omitempty"`
}

func runEmancipate(ctx context.Context, inv invocation) error {
	project := inv.args[0]
	result, err := inv.store.Emancipate(ctx, inv.options, project, engine.EmancipateOptions{Reason: inv.flags.message, ExpectedHead: inv.flags.expectedHead})
	if err != nil {
		return err
	}
	e := result.Emancipation
	if inv.output.json {
		return inv.output.JSON(emancipateJSON{Schema: schemaVersion, Project: project, Outcome: result.Outcome, Head: result.Head,
			Parent: forkParentJSON{Project: result.Parent.Project, Branch: result.Parent.Branch}, Reason: e.Reason, Since: timeJSON(e.At), Actor: e.Actor, Notes: result.Notes})
	}
	if result.Outcome == engine.EmancipateAlready {
		inv.output.Result("already emancipated since %s by %s%s\n", dateOnly(e.At), e.Actor, quotedReason(e.Reason))
		return nil
	}
	inv.output.Result("emancipated %s from %s: new head %s\n", project, onTarget(result.Parent.Project, result.Parent.Branch), result.Head)
	inv.output.Result("reason: %s\n", oneLine(e.Reason))
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	inv.output.Hint("%s", clierr.Command("to follow it again: ", "rejoin", project).Text)
	return nil
}

func runRejoin(ctx context.Context, inv invocation) error {
	project := inv.args[0]
	result, err := inv.store.Rejoin(ctx, inv.options, project, engine.RejoinOptions{Message: inv.flags.message, ExpectedHead: inv.flags.expectedHead})
	if err != nil {
		return err
	}
	parent := onTarget(result.Parent.Project, result.Parent.Branch)
	if inv.output.json {
		out := rejoinJSON{Schema: schemaVersion, Project: project, Outcome: result.Outcome, Head: result.Head,
			Parent: forkParentJSON{Project: result.Parent.Project, Branch: result.Parent.Branch}, Notes: result.Notes}
		if result.Behind >= 0 {
			out.Behind, out.BehindCapped = cappedCount(result.Behind)
		}
		return inv.output.JSON(out)
	}
	if result.Outcome == engine.EmancipateAlready {
		inv.output.Result("already follows %s\n", parent)
		return nil
	}
	inv.output.Result("rejoined %s to %s: new head %s\n", project, parent, result.Head)
	switch {
	case result.Behind > 1000:
		inv.output.Result("behind: more than 1000 commits\n")
	case result.Behind > 0:
		inv.output.Result("behind: %d %s\n", result.Behind, plural(result.Behind, "commit", "commits"))
	case result.Behind == 0:
		inv.output.Result("behind: 0 commits, up to date\n")
	}
	for _, note := range result.Notes {
		inv.output.Note("%s", note)
	}
	if result.Behind > 0 {
		inv.output.Hint("%s", clierr.Command("catch up: ", "update", project).Text)
	}
	return nil
}
