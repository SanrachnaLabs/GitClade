package engine

import (
	"context"
	"time"
)

// Seams for states that specs 21 and 22 create (roadmap spec 20 reads lineage
// today; the commands that produce these states come later). Each returns
// "none" until its spec fills it in. forks and forks --missing already ask
// them, so only these bodies change then.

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
// FILLED BY SPEC 21: read the merge state file (01 §6), whose `op` is
// "update", and for rev check `merge-base --is-ancestor <rev> <source commit>`.
func (s *Store) updateInProgress(_ context.Context, _, _ string) (*UpdateProgress, error) {
	return nil, nil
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
