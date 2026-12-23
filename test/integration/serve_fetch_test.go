package integration

// What a fetch from a server downloads: only what the clone lacks, however many
// branches it has.

import (
	"bytes"
	bytesorder "encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// packCounter stands in front of a server and notes how many objects the pack
// of each fetch carried.
type packCounter struct {
	mu      sync.Mutex
	objects []int
}

// counting returns a server that answers like s, through a counter.
func (s *testServer) counting(t *testing.T) (*testServer, *packCounter) {
	t.Helper()
	target, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	counter := &packCounter{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if !strings.HasSuffix(resp.Request.URL.Path, "/fetch") || resp.StatusCode != http.StatusOK {
			return nil
		}
		pack, err := io.ReadAll(resp.Body)
		if err != nil || len(pack) < 12 {
			return fmt.Errorf("a pack of %d bytes: %v", len(pack), err)
		}
		counter.mu.Lock()
		counter.objects = append(counter.objects, int(bytesorder.BigEndian.Uint32(pack[8:12])))
		counter.mu.Unlock()
		resp.Body = io.NopCloser(bytes.NewReader(pack))
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	return &testServer{t: t, scheme: "http", addr: strings.TrimPrefix(front.URL, "http://")}, counter
}

// last runs fetch and returns how many objects its one pack carried.
func (p *packCounter) last(t *testing.T, fetch func()) int {
	t.Helper()
	p.mu.Lock()
	before := len(p.objects)
	p.mu.Unlock()
	fetch()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.objects) != before+1 {
		t.Fatalf("%d fetches, want 1", len(p.objects)-before)
	}
	return p.objects[before]
}

// storeImport runs git fast-import in the store; every commit adds the one file
// it is named after.
func storeImport(t *testing.T, root string, commits []struct{ ref, from, name string }) {
	t.Helper()
	var stream bytes.Buffer
	for _, c := range commits {
		fmt.Fprintf(&stream, "commit %s\ncommitter agent:t <t@agent.clade.invalid> 1700000000 +0000\ndata %d\n%s\n", c.ref, len(c.name), c.name)
		if c.from != "" {
			fmt.Fprintf(&stream, "from %s\n", c.from)
		}
		fmt.Fprintf(&stream, "M 100644 inline %s\ndata %d\n%s\n\n", c.name, len(c.name), c.name)
	}
	gitInput(t, filepath.Join(root, ".store", "repo.git"), gitEnv(t), stream.String(), "fast-import", "--quiet")
}

func TestServeFetchDownloadsOnlyWhatIsNewInAManyBranchClone(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	tok := token(t, root, "t", "agent:t", "--project", "apps/site")
	base := gitRun(t, root, "rev-parse", mainRef("apps/site"))
	ref := func(name string) string { return "refs/heads/projects/apps/site/_b/" + name }

	// 1,000 branches, each with a commit of its own; "long" has twenty.
	var commits []struct{ ref, from, name string }
	for i := 0; i < 999; i++ {
		commits = append(commits, struct{ ref, from, name string }{ref(fmt.Sprintf("b%03d", i)), base, fmt.Sprintf("b%03d", i)})
	}
	for i := 0; i < 20; i++ {
		c := struct{ ref, from, name string }{ref: ref("long"), name: fmt.Sprintf("long%02d", i)}
		if i == 0 {
			c.from = base
		}
		commits = append(commits, c)
	}
	storeImport(t, root, commits)
	// A choice of haves by hash would leave this one out: make it one that sorts
	// late among the heads.
	late := func() bool {
		heads := strings.Fields(gitRun(t, root, "for-each-ref", "--format=%(objectname)", "refs/heads/projects/apps/site"))
		slices.Sort(heads)
		return slices.Index(heads, gitRun(t, root, "rev-parse", ref("long"))) >= 256
	}
	for i := 20; !late(); i++ {
		storeImport(t, root, []struct{ ref, from, name string }{{ref("long"), ref("long") + "^0", fmt.Sprintf("long%02d", i)}})
	}

	s, fetched := startServer(t, root).counting(t)
	c := s.mustClone(t, tok, "apps/site")
	storeImport(t, root, []struct{ ref, from, name string }{{ref("long"), ref("long") + "^0", "one-more"}})
	got := fetched.last(t, func() { c.mustGit("fetch", "-q", "origin") })
	// The commit, its tree and the new file.
	if got != 3 {
		t.Errorf("the fetch of one new commit carried %d objects", got)
	}
	c.mustGit("fsck", "--connectivity-only")
	if c.mustGit("rev-parse", "origin/long") != gitRun(t, root, "rev-parse", ref("long")) {
		t.Error("origin/long is behind")
	}
}

func TestServeFetchOfAForkAndAShallowClone(t *testing.T) {
	t.Parallel()
	root := seeded(t)
	mustRun(t, root, "fork", "apps/site", "apps/fork")
	tok := token(t, root, "t", "agent:t", "--project", "apps/*")
	s, fetched := startServer(t, root).counting(t)

	f := s.mustClone(t, tok, "apps/fork")
	storeImport(t, root, []struct{ ref, from, name string }{{mainRef("apps/site"), mainRef("apps/site") + "^0", "template"}})
	if got := fetched.last(t, func() { f.mustGit("fetch", "-q", "upstream") }); got != 3 {
		t.Errorf("the upstream's new commit carried %d objects", got)
	}
	f.mustGit("merge", "-q", "--no-edit", "upstream/main")

	// A shallow copy of a clone, pointed at the server.
	full := s.mustClone(t, tok, "apps/site")
	shallow := &clone{t: t, dir: filepath.Join(t.TempDir(), "shallow"), env: full.env}
	full.mustGit("clone", "-q", "--depth", "1", "file://"+full.dir, shallow.dir)
	shallow.mustGit("config", "remote.origin.url", "clade::http://"+s.addr+"/apps/site")
	shallow.mustGit("config", "clade.project", "apps/site")
	if _, err := os.Stat(filepath.Join(shallow.dir, ".git", "shallow")); err != nil {
		t.Fatal(err)
	}
	storeImport(t, root, []struct{ ref, from, name string }{{mainRef("apps/site"), mainRef("apps/site") + "^0", "later"}})
	if got := fetched.last(t, func() { shallow.mustGit("fetch", "-q", "origin") }); got != 3 {
		t.Errorf("the shallow clone's fetch carried %d objects", got)
	}
	shallow.mustGit("fsck", "--connectivity-only")
}
