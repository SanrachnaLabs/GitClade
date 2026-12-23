package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// What clade serve does with the store (roadmap spec 31). Every operation here
// is the engine's own code under the engine's own locks: the server adds the
// network, the tokens and their scope, and nothing else. Nothing in this file
// takes a project name from anywhere but the caller, which has already checked
// the token's scope for it.

func (s *Store) storeConfig() git.Config { return git.Config{Root: s.Root, GitDir: s.GitDir} }

// QuarantineDir is the folder pushed packs are indexed in, one per request.
func (s *Store) quarantineParent() string { return filepath.Join(s.Root, ".store", "tmp") }

// maxServeHaves is how many haves of a fetch are looked at; the rest are
// ignored, which only costs a larger pack. Against 10,000 branches that many add
// under half a second to a fetch, and 100,000 would add six. Wants and pushed
// refs have no count limit: the server bounds the size of the request instead.
const maxServeHaves = 10_000

// ServeUpstream is the branch a project follows, as a client sees it.
type ServeUpstream struct {
	Project, Branch, SHA string
}

// ServeRefs is the answer to a client's `list`: a project's branches and the
// upstream branch it follows (none when it has no parent, or is emancipated).
type ServeRefs struct {
	Project  string
	Head     string
	Branches []RemoteRef
	Upstream *ServeUpstream
}

// ServeRefs lists a project for a client. The caller has made sure the token
// may see project.
func (s *Store) ServeRefs(ctx context.Context, project string) (ServeRefs, error) {
	if err := validate.ProjectID(project); err != nil {
		return ServeRefs{}, err
	}
	view, err := s.RemoteView(ctx, project, project)
	if err != nil {
		return ServeRefs{}, err
	}
	refs := ServeRefs{Project: project, Head: view.Head, Branches: view.Branches}
	up, _, err := s.followedUpstream(ctx, project)
	if err != nil {
		return ServeRefs{}, err
	}
	if up != nil {
		head, err := s.Executor().BranchHead(ctx, up.Project, up.Branch)
		if err != nil {
			return ServeRefs{}, err
		}
		refs.Upstream = &ServeUpstream{Project: up.Project, Branch: up.Branch, SHA: head}
	}
	return refs, nil
}

// ServeUpstreamRefs lists the one branch project follows, read-only: the
// listing of the clone's upstream remote. It is PROJECT_NOT_FOUND when the
// project follows nothing, as a clone of it has no upstream remote then.
func (s *Store) ServeUpstreamRefs(ctx context.Context, project string) (ServeRefs, error) {
	refs, err := s.ServeRefs(ctx, project)
	if err != nil {
		return ServeRefs{}, err
	}
	if refs.Upstream == nil {
		return ServeRefs{}, &clierr.Error{Code: clierr.ProjectNotFound, Message: "project " + project + " has no upstream",
			Data: map[string]any{"project": project}}
	}
	up := refs.Upstream
	return ServeRefs{Project: up.Project, Head: up.Branch, Branches: []RemoteRef{{Name: up.Branch, SHA: up.SHA}}}, nil
}

// visibleTips are the commits a client of project may read the history of:
// every live branch of the project and the upstream branch it follows.
func (s *Store) visibleTips(ctx context.Context, project string) ([]string, error) {
	refs, err := s.ServeRefs(ctx, project)
	if err != nil {
		return nil, err
	}
	tips := make([]string, 0, len(refs.Branches)+1)
	for _, branch := range refs.Branches {
		tips = append(tips, branch.SHA)
	}
	if refs.Upstream != nil {
		tips = append(tips, refs.Upstream.SHA)
	}
	return tips, nil
}

