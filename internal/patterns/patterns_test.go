package patterns

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
)

type testStore string

func (s testStore) StoreRoot() string { return string(s) }

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T, rules string) testStore {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".cladeprojects"), rules)
	if err := os.MkdirAll(filepath.Join(root, ".store", "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	return testStore(root)
}

// ordinaryMatcher uses a normal scratch repository's .gitignore, rather than
// the private excludes file used by production. All git calls use our executor.
func ordinaryMatcher(t *testing.T, rules string) *git.Executor {
	t.Helper()
	root := t.TempDir()
	bootstrap := git.New(git.Config{Root: root})
	if _, err := bootstrap.Run(context.Background(), []string{"init", "--template=", "--initial-branch=clade-test", "--", root}, git.RunOptions{}); err != nil {
		t.Fatal(git.Failure(err))
	}
	writeFile(t, filepath.Join(root, ".gitignore"), rules)
	return git.New(git.Config{Root: root, GitDir: filepath.Join(root, ".git"), WorkTree: root})
}

func directGit(t *testing.T, executor *git.Executor, path string) (State, int) {
	t.Helper()
	// Use an actual directory: git's slash-suffixed form can hide negations.
	root, err := executor.Run(context.Background(), []string{"rev-parse", "--show-toplevel"}, git.RunOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(git.Failure(err))
	}
	path = strings.TrimSuffix(path, "/")
	if err := os.MkdirAll(filepath.Join(strings.TrimSpace(string(root)), filepath.FromSlash(path)), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := executor.Run(context.Background(), []string{"check-ignore", "--no-index", "--non-matching", "--verbose", "--stdin", "-z"}, git.RunOptions{
		Stdin: strings.NewReader(path + "\x00"), ReadOnly: true, AllowedExitCodes: []int{1},
		ConfigOverrides: []string{"core.excludesFile=/dev/null"},
	})
	if err != nil {
		t.Fatal(git.Failure(err))
	}
	// Decode independently of the production parser to check the table itself.
	fields := bytes.Split(data, []byte{0})
	if len(fields) != 5 || string(fields[3]) != path || len(fields[4]) != 0 {
		t.Fatalf("direct git record = %q", data)
	}
	if len(fields[0]) == 0 {
		return None, 0
	}
	line, err := strconv.Atoi(string(fields[1]))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(fields[2], []byte("!")) {
		return Exclude, line
	}
	return Include, line
}

func TestConformance(t *testing.T) {
	type expected struct {
		path  string
		state State
		line  int
	}
	groups := []struct {
		name, rules string
		cases       []expected
	}{
		{"anchored", "apps/*/\n", []expected{
			{"apps/a", Include, 1}, {"apps/a/b", Include, 1}, {"x/apps/a", None, 0},
			{"apps", None, 0}, {"apps-a", None, 0}, {"apps/ab-c", Include, 1},
		}},
		{"unanchored star", "*/\n", []expected{
			{"a", Include, 1}, {"apps/a", Include, 1}, {"x/y/z", Include, 1}, {"abc-def", Include, 1},
		}},
		{"leading slash", "/apps/*/\n", []expected{
			{"apps/a", Include, 1}, {"apps/a/b", Include, 1}, {"x/apps/a", None, 0}, {"apps", None, 0},
		}},
		{"unanchored literal", "apps/\n", []expected{
			{"apps", Include, 1}, {"x/apps", Include, 1}, {"x/apps/a", Include, 1}, {"myapps", None, 0},
		}},
		{"anchored literal", "/apps/\n", []expected{
			{"apps", Include, 1}, {"apps/a", Include, 1}, {"x/apps", None, 0}, {"x/apps/a", None, 0},
		}},
		{"any depth", "**/\n", []expected{
			{"a", Include, 1}, {"a/b", Include, 1}, {"a/b/c", Include, 1}, {"apps/demo", Include, 1},
		}},
		{"leading double star", "**/apps/\n", []expected{
			{"apps", Include, 1}, {"x/apps", Include, 1}, {"x/y/apps", Include, 1}, {"x/app", None, 0},
		}},
		{"middle double star", "a/**/b/\n", []expected{
			{"a/b", Include, 1}, {"a/x/b", Include, 1}, {"a/x/y/b", Include, 1},
			{"a/b/c", Include, 1}, {"x/a/b", None, 0}, {"a/c", None, 0},
		}},
		{"single star depth", "a/*/b/\n", []expected{
			{"a/b", None, 0}, {"a/x/b", Include, 1}, {"a/x/y/b", None, 0}, {"a/xy/b/c", Include, 1},
		}},
		{"trailing double star", "a/**/\n", []expected{
			{"a", None, 0}, {"a/b", Include, 1}, {"a/b/c", Include, 1}, {"x/a/b", None, 0},
		}},
		{"question", "apps/?/\n", []expected{
			{"apps/a", Include, 1}, {"apps/1", Include, 1}, {"apps/ab", None, 0}, {"apps/a/b", Include, 1},
		}},
		{"range", "apps/[a-z]/\n", []expected{
			{"apps/a", Include, 1}, {"apps/z", Include, 1}, {"apps/1", None, 0}, {"apps/ab", None, 0},
		}},
		{"negated range", "apps/[!a]/\n", []expected{
			{"apps/a", None, 0}, {"apps/b", Include, 1}, {"apps/1", Include, 1}, {"apps/b/c", Include, 1},
		}},
		{"last exclusion", "apps/*/\n!apps/a/\n", []expected{
			{"apps/a", Exclude, 2}, {"apps/b", Include, 1}, {"apps/a/x", None, 0}, {"x/apps/a", None, 0},
		}},
		{"last inclusion", "!apps/a/\napps/*/\n", []expected{
			{"apps/a", Include, 2}, {"apps/b", Include, 2}, {"apps/a/x", Include, 2}, {"apps", None, 0},
		}},
		{"reinclusion", "apps/*/\n!apps/a/\napps/a/\n", []expected{
			{"apps/a", Include, 3}, {"apps/b", Include, 1}, {"apps/a/x", Include, 3},
		}},
		{"excluded ancestor", "f1/**/\n!f1/shared/\n", []expected{
			{"f1", None, 0}, {"f1/shared", Exclude, 2}, {"f1/shared/x", Include, 1}, {"f1/other/x", Include, 1},
		}},
		{"deeper include", "f1/**/\n!f1/shared/\nf1/shared/x/\n", []expected{
			{"f1/shared", Exclude, 2}, {"f1/shared/x", Include, 3}, {"f1/shared/y", Include, 1},
		}},
		{"only exclusion", "!apps/a/\n", []expected{
			{"apps/a", Exclude, 1}, {"apps/b", None, 0}, {"apps/a/x", None, 0},
		}},
		{"comments and blanks", "# comment\n\n\napps/*/\n# !apps/a/\n\n!apps/a/\n", []expected{
			{"apps/a", Exclude, 7}, {"apps/b", Include, 4}, {"apps", None, 0},
		}},
		{"escaped hash", "\\#apps/\n", []expected{
			{"#apps", Include, 1}, {"x/#apps/a", Include, 1}, {"apps", None, 0},
		}},
		{"escaped bang", "\\!apps/\n", []expected{
			{"!apps", Include, 1}, {"x/!apps/a", Include, 1}, {"apps", None, 0},
		}},
		{"escaped glob", "apps/\\*/\napps/\\?/\n", []expected{
			{"apps/*", Include, 1}, {"apps/?", Include, 2}, {"apps/a", None, 0},
		}},
		{"trailing spaces", "apps/*/   \n!apps/a/ \n", []expected{
			{"apps/a", Exclude, 2}, {"apps/b", Include, 1}, {"apps", None, 0},
		}},
		{"escaped space inside", "apps/a\\ b/\n", []expected{
			{"apps/a b", Include, 1}, {"apps/ab", None, 0}, {"apps/a b/c", Include, 1},
		}},
		{"leading space significant", " apps/\n", []expected{
			{" apps", Include, 1}, {"apps", None, 0}, {"x/ apps", Include, 1},
		}},
		{"CRLF", "# comment\r\napps/*/\r\n!apps/a/\r\n", []expected{
			{"apps/a", Exclude, 3}, {"apps/b", Include, 2}, {"x/apps/b", None, 0},
		}},
		{"no rules", "# only comments\n\n", []expected{
			{"apps/a", None, 0}, {"a", None, 0}, {"a/b/c", None, 0},
		}},
	}
	count := 0
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			store := newStore(t, group.rules)
			file, err := Read(filepath.Join(store.StoreRoot(), ".cladeprojects"))
			if err != nil {
				t.Fatal(err)
			}
			ordinary := ordinaryMatcher(t, group.rules)
			candidates := make([]string, len(group.cases))
			for i, tc := range group.cases {
				candidates[i] = tc.path + "/"
			}
			matches, err := file.evaluate(context.Background(), store.StoreRoot(), candidates)
			if err != nil {
				t.Fatal(err)
			}
			for i, tc := range group.cases {
				t.Run(tc.path, func(t *testing.T) {
					state, line := directGit(t, ordinary, candidates[i])
					if state != tc.state || line != tc.line {
						t.Errorf("table disagrees with direct git: got %s line %d; want %s line %d", state, line, tc.state, tc.line)
					}
					gotLine := 0
					if matches[i].Rule != nil {
						gotLine = matches[i].Rule.Line
						wantText := strings.TrimSuffix(strings.Split(group.rules, "\n")[gotLine-1], "\r")
						if matches[i].Rule.Text != wantText {
							t.Errorf("rule text = %q, want %q", matches[i].Rule.Text, wantText)
						}
					}
					if matches[i].State != tc.state || gotLine != tc.line {
						t.Errorf("matcher = %s line %d; want %s line %d", matches[i].State, gotLine, tc.state, tc.line)
					}
				})
			}
			assertClean(t, store)
		})
		count += len(group.cases)
	}
	if count < 60 {
		t.Fatalf("only %d conformance cases", count)
	}
	t.Logf("checked %d conformance cases against direct git", count)
}

