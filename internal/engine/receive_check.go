package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/ownfile"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// The checks of every new commit of a push (spec 30, "New commits are
// checked"). They run in the clone, before anything is copied: the objects are
// not in the store yet, and a refused push must leave the store as it was.

// pushCheck is what the checks need to know about the project.
type pushCheck struct {
	Project, Branch string
	// Tip is the pushed commit; Old is the branch head now ("" for a new branch).
	Tip, Old string
	// Exclude is every commit the store already has history for: the heads of
	// the project's branches and the upstream branch's head.
	Exclude []string
	// Heads are the project's branches. UpstreamHead is the head of the
	// upstream branch while the project follows it, else "".
	Heads        map[string]string
	UpstreamHead string
}

type violation struct {
	Code clierr.Code
	// Commit is the full SHA; Detail is a path, or what is wrong.
	Commit, Detail string
}

// checkPush checks every commit the push brings. It returns how many there
// are, or the error of the first rule that was broken (the rules in the order
// of pushPriority), listing every commit and path that breaks it.
func (s *Store) checkPush(ctx context.Context, clone *git.Executor, c pushCheck) (int, error) {
	commits, tooMany, err := clone.NewCommits(ctx, c.Tip, c.Exclude, maxPushCommits)
	if err != nil {
		return 0, err
	}
	if tooMany {
		return 0, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("a push may bring at most %d new commits", maxPushCommits),
			Hints: []clierr.Hint{clierr.Say("Push in steps: git push origin <commit>:refs/heads/" + c.Branch + " for an earlier commit first.")}}
	}
	if len(commits) == 0 {
		return 0, nil
	}
	inPush := make(map[string]bool, len(commits))
	for _, commit := range commits {
		inPush[commit.SHA] = true
	}
	var found []violation
	cross, err := s.crossProjectHistory(ctx, c, commits, inPush)
	if err != nil {
		return 0, err
	}
	found = append(found, cross...)
	for _, commit := range commits {
		if commit.Author == "" {
			found = append(found, violation{clierr.InvalidAuthor, commit.SHA, "no author name"})
		} else if _, err := ParseActor(commit.Author); err != nil {
			found = append(found, violation{clierr.InvalidAuthor, commit.SHA, "author " + strconv.Quote(commit.Author)})
		}
		for _, line := range validate.ReservedTrailerLines(commit.Message) {
			found = append(found, violation{clierr.TrailerNotAllowed, commit.SHA, "line " + strconv.Itoa(line) + ": " + messageLine(commit.Message, line)})
		}
		if problem := validate.PushedMessageProblem(commit.Message); problem != "" {
			found = append(found, violation{clierr.InvalidArgument, commit.SHA, "message " + problem})
		}
	}
	files, err := s.checkPushedFiles(ctx, clone, commits, inPush)
	if err != nil {
		return 0, err
	}
	found = append(found, files...)
	if c.UpstreamHead != "" {
		upstream, err := s.checkUpstreamMerges(ctx, clone, c, commits, inPush)
		if err != nil {
			return 0, err
		}
		found = append(found, upstream...)
	}
	if len(found) > 0 {
		return 0, pushViolations(c, found)
	}
	return len(commits), nil
}

func messageLine(message string, number int) string {
	lines := strings.Split(strings.TrimRight(message, " \t\r\n"), "\n")
	if number < 1 || number > len(lines) {
		return ""
	}
	text := strings.TrimSpace(lines[number-1])
	if len(text) > 80 {
		text = text[:80] + "…"
	}
	return text
}

