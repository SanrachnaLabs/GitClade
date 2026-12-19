package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Lineage (roadmap spec 20): who a project's parent is, read from the project's
// own main history, walking first parents from its head. The cache in
// .store/lineage/<project>.json only saves that walk; it is never trusted over
// history (see lineageCacheValid).

// LineageParent is the project and branch a project was forked from, and the
// commit it started at: the Clade-Forked-From trailer of its fork commit.
type LineageParent struct{ Project, Branch, Commit string }

// Emancipation is the commit that took a project off its parent (spec 23).
// Reason is the commit's message body.
type Emancipation struct {
	Commit string
	At     time.Time
	Actor  string
	Reason string
}

// Lineage is what history says about a project's parent. Parent is nil for a
// project that was not forked. Emancipated is nil while the project follows
// its parent; it has a parent but no upstream otherwise.
type Lineage struct {
	ForkCommit  string
	Parent      *LineageParent
	Emancipated *Emancipation
}

// Upstream is the parent while the project follows it.
func (l Lineage) Upstream() *LineageParent {
	if l.Parent == nil || l.Emancipated != nil {
		return nil
	}
	return l.Parent
}

// lineageRecord is a Lineage with the main head it was last known to be true at.
type lineageRecord struct {
	Lineage
	CheckedHead string
}

// lineageOps are the commit ops that can change a Lineage. update and
// update-skip merge the parent in and never change who the parent is.
var lineageOps = map[string]bool{"fork": true, "emancipate": true, "rejoin": true}

// lineageCheckLimit bounds the commits one cache validity check reads. Past it
// the cache is simply rebuilt.
const lineageCheckLimit = 500

// lineageWorkers bounds the git processes running at once when many projects
// need their lineage read.
const lineageWorkers = 8

func (s *Store) lineagePath(project string) string {
	return filepath.Join(s.Root, ".store", "lineage", filepath.FromSlash(project)+".json")
}

var hexSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// parseForkedFrom reads a Clade-Forked-From value, <project>@<branch>@<sha>.
func parseForkedFrom(value string) (LineageParent, bool) {
	parts := strings.Split(value, "@")
	if len(parts) != 3 || validate.ProjectID(parts[0]) != nil || validate.BranchName(parts[1]) != nil || !hexSHA.MatchString(parts[2]) {
		return LineageParent{}, false
	}
	return LineageParent{Project: parts[0], Branch: parts[1], Commit: parts[2]}, true
}

func newEmancipation(c git.Commit) *Emancipation {
	actor := c.Actor
	if actor == "" {
		actor = c.Author
	}
	return &Emancipation{Commit: c.SHA, At: c.Time, Actor: actor, Reason: strings.TrimSpace(c.Body)}
}

// walkLineage reads a Lineage from history, newest commit first, along first
// parents only (spec 20, "The lineage rule"):
//
//  1. the first emancipate or rejoin decides whether the project follows its
//     parent; older ones don't matter;
//  2. the first fork commit names the parent, and ends the walk, so the
//     template's own history (and its own fork commit) is never read;
//  3. a root commit reached first means the project was not forked.
//
// Merges and updates keep the target as first parent, so neither a merged
// branch nor an update's second parent can be mistaken for the project's own
// history. The walk is chunked: its cost follows the project's own commits.
func (s *Store) walkLineage(ctx context.Context, head string) (Lineage, error) {
	ex := s.Executor()
	var w lineageWalk
	start, chunk := head, 100
	for start != "" {
		commits, ok, err := ex.FirstParentLog(ctx, start, "", chunk)
		if err != nil {
			return Lineage{}, err
		}
		if !ok || len(commits) == 0 {
			return Lineage{}, &clierr.Error{Code: clierr.Internal, Message: "could not read history from commit " + start}
		}
		for _, c := range commits {
			if w.step(c) {
				return w.result, nil
			}
		}
		last := commits[len(commits)-1]
		start = ""
		if len(last.Parents) > 0 {
			start = last.Parents[0]
		}
		chunk = min(chunk*2, 2000)
	}
	return Lineage{}, nil
}

