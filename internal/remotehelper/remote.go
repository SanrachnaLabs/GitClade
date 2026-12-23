package remotehelper

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// The helper talking to clade serve (spec 31), for a clade::https://host/<project>
// URL. The protocol with git is the same as for a local store; only where the
// answers come from differs, and the rules are the server's. What the helper
// adds is the shape of a push over a network: one complete (not thin) pack of
// what the server's listing shows it lacks, which is the only kind the server
// takes.

// remoteSession is the helper's state for a server URL.
type remoteSession struct {
	target serveproto.Target
	client *Client
	// refs is what `list` showed: the project's branches, and the upstream.
	refs     serveproto.Refs
	upstream bool
	// project is the project the requests are about: the clone's own. A URL
	// naming another project is that project's upstream, read through it.
	project string
}

// maxHaves is how many commits of the clone are offered as haves; the server
// reads as many. More only makes a larger pack. Against 10,000 branches they add
// under half a second to a fetch, and 100,000 would add six. A variable for tests.
var maxHaves = 10_000

func (h *helper) openRemote() error {
	if h.remote.client != nil {
		return nil
	}
	h.remote.project = h.project
	if gitDir := h.Getenv("GIT_DIR"); gitDir != "" {
		abs, err := filepath.Abs(gitDir)
		if err != nil {
			return err
		}
		h.gitDir = abs
		h.clone, err = cloneConfig(h.ctx, h.cloneExecutor(), configProject)
		if err != nil {
			return err
		}
	}
	if h.clone != "" && h.project != h.clone {
		// The upstream remote of a clone: the parent is read through the project.
		h.remote.upstream = true
		h.remote.project = h.clone
	}
	if err := validate.ProjectID(h.remote.project); err != nil {
		return err
	}
	client, err := NewClient(h.remote.target, h.Getenv)
	if err != nil {
		return err
	}
	h.remote.client = client
	return nil
}

// configProject is the clone's clade.project; the same key as engine.ConfigProject.
const configProject = "clade.project"

func (h *helper) cloneExecutor() *git.Executor {
	return git.New(git.Config{GitDir: h.gitDir})
}

func (h *helper) remoteList() error {
	if err := h.openRemote(); err != nil {
		return err
	}
	refs, err := h.remote.client.Refs(h.ctx, h.remote.project, h.remote.upstream)
	if err != nil {
		return err
	}
	if h.remote.upstream && refs.Project != h.project {
		return &clierr.Error{Code: clierr.ProjectNotFound, Message: "project " + h.project + " isn't available from this clone, which belongs to " + h.clone,
			Data:  map[string]any{"project": h.project},
			Hints: []clierr.Hint{clierr.Say("A clone can reach its own project, and the upstream it follows.")}}
	}
	h.remote.refs = refs
	h.listed = map[string]string{}
	var out strings.Builder
	for _, branch := range refs.Branches {
		fmt.Fprintf(&out, "%s refs/heads/%s\n", branch.SHA, branch.Name)
		h.listed[branch.Name] = branch.SHA
	}
	if refs.Head != "" {
		fmt.Fprintf(&out, "@refs/heads/%s HEAD\n", refs.Head)
	}
	out.WriteString("\n")
	h.didList = true
	h.reply(out.String())
	return nil
}

func (h *helper) remoteFetch(reader *bufio.Reader, first string) error {
	lines, err := readBatch(reader, first, "fetch")
	if err != nil {
		return err
	}
	if err := h.openRemote(); err != nil {
		return err
	}
	if h.gitDir == "" {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "fetch needs a git repository to put the objects in"}
	}
	seen := map[string]bool{}
	var wants, branches []string
	for _, line := range lines {
		sha, ref, _ := strings.Cut(line, " ")
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			branches = append(branches, name)
		}
		if sha != "" && !seen[sha] {
			seen[sha] = true
			wants = append(wants, sha)
		}
	}
	haves, err := h.haves(wants, branches)
	if err != nil {
		return err
	}
	body, err := h.remote.client.Fetch(h.ctx, h.remote.project, wants, haves)
	if err != nil {
		return err
	}
	defer body.Close()
	// The pack may be thin, against objects the clone offered as haves: git
	// completes it from the clone's own objects.
	if _, err := git.InstallPack(h.ctx, h.cloneExecutor(), body, false); err != nil {
		if h.ctx.Err() != nil {
			return h.ctx.Err()
		}
		return &clierr.Error{Code: clierr.RemoteUnreachable, Message: "the pack from the server could not be stored", Retryable: true, Cause: err}
	}
	h.reply("\n")
	return nil
}

