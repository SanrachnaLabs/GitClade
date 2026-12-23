package git

import (
	"context"
	"errors"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// RefDeletion moves one branch head to its deleted ref: the deleted ref is
// created at Tombstone and Ref is deleted, checked against Head.
type RefDeletion struct {
	Ref, Deleted, Tombstone, Head string
}

// DeleteProjectRefs atomically preserves the tombstone and removes main with
// an expected old value. All arguments are validated IDs or derived refs.
func (e *Executor) DeleteProjectRefs(ctx context.Context, main, deleted, tombstone, head, actor string) error {
	return e.DeleteRefs(ctx, []RefDeletion{{Ref: main, Deleted: deleted, Tombstone: tombstone, Head: head}}, actor)
}

// DeleteRefs applies every deletion in one ref transaction: all or nothing.
func (e *Executor) DeleteRefs(ctx context.Context, deletions []RefDeletion, actor string) error {
	var input strings.Builder
	var changes []refChange
	for _, d := range deletions {
		input.WriteString("create " + d.Deleted + "\x00" + d.Tombstone + "\x00delete " + d.Ref + "\x00" + d.Head + "\x00")
		changes = append(changes, refChange{Ref: d.Deleted, New: d.Tombstone}, refChange{Ref: d.Ref, Old: d.Head})
	}
	current, err := e.writeRefs(ctx, []string{"update-ref", "-m", "clade delete " + actor, "--stdin", "-z"}, input.String(), changes)
	if err == nil {
		return nil
	}
	for _, d := range deletions {
		if current != nil && current[d.Ref] != d.Head {
			return &clierr.Error{Code: clierr.HeadMoved, Message: "branch head moved during delete", Retryable: true,
				Hints: []clierr.Hint{clierr.Say("Review the current head with clade info, then retry.")}, Cause: err}
		}
	}
	return Failure(err)
}

// DeletedRef is one soft-deleted branch head:
// refs/clade/deleted/<project>/_b/<branch>/<unixNano>. Author is the
// tombstone's author name, which is the deleting actor (01 §5).
type DeletedRef struct {
	Ref, Project, Branch, Stamp, Commit, Author string
}

const deletedRefPrefix = "refs/clade/deleted/"

// DeletedRefs lists deleted refs under prefix, which must start with
// refs/clade/deleted/. A ref that doesn't parse as a clade deleted ref (for
// example one an operator added by hand) is skipped, not an error.
func (e *Executor) DeletedRefs(ctx context.Context, prefix string) ([]DeletedRef, error) {
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname)%00%(objectname)%00%(authorname)", prefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var refs []DeletedRef
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		fields := strings.Split(line, "\x00")
		if len(fields) != 3 {
			continue
		}
		project, branch, stamp, err := parseDeletedRef(fields[0])
		if err != nil {
			continue
		}
		refs = append(refs, DeletedRef{Ref: fields[0], Project: project, Branch: branch, Stamp: stamp, Commit: fields[1], Author: fields[2]})
	}
	return refs, nil
}

// parseDeletedRef reads refs/clade/deleted/<project>/_b/<branch>/<unixNano>.
func parseDeletedRef(ref string) (project, branch, stamp string, err error) {
	project, rest, found := strings.Cut(strings.TrimPrefix(ref, deletedRefPrefix), "/_b/")
	slash := strings.LastIndex(rest, "/")
	if !found || slash < 0 || !isStamp(rest[slash+1:]) {
		return "", "", "", errNotDeletedRef
	}
	branch, stamp = rest[:slash], rest[slash+1:]
	if err := validate.ProjectID(project); err != nil {
		return "", "", "", err
	}
	return project, branch, stamp, validate.BranchName(branch)
}

var errNotDeletedRef = errors.New("it isn't <project>/_b/<branch>/<unixNano>")

func isStamp(value string) bool {
	if value == "" || len(value) > 19 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// RefRestore brings one branch back: Ref is created at Head and the deleted
// ref, checked against Tombstone, is removed.
type RefRestore struct {
	Ref, Head, Deleted, Tombstone string
}

// RestoreRefs applies every restore in one ref transaction: all or nothing.
func (e *Executor) RestoreRefs(ctx context.Context, restores []RefRestore, actor string) error {
	var input strings.Builder
	var changes []refChange
	for _, r := range restores {
		input.WriteString("create " + r.Ref + "\x00" + r.Head + "\x00delete " + r.Deleted + "\x00" + r.Tombstone + "\x00")
		changes = append(changes, refChange{Ref: r.Ref, New: r.Head}, refChange{Ref: r.Deleted, Old: r.Tombstone})
	}
	_, err := e.writeRefs(ctx, []string{"update-ref", "-m", "clade undelete " + actor, "--stdin", "-z"}, input.String(), changes)
	return Failure(err)
}