func assertClean(t *testing.T, store testStore) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(store.StoreRoot(), ".store", "tmp"))
	if err != nil {
		t.Fatalf("matcher left scratch files: %v, %v", entries, err)
	}
	for _, entry := range entries {
		if entry.Name() != ".gitignore" { // Deliberate isolation-test fixture.
			t.Fatalf("matcher left scratch file: %s", entry.Name())
		}
	}
}

func TestEligible(t *testing.T) {
	for _, tc := range []struct {
		name, rules, path string
		eligible          bool
		state             State
		line              int
		blocked           string
		blockedLine       int
	}{
		{"selected", "# comment\napps/*/\n", "apps/a", true, Include, 2, "", 0},
		{"unmatched", "apps/*/\n", "other/a", false, None, 0, "", 0},
		{"self excluded", "apps/*/\n!apps/a/\n", "apps/a", false, Exclude, 2, "apps/a", 2},
		{"ancestor excluded", "f1/**/\n!f1/shared/\n", "f1/shared/x", false, Include, 1, "f1/shared", 2},
		{"explicit deeper include blocked", "f1/**/\n!f1/shared/\nf1/shared/x/\n", "f1/shared/x", false, Include, 3, "f1/shared", 2},
		{"deep ancestor", "f1/**/\n!f1/shared/\n", "f1/shared/x/y", false, Include, 1, "f1/shared", 2},
		{"sibling allowed", "f1/**/\n!f1/shared/\n", "f1/other/x", true, Include, 1, "", 0},
		{"last rule includes parent", "f1/**/\n!f1/shared/\nf1/shared/\n", "f1/shared/x", true, Include, 3, "", 0},
		{"empty", "# nothing\n", "a", false, None, 0, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t, tc.rules)
			got, err := Eligible(context.Background(), store, tc.path)
			if err != nil {
				t.Fatal(err)
			}
			line := 0
			if got.Rule != nil {
				line = got.Rule.Line
			}
			if got.Eligible != tc.eligible || got.State != tc.state || line != tc.line {
				t.Fatalf("eligibility = %+v", got)
			}
			if tc.blocked == "" {
				if got.Blocked != nil {
					t.Fatalf("unexpected block: %+v", got.Blocked)
				}
			} else if got.Blocked == nil || got.Blocked.Path != tc.blocked || got.Blocked.Rule.Line != tc.blockedLine {
				t.Fatalf("blocked = %+v", got.Blocked)
			}
			if !got.Eligible {
				e := clierr.From(got.NotAllowed(tc.path))
				if e.Code != clierr.ProjectPathNotAllowed || !strings.Contains(e.Message, tc.path) || len(e.Hints) == 0 {
					t.Fatalf("not allowed error = %+v", e)
				}
				decidingLine := tc.line
				if tc.blockedLine > 0 {
					decidingLine = tc.blockedLine
				}
				if decidingLine > 0 && !strings.Contains(e.Message, fmt.Sprintf("line %d", decidingLine)) {
					t.Fatalf("missing deciding line: %s", e.Message)
				}
				if decidingLine == 0 && !strings.Contains(e.Message, "no pattern matched") {
					t.Fatalf("missing no-match explanation: %s", e.Message)
				}
				for _, pattern := range got.Includes {
					if !strings.Contains(e.Hints[0].Text, pattern) {
						t.Fatalf("missing include %q in hint %q", pattern, e.Hints[0].Text)
					}
				}
			}
			assertClean(t, store)
		})
	}
}