// lineageWalk is the lineage rule as a state machine over commits, newest
// first. The per-project walk (walkLineage) and the batched one (lineageBatch)
// both feed it, so they cannot disagree about what history says.
type lineageWalk struct {
	result       Lineage
	emancipation *Emancipation
	decided      bool
}

// step takes the next commit and reports whether the walk is over.
func (w *lineageWalk) step(c git.Commit) (done bool) {
	switch c.Op {
	case "emancipate":
		if !w.decided {
			w.emancipation, w.decided = newEmancipation(c), true
		}
	case "rejoin":
		w.decided = true
	case "fork":
		if parent, ok := parseForkedFrom(c.ForkedFrom); ok {
			w.result = Lineage{ForkCommit: c.SHA, Parent: &parent, Emancipated: w.emancipation}
		}
		return true
	}
	return false
}

// lineageFile is the cache's JSON form.
type lineageFile struct {
	ForkCommit  string             `json:"fork_commit"`
	Parent      *lineageParentFile `json:"parent"`
	Emancipated *emancipationFile  `json:"emancipated"`
	CheckedHead string             `json:"checked_head"`
}

type lineageParentFile struct {
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
}

type emancipationFile struct {
	Commit string `json:"commit"`
	At     string `json:"at"`
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
}

func (r lineageRecord) file() lineageFile {
	f := lineageFile{ForkCommit: r.ForkCommit, CheckedHead: r.CheckedHead}
	if r.Parent != nil {
		f.Parent = &lineageParentFile{Project: r.Parent.Project, Branch: r.Parent.Branch, Commit: r.Parent.Commit}
	}
	if e := r.Emancipated; e != nil {
		f.Emancipated = &emancipationFile{Commit: e.Commit, At: e.At.UTC().Format(time.RFC3339), Actor: e.Actor, Reason: e.Reason}
	}
	return f
}

// decodeLineage checks a cache file's shape; anything unexpected is an error,
// and the caller then walks history instead.
func decodeLineage(data []byte) (lineageRecord, error) {
	var f lineageFile
	if err := json.Unmarshal(data, &f); err != nil {
		return lineageRecord{}, err
	}
	if !hexSHA.MatchString(f.CheckedHead) {
		return lineageRecord{}, errors.New("checked_head is not a commit")
	}
	rec := lineageRecord{CheckedHead: f.CheckedHead}
	if f.Parent == nil {
		if f.ForkCommit != "" || f.Emancipated != nil {
			return lineageRecord{}, errors.New("a project without a parent has a fork commit or emancipation")
		}
		return rec, nil
	}
	parent, ok := parseForkedFrom(f.Parent.Project + "@" + f.Parent.Branch + "@" + f.Parent.Commit)
	if !ok || !hexSHA.MatchString(f.ForkCommit) {
		return lineageRecord{}, errors.New("invalid parent or fork_commit")
	}
	rec.ForkCommit, rec.Parent = f.ForkCommit, &parent
	if e := f.Emancipated; e != nil {
		at, err := time.Parse(time.RFC3339, e.At)
		if err != nil || !hexSHA.MatchString(e.Commit) {
			return lineageRecord{}, errors.New("invalid emancipated record")
		}
		rec.Emancipated = &Emancipation{Commit: e.Commit, At: at.UTC(), Actor: e.Actor, Reason: e.Reason}
	}
	return rec, nil
}

// readLineageCache returns nil for a missing, unreadable or malformed cache:
// all three are rebuilt from history. Cache files are read without a lock.
func (s *Store) readLineageCache(project string) *lineageRecord {
	data, err := os.ReadFile(s.lineagePath(project))
	if err != nil {
		return nil
	}
	rec, err := decodeLineage(data)
	if err != nil {
		return nil
	}
	return &rec
}