// haves are the commits the clone already has that the server may build the
// pack against: the heads of its branches and remote-tracking branches. The
// server uses only those it can see in the project. As no more than maxHaves are
// sent, the likeliest to help come first: what the wanted branches were at this
// remote's last fetch, then its other tracking branches, then the rest; each
// group newest first.
func (h *helper) haves(wants, branches []string) ([]string, error) {
	out, err := h.cloneExecutor().Run(h.ctx, []string{"for-each-ref", "--sort=-committerdate", "--format=%(objectname) %(objecttype) %(refname)", "refs/heads", "refs/remotes"}, git.RunOptions{ReadOnly: true})
	if err != nil {
		return nil, git.Failure(err)
	}
	isWant := map[string]bool{}
	for _, sha := range wants {
		isWant[sha] = true
	}
	wanted := map[string]bool{}
	for _, name := range branches {
		wanted[name] = true
	}
	tracking := "refs/remotes/" + h.name + "/"
	var before, sameRemote, others []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[1] != "commit" || isWant[fields[0]] {
			continue
		}
		name, ok := strings.CutPrefix(fields[2], tracking)
		switch {
		case ok && wanted[name]:
			before = append(before, fields[0])
		case ok:
			sameRemote = append(sameRemote, fields[0])
		default:
			others = append(others, fields[0])
		}
	}
	seen := map[string]bool{}
	var haves []string
	for _, sha := range append(append(before, sameRemote...), others...) {
		if !seen[sha] && len(haves) < maxHaves {
			seen[sha] = true
			haves = append(haves, sha)
		}
	}
	return haves, nil
}

// pushSpec is one parsed "push" line.
type pushSpec struct {
	src, dst, commit, old string
	err                   error
}

// resolveAll names the commits of srcs with one git process, as a push may name
// thousands of refs. A source that is not a commit has no entry.
func (h *helper) resolveAll(srcs []string) (map[string]string, error) {
	commits := map[string]string{}
	if len(srcs) == 0 || h.gitDir == "" {
		return commits, nil
	}
	var input strings.Builder
	for _, src := range srcs {
		input.WriteString(src + "^{commit}\n")
	}
	out, err := h.cloneExecutor().Run(h.ctx, []string{"cat-file", "--batch-check=%(objectname) %(objecttype)"},
		git.RunOptions{ReadOnly: true, Stdin: strings.NewReader(input.String())})
	if err != nil {
		return nil, git.Failure(err)
	}
	// One line for each line of input, in order.
	for i, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		sha, kind, _ := strings.Cut(line, " ")
		if i < len(srcs) && kind == "commit" && git.ValidObjectName(sha) && !strings.HasPrefix(srcs[i], "-") {
			commits[srcs[i]] = sha
		}
	}
	return commits, nil
}

func (h *helper) remotePush(reader *bufio.Reader, first string) error {
	lines, err := readBatch(reader, first, "push")
	if err != nil {
		return err
	}
	if h.remote.client == nil || !h.didList {
		if err := h.remoteList(); err != nil {
			return err
		}
	}
	refs := h.remote.refs
	var specs []*pushSpec
	var srcs []string
	for _, line := range lines {
		spec := &pushSpec{}
		specs = append(specs, spec)
		line = strings.TrimPrefix(line, "+")
		src, dst, ok := strings.Cut(line, ":")
		spec.src, spec.dst = src, dst
		switch {
		case !ok || dst == "":
			spec.dst = line
			spec.err = &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid push refspec " + fmt.Sprintf("%q", line)}
		case h.remote.upstream || h.clone == "":
			spec.err = &clierr.Error{Code: clierr.UpstreamReadOnly, Message: "upstream " + h.project + " is read-only here",
				Hints: []clierr.Hint{clierr.Say("upstream is the template and is read-only here. Change it in its own project.")}}
		case !refs.Write:
			spec.err = &clierr.Error{Code: clierr.ReadOnlyToken, Message: "this token can clone and fetch, not push",
				Hints: []clierr.Hint{clierr.Say("Ask the operator for a token that can write.")}}
		}
		if spec.err == nil && spec.src != "" {
			srcs = append(srcs, spec.src)
		}
	}
	commits, err := h.resolveAll(srcs)
	if err != nil {
		return err
	}
	var updates []serveproto.Update
	var tips []string
	for _, spec := range specs {
		if spec.err != nil {
			continue
		}
		if name, ok := strings.CutPrefix(spec.dst, "refs/heads/"); ok {
			spec.old = h.listed[name]
		}
		if spec.src != "" {
			if spec.commit = commits[spec.src]; spec.commit == "" {
				// Not in the batch's answer: asking about it alone says why.
				if spec.commit, spec.err = h.resolve(spec.src); spec.err != nil {
					continue
				}
			}
			tips = append(tips, spec.commit)
		}
		updates = append(updates, serveproto.Update{Ref: spec.dst, Old: spec.old, New: spec.commit})
	}
	var results []serveproto.Result
	// lost says what became of a sent ref when an interrupt left no answer.
	var lost func(ref string) error
	if len(updates) > 0 {
		results, err = h.sendPush(updates, tips)
		switch {
		case err == nil:
		case h.dryRun && h.ctx.Err() != nil:
			lost = engine.PushInterrupted
		case errors.Is(err, errPushNotSent):
			lost = pushNotSent
		case errors.Is(err, errPushUnanswered):
			lost = pushUnanswered
		default:
			return err
		}
	}
	var out strings.Builder
	var moved []string
	next := 0
	for _, spec := range specs {
		if spec.err != nil {
			h.pushError(&out, spec.dst, spec.err)
			continue
		}
		if lost != nil {
			h.pushError(&out, spec.dst, lost(spec.dst))
			continue
		}
		if next >= len(results) {
			h.pushError(&out, spec.dst, &clierr.Error{Code: clierr.RemoteUnreachable, Message: "the server did not answer for " + spec.dst})
			continue
		}
		result := results[next]
		next++
		if result.Error != nil {
			h.pushError(&out, spec.dst, serveproto.Decode(result.Error))
			continue
		}
		h.changed = h.changed || (!h.dryRun && result.Outcome != "up_to_date")
		switch {
		case result.Outcome == "up_to_date":
			moved = append(moved, spec.dst+" was already up to date")
		case !h.dryRun:
			moved = append(moved, "the server pushed "+spec.dst)
		}
		fmt.Fprintf(&out, "ok %s\n", spec.dst)
	}
	// As for a local push: git may be gone, so the terminal is told what
	// moved, before anything is written to git.
	if h.ctx.Err() != nil {
		for _, note := range moved {
			fmt.Fprintf(h.Err, "note: %s\n", note)
		}
	}
	out.WriteString("\n")
	h.reply(out.String())
	return nil
}