func TestInvalidFile(t *testing.T) {
	for _, tc := range []struct {
		content string
		line    int
	}{
		{"apps/*/\nmarker\n", 2}, {"#comment\n\n!marker\n", 3},
		{"\\#marker\n", 1}, {"\\!marker\n", 1}, {"apps/*/\\ \n", 1},
		{"apps/*/\t\n", 1}, {"   #not-a-comment\n", 1},
	} {
		t.Run(tc.content, func(t *testing.T) {
			store := newStore(t, tc.content)
			_, err := Eligible(context.Background(), store, "apps/a")
			if err == nil {
				t.Fatal("invalid pattern accepted")
			}
			e := clierr.From(err)
			if e.Code != clierr.InvalidPatternFile || !strings.Contains(e.Message, markerReason) || !strings.Contains(e.Message, fmt.Sprintf("line %d", tc.line)) || !strings.Contains(e.Hints[0].Text, fmt.Sprintf("Fix line %d", tc.line)) {
				t.Fatalf("invalid pattern error = %+v", e)
			}
			assertClean(t, store)
		})
	}
	for _, unreadable := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing or unreadable %v", unreadable), func(t *testing.T) {
			store := newStore(t, "apps/*/\n")
			path := filepath.Join(store.StoreRoot(), ".cladeprojects")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if unreadable {
				// A directory fails ReadFile reliably, including under privileged CI.
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			_, err := Eligible(context.Background(), store, "apps/a")
			if err == nil || clierr.From(err).Code != clierr.InvalidPatternFile || !strings.Contains(clierr.From(err).Message, path+" line 0") || len(clierr.From(err).HintTexts()) == 0 {
				t.Fatalf("unreadable file = %v", err)
			}
			if !unreadable && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing cause lost: %v", err)
			}
			assertClean(t, store)
		})
	}
}

