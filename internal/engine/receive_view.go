package engine

import (
	"context"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// What a clade:: remote shows git (spec 30): the branches of one project, or,
// for the upstream remote of a fork, the one branch it follows.

// RemoteRef is a branch as git sees it.
type RemoteRef struct {
	Name string
	SHA  string
}

// RemoteView is the answer to a remote helper's `list`.
type RemoteView struct {
	// Project owns the refs; Branches are its live branches, main first.
	Project  string
	Branches []RemoteRef
	// ReadOnly is set when pushes to this remote are refused: the upstream
	// of a fork, or a project that isn't the clone's own.
	ReadOnly bool
	// Head is the branch git's HEAD of this remote points to ("" for none).
	Head string
}

// RemoteView lists what the URL names. cloneProject is the project the
// repository was cloned from (its clade.project); it alone can be pushed to,
// and its parent is shown read-only, as the one branch it follows. Without a
// clone project (ls-remote outside a clone), any project is shown read-only.
func (s *Store) RemoteView(ctx context.Context, project, cloneProject string) (RemoteView, error) {
	if err := validate.ProjectID(project); err != nil {
		return RemoteView{}, err
	}
	view := RemoteView{Project: project}
	if cloneProject != "" && project != cloneProject {
		upstream, _, err := s.followedUpstream(ctx, cloneProject)
		if err != nil {
			return RemoteView{}, err
		}
		if upstream == nil || upstream.Project != project {
			return RemoteView{}, &clierr.Error{Code: clierr.ProjectNotFound, Message: "project " + project + " isn't available from this clone, which belongs to " + cloneProject,
				Data:  map[string]any{"project": project},
				Hints: []clierr.Hint{clierr.Say("A clone can reach its own project, and the upstream it follows.")}}
		}
		head, err := s.Executor().BranchHead(ctx, upstream.Project, upstream.Branch)
		if err != nil {
			return RemoteView{}, err
		}
		view.ReadOnly = true
		view.Branches = []RemoteRef{{Name: upstream.Branch, SHA: head}}
		view.Head = upstream.Branch
		return view, nil
	}
	refs, err := s.Executor().ProjectBranches(ctx, project)
	if err != nil {
		return RemoteView{}, err
	}
	for _, ref := range refs {
		view.Branches = append(view.Branches, RemoteRef{Name: ref.Name, SHA: ref.Head})
	}
	view.ReadOnly = cloneProject == ""
	view.Head = MainBranch
	return view, nil
}

// CheckFetch makes sure every commit git asks for is in the history of what
// the view listed: a fetch copies nothing, the objects are already shared, so
// this is only the promise that nothing else is handed out (01 §4).
func (s *Store) CheckFetch(ctx context.Context, view RemoteView, shas []string) error {
	refs := make([]string, len(view.Branches))
	for i, ref := range view.Branches {
		refs[i] = s.BranchRef(view.Project, ref.Name)
	}
	for _, sha := range shas {
		ok, err := s.Executor().HasCommit(ctx, sha)
		if err != nil {
			return err
		}
		if ok {
			have, err := s.Executor().RefsContaining(ctx, sha, refs)
			if err != nil {
				return err
			}
			ok = len(have) > 0
		}
		if !ok {
			return &clierr.Error{Code: clierr.InvalidArgument, Message: "commit " + sha + " isn't in the history of project " + view.Project,
				Data: map[string]any{"commit": sha}}
		}
	}
	return nil
}