// ServeFetch writes to w a pack of the objects reachable from wants that the
// client lacks. This is where isolation is enforced (spec 31):
//
//   - every want must be a commit in the history of the project's branches or
//     of its upstream branch, else the whole request is refused, with the same
//     answer whether the commit belongs to another project or doesn't exist;
//   - a have that is not in that same history is dropped before pack-objects
//     runs. A have that reached it would change what the pack holds (objects
//     reachable from it are left out) and would let a delta be built against an
//     object the client can't be known to have, which leaks its content.
//
// It returns how many bytes of pack were written; an error with none written
// can still be answered as a plain error.
func (s *Store) ServeFetch(ctx context.Context, project string, wants, haves []string, w io.Writer) (written int64, err error) {
	if err := validate.ProjectID(project); err != nil {
		return 0, err
	}
	if len(wants) == 0 {
		return 0, &clierr.Error{Code: clierr.InvalidArgument, Message: "a fetch names at least one commit"}
	}
	if len(haves) > maxServeHaves {
		haves = haves[:maxServeHaves]
	}
	for _, sha := range append(append([]string(nil), wants...), haves...) {
		if !git.ValidObjectName(sha) {
			return 0, &clierr.Error{Code: clierr.InvalidArgument, Message: "commits are named by their full object name"}
		}
	}
	tips, err := s.visibleTips(ctx, project)
	if err != nil {
		return 0, err
	}
	ex := s.Executor()
	wants = dedupe(wants)
	types, err := ex.ObjectTypes(ctx, wants)
	if err != nil {
		return 0, err
	}
	var refused []string
	var commits []string
	for _, sha := range wants {
		if types[sha] == "commit" {
			commits = append(commits, sha)
		} else {
			refused = append(refused, sha)
		}
	}
	outside, err := ex.NotReachable(ctx, commits, tips)
	if err != nil {
		return 0, err
	}
	refused = append(refused, outside...)
	if len(refused) > 0 {
		return 0, notInProject(project, refused)
	}
	// Drop every have the project can't see. A have that isn't a commit of the
	// store at all is dropped too: the client may simply have newer objects.
	haves = dedupe(haves)
	htypes, err := ex.ObjectTypes(ctx, haves)
	if err != nil {
		return 0, err
	}
	var candidates []string
	for _, sha := range haves {
		if htypes[sha] == "commit" {
			candidates = append(candidates, sha)
		}
	}
	hidden, err := ex.NotReachable(ctx, candidates, tips)
	if err != nil {
		return 0, err
	}
	drop := map[string]bool{}
	for _, sha := range hidden {
		drop[sha] = true
	}
	var allowed []string
	for _, sha := range candidates {
		if !drop[sha] {
			allowed = append(allowed, sha)
		}
	}
	counter := &countingWriter{w: w}
	err = ex.StreamPack(ctx, counter, wants, allowed)
	return counter.n, err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func notInProject(project string, shas []string) error {
	shas = dedupe(shas)
	data := map[string]any{"commits": shas}
	message := "commit " + shas[0] + " isn't in the history of project " + project
	if len(shas) > 1 {
		message = fmt.Sprintf("%d commits aren't in the history of project %s", len(shas), project)
	}
	return &clierr.Error{Code: clierr.InvalidArgument, Message: message, Data: data}
}

func dedupe(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := values[:0:0]
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// PushUpdate is one ref of a push to a server: the client's old value of the
// ref, the commit to move it to ("" deletes it), and the ref's name.
type PushUpdate struct {
	Ref, Old, New string
}

// PushOutcome is what became of one ref. Err is its refusal, if any.
type PushOutcome struct {
	Update PushUpdate
	Result ReceiveResult
	Err    error
}

// ServePush applies a push made over the network: the pack goes into a
// quarantine, every ref is checked with the rules of a local push (spec 30),
// and only the objects of a ref that passed reach the store: under that ref's
// locks, after its last check, just before it moves. A refused ref leaves
// nothing behind; a crash or an I/O error after the copy may leave objects.
//
// The pack is indexed without --fix-thin, so it can't lean on objects it
// didn't carry, and the objects a push brings (everything reachable from the
// new commit and not from the project's branches or its upstream) must all be
// in the pack: a pushed tree can't point at a blob of another project by name.
// pack is nil when the client sent no objects. A request-level failure (a pack
// git refuses, a body over the limit) is err; a refused ref is its outcome.
func (s *Store) ServePush(ctx context.Context, opts Options, project string, updates []PushUpdate, pack io.Reader, dryRun bool) ([]PushOutcome, error) {
	if err := validate.ProjectID(project); err != nil {
		return nil, err
	}
	if len(updates) == 0 {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "a push updates at least one ref"}
	}
	for _, u := range updates {
		if (u.New != "" && !git.ValidObjectName(u.New)) || (u.Old != "" && !git.ValidObjectName(u.Old)) {
			return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "a push names commits by their full object name"}
		}
	}
	if _, err := s.Executor().ProjectHead(ctx, project); err != nil {
		return nil, err
	}
	q, err := git.NewQuarantine(s.quarantineParent())
	if err != nil {
		return nil, storeIOError("create a quarantine", s.quarantineParent(), err)
	}
	defer q.Remove()
	if pack != nil {
		tracked := &trackedReader{r: pack}
		if err := q.IndexPack(ctx, s.storeConfig(), tracked); err != nil {
			return nil, packRefusal(tracked.err, err)
		}
	}
	var tips []string
	for _, u := range updates {
		if u.New != "" {
			tips = append(tips, u.New)
		}
	}
	push := s.NewPush(tips)
	outcomes := make([]PushOutcome, len(updates))
	// told is set once a ref moved or was refused: an interrupt must then not
	// replace the answers per ref with one error.
	told := false
	for i, u := range updates {
		var result ReceiveResult
		err := ctx.Err()
		if err == nil {
			result, err = push.Receive(ctx, opts, ReceiveRequest{Project: project, Dst: u.Ref, Commit: u.New, Expected: u.Old, Quarantine: q, DryRun: dryRun})
		}
		// A ref ends with the context's error only if it was not changed: a
		// write that has started on a branch finishes (04 §6).
		if Interrupted(err) {
			if !told {
				return nil, err
			}
			err = PushInterrupted(u.Ref)
		}
		told = told || err != nil || result.Changed()
		outcomes[i] = PushOutcome{Update: u, Result: result, Err: err}
	}
	return outcomes, nil
}