// writeLineageCache replaces the cache atomically: temp file, fsync, rename,
// fsync of the folder. A reader sees the old file or the new one, never half.
func (s *Store) writeLineageCache(project string, rec lineageRecord) error {
	return s.putLineageCache(project, rec, true)
}

// putLineageCache is writeLineageCache, with durable choosing whether the file
// and the folder are fsynced. A bulk rebuild (a fleet view on cold caches,
// maintain) turns it off: each fsync costs several milliseconds, a thousand of
// them were most of a cold `forks --templates`, and the cache only saves a
// walk. Rename still makes the replacement atomic, and a file a crash left
// empty or torn fails decodeLineage and is rebuilt from history, as a
// missing one is.
func (s *Store) putLineageCache(project string, rec lineageRecord, durable bool) (err error) {
	path := s.lineagePath(project)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return storeIOError("create lineage cache directory", dir, err)
	}
	data, err := json.Marshal(rec.file())
	if err != nil {
		return err
	}
	tmpDir := filepath.Join(s.Root, ".store", "tmp")
	tmp, err := os.CreateTemp(tmpDir, "lineage-")
	if err != nil {
		return storeIOError("create lineage cache", tmpDir, err)
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	_, err = tmp.Write(append(data, '\n'))
	if err == nil && durable {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0644)
	}
	if err != nil {
		return storeIOError("write lineage cache", tmp.Name(), err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return storeIOError("save lineage cache", path, err)
	}
	if durable {
		if d, openErr := os.Open(dir); openErr == nil {
			_ = d.Sync()
			d.Close()
		}
	}
	return nil
}

// lineageCacheValid is the validity rule of spec 20, checked against history:
// the cache is good while the head it was checked at is still on the
// first-parent chain of main's head, and none of the commits since carries a
// lineage op. That is one bounded git log over the new commits only.
//
// "On the first-parent chain" is stricter than "an ancestor". A fast-forward
// merge of a branch that had merged main in leaves the old head only as a
// second parent, so a plain ancestor test would trust a cache whose
// emancipate commit the walk no longer sees. It's checked by the oldest new
// commit having the checked head as its first parent.
func (s *Store) lineageCacheValid(ctx context.Context, rec lineageRecord, head string) (bool, error) {
	if rec.CheckedHead == head {
		return true, nil
	}
	commits, ok, err := s.Executor().FirstParentLog(ctx, head, rec.CheckedHead, lineageCheckLimit)
	if err != nil || !ok || len(commits) == 0 {
		return false, err
	}
	oldest := commits[len(commits)-1]
	if len(oldest.Parents) == 0 || oldest.Parents[0] != rec.CheckedHead {
		return false, nil
	}
	for _, c := range commits {
		if lineageOps[c.Op] {
			return false, nil
		}
	}
	return true, nil
}

// lineageOutcome says how a lineage was found.
type lineageOutcome struct {
	// Wrote is true when the cache file was written.
	Wrote bool
}

// lineageOf returns the lineage of a project whose main is at head. A valid
// cache saves the walk; a missing, stale or unreadable one is rebuilt from
// history. With writeBack the cache is brought up to head afterwards, so the
// next call has nothing to check; that write is best-effort, because the
// cache only ever saves work.
func (s *Store) lineageOf(ctx context.Context, project, head string, writeBack bool) (Lineage, lineageOutcome, error) {
	return s.readLineage(ctx, project, head, writeBack, nil)
}

func (s *Store) readLineage(ctx context.Context, project, head string, writeBack bool, batch *lineageBatch) (Lineage, lineageOutcome, error) {
	cacheValid, walk := s.lineageCacheValid, s.walkLineage
	if batch != nil {
		cacheValid, walk = batch.cacheValid, batch.walk
	}
	var outcome lineageOutcome
	if rec := s.readLineageCache(project); rec != nil {
		valid, err := cacheValid(ctx, *rec, head)
		if err != nil {
			return Lineage{}, outcome, err
		}
		if valid {
			if writeBack && rec.CheckedHead != head {
				rec.CheckedHead = head
				outcome.Wrote = s.putLineageCache(project, *rec, batch == nil) == nil
			}
			return rec.Lineage, outcome, nil
		}
	}
	lineage, err := walk(ctx, head)
	if err != nil {
		return Lineage{}, outcome, err
	}
	if writeBack {
		outcome.Wrote = s.putLineageCache(project, lineageRecord{Lineage: lineage, CheckedHead: head}, batch == nil) == nil
	}
	return lineage, outcome, nil
}

