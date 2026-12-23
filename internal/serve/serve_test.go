package serve

// Roadmap spec 31 at the level of the HTTP API: a real store, the real handler
// on a loopback test server, real git building the packs a client would send,
// and attackers' packs built by hand.

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fixture struct {
	t     *testing.T
	root  string
	store *engine.Store
	srv   *Server
	ts    *httptest.Server
	log   *syncBuffer
	now   time.Time
}

var operator = engine.Options{Actor: engine.Actor{Kind: "user", ID: "operator"}, LockTimeout: 10 * time.Second}

func newFixture(t *testing.T, tweak func(*Config)) *fixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	opts := operator
	opts.Root = root
	store, err := engine.Init(ctx, opts, []string{"apps/**/", "templates/*/"})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := NewTokenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, store: store, log: &syncBuffer{}, now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	cfg := Config{Store: store, Tokens: tokens, Listen: "127.0.0.1:0", Log: f.log, LockTimeout: 10 * time.Second, Now: func() time.Time { return f.now }}
	if tweak != nil {
		tweak(&cfg)
	}
	f.srv, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.ts = httptest.NewServer(f.srv)
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fixture) opts() engine.Options {
	o := operator
	o.Root = f.root
	return o
}

func (f *fixture) create(project string, files map[string]string) string {
	f.t.Helper()
	for name, content := range files {
		path := filepath.Join(f.store.WorkspacePath(project), name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			f.t.Fatal(err)
		}
	}
	res, err := f.store.Create(context.Background(), f.opts(), project, engine.CreateOptions{Message: "Create " + project, Adopt: len(files) > 0})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.Head
}

func (f *fixture) fork(source, project string) string {
	f.t.Helper()
	res, err := f.store.Fork(context.Background(), f.opts(), source, project, engine.ForkOptions{})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.Head
}

func (f *fixture) commit(project, name, content string) string {
	f.t.Helper()
	path := filepath.Join(f.store.WorkspacePath(project), name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		f.t.Fatal(err)
	}
	res, err := f.store.Commit(context.Background(), f.opts(), project, engine.CommitOptions{Message: "Change " + name})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.Head
}

func (f *fixture) head(project string) string {
	f.t.Helper()
	h, err := f.store.Executor().ProjectHead(context.Background(), project)
	if err != nil {
		f.t.Fatal(err)
	}
	return h
}

func (f *fixture) token(id, actor string, write bool, projects ...string) string {
	f.t.Helper()
	a, err := engine.ParseActor(actor)
	if err != nil {
		f.t.Fatal(err)
	}
	secret, _, err := AddToken(context.Background(), f.root, TokenOptions{ID: id, Actor: a, Projects: projects, ReadOnly: !write}, time.Second)
	if err != nil {
		f.t.Fatal(err)
	}
	return secret
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r reply) errorObject(t *testing.T) map[string]any {
	t.Helper()
	var line serveproto.ErrorLine
	if err := json.Unmarshal(r.body, &line); err != nil || line.Error == nil {
		t.Fatalf("not an error object (status %d): %q", r.status, r.body)
	}
	return line.Error
}

func (r reply) code(t *testing.T) string {
	t.Helper()
	code, _ := r.errorObject(t)["code"].(string)
	return code
}

func (f *fixture) do(method, path, token string, body io.Reader, headers ...string) reply {
	f.t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, body)
	if err != nil {
		f.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, resp.Header, data}
}

func (f *fixture) refs(token, project string) reply {
	return f.do("GET", "/v1/projects/"+project+"/refs", token, nil)
}

func (f *fixture) fetch(token, project string, wants, haves []string) reply {
	data, _ := json.Marshal(serveproto.FetchRequest{Schema: 1, Wants: wants, Haves: haves})
	return f.do("POST", "/v1/projects/"+project+"/fetch", token, bytes.NewReader(data))
}

func (f *fixture) push(token, project string, updates []serveproto.Update, pack []byte) reply {
	return f.do("POST", "/v1/projects/"+project+"/push", token, bytes.NewReader(pushBody(f.t, updates, pack)))
}

func pushBody(t *testing.T, updates []serveproto.Update, pack []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := serveproto.WritePushHeader(&b, serveproto.PushHeader{Updates: updates}); err != nil {
		t.Fatal(err)
	}
	b.Write(pack)
	return b.Bytes()
}

func (r reply) results(t *testing.T) []serveproto.Result {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	var out serveproto.PushResponse
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatal(err)
	}
	return out.Results
}

