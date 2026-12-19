package engine

import (
	"context"
	"time"
)

// Seams for states that specs 21 and 22 create (roadmap spec 20 reads lineage;
// the commands that produce these states come later). updateInProgress is
// filled by spec 21; the others return "none" until spec 22 fills them in.
// forks and forks --missing ask them, so only these bodies change.

// UpdateProgress is an update merge in progress on a project's main branch.
type UpdateProgress struct {
	Since     time.Time
	Actor     string
	Conflicts int // conflicted files
}

// updateInProgress reports an update from the project's upstream in progress
// on its main branch. With rev set, only an update whose source contains rev
// counts (forks --missing); empty rev means any update (forks).
//
// It reads the merge state file (01 §6) of main without a lock, as every
// lineage read does: a state counts while its base is still main's head, so a
// leftover file of a finished or abandoned merge never shows as an update. A
// state file that can't be read is not reported here; verify says so.
func (s *Store) updateInProgress(ctx context.Context, project, rev string) (*UpdateProgress, error) {
	state, err := s.readMergeState(project, MainBranch)
	if err != nil || state == nil || !state.IsUpdate() {
		return nil, nil
	}
	head, err := s.Executor().ProjectHead(ctx, project)
	if err != nil {
		return nil, err
	}
	if state.Base != head {
		return nil, nil
	}
	if rev != "" {
		contained, err := s.Executor().IsAncestor(ctx, rev, state.FromCommit)
		if err != nil || !contained {
			return nil, err
		}
	}
	since, _ := time.Parse(time.RFC3339, state.StartedAt)
	return &UpdateProgress{Since: since, Actor: state.Actor.Kind + ":" + state.Actor.ID, Conflicts: len(state.Conflicts)}, nil
}

// updateBranch reports a branch of the project that has an update containing
// rev in progress or finished but not merged: what a rollout's
// --conflicts-to-branch leaves. It returns the branch name.
//
// FILLED BY SPEC 22: look for branches whose merge state or head has rev from
// the upstream, created by a rollout.
func (s *Store) updateBranch(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

// RolloutReason is why the latest rollout covering a commit left a project
// without it.
type RolloutReason struct {
	Code string // for example DIRTY_WORKSPACE
	At   time.Time
}

// rolloutReason returns the reason the latest rollout of the project's
// template that covers rev recorded for the project, or nil.
//
// FILLED BY SPEC 22: read the newest .store/rollouts/<template>/*.json whose
// commit contains rev, and find the project's result in it.
func (s *Store) rolloutReason(_ context.Context, _, _ string) (*RolloutReason, error) {
	return nil, nil
}