func TestEligibilityIsolationAndEdits(t *testing.T) {
	store := newStore(t, "# one\n\napps/*/\n")
	bootstrap := git.New(git.Config{Root: store.StoreRoot()})
	if _, err := bootstrap.Run(context.Background(), []string{"init", "--bare", "--template=", "--initial-branch=clade-unused", "--", filepath.Join(store.StoreRoot(), ".store", "repo.git")}, git.RunOptions{}); err != nil {
		t.Fatal(git.Failure(err))
	}
	baseline, err := Eligible(context.Background(), store, "apps/demo")
	if err != nil || !baseline.Eligible {
		t.Fatalf("baseline = %+v, %v", baseline, err)
	}
	for _, path := range []string{
		".gitignore", "apps/.gitignore", "apps/demo/.gitignore", ".store/.gitignore",
		".store/tmp/.gitignore", ".store/ignore", ".store/repo.git/info/exclude",
	} {
		writeFile(t, filepath.Join(store.StoreRoot(), path), "!apps/*/\n!**/\n")
	}
	got, err := Eligible(context.Background(), store, "apps/demo")
	if err != nil || !reflect.DeepEqual(got, baseline) {
		t.Fatalf("ignore files changed eligibility: %+v, %v", got, err)
	}
	// A workspace ignore file also cannot make an unselected path eligible.
	writeFile(t, filepath.Join(store.StoreRoot(), ".gitignore"), "other/*/\n")
	got, err = Eligible(context.Background(), store, "other/demo")
	if err != nil || got.Eligible || got.Rule != nil || got.State != None {
		t.Fatalf("ignore file selected project: %+v, %v", got, err)
	}
	writeFile(t, filepath.Join(store.StoreRoot(), ".cladeprojects"), "apps/*/\n!apps/demo/\n")
	got, err = Eligible(context.Background(), store, "apps/demo")
	if err != nil || got.Eligible || got.State != Exclude {
		t.Fatalf("edits not observed: %+v, %v", got, err)
	}
	assertClean(t, store)
}

