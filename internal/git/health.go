package git

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// ProjectBranch is one live branch head anywhere in the store.
type ProjectBranch struct {
	Project, Branch, Head string
	// Updated is the commit time of Head.
	Updated time.Time
}

// AllBranches lists every live branch of every project, by project and branch.
func (e *Executor) AllBranches(ctx context.Context) ([]ProjectBranch, error) {
	records, err := e.headRecords(ctx, "refs/heads/projects/")
	if err != nil {
		return nil, err
	}
	branches := make([]ProjectBranch, 0, len(records))
	for _, r := range records {
		branches = append(branches, ProjectBranch{Project: r.project, Branch: r.branch, Head: r.head, Updated: r.updated})
	}
	return branches, nil
}

// DeletedCounts counts soft-deleted branches (every deleted ref) and deleted
// projects (deleted refs of main: one per project deletion).
func (e *Executor) DeletedCounts(ctx context.Context) (branches, projects int, err error) {
	out, err := e.Run(ctx, []string{"for-each-ref", "--format=%(refname)", "refs/clade/deleted/"}, RunOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, Failure(err)
	}
	for _, ref := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if ref == "" {
			continue
		}
		branches++
		// The first /_b/ ends the project; a branch may have _b parts too.
		_, rest, _ := strings.Cut(ref, "/_b/")
		if stamp, found := strings.CutPrefix(rest, "main/"); found && !strings.Contains(stamp, "/") {
			projects++
		}
	}
	return branches, projects, nil
}

// TreeSize counts the files of a tree and their total bytes: what a workspace
// checked out at that tree holds, ignored files aside. Submodule entries have
// no size and are skipped.
func (e *Executor) TreeSize(ctx context.Context, tree string) (files, bytes int64, err error) {
	out, err := e.Run(ctx, []string{"ls-tree", "-r", "-l", "-z", "--full-tree", tree}, RunOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, Failure(err)
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, _, found := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !found || len(fields) != 4 || fields[1] != "blob" {
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			continue
		}
		files++
		bytes += size
	}
	return files, bytes, nil
}

// ObjectFormat is sha1 or sha256.
func (e *Executor) ObjectFormat(ctx context.Context) (string, error) {
	out, err := e.Run(ctx, []string{"rev-parse", "--show-object-format"}, RunOptions{ReadOnly: true})
	if err != nil {
		return "", Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Fsck runs a connectivity check and returns git's problem lines; none means
// the repository is connected. Dangling objects are normal here (pruned by
// maintain) and are not reported.
func (e *Executor) Fsck(ctx context.Context) ([]string, error) {
	out, err := e.Run(ctx, []string{"fsck", "--connectivity-only", "--no-dangling", "--no-progress"}, RunOptions{ReadOnly: true})
	if err == nil {
		return nil, nil
	}
	commandErr, ok := err.(*CommandError)
	if !ok {
		return nil, err
	}
	var problems []string
	for _, line := range strings.Split(string(out)+"\n"+commandErr.Stderr, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			problems = append(problems, line)
		}
	}
	if len(problems) == 0 {
		problems = []string{"git fsck exited with code " + strconv.Itoa(commandErr.ExitCode)}
	}
	return problems, nil
}
