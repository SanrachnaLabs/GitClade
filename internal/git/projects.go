package git

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type ProjectRef struct {
	Project  string
	Head     string
	Updated  time.Time
	Branches int
}

// BranchRef is one live branch of a project.
type BranchRef struct {
	Name    string
	Head    string
	Updated time.Time
}

const refFormat = "--format=%(refname)%00%(objectname)%00%(committerdate:iso-strict)"

type headRecord struct {
	project, branch, head string
	updated               time.Time
}

const headRefPrefix = "refs/heads/projects/"

// parseHeadRef splits a ref under refs/heads/projects/ at its first /_b/: _b
// can't occur in a project ID, so that is unambiguous. It fails for a name
// that only plain git can have given.
func parseHeadRef(ref string) (project, branch string, err error) {
	project, branch, found := strings.Cut(strings.TrimPrefix(ref, headRefPrefix), "/_b/")
	if !found {
		return "", "", errNoBranchPart
	}
	if err := validate.ProjectID(project); err != nil {
		return "", "", err
	}
	return project, branch, validate.BranchName(branch)
}

var errNoBranchPart = errors.New("it has no /_b/ between a project and a branch")

// BadRef is a ref among clade's own whose name clade can't read.
type BadRef struct {
	Ref, SHA, Problem string
	// Deleted is set for a ref under refs/clade/deleted/.
	Deleted bool
}

// BadRefs lists the branch and deleted refs that every listing leaves out.
func (e *Executor) BadRefs(ctx context.Context) ([]BadRef, error) {
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname)%00%(objectname)", headRefPrefix, deletedRefPrefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var bad []BadRef
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		ref, sha, found := strings.Cut(line, "\x00")
		if !found {
			continue
		}
		deleted := strings.HasPrefix(ref, deletedRefPrefix)
		var problem error
		if deleted {
			_, _, _, problem = parseDeletedRef(ref)
		} else {
			_, _, problem = parseHeadRef(ref)
		}
		if problem == nil {
			continue
		}
		message := problem.Error()
		var invalid *clierr.Error
		if errors.As(problem, &invalid) {
			message = invalid.Message
		}
		bad = append(bad, BadRef{Ref: ref, SHA: sha, Problem: message, Deleted: deleted})
	}
	return bad, nil
}

// headRecords lists the branch refs under prefix. A ref that clade can't read
// is left out, so that one bad name doesn't break every listing; verify
// reports it (BadRefs).
func (e *Executor) headRecords(ctx context.Context, prefix string) ([]headRecord, error) {
	out, err := e.Run(ctx, []string{"for-each-ref", refFormat, prefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var records []headRecord
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\x00")
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid project ref record")
		}
		project, branch, err := parseHeadRef(fields[0])
		if err != nil {
			continue
		}
		updated, err := time.Parse(time.RFC3339, fields[2])
		if err != nil {
			return nil, fmt.Errorf("invalid project commit date: %w", err)
		}
		records = append(records, headRecord{project: project, branch: branch, head: fields[1], updated: updated.UTC()})
	}
	return records, nil
}

// ProjectBranches lists a project's live branches: main first, then by name.
// A project without main doesn't exist, so that gives PROJECT_NOT_FOUND.
func (e *Executor) ProjectBranches(ctx context.Context, project string) ([]BranchRef, error) {
	if err := validate.ProjectID(project); err != nil {
		return nil, err
	}
	records, err := e.headRecords(ctx, "refs/heads/projects/"+project+"/_b/")
	if err != nil {
		return nil, err
	}
	var branches []BranchRef
	hasMain := false
	for _, record := range records {
		if record.project != project {
			continue
		}
		hasMain = hasMain || record.branch == "main"
		branches = append(branches, BranchRef{Name: record.branch, Head: record.head, Updated: record.updated})
	}
	if !hasMain {
		return nil, projectNotFound(project)
	}
	sort.Slice(branches, func(i, j int) bool {
		if (branches[i].Name == "main") != (branches[j].Name == "main") {
			return branches[i].Name == "main"
		}
		return branches[i].Name < branches[j].Name
	})
	return branches, nil
}

// BranchRefNames lists what follows /_b/ in every branch ref of a validated
// project ID, whether or not the project exists or clade accepts the name.
func (e *Executor) BranchRefNames(ctx context.Context, project string) ([]string, error) {
	prefix := "refs/heads/projects/" + project + "/_b/"
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname)", prefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	var names []string
	for _, ref := range strings.Split(string(out), "\n") {
		if name, found := strings.CutPrefix(ref, prefix); found {
			names = append(names, name)
		}
	}
	return names, nil
}

func projectNotFound(project string) error {
	return &clierr.Error{Code: clierr.ProjectNotFound, Message: "project " + project + " does not exist", Hints: []clierr.Hint{clierr.Command("", "list")}}
}