func TestEligibleValidatesIDAndContext(t *testing.T) {
	store := newStore(t, "*/\n")
	for _, id := range []string{"../a", "a//b", "A", "/a", "a/", "a/_b/b"} {
		if _, err := Eligible(context.Background(), store, id); err == nil || clierr.From(err).Code != clierr.InvalidProjectID {
			t.Fatalf("invalid ID %q = %v", id, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Eligible(ctx, store, "apps/a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled = %v", err)
	}
	assertClean(t, store)
}

func TestConcurrentEvaluations(t *testing.T) {
	store := newStore(t, "apps/*/\n!apps/excluded/\n")
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			path := "apps/demo"
			if i%2 == 1 {
				path = "apps/excluded"
			}
			got, err := Eligible(context.Background(), store, path)
			if err != nil || got.Eligible != (i%2 == 0) {
				t.Errorf("concurrent evaluation = %+v, %v", got, err)
			}
		}(i)
	}
	wg.Wait()
	assertClean(t, store)
}

func TestEligibleAllMatchesEligible(t *testing.T) {
	store := newStore(t, "apps/*/\nf1/**/\n!f1/shared/\nf1/shared/x/\n!apps/old/\n")
	ids := []string{"apps/a", "apps/old", "f1/shared/x", "f1/shared/x/y", "f1/other/x", "other/a", "apps/a", "f1"}
	all, err := EligibleAll(context.Background(), store, ids)
	if err != nil || len(all) != len(ids) {
		t.Fatalf("EligibleAll = %v, %v", all, err)
	}
	for i, id := range ids {
		one, err := Eligible(context.Background(), store, id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(one, all[i]) {
			t.Errorf("%s: EligibleAll %+v, Eligible %+v", id, all[i], one)
		}
	}
	if none, err := EligibleAll(context.Background(), store, nil); err != nil || none != nil {
		t.Fatalf("empty = %v, %v", none, err)
	}
	if _, err := EligibleAll(context.Background(), store, []string{"apps/a", "Bad"}); err == nil || clierr.From(err).Code != clierr.InvalidProjectID {
		t.Fatalf("invalid ID = %v", err)
	}
}

func TestSelectUsesTheCallersRules(t *testing.T) {
	store := newStore(t, "apps/*/\n") // .cladeprojects plays no part
	ids := []string{"apps/sales", "apps/hr", "templates/react", "f1/a/deep", "apps/x/inner"}
	for _, tc := range []struct {
		rules []string
		want  []bool
	}{
		{[]string{"apps/*"}, []bool{true, true, false, false, true}}, // a matched folder takes its children
		{[]string{"apps/*", "!apps/hr"}, []bool{true, false, false, false, true}},
		{[]string{"templates/*", "apps/hr"}, []bool{false, true, true, false, false}},
		{[]string{"deep"}, []bool{false, false, false, true, false}}, // no slash: any depth
		{[]string{"/f1/"}, []bool{false, false, false, true, false}},
		{[]string{"nothing"}, []bool{false, false, false, false, false}},
		{nil, []bool{false, false, false, false, false}},
	} {
		got, err := Select(context.Background(), store, tc.rules, ids)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Select(%q) = %v, %v; want %v", tc.rules, got, err, tc.want)
		}
	}
	if got, err := Select(context.Background(), store, []string{"apps/*"}, nil); err != nil || got != nil {
		t.Fatalf("no ids = %v, %v", got, err)
	}
	if _, err := Select(context.Background(), store, []string{"apps/*"}, []string{"Bad ID"}); err == nil {
		t.Fatal("invalid ID accepted")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Select(cancelled, store, []string{"apps/*"}, ids); err == nil {
		t.Fatal("cancelled context ignored")
	}
}
