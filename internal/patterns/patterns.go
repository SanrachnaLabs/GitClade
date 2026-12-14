// Package patterns evaluates folder eligibility using git's own matcher.
package patterns

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

type State string

const (
	None    State = "none"
	Include State = "include"
	Exclude State = "exclude"
)

type Rule struct {
	Line int
	Text string // Original line, without CRLF; trailing spaces are preserved.
}

type File struct {
	Path  string
	Rules []Rule
}

const markerReason = "marker file patterns are not supported in this version"

// Parse checks folder-only syntax. Git treats malformed globs as literals or
// nonmatches; we deliberately leave glob interpretation to git as well.
func Parse(path string, data []byte) (*File, error) {
	file := &File{Path: path}
	for i, text := range strings.Split(string(data), "\n") {
		text = strings.TrimSuffix(text, "\r")
		line := i + 1
		if strings.ContainsRune(text, 0) {
			return nil, invalidFile(path, line, "lines must not contain NUL", nil)
		}
		trimmed := trimTrailingSpaces(text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasSuffix(trimmed, "/") {
			return nil, invalidFile(path, line, markerReason, nil)
		}
		file.Rules = append(file.Rules, Rule{Line: line, Text: text})
	}
	return file, nil
}

// git strips unescaped trailing ASCII spaces, not tabs. A backslash quotes
// exactly the next byte, including another backslash or a space.
func trimTrailingSpaces(line string) string {
	end := 0
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			i++
			end = i + 1
		} else if line[i] != ' ' {
			end = i + 1
		}
	}
	return line[:end]
}

func Read(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// Line zero identifies a file-level I/O error, not a source line.
		return nil, invalidFile(path, 0, "could not read pattern file", err)
	}
	return Parse(path, data)
}

func invalidFile(path string, line int, reason string, cause error) error {
	location := fmt.Sprintf("%s line %d", path, line)
	hint := "Create or make readable " + path + " with folder patterns such as apps/*/."
	if line > 0 {
		hint = fmt.Sprintf("Fix line %d of %s.", line, path)
	}
	return &clierr.Error{
		Code: clierr.InvalidPatternFile, Message: location + ": " + reason,
		Hints: []clierr.Hint{clierr.Say(hint)}, Cause: cause,
	}
}

// Store is the only store capability required by the matcher. It avoids a
// dependency on command logic; Root must be a trusted absolute store path.
type Store interface {
	StoreRoot() string
}

type BlockedAncestor struct {
	Path string
	Rule Rule
}

type Result struct {
	Eligible bool
	State    State // State of P itself, before the excluded-ancestor check.
	Rule     *Rule
	Blocked  *BlockedAncestor // Outermost excluded ancestor, including P.
	Includes []string         // Include patterns for actionable error hints.
}

func Eligible(ctx context.Context, store Store, projectID string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := validate.ProjectID(projectID); err != nil {
		return Result{}, err
	}
	root := store.StoreRoot()
	file, err := Read(filepath.Join(root, ".cladeprojects"))
	if err != nil {
		return Result{}, err
	}
	segments := strings.Split(projectID, "/")
	candidates := make([]string, len(segments))
	for i := range segments {
		candidates[i] = strings.Join(segments[:i+1], "/") + "/"
	}
	matches, err := file.evaluate(ctx, root, candidates)
	if err != nil {
		return Result{}, err
	}
	result := Result{State: None}
	for _, rule := range file.Rules {
		if !strings.HasPrefix(rule.Text, "!") {
			result.Includes = append(result.Includes, trimTrailingSpaces(rule.Text))
		}
	}
	for i, match := range matches {
		if i == len(matches)-1 {
			result.State, result.Rule = match.State, match.Rule
		}
		if match.State == Exclude && result.Blocked == nil {
			result.Blocked = &BlockedAncestor{Path: strings.TrimSuffix(candidates[i], "/"), Rule: *match.Rule}
		}
	}
	result.Eligible = result.State == Include && result.Blocked == nil
	return result, nil
}