// parallelDo runs fn for 0..count-1, at most workers at a time, and returns
// the first error, cancelling the rest.
func parallelDo(ctx context.Context, count, workers int, fn func(context.Context, int) error) error {
	if count == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	next := make(chan int)
	for w := 0; w < min(workers, count); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := fn(ctx, i); err != nil {
					mu.Lock()
					if first == nil {
						first = err
						cancel()
					}
					mu.Unlock()
				}
			}
		}()
	}
	for i := 0; i < count; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}

// member is one live project in the family index.
type member struct {
	Project string
	Head    string // main's head
	Updated time.Time
	Lineage Lineage
}

// family is every live project with its lineage: the index forks, info and
// maintain work from. Heads are one snapshot of the refs.
type family struct {
	// branches maps "<project>@<branch>" to its head.
	branches  map[string]string
	members   []*member // by project path
	byProject map[string]*member
	// children maps a parent project to the members whose parent it is,
	// whatever the parent branch, by project path.
	children map[string][]*member
}

func (f *family) head(project, branch string) (string, bool) {
	head, ok := f.branches[project+"@"+branch]
	return head, ok
}

// loadFamily reads every project's lineage. With cache files that are current
// (the usual case) that costs the one ref listing and one file read per
// project; a project whose main moved since its cache was written costs one
// bounded git log, run a few at a time, and its cache is brought up to date.
func (s *Store) loadFamily(ctx context.Context) (*family, error) {
	branches, err := s.Executor().AllBranches(ctx)
	if err != nil {
		return nil, err
	}
	f := &family{branches: make(map[string]string, len(branches)), byProject: map[string]*member{}, children: map[string][]*member{}}
	for _, b := range branches {
		f.branches[b.Project+"@"+b.Branch] = b.Head
		if b.Branch == MainBranch {
			m := &member{Project: b.Project, Head: b.Head, Updated: b.Updated}
			f.members = append(f.members, m)
			f.byProject[b.Project] = m
		}
	}
	sort.Slice(f.members, func(i, j int) bool { return f.members[i].Project < f.members[j].Project })
	batch := s.newLineageBatch()
	defer batch.Close()
	err = parallelDo(ctx, len(f.members), lineageWorkers, func(ctx context.Context, i int) error {
		m := f.members[i]
		lineage, _, err := s.readLineage(ctx, m.Project, m.Head, true, batch)
		m.Lineage = lineage
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, m := range f.members {
		if m.Lineage.Parent != nil {
			f.children[m.Lineage.Parent.Project] = append(f.children[m.Lineage.Parent.Project], m)
		}
	}
	return f, nil
}

// LineageInfo is a project's lineage as the commands show it.
type LineageInfo struct {
	Lineage
	// Forks counts the projects whose parent this project is (non-deleted,
	// any parent branch).
	Forks int
}

// Lineage reads one project's lineage, and how many forks it has.
func (s *Store) Lineage(ctx context.Context, project string) (LineageInfo, error) {
	if err := validate.ProjectID(project); err != nil {
		return LineageInfo{}, err
	}
	f, err := s.loadFamily(ctx)
	if err != nil {
		return LineageInfo{}, err
	}
	m := f.byProject[project]
	if m == nil {
		if _, err := s.Executor().ProjectHead(ctx, project); err != nil {
			return LineageInfo{}, err
		}
		return LineageInfo{}, &clierr.Error{Code: clierr.ProjectNotFound, Message: "project " + project + " does not exist"}
	}
	return LineageInfo{Lineage: m.Lineage, Forks: len(f.children[project])}, nil
}

// refreshLineage walks every project's history and rewrites each cache that is
// missing, unreadable, behind main's head or different from what history says,
// and counts the cache files it wrote; maintain calls it. Unlike the commands
// that read lineage it never takes a cache's word for anything: this is where
// a cache that disagrees with history is put right (spec 20).
func (s *Store) refreshLineage(ctx context.Context) (int, error) {
	branches, err := s.Executor().AllBranches(ctx)
	if err != nil {
		return 0, err
	}
	var mains []git.ProjectBranch
	for _, b := range branches {
		if b.Branch == MainBranch {
			mains = append(mains, b)
		}
	}
	var mu sync.Mutex
	written := 0
	batch := s.newLineageBatch()
	defer batch.Close()
	err = parallelDo(ctx, len(mains), lineageWorkers, func(ctx context.Context, i int) error {
		project, head := mains[i].Project, mains[i].Head
		truth, err := batch.walk(ctx, head)
		if err != nil {
			return err
		}
		if rec := s.readLineageCache(project); rec != nil && rec.CheckedHead == head && lineageDifference(rec.Lineage, truth) == "" {
			return nil
		}
		if s.putLineageCache(project, lineageRecord{Lineage: truth, CheckedHead: head}, false) == nil {
			mu.Lock()
			written++
			mu.Unlock()
		}
		return nil
	})
	return written, err
}

// lineage (a verify step) reports caches whose content disagrees with what history says
// (info, stale_lineage). A cache that is merely behind main's head but says
// the right thing is fine: it is brought up to date by the next command that
// needs it.
func (v *verifier) lineage(ctx context.Context, live map[string]string, projects map[string]bool) error {
	var names []string
	for project := range projects {
		names = append(names, project)
	}
	sort.Strings(names)
	type finding struct{ subject, detail string }
	findings := make([]*finding, len(names))
	batch := v.s.newLineageBatch()
	defer batch.Close()
	err := parallelDo(ctx, len(names), lineageWorkers, func(ctx context.Context, i int) error {
		project := names[i]
		path := v.s.lineagePath(project)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil // no cache is fine: it is rebuilt when needed
		}
		rel := ".store/lineage/" + project + ".json"
		if err != nil {
			return storeIOError("read lineage cache", path, err)
		}
		rec, decodeErr := decodeLineage(data)
		if decodeErr != nil {
			findings[i] = &finding{project, rel + " is unreadable (" + decodeErr.Error() + "); the next forks or maintain rebuilds it from history"}
			return nil
		}
		truth, err := batch.walk(ctx, live[project+"@"+MainBranch])
		if err != nil {
			return err
		}
		if diff := lineageDifference(rec.Lineage, truth); diff != "" {
			findings[i] = &finding{project, rel + " " + diff + "; maintain rewrites it from history"}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, f := range findings {
		if f != nil {
			v.add(IssueStaleLineage, f.subject, f.detail)
		}
	}
	return nil
}

// lineageDifference says how a cached lineage differs from the walked one, or
// "" when they agree.
func lineageDifference(cached, truth Lineage) string {
	describe := func(l Lineage) string {
		if l.Parent == nil {
			return "no parent"
		}
		text := "parent " + l.Parent.Project + "@" + l.Parent.Branch + "@" + l.Parent.Commit[:12]
		if l.Emancipated != nil {
			text += ", emancipated by " + l.Emancipated.Commit[:12]
		}
		return text
	}
	same := cached.ForkCommit == truth.ForkCommit && (cached.Parent == nil) == (truth.Parent == nil) &&
		(cached.Emancipated == nil) == (truth.Emancipated == nil)
	if same && cached.Parent != nil {
		same = *cached.Parent == *truth.Parent
	}
	if same && cached.Emancipated != nil {
		same = cached.Emancipated.Commit == truth.Emancipated.Commit
	}
	if same {
		return ""
	}
	return fmt.Sprintf("says %s, but history says %s", describe(cached), describe(truth))
}