// pushError reports a refused ref: the line git shows, and the whole error.
func (h *helper) pushError(out *strings.Builder, dst string, err error) {
	e := clierr.From(err)
	fmt.Fprintf(out, "error %s %s: %s\n", dst, e.Code, firstLine(e.Message))
	clierr.Print(h.Err, err)
}

// sendPush builds the pack and sends it with the ref updates.
func (h *helper) sendPush(updates []serveproto.Update, tips []string) (results []serveproto.Result, err error) {
	sending := false
	defer func() {
		// Whatever an interrupt broke before the request was under way.
		if err != nil && !sending && h.ctx.Err() != nil {
			err = errPushNotSent
		}
	}()
	file, err := os.CreateTemp(h.gitDir, "clade-push-")
	if err != nil {
		return nil, &clierr.Error{Code: clierr.Internal, Message: "could not create a temporary file in the clone", Cause: err}
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := serveproto.WritePushHeader(file, serveproto.PushHeader{Updates: updates, DryRun: h.dryRun}); err != nil {
		return nil, err
	}
	headerLen, _ := file.Seek(0, io.SeekCurrent)
	if len(tips) > 0 {
		exclude, err := h.listedInClone()
		if err != nil {
			return nil, err
		}
		objects, err := h.cloneExecutor().BuildPack(h.ctx, file, tips, exclude)
		if err != nil {
			return nil, err
		}
		if objects == 0 {
			// Nothing is new: the header alone is the whole push.
			if err := file.Truncate(headerLen); err != nil {
				return nil, err
			}
		}
	}
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	open := func() (io.Reader, error) {
		return io.NewSectionReader(file, 0, size), nil
	}
	var waiting func()
	if !h.dryRun {
		waiting = func() {
			// Only the answer is missing now. The second signal ends clade as it
			// is, so the pack mustn't wait for this function to return.
			_ = os.Remove(file.Name())
			fmt.Fprintf(h.Err, "note: the push was already sent, so the server may apply it: waiting up to %s for its answer.\n", answerWait)
			fmt.Fprintln(h.Err, "note: another Ctrl-C stops at once, and `git fetch` then shows the result. If your prompt is already back, git has ended and the answer is printed here.")
		}
	}
	sending = true
	response, err := h.remote.client.Push(h.ctx, h.remote.project, open, size, waiting)
	if err != nil {
		return nil, err
	}
	return response.Results, nil
}

// listedInClone is every commit the server listed (the project's branches and
// its upstream) that the clone has: what the pack leaves out, because the
// server has it in the project's history.
func (h *helper) listedInClone() ([]string, error) {
	var listed []string
	for _, branch := range h.remote.refs.Branches {
		listed = append(listed, branch.SHA)
	}
	if up := h.remote.refs.Upstream; up != nil {
		listed = append(listed, up.SHA)
	}
	have, err := h.cloneExecutor().ExistingObjects(h.ctx, listed)
	if err != nil {
		return nil, err
	}
	var exclude []string
	for _, sha := range listed {
		if have[sha] {
			exclude = append(exclude, sha)
		}
	}
	return exclude, nil
}