func (e *Executor) ProjectRefs(ctx context.Context) ([]ProjectRef, error) {
	records, err := e.headRecords(ctx, "refs/heads/projects/")
	if err != nil {
		return nil, err
	}
	byProject := map[string]*ProjectRef{}
	for _, record := range records {
		ref := byProject[record.project]
		if ref == nil {
			ref = &ProjectRef{Project: record.project}
			byProject[record.project] = ref
		}
		ref.Branches++
		if record.branch == "main" {
			ref.Head, ref.Updated = record.head, record.updated
		}
	}
	var projects []ProjectRef
	for _, ref := range byProject {
		if ref.Head != "" { // a project exists exactly when its main exists
			projects = append(projects, *ref)
		}
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].Project < projects[j].Project })
	return projects, nil
}

// ProjectHead accepts a validated ID and never consults the bare repo's HEAD.
func (e *Executor) ProjectHead(ctx context.Context, project string) (string, error) {
	return e.BranchHead(ctx, project, "main")
}

// BranchHead gives PROJECT_NOT_FOUND when the project's main is missing and
// BRANCH_NOT_FOUND when only the branch is.
func (e *Executor) BranchHead(ctx context.Context, project, branch string) (string, error) {
	if err := validate.ProjectID(project); err != nil {
		return "", err
	}
	if err := validate.BranchName(branch); err != nil {
		return "", err
	}
	var head string
	var err error
	if check, ok := ctx.Value(headCheckKey{}).(headCheck); ok && check.project == project && check.branch == branch {
		head, err = e.checkedHead(ctx, check)
	} else {
		head, err = e.refValue(ctx, "refs/heads/projects/"+project+"/_b/"+branch)
	}
	if err != nil {
		return "", err
	}
	if head != "" {
		return head, nil
	}
	if branch != "main" {
		main, err := e.refValue(ctx, "refs/heads/projects/"+project+"/_b/main")
		if err != nil {
			return "", err
		}
		if main != "" {
			return "", &clierr.Error{Code: clierr.BranchNotFound, Message: "branch " + branch + " of project " + project + " does not exist",
				Hints: []clierr.Hint{clierr.Command("", "branch", "list", project)}}
		}
	}
	return "", projectNotFound(project)
}

type headCheckKey struct{}

type headCheck struct {
	project, branch string
	allow           func(names []string) error
}

// CheckBranchHead makes BranchHead, for this one branch, read it among all the
// project's branch names and fail when allow refuses them. It is one git
// process either way.
func CheckBranchHead(ctx context.Context, project, branch string, allow func(names []string) error) context.Context {
	return context.WithValue(ctx, headCheckKey{}, headCheck{project: project, branch: branch, allow: allow})
}

// checkedHead is the branch's head, or "" when there is no such branch.
func (e *Executor) checkedHead(ctx context.Context, check headCheck) (string, error) {
	prefix := "refs/heads/projects/" + check.project + "/_b/"
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname) %(objectname)", prefix}, RunOptions{ReadOnly: true})
	if err != nil {
		return "", Failure(err)
	}
	var names []string
	head := ""
	for _, line := range strings.Split(string(out), "\n") {
		ref, sha, _ := strings.Cut(line, " ")
		if name, found := strings.CutPrefix(ref, prefix); found {
			names = append(names, name)
			if name == check.branch {
				head = sha
			}
		}
	}
	if head == "" {
		return "", nil // nothing to protect; BranchHead says what is missing
	}
	return head, check.allow(names)
}

func (e *Executor) refValue(ctx context.Context, ref string) (string, error) {
	out, err := e.Run(ctx, []string{"rev-parse", "--verify", "--quiet", ref}, RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
	if err != nil {
		return "", Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

// UpdateRef always supplies an expected old value. Empty old means creation.
// The outcome is as writeRefs describes; a ref that is elsewhere is HEAD_MOVED.
func (e *Executor) UpdateRef(ctx context.Context, ref, new, old, op, actor string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	expected := old
	if old == "" {
		format, err := e.Run(ctx, []string{"rev-parse", "--show-object-format"}, RunOptions{ReadOnly: true})
		if err != nil {
			return Failure(err)
		}
		length := 40
		if strings.TrimSpace(string(format)) == "sha256" {
			length = 64
		}
		expected = strings.Repeat("0", length)
	}
	current, err := e.writeRefs(ctx, []string{"update-ref", "-m", "clade " + op + " " + actor, ref, new, expected}, "",
		[]refChange{{Ref: ref, Old: old, New: new}})
	if err == nil {
		return nil
	}
	// Classify CAS failures by the actual ref value rather than localized stderr.
	if current != nil && current[ref] != old {
		return &clierr.Error{Code: clierr.HeadMoved, Message: "project head moved during " + op, Retryable: true, Hints: []clierr.Hint{clierr.Say("Review the current head with clade info, then retry.")}, Cause: err}
	}
	return Failure(err)
}