// Interrupted reports whether err is that of a cancelled or timed out context.
func Interrupted(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// PushInterrupted is the answer for a ref of a push that an interrupt kept
// from being applied.
func PushInterrupted(ref string) error {
	return &clierr.Error{Code: clierr.Interrupted, Message: "the push was interrupted; " + ref + " was not changed", Retryable: true,
		Hints: []clierr.Hint{clierr.Say("Push it again.")}}
}

// trackedReader remembers the error of the body it reads, so a body that ran
// over its limit is told apart from a pack that is simply broken.
type trackedReader struct {
	r   io.Reader
	err error
}

func (t *trackedReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		t.err = err
	}
	return n, err
}

func packRefusal(bodyErr, err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(bodyErr, &tooLarge) {
		return &clierr.Error{Code: clierr.PayloadTooLarge, Message: fmt.Sprintf("the push is larger than the server's limit of %d bytes", tooLarge.Limit),
			Data:  map[string]any{"limit": tooLarge.Limit},
			Hints: []clierr.Hint{clierr.Say("Push fewer commits at a time, or ask the operator to raise --max-body.")}}
	}
	if bodyErr != nil {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "the push body could not be read", Cause: bodyErr}
	}
	var problem *git.PackProblem
	if errors.As(err, &problem) {
		if problem.Missing {
			return &clierr.Error{Code: clierr.CrossProjectHistory, Message: "the pack refers to objects it does not carry",
				Details: []string{problem.Message},
				Hints:   []clierr.Hint{clierr.Say("A push over the network must carry every new object itself: use git-remote-clade, which sends a complete pack.")}}
		}
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "the pack was refused: " + problem.Message}
	}
	return err
}

// checkQuarantine refuses a push that brings an object it didn't send: the
// objects reachable from the new commit and not from this project's branches or
// its upstream must all be in the pack. Anything else would be an object of the
// store that the client named without having it, which is how it could be made
// part of its own project and then fetched back.
func (s *Store) checkQuarantine(ctx context.Context, overlay *git.Executor, q *git.Quarantine, c pushCheck) error {
	stray, err := git.FirstStrayObject(ctx, overlay, q.Own(s.storeConfig()), []string{c.Tip}, c.Exclude, q.Objects)
	if err != nil {
		return err
	}
	if stray != "" {
		return strayObjectError(c, stray)
	}
	if ok, err := overlay.HasCommit(ctx, c.Tip); err != nil {
		return err
	} else if !ok {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "the pushed object " + strings.TrimSpace(c.Tip) + " is not a commit"}
	}
	return nil
}

// strayObjectError is the one answer for an object a push refers to and did not
// send, whether another project has it or nobody does: nothing in it depends on
// the store, but the object's own name, which the client wrote.
func strayObjectError(c pushCheck, sha string) error {
	base := "origin/main"
	if c.Old != "" {
		base = "origin/" + c.Branch
	}
	return &clierr.Error{Code: clierr.CrossProjectHistory,
		Details: []string{shortSHA(sha)},
		Data:    map[string]any{"objects": []string{sha}},
		Message: "the push refers to objects that are not in this project's history and were not sent",
		Hints:   []clierr.Hint{clierr.Say("Recreate the change on top of " + base + " and push again; the push must carry every new object itself.")}}
}