// NotAllowed builds the creation error from the same snapshot used to decide
// eligibility, so edits to .cladeprojects cannot change its explanation.
func (r Result) NotAllowed(projectID string) error {
	message := fmt.Sprintf("project path %q is not allowed: no pattern matched", projectID)
	if r.Blocked != nil {
		message = fmt.Sprintf("project path %q is blocked by excluded ancestor %q: rule %q at line %d", projectID, r.Blocked.Path, r.Blocked.Rule.Text, r.Blocked.Rule.Line)
	} else if r.Rule != nil {
		message = fmt.Sprintf("project path %q is not allowed: deciding rule %q at line %d", projectID, r.Rule.Text, r.Rule.Line)
	}
	quoted := make([]string, len(r.Includes))
	for i, pattern := range r.Includes {
		quoted[i] = fmt.Sprintf("`%s`", pattern)
	}
	hint := "Add an include folder pattern to .cladeprojects, for example apps/*/."
	if len(quoted) > 0 {
		hint = "Use a path matching one of: " + strings.Join(quoted, ", ") + ", or edit .cladeprojects."
	}
	return &clierr.Error{Code: clierr.ProjectPathNotAllowed, Message: message, Hints: []clierr.Hint{clierr.Say(hint)}}
}

type match struct {
	State State
	Rule  *Rule
}

// evaluate batches all paths into one check-ignore. A new private git dir and
// empty work tree have no .gitignore or info/exclude and never use the store's
// repository or ignore file. No state is shared between concurrent evaluations.
func (f *File) evaluate(ctx context.Context, root string, candidates []string) (_ []match, err error) {
	tmp := filepath.Join(root, ".store", "tmp")
	scratch, err := os.MkdirTemp(tmp, "patterns-")
	if err != nil {
		return nil, patternIO("create matcher directory", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(scratch); cleanupErr != nil {
			err = errors.Join(err, patternIO("remove matcher directory", cleanupErr))
		}
	}()
	workTree := filepath.Join(scratch, "work")
	if err := os.Mkdir(workTree, 0700); err != nil {
		return nil, patternIO("create matcher work tree", err)
	}
	// Git can omit or misreport a negated directory rule for a slash-suffixed
	// query. Submit both spellings in the same batch, and use the unsuffixed
	// directory's record. Real private directories give git the directory type
	// without consulting any part of the actual project workspace.
	queries := make([]string, 0, 2*len(candidates))
	for _, candidate := range candidates {
		directory := strings.TrimSuffix(candidate, "/")
		if err := os.MkdirAll(filepath.Join(workTree, filepath.FromSlash(directory)), 0700); err != nil {
			return nil, patternIO("create matcher candidate directory", err)
		}
		queries = append(queries, candidate, directory)
	}
	rulesPath := filepath.Join(scratch, "rules")
	var rules strings.Builder
	for _, rule := range f.Rules {
		rules.WriteString(rule.Text)
		rules.WriteByte('\n')
	}
	if err := os.WriteFile(rulesPath, []byte(rules.String()), 0600); err != nil {
		return nil, patternIO("write matcher rules", err)
	}
	gitDir := filepath.Join(scratch, "repo.git")
	bootstrap := git.New(git.Config{Root: root})
	if _, err := bootstrap.Run(ctx, []string{"init", "--bare", "--template=", "--initial-branch=clade-patterns", "--", gitDir}, git.RunOptions{}); err != nil {
		return nil, git.Failure(err)
	}
	executor := git.New(git.Config{Root: root, GitDir: gitDir, WorkTree: workTree})
	data, err := executor.Run(ctx, []string{"check-ignore", "--no-index", "--non-matching", "--verbose", "--stdin", "-z"}, git.RunOptions{
		ReadOnly: true, Stdin: strings.NewReader(strings.Join(queries, "\x00") + "\x00"), AllowedExitCodes: []int{1},
		ConfigOverrides: []string{"core.excludesFile=" + rulesPath},
	})
	if err != nil {
		return nil, git.Failure(err)
	}
	records, err := git.ParseCheckIgnore(data)
	if err != nil || len(records) != len(queries) {
		return nil, patternIO("parse matcher output", err)
	}
	matches := make([]match, len(candidates))
	for i := range candidates {
		record := records[2*i+1]
		matches[i].State = None
		if records[2*i].Path != candidates[i] || record.Path != strings.TrimSuffix(candidates[i], "/") {
			return nil, patternIO("match candidate to git output", nil)
		}
		if record.Line == 0 {
			continue
		}
		if record.Line > len(f.Rules) {
			return nil, patternIO("map matcher source line", nil)
		}
		rule := f.Rules[record.Line-1]
		matches[i] = match{State: Include, Rule: &rule}
		if strings.HasPrefix(record.Pattern, "!") {
			matches[i].State = Exclude
		}
	}
	return matches, nil
}

func patternIO(operation string, cause error) error {
	return &clierr.Error{Code: clierr.Internal, Message: "could not " + operation, Cause: cause}
}