// crossProjectHistory finds pushed commits that build on the history of
// another project. A new commit is one the store has not seen, or has seen
// only unreferenced (the objects of an earlier push that failed before its
// branch moved); a commit the store already has under another project's refs
// is that project's, and a commit may not have it for a parent. Looking at the
// oldest commits the store already has is enough: whatever builds on them has
// them in its history.
func (s *Store) crossProjectHistory(ctx context.Context, c pushCheck, commits []git.PushedCommit, inPush map[string]bool) ([]violation, error) {
	shas := make([]string, len(commits))
	for i, commit := range commits {
		shas[i] = commit.SHA
	}
	known, err := s.Executor().ExistingObjects(ctx, shas)
	if err != nil {
		return nil, err
	}
	if len(known) == 0 {
		return nil, nil
	}
	children := map[string][]string{}
	for _, commit := range commits {
		for _, parent := range commit.Parents {
			children[parent] = append(children[parent], commit.SHA)
		}
	}
	ownHeads := "refs/heads/projects/" + c.Project + "/_b/"
	ownDeleted := "refs/clade/deleted/" + c.Project + "/_b/"
	var found []violation
	for _, commit := range commits {
		if !known[commit.SHA] {
			continue
		}
		oldest := true
		for _, parent := range commit.Parents {
			if inPush[parent] && known[parent] {
				oldest = false
			}
		}
		if !oldest {
			continue
		}
		containing, err := s.Executor().RefsContaining(ctx, commit.SHA, []string{"refs/heads/projects/", "refs/clade/deleted/"})
		if err != nil {
			return nil, err
		}
		foreign := false
		for ref := range containing {
			if !strings.HasPrefix(ref, ownHeads) && !strings.HasPrefix(ref, ownDeleted) {
				foreign = true
				break
			}
		}
		if !foreign {
			continue
		}
		builders := children[commit.SHA]
		if len(builders) == 0 {
			builders = []string{commit.SHA}
		}
		for _, builder := range builders {
			found = append(found, violation{clierr.CrossProjectHistory, builder, "builds on " + shortSHA(commit.SHA) + ", which belongs to another project"})
		}
	}
	return found, nil
}