// objects lists every object of the store.
func (f *fixture) objects() []string {
	f.t.Helper()
	cmd := exec.Command("git", "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	cmd.Env = append(os.Environ(), "GIT_DIR="+f.store.GitDir)
	out, err := cmd.Output()
	if err != nil {
		f.t.Fatal(err)
	}
	lines := strings.Fields(string(out))
	sort.Strings(lines)
	return lines
}

func (f *fixture) noQuarantine() {
	f.t.Helper()
	entries, _ := os.ReadDir(filepath.Join(f.root, ".store", "tmp"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "quarantine-") {
			f.t.Errorf("quarantine %s was left behind", e.Name())
		}
	}
}

func sameSet(a, b []string) bool { return strings.Join(a, " ") == strings.Join(b, " ") }

// scratch is a client repository that reads the store's objects through
// alternates, as a local clone does: it can build any pack, even one an honest
// client wouldn't.
type scratch struct {
	t   *testing.T
	dir string
}

func (f *fixture) scratch() *scratch {
	f.t.Helper()
	s := &scratch{t: f.t, dir: f.t.TempDir()}
	s.git("", "init", "-q", "--initial-branch=main")
	alt := filepath.Join(s.dir, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alt, []byte(filepath.Join(f.store.GitDir, "objects")+"\n"), 0644); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (s *scratch) git(stdin string, args ...string) string {
	s.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = s.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=agent:attacker", "GIT_AUTHOR_EMAIL=a@agent.clade.invalid", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@x.invalid")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("git %v: %v\n%s", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (s *scratch) gitBytes(stdin string, args ...string) []byte {
	s.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = s.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("git %v: %v", args, err)
	}
	return out
}

// commitOn makes a commit on top of parent with the given files (path→content).
func (s *scratch) commitOn(parent string, files map[string]string, message string) string {
	s.t.Helper()
	s.git("", "checkout", "-q", "--detach", parent)
	for name, content := range files {
		path := filepath.Join(s.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			s.t.Fatal(err)
		}
	}
	s.git("", "add", "-A")
	s.git("", "commit", "-q", "-m", message)
	return s.git("", "rev-parse", "HEAD")
}

// honestPack is the pack git-remote-clade sends: everything of tip that isn't
// in the history of exclude, with no thin deltas.
func (s *scratch) honestPack(tip string, exclude ...string) []byte {
	input := tip + "\n"
	for _, e := range exclude {
		input += "^" + e + "\n"
	}
	return s.gitBytes(input, "pack-objects", "--revs", "--stdout", "--delta-base-offset", "-q")
}

func update(ref, old, new string) []serveproto.Update {
	return []serveproto.Update{{Ref: ref, Old: old, New: new}}
}

// ---------------------------------------------------------------------------

func TestScopedTokenSeesOnlyItsProjects(t *testing.T) {
	f := newFixture(t, nil)
	f.create("apps/sales-dash", map[string]string{"a.txt": "a\n"})
	f.create("apps/sales-two", map[string]string{"a.txt": "a\n"})
	hr := f.create("apps/hr-portal", map[string]string{"salaries.txt": "secret\n"})
	tok := f.token("builder-7", "agent:builder-7", true, "apps/sales-*")

	if r := f.refs(tok, "apps/sales-dash"); r.status != 200 {
		t.Fatalf("visible project: %d %s", r.status, r.body)
	}
	// A project the token can't see, one that doesn't exist, and one that
	// matches the patterns but doesn't exist give the same answer.
	ops := map[string]func(project string) reply{
		"refs":     func(p string) reply { return f.refs(tok, p) },
		"upstream": func(p string) reply { return f.do("GET", "/v1/projects/"+p+"/refs?upstream=1", tok, nil) },
		"fetch":    func(p string) reply { return f.fetch(tok, p, []string{hr}, nil) },
		"push":     func(p string) reply { return f.push(tok, p, update("refs/heads/x", "", hr), nil) },
	}
	for name, op := range ops {
		var bodies []string
		for _, project := range []string{"apps/hr-portal", "apps/does-not-exist", "apps/sales-missing"} {
			r := op(project)
			if r.status != 404 || r.code(t) != "PROJECT_NOT_FOUND" {
				t.Fatalf("%s %s: %d %s", name, project, r.status, r.body)
			}
			bodies = append(bodies, strings.ReplaceAll(string(r.body), project, "<P>"))
		}
		if bodies[0] != bodies[1] || bodies[1] != bodies[2] {
			t.Errorf("%s answers differ:\n%s\n%s\n%s", name, bodies[0], bodies[1], bodies[2])
		}
	}
	if strings.Contains(f.log.String(), "secret") {
		t.Error("log has content")
	}
}

func TestUpstreamIsReadableWithItsFork(t *testing.T) {
	f := newFixture(t, nil)
	f.create("templates/base", map[string]string{"t.txt": "t\n"})
	f.fork("templates/base", "apps/mine")
	tok := f.token("t", "agent:t", true, "apps/mine")

	r := f.refs(tok, "apps/mine")
	var refs serveproto.Refs
	if err := json.Unmarshal(r.body, &refs); err != nil || refs.Upstream == nil || refs.Upstream.Project != "templates/base" {
		t.Fatalf("refs: %s", r.body)
	}
	up := f.do("GET", "/v1/projects/apps/mine/refs?upstream=1", tok, nil)
	var upRefs serveproto.Refs
	if err := json.Unmarshal(up.body, &upRefs); err != nil || upRefs.Project != "templates/base" || len(upRefs.Branches) != 1 {
		t.Fatalf("upstream refs: %d %s", up.status, up.body)
	}
	if r := f.fetch(tok, "apps/mine", []string{upRefs.Branches[0].SHA}, nil); r.status != 200 {
		t.Fatalf("fetch of the upstream branch: %d %s", r.status, r.body)
	}
	// The parent itself is a project the token can't see.
	if r := f.refs(tok, "templates/base"); r.status != 404 {
		t.Errorf("parent listed: %d", r.status)
	}
	// A project with no parent has no upstream.
	f.create("apps/solo", map[string]string{"s": "s\n"})
	tok2 := f.token("s", "agent:s", true, "apps/solo")
	if r := f.do("GET", "/v1/projects/apps/solo/refs?upstream=1", tok2, nil); r.status != 404 {
		t.Errorf("upstream of a project without one: %d", r.status)
	}
}

func TestFetchRefusesForeignWant(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a": "a\n"})
	secret := f.create("apps/secret", map[string]string{"s": "secret\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")

	if r := f.fetch(tok, "apps/mine", []string{mine}, nil); r.status != 200 || len(r.body) < 12 || string(r.body[:4]) != "PACK" {
		t.Fatalf("own fetch: %d %q", r.status, r.body)
	}
	// Another project's commit, its tree, a made-up name: all refused alike.
	tree := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", secret+"^{tree}"))
	var answers []string
	for _, want := range []string{secret, tree, strings.Repeat("a", 40)} {
		r := f.fetch(tok, "apps/mine", []string{mine, want}, nil)
		if r.status != 400 || r.code(t) != "INVALID_ARGUMENT" || bytes.Contains(r.body, []byte("PACK")) {
			t.Fatalf("want %s: %d %s", want, r.status, r.body)
		}
		answers = append(answers, strings.ReplaceAll(string(r.body), want, "<X>"))
	}
	if answers[0] != answers[1] || answers[1] != answers[2] {
		t.Errorf("answers differ:\n%s", strings.Join(answers, "\n"))
	}
	// Even a want that is the project's own commit, named together with a
	// foreign one, gives no pack.
	if r := f.fetch(tok, "apps/mine", nil, nil); r.status != 400 {
		t.Errorf("empty wants: %d", r.status)
	}
	if r := f.fetch(tok, "apps/mine", []string{"main"}, nil); r.status != 400 {
		t.Errorf("a ref name as a want: %d", r.status)
	}
}

func runGit(t *testing.T, gitDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_DIR="+gitDir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// packObjects reads a pack's objects by indexing it into an empty repository
// with the given alternate (the objects a thin pack may lean on).
func packObjects(t *testing.T, pack []byte, alternate string) []string {
	t.Helper()
	dir := t.TempDir()
	run := func(stdin []byte, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		cmd.Stdin = bytes.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run(nil, "init", "-q", "--bare")
	if alternate != "" {
		if err := os.WriteFile(filepath.Join(dir, "objects", "info", "alternates"), []byte(alternate+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Without --fix-thin, so only the objects the pack carries are counted.
	run(pack, "index-pack", "--stdin")
	// Alternates are left out of --batch-all-objects' own listing by naming the
	// repository's objects explicitly.
	idx, _ := filepath.Glob(filepath.Join(dir, "objects", "pack", "*.idx"))
	if len(idx) != 1 {
		t.Fatalf("pack not indexed")
	}
	listing := exec.Command("git", "show-index")
	listing.Dir = dir // some versions of git crash outside a repository
	data, err := os.ReadFile(idx[0])
	if err != nil {
		t.Fatal(err)
	}
	listing.Stdin = bytes.NewReader(data)
	res, err := listing.Output()
	if err != nil {
		t.Fatal(err)
	}
	var shas []string
	for _, line := range strings.Split(strings.TrimSpace(string(res)), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 {
			shas = append(shas, fields[1])
		}
	}
	sort.Strings(shas)
	return shas
}

func TestFetchIgnoresForeignHave(t *testing.T) {
	f := newFixture(t, nil)
	base := f.create("apps/mine", map[string]string{"a.txt": strings.Repeat("a line\n", 50)})
	// A project forked from it has the whole history of apps/mine below its own
	// commit: if the server honoured it as a have, nothing would be left to send.
	f.fork("apps/mine", "apps/hidden")
	foreign := f.commit("apps/hidden", "secret.txt", "secret\n")
	tok := f.token("t", "agent:t", true, "apps/mine")

	without := f.fetch(tok, "apps/mine", []string{base}, nil)
	with := f.fetch(tok, "apps/mine", []string{base}, []string{foreign})
	if without.status != 200 || with.status != 200 {
		t.Fatalf("fetch: %d %d", without.status, with.status)
	}
	a, b := packObjects(t, without.body, ""), packObjects(t, with.body, "")
	if len(a) == 0 || !sameSet(a, b) {
		t.Fatalf("the foreign have changed the pack:\nwithout: %v\nwith:    %v", a, b)
	}
	// The same have, a commit the project can see, is honoured: nothing is sent.
	own := f.fetch(tok, "apps/mine", []string{base}, []string{base})
	if got := packObjects(t, own.body, f.store.GitDir+"/objects"); len(got) != 0 {
		t.Errorf("a have the project can see sent %d objects", len(got))
	}
	// A have that isn't an object at all, or isn't a commit, is dropped too, and
	// what comes back is what a foreign have gets: no have tells the two apart.
	unknown := f.fetch(tok, "apps/mine", []string{base}, []string{strings.Repeat("b", 40)})
	if unknown.status != 200 {
		t.Errorf("unknown have: %d %s", unknown.status, unknown.body)
	} else if c := packObjects(t, unknown.body, ""); !sameSet(a, c) {
		t.Errorf("a made-up have changed the pack:\nforeign: %v\nmade-up: %v", a, c)
	}
	if r := f.fetch(tok, "apps/mine", []string{base}, []string{"not-a-sha"}); r.status != 400 {
		t.Errorf("malformed have: %d", r.status)
	}
}

func TestPushAcceptsAnHonestPackAndRecordsTheTokensActor(t *testing.T) {
	f := newFixture(t, nil)
	head := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	tok := f.token("builder-7", "agent:builder-7", true, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(head, map[string]string{"b.txt": "b\n"}, "Add b")

	r := f.push(tok, "apps/mine", update("refs/heads/main", head, tip), s.honestPack(tip, head))
	res := r.results(t)
	if len(res) != 1 || !res[0].OK || res[0].Outcome != "updated" || res[0].Commits != 1 {
		t.Fatalf("results: %s", r.body)
	}
	if got := f.head("apps/mine"); got != tip {
		t.Fatalf("main = %s", got)
	}
	if data, err := os.ReadFile(filepath.Join(f.store.WorkspacePath("apps/mine"), "b.txt")); err != nil || string(data) != "b\n" {
		t.Errorf("workspace: %q %v", data, err)
	}
	reflog := runGit(t, f.store.GitDir, "reflog", "show", "--format=%gs", f.store.MainRef("apps/mine"))
	if !strings.HasPrefix(reflog, "clade push agent:builder-7") {
		t.Errorf("reflog: %s", reflog)
	}
	f.noQuarantine()

	// A branch created by a push, and a delete.
	tip2 := s.commitOn(tip, map[string]string{"c.txt": "c\n"}, "Add c")
	res = f.push(tok, "apps/mine", update("refs/heads/agent/fix", "", tip2), s.honestPack(tip2, tip)).results(t)
	if !res[0].OK || res[0].Outcome != "created" {
		t.Fatalf("new branch: %+v", res)
	}
	res = f.push(tok, "apps/mine", update("refs/heads/agent/fix", tip2, ""), nil).results(t)
	if !res[0].OK || res[0].Outcome != "deleted" {
		t.Fatalf("delete: %+v", res)
	}
	// Moving the branch to a commit the project already has needs no pack.
	res = f.push(tok, "apps/mine", update("refs/heads/again", "", tip), nil).results(t)
	if !res[0].OK {
		t.Fatalf("branch at an existing commit: %+v", res)
	}
}

func TestPushRefusesObjectsItDidNotSend(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	f.create("apps/hidden", map[string]string{"payroll.txt": strings.Repeat("salary line\n", 100)})
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()

	// A commit whose tree points at the other project's blob by name; the pack
	// has the commit and the tree, and leaves the blob out.
	blob := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", f.head("apps/hidden")+":payroll.txt"))
	tip := s.commitOn(mine, map[string]string{"extra.txt": "x\n"}, "Reference")
	s.git("", "update-index", "--add", "--cacheinfo", "100644,"+blob+",leak.txt")
	tree := s.git("", "write-tree")
	tip = s.git("", "commit-tree", tree, "-p", mine, "-m", "Leak")
	list := s.git("", "rev-list", "--objects", tip, "^"+mine)
	var wanted []string
	for _, line := range strings.Split(list, "\n") {
		if sha, _, _ := strings.Cut(line, " "); sha != blob {
			wanted = append(wanted, sha)
		}
	}
	pack := s.gitBytes(strings.Join(wanted, "\n")+"\n", "pack-objects", "--stdout", "-q")

	before := f.objects()
	r := f.push(tok, "apps/mine", update("refs/heads/main", mine, tip), pack)
	res := r.results(t)
	if res[0].OK || res[0].Error["code"] != "CROSS_PROJECT_HISTORY" {
		t.Fatalf("a pack that leans on another project's blob was accepted: %s", r.body)
	}
	if text := string(r.body); !strings.Contains(text, blob[:7]) || strings.Contains(text, "leak.txt") {
		t.Errorf("the refusal should name the object the client wrote, and no path: %s", text)
	}
	if after := f.objects(); !sameSet(before, after) {
		t.Errorf("the store gained objects: %v", after)
	}
	if f.head("apps/mine") != mine {
		t.Error("main moved")
	}
	f.noQuarantine()

	// The same push with the blob in the pack is a push of that content, which
	// its sender had: it is the sender's own, and passes this check.
	full := s.honestPack(tip, mine)
	if res := f.push(tok, "apps/mine", update("refs/heads/main", mine, tip), full).results(t); !res[0].OK {
		t.Fatalf("a complete pack: %+v", res)
	}
}

// craftedPack builds a pack by hand: the objects git itself would never send.
type packEntry struct {
	kind int    // 1 commit, 2 tree, 3 blob, 7 ref-delta
	base string // for a ref-delta: the base object's name
	data []byte // the object, or for a ref-delta its delta
}

func craftedPack(t *testing.T, entries []packEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("PACK")
	binary.Write(&b, binary.BigEndian, uint32(2))
	binary.Write(&b, binary.BigEndian, uint32(len(entries)))
	for _, e := range entries {
		size := len(e.data)
		first := byte(e.kind<<4) | byte(size&15)
		size >>= 4
		if size > 0 {
			first |= 0x80
		}
		b.WriteByte(first)
		for size > 0 {
			c := byte(size & 0x7f)
			size >>= 7
			if size > 0 {
				c |= 0x80
			}
			b.WriteByte(c)
		}
		if e.kind == 7 {
			raw, err := hex.DecodeString(e.base)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(raw)
		}
		z := zlib.NewWriter(&b)
		z.Write(e.data)
		z.Close()
	}
	sum := sha1.Sum(b.Bytes())
	b.Write(sum[:])
	return b.Bytes()
}

func varint(n int) []byte {
	var out []byte
	for {
		c := byte(n & 0x7f)
		n >>= 7
		if n > 0 {
			out = append(out, c|0x80)
		} else {
			return append(out, c)
		}
	}
}

func gitObjectName(kind string, data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func TestPushRefusesADeltaAgainstAForeignBase(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	secret := strings.Repeat("salary line number one\n", 200)
	hidden := f.create("apps/hidden", map[string]string{"payroll.txt": secret})
	tok := f.token("t", "agent:t", true, "apps/mine")
	hiddenBlob := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", hidden+":payroll.txt"))
	aBlob := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", mine+":a.txt"))

	// payroll.txt, sent as "the other project's blob, and one more line": a
	// delta against a base that the pack leaves out and the store has.
	extra := "one more\n"
	delta := append(append(varint(len(secret)), varint(len(secret)+len(extra))...),
		0x80|0x10|0x20, byte(len(secret)&0xff), byte(len(secret)>>8), byte(len(extra)))
	delta = append(delta, extra...)
	newBlob := gitObjectName("blob", []byte(secret+extra))
	var tree bytes.Buffer
	for _, e := range []struct{ name, sha string }{{"a.txt", aBlob}, {"payroll.txt", newBlob}} {
		raw, _ := hex.DecodeString(e.sha)
		fmt.Fprintf(&tree, "100644 %s\x00", e.name)
		tree.Write(raw)
	}
	treeName := gitObjectName("tree", tree.Bytes())
	commit := []byte("tree " + treeName + "\nparent " + mine + "\nauthor agent:x <x@agent.clade.invalid> 1700000000 +0000\ncommitter agent:x <x@agent.clade.invalid> 1700000000 +0000\n\nNear copy\n")
	tip := gitObjectName("commit", commit)
	pack := craftedPack(t, []packEntry{{kind: 1, data: commit}, {kind: 2, data: tree.Bytes()}, {kind: 7, base: hiddenBlob, data: delta}})

	// Control: completed from the store (what --fix-thin would do), it is a
	// valid pack, so the refusal below is the server's rule and not a bad pack.
	dir := t.TempDir()
	run := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		cmd.Stdin = bytes.NewReader(pack)
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%v: %s", err, out)
		}
		return err
	}
	if err := run("init", "-q", "--bare"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "objects", "info", "alternates"), []byte(filepath.Join(f.store.GitDir, "objects")+"\n"), 0644)
	if err := run("index-pack", "--stdin"); err == nil || !strings.Contains(err.Error(), "unresolved delta") {
		t.Fatalf("the pack is not thin: %v", err)
	}
	if err := run("index-pack", "--stdin", "--fix-thin", "--strict"); err != nil {
		t.Fatalf("the pack is not a valid thin pack: %v", err)
	}

	before := f.objects()
	r := f.push(tok, "apps/mine", update("refs/heads/main", mine, tip), pack)
	if r.status != 400 || r.code(t) != "CROSS_PROJECT_HISTORY" || !bytes.Contains(r.body, []byte("does not carry")) {
		t.Fatalf("thin pack: %d %s", r.status, r.body)
	}
	if after := f.objects(); !sameSet(before, after) {
		t.Errorf("the store gained objects")
	}
	f.noQuarantine()
	if f.head("apps/mine") != mine {
		t.Error("main moved")
	}
}

func TestPushRefusesAForeignParent(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	f.create("apps/hidden", map[string]string{"h.txt": "h\n"})
	hidden := f.head("apps/hidden")
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(hidden, map[string]string{"m.txt": "m\n"}, "Built on the other project")

	before := f.objects()
	// Leaving the foreign history out of the pack: it is not carried.
	r := f.push(tok, "apps/mine", update("refs/heads/x", "", tip), s.honestPack(tip, mine, hidden))
	if res := r.results(t); res[0].OK || res[0].Error["code"] != "CROSS_PROJECT_HISTORY" {
		t.Fatalf("lean pack: %s", r.body)
	}
	// Carrying it: the commit is another project's, which nothing may build on.
	r = f.push(tok, "apps/mine", update("refs/heads/x", "", tip), s.honestPack(tip, mine))
	if res := r.results(t); res[0].OK || res[0].Error["code"] != "CROSS_PROJECT_HISTORY" {
		t.Fatalf("full pack: %s", r.body)
	}
	if after := f.objects(); !sameSet(before, after) {
		t.Errorf("the store gained objects")
	}
	// A commit named that nobody has gets the same answer as a foreign one.
	r = f.push(tok, "apps/mine", update("refs/heads/x", "", strings.Repeat("c", 40)), nil)
	if res := r.results(t); res[0].OK || res[0].Error["code"] != "CROSS_PROJECT_HISTORY" {
		t.Fatalf("unknown tip: %s", r.body)
	}
	r = f.push(tok, "apps/mine", update("refs/heads/x", "", hidden), nil)
	if res := r.results(t); res[0].OK || res[0].Error["code"] != "CROSS_PROJECT_HISTORY" {
		t.Fatalf("foreign tip: %s", r.body)
	}
	f.noQuarantine()
}

// A push must not tell an object another project has from one nobody has
// (spec 31): a client that could would learn whether specific content, say a
// guessed secret file's hash, exists in the store. Each case below is built
// twice, once naming a foreign object and once a made-up one, and the two
// answers must be the same bytes but for the name the client itself wrote.
func TestPushGivesNoOracleForForeignOrMissingObjects(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	secret := strings.Repeat("salary line number one\n", 200)
	hidden := f.create("apps/hidden", map[string]string{"payroll.txt": secret, "dir/deep.txt": "deep\n"})
	hiddenBlob := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", hidden+":payroll.txt"))
	hiddenTree := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", hidden+":dir"))
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()
	madeUp := strings.Repeat("d", 40)
	for _, name := range []string{hiddenBlob, hiddenTree, hidden, madeUp} {
		if name == "" {
			t.Fatal("no object name")
		}
	}

	mineTree := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", mine+"^{tree}"))
	aBlob := strings.TrimSpace(runGit(t, f.store.GitDir, "rev-parse", mine+":a.txt"))
	// treeWith writes a tree of a.txt and one more entry that points at name,
	// whatever it is, without checking that it exists.
	treeWith := func(mode, kind, name string) string {
		return s.git(fmt.Sprintf("100644 blob %s\ta.txt\n%s %s %s\tother\n", aBlob, mode, kind, name), "mktree", "--missing")
	}
	// commitText is a commit object by hand, since git commit-tree won't name a
	// parent it hasn't got.
	commitText := func(tree string, parents ...string) (string, []byte) {
		text := "tree " + tree + "\n"
		for _, p := range parents {
			text += "parent " + p + "\n"
		}
		text += "author agent:x <x@agent.clade.invalid> 1700000000 +0000\ncommitter agent:x <x@agent.clade.invalid> 1700000000 +0000\n\nCase\n"
		return gitObjectName("commit", []byte(text)), []byte(text)
	}
	packOf := func(entries ...packEntry) []byte { return craftedPack(t, entries) }
	treeData := func(tree string) []byte {
		return s.gitBytes("", "cat-file", "tree", tree)
	}

	type pushCase struct {
		name         string
		foreign, bad pushAttempt
	}
	build := func(treeName string) pushAttempt {
		tree := treeWith("100644", "blob", treeName)
		tip, commit := commitText(tree, mine)
		return pushAttempt{tip: tip, pack: packOf(packEntry{kind: 1, data: commit}, packEntry{kind: 2, data: treeData(tree)}), named: treeName}
	}
	buildSub := func(treeName string) pushAttempt {
		tree := treeWith("040000", "tree", treeName)
		tip, commit := commitText(tree, mine)
		return pushAttempt{tip: tip, pack: packOf(packEntry{kind: 1, data: commit}, packEntry{kind: 2, data: treeData(tree)}), named: treeName}
	}
	buildParent := func(parent string) pushAttempt {
		tip, commit := commitText(mineTree, parent)
		return pushAttempt{tip: tip, pack: packOf(packEntry{kind: 1, data: commit}), named: parent}
	}
	buildDelta := func(base string) pushAttempt {
		extra := "one more\n"
		delta := append(append(varint(len(secret)), varint(len(secret)+len(extra))...),
			0x80|0x10|0x20, byte(len(secret)&0xff), byte(len(secret)>>8), byte(len(extra)))
		delta = append(delta, extra...)
		newBlob := gitObjectName("blob", []byte(secret+extra))
		var tree bytes.Buffer
		for _, e := range []struct{ name, sha string }{{"a.txt", aBlob}, {"payroll.txt", newBlob}} {
			raw, _ := hex.DecodeString(e.sha)
			fmt.Fprintf(&tree, "100644 %s\x00", e.name)
			tree.Write(raw)
		}
		treeName := gitObjectName("tree", tree.Bytes())
		tip, commit := commitText(treeName, mine)
		return pushAttempt{tip: tip, named: base,
			pack: packOf(packEntry{kind: 1, data: commit}, packEntry{kind: 2, data: tree.Bytes()}, packEntry{kind: 7, base: base, data: delta})}
	}
	cases := []pushCase{
		{"tree entry, blob", build(hiddenBlob), build(madeUp)},
		{"tree entry, tree", buildSub(hiddenTree), buildSub(madeUp)},
		{"commit parent", buildParent(hidden), buildParent(madeUp)},
		{"delta base", buildDelta(hiddenBlob), buildDelta(madeUp)},
		{"tip itself", pushAttempt{tip: hidden, named: hidden}, pushAttempt{tip: madeUp, named: madeUp}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := f.objects()
			var answers []string
			for _, attempt := range []pushAttempt{c.foreign, c.bad} {
				r := f.push(tok, "apps/mine", update("refs/heads/x", "", attempt.tip), attempt.pack)
				code := r.code
				var coded string
				if r.status == 200 {
					res := r.results(t)
					if res[0].OK {
						t.Fatalf("the push was accepted: %s", r.body)
					}
					coded, _ = res[0].Error["code"].(string)
				} else {
					coded = code(t)
				}
				if coded != "CROSS_PROJECT_HISTORY" {
					t.Fatalf("code %q: %d %s", coded, r.status, r.body)
				}
				text := string(r.body)
				for _, name := range []string{attempt.tip, attempt.named} {
					text = strings.ReplaceAll(text, name, "<FULL>")
					text = strings.ReplaceAll(text, name[:12], "<SHORT>")
					text = strings.ReplaceAll(text, name[:7], "<SHORT>")
				}
				answers = append(answers, fmt.Sprintf("%d %s", r.status, text))
				if after := f.objects(); !sameSet(before, after) {
					t.Errorf("the store gained objects: %d", len(after)-len(before))
				}
				f.noQuarantine()
			}
			if answers[0] != answers[1] {
				t.Errorf("a foreign object and a made-up one are told apart:\nforeign: %s\nmade-up: %s", answers[0], answers[1])
			}
		})
	}
}

// pushAttempt is a push built to lean on one object it doesn't send.
type pushAttempt struct {
	tip   string
	pack  []byte
	named string // the object it leans on
}

func TestRefusedPushLeavesNoObjectsAndMixedPushKeepsOnlyTheGoodRef(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()

	bad := s.commitOn(mine, map[string]string{".env": "SECRET=1\n"}, "Add env")
	before := f.objects()
	r := f.push(tok, "apps/mine", update("refs/heads/main", mine, bad), s.honestPack(bad, mine))
	res := r.results(t)
	if res[0].OK || res[0].Error["code"] != "IGNORED_FILE_PUSHED" {
		t.Fatalf("an ignored file: %s", r.body)
	}
	if after := f.objects(); !sameSet(before, after) {
		t.Errorf("a refused push left objects: %d new", len(after)-len(before))
	}
	f.noQuarantine()

	// One pack, two refs: the good one is applied, and only its objects are kept.
	good := s.commitOn(mine, map[string]string{"good.txt": "good\n"}, "Good")
	both := s.gitBytes(good+"\n"+bad+"\n^"+mine+"\n", "pack-objects", "--revs", "--stdout", "-q")
	r = f.push(tok, "apps/mine", []serveproto.Update{{Ref: "refs/heads/bad", New: bad}, {Ref: "refs/heads/good", New: good}}, both)
	res = r.results(t)
	if res[0].OK || !res[1].OK {
		t.Fatalf("mixed push: %s", r.body)
	}
	blob := strings.TrimSpace(s.git("", "rev-parse", bad+":.env"))
	for _, sha := range f.objects() {
		if sha == blob || sha == bad {
			t.Errorf("object %s of the refused ref reached the store", sha)
		}
	}
	if f.head("apps/mine") != mine {
		t.Error("main moved")
	}
}

// A delete over the network names the head the client saw. None means it saw no
// such branch, so a branch that exists by now is not that client's to delete.
func TestPushStaleDelete(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(mine, map[string]string{"b.txt": "b\n"}, "B")
	if res := f.push(tok, "apps/mine", update("refs/heads/agent/fix", "", tip), s.honestPack(tip, mine)).results(t); !res[0].OK {
		t.Fatal(res)
	}
	head := func() string {
		return strings.TrimSpace(runGit(t, f.store.GitDir, "for-each-ref", "--format=%(objectname)", "refs/heads/projects/apps/mine/_b/agent/fix"))
	}
	deleted := func() string {
		return strings.TrimSpace(runGit(t, f.store.GitDir, "for-each-ref", "refs/clade/deleted/"))
	}
	for _, old := range []string{mine, ""} {
		for _, dryRun := range []bool{true, false} {
			var body bytes.Buffer
			if err := serveproto.WritePushHeader(&body, serveproto.PushHeader{Updates: update("refs/heads/agent/fix", old, ""), DryRun: dryRun}); err != nil {
				t.Fatal(err)
			}
			res := f.do("POST", "/v1/projects/apps/mine/push", tok, &body).results(t)
			if res[0].OK || res[0].Error["code"] != "HEAD_MOVED" || res[0].Error["retryable"] != true {
				t.Errorf("old %q, dry run %v: %+v", old, dryRun, res)
			}
			if head() != tip || deleted() != "" {
				t.Fatalf("old %q, dry run %v: head %q, deleted %q", old, dryRun, head(), deleted())
			}
		}
	}
	res := f.push(tok, "apps/mine", update("refs/heads/nothing", "", ""), nil).results(t)
	if res[0].OK || res[0].Error["code"] != "BRANCH_NOT_FOUND" {
		t.Errorf("missing branch: %+v", res)
	}
	if res := f.push(tok, "apps/mine", update("refs/heads/agent/fix", tip, ""), nil).results(t); !res[0].OK || res[0].Outcome != "deleted" {
		t.Fatalf("delete at the listed head: %+v", res)
	}
}

func TestPushRulesAndMessages(t *testing.T) {
	f := newFixture(t, nil)
	mine := f.create("apps/mine", map[string]string{"a.txt": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(mine, map[string]string{"b.txt": "b\n"}, "B")
	pack := s.honestPack(tip, mine)

	cases := []struct {
		name string
		u    serveproto.Update
		code string
	}{
		{"tag", serveproto.Update{Ref: "refs/tags/v1", New: tip}, "REF_NOT_ALLOWED"},
		{"other ref", serveproto.Update{Ref: "refs/notes/x", New: tip}, "REF_NOT_ALLOWED"},
		{"bad branch", serveproto.Update{Ref: "refs/heads/../x", New: tip}, "INVALID_BRANCH_NAME"},
		{"delete main", serveproto.Update{Ref: "refs/heads/main", Old: mine}, "CANNOT_DELETE_MAIN"},
		{"stale old", serveproto.Update{Ref: "refs/heads/main", Old: tip, New: tip}, "HEAD_MOVED"},
	}
	for _, c := range cases {
		res := f.push(tok, "apps/mine", []serveproto.Update{c.u}, pack).results(t)
		if res[0].OK || res[0].Error["code"] != c.code {
			t.Errorf("%s: %+v", c.name, res)
		}
	}
	if f.head("apps/mine") != mine {
		t.Error("main moved")
	}
	// A force push over a newer head isn't a fast-forward.
	if res := f.push(tok, "apps/mine", update("refs/heads/main", mine, tip), pack).results(t); !res[0].OK {
		t.Fatal(res)
	}
	other := s.commitOn(mine, map[string]string{"z.txt": "z\n"}, "Z")
	res := f.push(tok, "apps/mine", update("refs/heads/main", tip, other), s.honestPack(other, tip, mine)).results(t)
	if res[0].OK || res[0].Error["code"] != "NON_FAST_FORWARD" {
		t.Errorf("force: %+v", res)
	}
	// A pushed tree object is not a commit.
	tree := s.git("", "rev-parse", tip+"^{tree}")
	r := f.push(tok, "apps/mine", update("refs/heads/t", "", tree), nil)
	if res := r.results(t); res[0].OK {
		t.Errorf("a tree pushed as a commit: %s", r.body)
	}
}

func TestAuthentication(t *testing.T) {
	f := newFixture(t, nil)
	f.create("apps/mine", map[string]string{"a": "a\n"})
	good := f.token("t", "agent:t", true, "apps/mine")
	expiring, _, err := AddToken(context.Background(), f.root, TokenOptions{ID: "old", Actor: engine.Actor{Kind: "agent", ID: "o"}, Projects: []string{"apps/mine"}, Expires: f.now.Add(time.Hour)}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wrong := "clade_" + strings.Repeat("x", 43)

	var answers []string
	for _, tok := range []string{"", wrong, "not even a token"} {
		r := f.refs(tok, "apps/mine")
		if r.status != 401 || r.code(t) != "UNAUTHENTICATED" || r.header.Get("WWW-Authenticate") == "" {
			t.Fatalf("token %q: %d %s", tok, r.status, r.body)
		}
		answers = append(answers, string(r.body))
	}
	if answers[0] != answers[1] || answers[1] != answers[2] {
		t.Errorf("refusals differ: %v", answers)
	}
	// Not even a malformed Authorization header.
	if r := f.do("GET", "/v1/projects/apps/mine/refs", "", nil, "Authorization", "Basic abc"); r.status != 401 {
		t.Errorf("basic auth: %d", r.status)
	}
	if r := f.refs(expiring, "apps/mine"); r.status != 200 {
		t.Fatalf("token before expiry: %d", r.status)
	}
	// Expired: the same answer as an unknown token.
	f.now = f.now.Add(2 * time.Hour)
	expired := f.refs(expiring, "apps/mine")
	if expired.status != 401 || string(expired.body) != answers[1] {
		t.Errorf("expired: %d %s", expired.status, expired.body)
	}
	// Removed while a client works: the next request fails.
	if r := f.refs(good, "apps/mine"); r.status != 200 {
		t.Fatal(r.status)
	}
	if err := RemoveToken(context.Background(), f.root, "t", time.Second); err != nil {
		t.Fatal(err)
	}
	if r := f.refs(good, "apps/mine"); r.status != 401 {
		t.Errorf("after removal: %d", r.status)
	}
	// And a token added later is accepted without a restart.
	late := f.token("late", "agent:late", true, "apps/mine")
	if r := f.refs(late, "apps/mine"); r.status != 200 {
		t.Errorf("new token: %d", r.status)
	}
	// Logs hold the token's id and never a secret, known or not.
	logs := f.log.String()
	for _, secret := range []string{good, expiring, late, wrong, "not even a token"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log contains a token: %q", secret)
		}
	}
	for _, want := range []string{`"token":"t"`, `"code":"UNAUTHENTICATED"`, `"op":"refs"`, `"project":"apps/mine"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s:\n%s", want, logs)
		}
	}
}

func TestBrokenTokenFileServesNobody(t *testing.T) {
	f := newFixture(t, nil)
	f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	if err := os.WriteFile(TokenPath(f.root), []byte("{ broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := f.refs(tok, "apps/mine"); r.status == 200 {
		t.Fatal("a broken token file still serves")
	}
}

func TestReadOnlyToken(t *testing.T) {
	f := newFixture(t, nil)
	head := f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("ro", "agent:ro", false, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(head, map[string]string{"b": "b\n"}, "B")
	r := f.push(tok, "apps/mine", update("refs/heads/main", head, tip), s.honestPack(tip, head))
	if r.status != 403 || r.code(t) != "READ_ONLY_TOKEN" {
		t.Fatalf("push: %d %s", r.status, r.body)
	}
	if f.head("apps/mine") != head {
		t.Error("main moved")
	}
	if r := f.fetch(tok, "apps/mine", []string{head}, nil); r.status != 200 {
		t.Errorf("a read-only token can't fetch: %d", r.status)
	}
	var refs serveproto.Refs
	_ = json.Unmarshal(f.refs(tok, "apps/mine").body, &refs)
	if refs.Write || refs.Actor != "agent:ro" {
		t.Errorf("refs: %+v", refs)
	}
	// A project it can't see is still not found, not forbidden.
	if r := f.push(tok, "apps/other", update("refs/heads/main", head, tip), nil); r.code(t) != "PROJECT_NOT_FOUND" {
		t.Errorf("hidden project: %s", r.body)
	}
}

func TestPayloadTooLarge(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxBody = 4096 })
	head := f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(head, map[string]string{"big.txt": strings.Repeat("x", 9000)}, "Big")
	pack := s.gitBytes(tip+"\n^"+head+"\n", "pack-objects", "--revs", "--stdout", "-q", "--compression=0")
	body := pushBody(t, update("refs/heads/main", head, tip), pack)
	if int64(len(body)) <= 4096 {
		t.Fatalf("test body is only %d bytes", len(body))
	}
	// Declared length: refused before the body is read.
	r := f.do("POST", "/v1/projects/apps/mine/push", tok, bytes.NewReader(body))
	if r.status != 413 || r.code(t) != "PAYLOAD_TOO_LARGE" {
		t.Fatalf("declared: %d %s", r.status, r.body)
	}
	// Undeclared (chunked): refused while it is read.
	r = f.do("POST", "/v1/projects/apps/mine/push", tok, io.MultiReader(bytes.NewReader(body)))
	if r.status != 413 || r.code(t) != "PAYLOAD_TOO_LARGE" {
		t.Fatalf("chunked: %d %s", r.status, r.body)
	}
	if f.head("apps/mine") != head {
		t.Error("main moved")
	}
	f.noQuarantine()
	// A huge fetch body is refused too.
	r = f.do("POST", "/v1/projects/apps/mine/fetch", tok, io.MultiReader(strings.NewReader(`{"wants":["`+strings.Repeat("a", maxSmallBody)+`"]}`)))
	if r.status != 413 || r.code(t) != "PAYLOAD_TOO_LARGE" {
		t.Errorf("fetch body: %d", r.status)
	}
}

func TestServerBusy(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxConcurrent = 1 })
	head := f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")

	// One push that never finishes sending its body holds the only slot.
	pr, pw := io.Pipe()
	done := make(chan reply, 1)
	go func() {
		req, _ := http.NewRequest("POST", f.ts.URL+"/v1/projects/apps/mine/push", pr)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- reply{status: -1}
			return
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		done <- reply{resp.StatusCode, resp.Header, data}
	}()
	var header bytes.Buffer
	_ = serveproto.WritePushHeader(&header, serveproto.PushHeader{Updates: update("refs/heads/x", "", head)})
	go pw.Write(header.Bytes())
	// Nothing else is running, so the push is admitted: give it time to arrive.
	time.Sleep(500 * time.Millisecond)
	select {
	case r := <-done:
		t.Fatalf("the stalled push ended: %d %s", r.status, r.body)
	default:
	}

	deadline := time.Now().Add(10 * time.Second)
	var busy reply
	for time.Now().Before(deadline) {
		busy = f.refs(tok, "apps/mine")
		if busy.status == 503 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if busy.status != 503 {
		pw.Close()
		t.Fatalf("busy: %d %s\nlog:\n%s", busy.status, busy.body, f.log.String())
	}
	if busy.status != 503 || busy.code(t) != "SERVER_BUSY" || busy.errorObject(t)["retryable"] != true || busy.header.Get("Retry-After") == "" {
		t.Fatalf("busy: %d %s", busy.status, busy.body)
	}
	if e := clierr.ExitCode(serveproto.Decode(busy.errorObject(t))); e != 3 {
		t.Errorf("exit code %d", e)
	}
	pw.Close()
	if r := <-done; r.status == -1 {
		t.Error("the stalled request failed at the transport")
	}
	// The slot is free again.
	if r := f.refs(tok, "apps/mine"); r.status != 200 {
		t.Errorf("after: %d", r.status)
	}
}

func TestMalformedRequests(t *testing.T) {
	f := newFixture(t, nil)
	f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/*", "!apps/blocked")

	for _, c := range []struct {
		name, method, path string
		body               string
		status             int
		code               string
	}{
		{"fetch not json", "POST", "/v1/projects/apps/mine/fetch", "{nope", 400, "INVALID_ARGUMENT"},
		{"fetch empty", "POST", "/v1/projects/apps/mine/fetch", "", 400, "INVALID_ARGUMENT"},
		{"push garbage", "POST", "/v1/projects/apps/mine/push", "garbage bytes here", 400, "INVALID_ARGUMENT"},
		{"push empty", "POST", "/v1/projects/apps/mine/push", "", 400, "INVALID_ARGUMENT"},
		{"wrong method", "GET", "/v1/projects/apps/mine/push", "", 400, "INVALID_ARGUMENT"},
		{"post refs", "POST", "/v1/projects/apps/mine/refs", "", 400, "INVALID_ARGUMENT"},
		{"unknown op", "GET", "/v1/projects/apps/mine/files", "", 400, "INVALID_ARGUMENT"},
		{"v2", "GET", "/v2/projects/apps/mine/refs", "", 400, "INVALID_ARGUMENT"},
		{"root", "GET", "/", "", 400, "INVALID_ARGUMENT"},
		{"the token file", "GET", "/.store/serve/tokens.json", "", 400, "INVALID_ARGUMENT"},
		{"traversal", "GET", "/v1/projects/.store/serve/tokens.json/refs", "", 400, "INVALID_PROJECT_ID"},
		{"dotdot", "GET", "/v1/projects/apps/../.store/refs", "", 400, "INVALID_PROJECT_ID"},
		{"encoded slash", "GET", "/v1/projects/apps%2Fmine/refs", "", 400, "INVALID_ARGUMENT"},
		{"uppercase", "GET", "/v1/projects/Apps/mine/refs", "", 400, "INVALID_PROJECT_ID"},
		{"excluded project", "GET", "/v1/projects/apps/blocked/refs", "", 404, "PROJECT_NOT_FOUND"},
	} {
		var body io.Reader
		if c.body != "" {
			body = strings.NewReader(c.body)
		}
		r := f.do(c.method, c.path, tok, body)
		if r.status != c.status || r.code(t) != c.code {
			t.Errorf("%s: %d %s", c.name, r.status, r.body)
		}
		if bytes.Contains(r.body, []byte("sha256")) || bytes.Contains(r.body, []byte(tok)) {
			t.Errorf("%s: the answer shows the token file", c.name)
		}
	}
	// Whatever the push refs say, they are validated like a local push's.
	r := f.push(tok, "apps/mine", []serveproto.Update{{Ref: "refs/heads/x", New: "zzzz"}}, nil)
	if r.status != 400 || r.code(t) != "INVALID_ARGUMENT" {
		t.Errorf("bad sha: %d %s", r.status, r.body)
	}
	r = f.push(tok, "apps/mine", nil, nil)
	if r.status != 400 {
		t.Errorf("no updates: %d", r.status)
	}
	// The tokens never leave the store through an API: the answer to a valid
	// request has no path of the store in it either.
	if r := f.refs(tok, "apps/mine"); bytes.Contains(r.body, []byte(f.root)) {
		t.Error("refs shows the store path")
	}
}

func TestListenRules(t *testing.T) {
	for addr, loopback := range map[string]bool{
		"127.0.0.1:8417": true, "127.5.5.5:1": true, "[::1]:8417": true, "localhost:8417": true,
		"0.0.0.0:8417": false, ":8417": false, "[::]:8417": false, "192.168.1.5:8417": false, "example.com:443": false, "10.0.0.1:1": false,
	} {
		got, err := ListenIsLoopback(addr)
		if err != nil || got != loopback {
			t.Errorf("%s: %v, %v", addr, got, err)
		}
	}
	if _, err := ListenIsLoopback("8417"); err == nil {
		t.Error("a bare port is not host:port")
	}
	f := newFixture(t, nil)
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:8417"} {
		_, err := New(Config{Store: f.store, Tokens: f.srv.cfg.Tokens, Listen: addr})
		e := clierr.From(err)
		if err == nil || e.Code != clierr.InvalidArgument || !strings.Contains(e.Message, "TLS is required") {
			t.Errorf("%s: %v", addr, err)
		}
	}
	if _, err := New(Config{Store: f.store, Tokens: f.srv.cfg.Tokens, Listen: "127.0.0.1:0", TLSCert: "x.pem"}); err == nil {
		t.Error("a certificate without a key")
	}
}

func TestShutdownLetsRequestsFinish(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.ShutdownGrace = 20 * time.Second })
	head := f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	s := f.scratch()
	tip := s.commitOn(head, map[string]string{"b": "b\n"}, "B")
	body := pushBody(t, update("refs/heads/main", head, tip), s.honestPack(tip, head))

	ln, err := f.srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- f.srv.Serve(ctx, ln) }()
	url := "http://" + ln.Addr().String()

	// A push whose body arrives slowly is running when SIGTERM comes.
	pr, pw := io.Pipe()
	got := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("POST", url+"/v1/projects/apps/mine/push", pr)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- -1
			return
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		got <- resp.StatusCode
	}()
	go pw.Write(body[:20])
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(f.log.String(), `"event":"listening"`) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	stop()
	select {
	case <-served:
		t.Fatal("the server exited with a request running")
	case <-time.After(300 * time.Millisecond):
	}
	// New connections are refused while it drains.
	waitRefused(t, ln.Addr().String())
	pw.Write(body[20:])
	pw.Close()
	if status := <-got; status != 200 {
		t.Errorf("the running request got %d", status)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not exit after the last request")
	}
	if f.head("apps/mine") != tip {
		t.Error("the push was lost")
	}
	if !strings.Contains(f.log.String(), `"event":"stopped"`) {
		t.Errorf("log:\n%s", f.log.String())
	}
}

func waitRefused(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, err := (&http.Client{Timeout: time.Second}).Get("http://" + addr + "/")
		if err != nil {
			return
		}
		c.Body.Close()
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the server kept accepting connections while shutting down")
}

func TestShutdownForcesAfterTheGracePeriod(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.ShutdownGrace = 300 * time.Millisecond })
	f.create("apps/mine", map[string]string{"a": "a\n"})
	tok := f.token("t", "agent:t", true, "apps/mine")
	ln, _ := f.srv.Listen()
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- f.srv.Serve(ctx, ln) }()
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() {
		req, _ := http.NewRequest("POST", "http://"+ln.Addr().String()+"/v1/projects/apps/mine/push", pr)
		req.Header.Set("Authorization", "Bearer "+tok)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	go pw.Write([]byte{0, 0})
	time.Sleep(300 * time.Millisecond)
	stop()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the server never gave up on a stalled request")
	}
}

func TestTokenFile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".store"), 0755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	actor := engine.Actor{Kind: "agent", ID: "a"}
	secret, token, err := AddToken(ctx, root, TokenOptions{ID: "a", Actor: actor, Projects: []string{"apps/*"}, Expires: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(TokenPath(root))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("token file mode: %v %v", info, err)
	}
	if dir, _ := os.Stat(filepath.Dir(TokenPath(root))); dir.Mode().Perm()&0077 != 0 {
		t.Errorf("token folder mode %v", dir.Mode())
	}
	data, _ := os.ReadFile(TokenPath(root))
	if bytes.Contains(data, []byte(secret)) || !bytes.Contains(data, []byte(token.SHA256)) || len(secret) < 40 || !strings.HasPrefix(secret, "clade_") {
		t.Errorf("secret %q stored as: %s", secret, data)
	}
	if _, _, err := AddToken(ctx, root, TokenOptions{ID: "a", Actor: actor, Projects: []string{"x"}}, time.Second); err == nil {
		t.Error("duplicate id accepted")
	}
	for _, bad := range []TokenOptions{{ID: "b/c", Actor: actor, Projects: []string{"x"}}, {ID: "b", Projects: []string{"x"}}, {ID: "b", Actor: actor}} {
		if _, _, err := AddToken(ctx, root, bad, time.Second); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	other, _, _ := AddToken(ctx, root, TokenOptions{ID: "b", Actor: actor, Projects: []string{"x"}, ReadOnly: true}, time.Second)
	if other == secret {
		t.Fatal("two tokens are equal")
	}
	file, err := NewTokenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if tk, _ := file.Lookup(secret, now); tk == nil || tk.ID != "a" || !tk.Write {
		t.Errorf("lookup: %+v", tk)
	}
	if tk, _ := file.Lookup(other, now); tk == nil || tk.ID != "b" || tk.Write {
		t.Errorf("lookup: %+v", tk)
	}
	if tk, _ := file.Lookup(secret, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)); tk != nil {
		t.Error("expired token found")
	}
	if tk, _ := file.Lookup(secret+"x", now); tk != nil {
		t.Error("a different secret found")
	}
	list, _ := ListTokens(root)
	if len(list) != 2 || list[0].ID != "a" {
		t.Errorf("list: %+v", list)
	}
	if err := RemoveToken(ctx, root, "a", time.Second); err != nil {
		t.Fatal(err)
	}
	if tk, _ := file.Lookup(secret, now); tk != nil {
		t.Error("removed token found")
	}
	if err := RemoveToken(ctx, root, "a", time.Second); err == nil {
		t.Error("removed twice")
	}
	// Invalid files are refused whole.
	for _, content := range []string{`{"tokens":[{"id":"x","actor":"bob","sha256":"00","projects":["a"]}]}`, `{"tokens":[{"id":"x","actor":"agent:x","sha256":"` + strings.Repeat("0", 64) + `","projects":[]}]}`, `{"tokens":[{"id":"x","actor":"agent:x","sha256":"` + strings.Repeat("0", 64) + `","projects":["a"],"expires":"soon"}]}`} {
		if _, err := ParseTokens([]byte(content)); err == nil {
			t.Errorf("accepted %s", content)
		}
	}
}

func TestParseSizeAndExpiry(t *testing.T) {
	for in, want := range map[string]int64{"512MiB": 512 << 20, "1GiB": 1 << 30, "64KiB": 64 << 10, "1000": 1000, "2MB": 2000000, "10B": 10} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0", "-1MiB", "lots", "1.5GiB", "99999999999TiB"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"2027-03-01T00:00:00Z": time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC),
		"2027-03-01":           time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC),
		"30d":                  now.AddDate(0, 0, 30),
		"12h":                  now.Add(12 * time.Hour),
	} {
		if got, err := ParseExpiry(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"soon", "0d", "-3d", "1x", "d"} {
		if _, err := ParseExpiry(in, now); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}