// checkPushedFiles applies the path, ignore, symlink, gitlink and size rules
// to every path a pushed commit adds or changes (for a merge, against each
// parent), and the file-count limit to every commit's tree.
func (s *Store) checkPushedFiles(ctx context.Context, clone *git.Executor, commits []git.PushedCommit, inPush map[string]bool) ([]violation, error) {
	var first, others []git.DiffPair
	for _, commit := range commits {
		if len(commit.Parents) == 0 {
			first = append(first, git.DiffPair{Commit: commit.SHA})
			continue
		}
		first = append(first, git.DiffPair{Commit: commit.SHA, Parent: commit.Parents[0]})
		for _, parent := range commit.Parents[1:] {
			others = append(others, git.DiffPair{Commit: commit.SHA, Parent: parent})
		}
	}
	againstFirst, err := clone.PairChanges(ctx, first)
	if err != nil {
		return nil, err
	}
	againstOthers, err := clone.PairChanges(ctx, others)
	if err != nil {
		return nil, err
	}
	limits := stageLimits{files: MaxFiles, bytes: MaxFileBytes}
	if s.stagingLimits != nil {
		limits = *s.stagingLimits
	}

	var found []violation
	// File counts follow the first parents: a commit has its first parent's
	// files, plus those it adds, minus those it removes.
	counts := map[string]int{}
	for _, commit := range commits {
		base := 0
		if len(commit.Parents) > 0 {
			parent := commit.Parents[0]
			if n, ok := counts[parent]; ok {
				base = n
			} else if !inPush[parent] {
				files, _, err := clone.TreeSize(ctx, parent)
				if err != nil {
					return nil, err
				}
				base = int(files)
				counts[parent] = base
			}
		}
		for _, change := range againstFirst[commit.SHA] {
			switch change.Status {
			case "A":
				base++
			case "D":
				base--
			}
		}
		counts[commit.SHA] = base
		if base > limits.files {
			found = append(found, violation{clierr.TooManyFiles, commit.SHA, fmt.Sprintf("%d files (limit %d)", base, limits.files)})
		}
	}

	type entry struct {
		commit string
		change git.RawChange
	}
	var entries []entry
	seenEntry := map[[2]string]bool{}
	pathSet := map[string]bool{}
	blobSet := map[string]bool{}
	for _, commit := range commits {
		for _, set := range [][]git.RawChange{againstFirst[commit.SHA], againstOthers[commit.SHA]} {
			for _, change := range set {
				key := [2]string{commit.SHA, change.Path}
				if isDeletion(change) || seenEntry[key] {
					continue
				}
				seenEntry[key] = true
				entries = append(entries, entry{commit.SHA, change})
				switch change.NewMode {
				case "100644", "100755":
					blobSet[change.NewSHA] = true
				}
				if validate.WorkspacePath(change.Path, false) == nil {
					pathSet[change.Path] = true
				}
			}
		}
	}
	ignored := map[string]bool{}
	if len(pathSet) > 0 {
		paths := make([]string, 0, len(pathSet))
		for path := range pathSet {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		scratch, err := os.MkdirTemp(filepath.Join(s.Root, ".store", "tmp"), "receive-")
		if err != nil {
			return nil, storeIOError("create scratch folder", filepath.Join(s.Root, ".store", "tmp"), err)
		}
		defer os.RemoveAll(scratch)
		checker := git.New(git.Config{Root: s.Root, GitDir: s.GitDir, WorkTree: scratch, IndexFile: filepath.Join(scratch, "index")})
		matched, err := checker.StoreIgnored(ctx, paths)
		if err != nil {
			return nil, err
		}
		for _, path := range matched {
			ignored[path] = true
		}
	}
	sizes := map[string]int64{}
	if len(blobSet) > 0 {
		shas := make([]string, 0, len(blobSet))
		for sha := range blobSet {
			shas = append(shas, sha)
		}
		sort.Strings(shas)
		if sizes, err = clone.ObjectSizes(ctx, shas); err != nil {
			return nil, err
		}
	}
	for _, e := range entries {
		path := e.change.Path
		switch e.change.NewMode {
		case "160000":
			found = append(found, violation{clierr.NestedRepository, e.commit, path})
		case "120000":
			found = append(found, violation{clierr.SymlinkNotAllowed, e.commit, path})
		}
		if validate.WorkspacePath(path, false) != nil {
			found = append(found, violation{clierr.InvalidPath, e.commit, strconv.Quote(path)})
			continue
		}
		if ignored[path] {
			found = append(found, violation{clierr.IgnoredFilePushed, e.commit, path})
		}
		if size, ok := sizes[e.change.NewSHA]; ok && size > limits.bytes {
			found = append(found, violation{clierr.FileTooLarge, e.commit, fmt.Sprintf("%s (%d bytes)", path, size)})
		}
	}
	return found, nil
}

func isDeletion(change git.RawChange) bool { return change.NewMode == "000000" }

// checkUpstreamMerges holds the merges of the template to its rules: a merge
// whose later parent is in the upstream's history leaves the owned paths as in
// its first parent (spec 23), and a merge may not turn the upstream's history
// into its own first-parent line, which is where lineage is read from.
func (s *Store) checkUpstreamMerges(ctx context.Context, clone *git.Executor, c pushCheck, commits []git.PushedCommit, inPush map[string]bool) ([]violation, error) {
	inUpstream := map[string]bool{}
	upstream := func(sha string) (bool, error) {
		if known, ok := inUpstream[sha]; ok {
			return known, nil
		}
		reached, err := clone.IsAncestor(ctx, sha, c.UpstreamHead)
		inUpstream[sha] = reached
		return reached, err
	}
	heads := git.Heads{Current: c.Heads[MainBranch], Branches: c.Heads}
	bySHA := map[string]git.PushedCommit{}
	for _, commit := range commits {
		bySHA[commit.SHA] = commit
	}
	// firstParentRoot follows first parents through the commits of this push to
	// the first commit the store already has ("" for a push that starts a root).
	roots := map[string]string{}
	firstParentRoot := func(sha string) string {
		var path []string
		root := sha
		for inPush[root] {
			if known, ok := roots[root]; ok {
				root = known
				break
			}
			path = append(path, root)
			next := bySHA[root]
			if len(next.Parents) == 0 {
				root = ""
				break
			}
			root = next.Parents[0]
		}
		for _, visited := range path {
			roots[visited] = root
		}
		return root
	}
	var found []violation
	for _, commit := range commits {
		if len(commit.Parents) < 2 {
			continue
		}
		// The line of first parents, through the commits of this push, ends at
		// a commit the store already has. When that one is the upstream's and
		// not this project's own, the merge has the upstream as its base: the
		// project is being merged into the template, not the other way round.
		base := commit.Parents[0]
		root := firstParentRoot(base)
		if root != "" {
			rootUpstream, err := upstream(root)
			if err != nil {
				return nil, err
			}
			if rootUpstream {
				ownHistory, err := clone.ReachableInProject(ctx, heads, root)
				if err != nil {
					return nil, err
				}
				if !ownHistory {
					found = append(found, violation{clierr.CrossProjectHistory, commit.SHA,
						"merges the project into " + shortSHA(root) + " of the upstream, so the upstream becomes its first parent"})
					continue
				}
			}
		}
		merged := false
		for _, parent := range commit.Parents[1:] {
			reached, err := upstream(parent)
			if err != nil {
				return nil, err
			}
			merged = merged || reached
		}
		if !merged {
			continue
		}
		matcher, err := s.ownedFromCommit(ctx, clone, c.Project, base)
		if err != nil {
			return nil, err
		}
		changed, err := clone.ChangedPaths(ctx, base, commit.SHA)
		if err != nil {
			return nil, err
		}
		for _, path := range changed {
			// Many rules against many paths take a while (both come from the push).
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if matcher.Owned(path) {
				found = append(found, violation{clierr.OwnedPathChanged, commit.SHA, path})
			}
		}
	}
	return found, nil
}

// ownedFromCommit reads .clade-own from a commit's tree.
func (s *Store) ownedFromCommit(ctx context.Context, ex *git.Executor, project, commit string) (*ownfile.Matcher, error) {
	entries, err := ex.TreeEntries(ctx, commit, ownfile.FileName, false)
	if err != nil {
		return nil, err
	}
	if len(entries) != 1 || entries[0].Path != ownfile.FileName {
		return ownfile.Parse(nil)
	}
	data, err := ex.Blob(ctx, entries[0].SHA)
	if err != nil {
		return nil, err
	}
	matcher, err := ownfile.Parse(data)
	if err != nil {
		return nil, invalidOwnFile(project, err)
	}
	return matcher, nil
}

// maxViolationLines bounds the lines of detail an error lists.
const maxViolationLines = 50

// pushPriority is the order the rules are reported in: one error says one rule.
var pushPriority = []clierr.Code{
	clierr.CrossProjectHistory, clierr.InvalidAuthor, clierr.TrailerNotAllowed, clierr.InvalidArgument,
	clierr.InvalidPath, clierr.NestedRepository, clierr.SymlinkNotAllowed, clierr.IgnoredFilePushed,
	clierr.FileTooLarge, clierr.TooManyFiles, clierr.OwnedPathChanged,
}

// pushViolations is the error of the first broken rule, with every commit and
// path that breaks it and the commands that fix the history locally.
func pushViolations(c pushCheck, found []violation) error {
	var code clierr.Code
	for _, candidate := range pushPriority {
		for _, v := range found {
			if v.Code == candidate {
				code = candidate
			}
		}
		if code != "" {
			break
		}
	}
	var mine []violation
	seen := map[violation]bool{}
	for _, v := range found {
		if v.Code == code && !seen[v] {
			seen[v] = true
			mine = append(mine, v)
		}
	}
	var details, commits, paths []string
	seenCommit, seenPath := map[string]bool{}, map[string]bool{}
	for i, v := range mine {
		if i < maxViolationLines {
			details = append(details, shortSHA(v.Commit)+"  "+v.Detail)
		} else if i == maxViolationLines {
			details = append(details, fmt.Sprintf("… and %d more", len(mine)-maxViolationLines))
		}
		if !seenCommit[v.Commit] {
			seenCommit[v.Commit] = true
			commits = append(commits, v.Commit)
		}
		if usesPath(code) && !seenPath[v.Detail] {
			seenPath[v.Detail] = true
			paths = append(paths, v.Detail)
		}
	}
	base := "origin/main"
	if c.Old != "" {
		base = "origin/" + c.Branch
	}
	count := len(commits)
	noun := "commits"
	if count == 1 {
		noun = "commit"
	}
	data := map[string]any{"commits": commits}
	if len(paths) > 0 {
		data["paths"] = paths
	}
	e := &clierr.Error{Code: code, Details: details, Data: data}
	switch code {
	case clierr.CrossProjectHistory:
		e.Message = fmt.Sprintf("%d pushed %s build on history from another project", count, noun)
		e.Hints = []clierr.Hint{clierr.Say("This commit builds on history from another project. Recreate the change on top of " + base + ".")}
	case clierr.InvalidAuthor:
		e.Message = fmt.Sprintf("%d pushed %s ha%s an author that isn't <kind>:<id>", count, noun, plural(count, "s", "ve"))
		e.Hints = []clierr.Hint{
			clierr.Say("git config user.name agent:<your-id>, then git commit --amend --reset-author"),
			clierr.Say("For older commits: git rebase -r " + base + " --exec 'git commit --amend --reset-author --no-edit'"),
		}
	case clierr.TrailerNotAllowed:
		e.Message = fmt.Sprintf("%d pushed %s ha%s Clade-* lines in the message, which only clade writes", count, noun, plural(count, "s", "ve"))
		e.Hints = []clierr.Hint{
			clierr.Say("Remove the Clade-… lines from the commit message: git commit --amend"),
			clierr.Say("For older commits: git rebase -i " + base + ", and reword them."),
		}
	case clierr.InvalidArgument:
		e.Message = fmt.Sprintf("%d pushed %s break%s the message rules", count, noun, plural(count, "s", ""))
		e.Hints = []clierr.Hint{clierr.Say("Messages need a non-empty subject line and at most 16 KiB of UTF-8: git commit --amend"),
			clierr.Say("For older commits: git rebase -i " + base + ", and reword them.")}
	case clierr.OwnedPathChanged:
		e.Message = fmt.Sprintf("%d pushed merge%s of the upstream change%s paths this project owns", count, plural(count, "", "s"), plural(count, "s", ""))
		e.Hints = []clierr.Hint{clierr.Say("Keep your own version, then amend the merge: git checkout HEAD^1 -- " + shellPaths(paths) + " && git commit --amend --no-edit"),
			clierr.Say("Owned paths are listed in .clade-own; the upstream's changes to them are never taken.")}
	default:
		switch code {
		case clierr.IgnoredFilePushed:
			e.Message = fmt.Sprintf("%d pushed %s add%s files the store ignores", count, noun, plural(count, "s", ""))
		case clierr.SymlinkNotAllowed:
			e.Message = fmt.Sprintf("%d pushed %s contain%s symlinks", count, noun, plural(count, "s", ""))
		case clierr.NestedRepository:
			e.Message = fmt.Sprintf("%d pushed %s contain%s nested git repositories", count, noun, plural(count, "s", ""))
		case clierr.FileTooLarge:
			e.Message = fmt.Sprintf("%d pushed %s contain%s files over %d bytes", count, noun, plural(count, "s", ""), MaxFileBytes)
		case clierr.TooManyFiles:
			e.Message = fmt.Sprintf("%d pushed %s ha%s too many files", count, noun, plural(count, "s", "ve"))
		case clierr.InvalidPath:
			e.Message = fmt.Sprintf("%d pushed %s contain%s file names clade can't version", count, noun, plural(count, "s", ""))
		}
		e.Hints = historyFixHints(code, base, paths)
	}
	return e
}

// usesPath says whether a violation's detail is a file path.
func usesPath(code clierr.Code) bool {
	switch code {
	case clierr.IgnoredFilePushed, clierr.SymlinkNotAllowed, clierr.NestedRepository, clierr.OwnedPathChanged:
		return true
	}
	return false
}

func shellPaths(paths []string) string {
	if len(paths) == 0 {
		return "<paths>"
	}
	quoted := make([]string, 0, min(len(paths), 10))
	for i, path := range paths {
		if i == 10 {
			quoted = append(quoted, "…")
			break
		}
		quoted = append(quoted, clierr.Quote(path))
	}
	return strings.Join(quoted, " ")
}

// historyFixHints are the git commands that remove a file from the commits
// not pushed yet. The store only ever receives clean commits, so fixing is the
// agent's job, on its own history (spec 30).
func historyFixHints(code clierr.Code, base string, paths []string) []clierr.Hint {
	var hints []clierr.Hint
	switch code {
	case clierr.IgnoredFilePushed:
		hints = append(hints, clierr.Say("The store never versions these files (see .store/ignore). Keep them out of git too: add them to .gitignore."))
	case clierr.FileTooLarge:
		hints = append(hints, clierr.Say("Files over 10 MiB aren't versioned. Add large or generated files to .gitignore."))
	case clierr.TooManyFiles:
		hints = append(hints, clierr.Say("A dependency or build folder is probably committed. Add it to .gitignore and remove it from git."))
	case clierr.SymlinkNotAllowed:
		hints = append(hints, clierr.Say("Replace symlinks with regular files."))
	case clierr.NestedRepository:
		hints = append(hints, clierr.Say("Projects can't contain git repositories. Delete the folder's .git."))
	case clierr.InvalidPath:
		hints = append(hints, clierr.Say("Rename these files: use relative paths without .. segments, backslashes, newlines or tabs, and no .git folder."))
	}
	list := shellPaths(paths)
	if len(paths) == 0 {
		list = "<paths>"
	}
	hints = append(hints,
		clierr.Say("If it is in your last commit: git rm --cached -- "+list+" && git commit --amend --no-edit"),
		clierr.Say("If it is in older commits, make one clean commit out of your unpushed ones: git reset --soft "+base+" && git rm --cached --ignore-unmatch -- "+list+" && git commit -m <message>"))
	return hints
}
