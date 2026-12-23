// Package remotehelper speaks git's remote-helper protocol for clade:: URLs
// (roadmap spec 30). The clade binary runs it when it is started under the name
// git-remote-clade. Everything about what may be pushed is the engine's:
// this package reads protocol lines, resolves refs in the clone, and prints
// the answers.
package remotehelper

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/git"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
	"github.com/SanrachnaLabs/GitClade/internal/validate"
)

// Name is what the binary is called when it is the helper.
const Name = engine.HelperName

// Env is everything a helper run is given.
type Env struct {
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
	Getenv func(string) string
	// Now is for tests; nil means the clock.
	Now func() time.Time
}

type helper struct {
	Env
	ctx context.Context
	// name is the remote's name as git gave it: its URL when it has none.
	name    string
	store   *engine.Store
	opts    engine.Options
	project string // the project the URL names
	clone   string // clade.project of the clone ("" outside a clone)
	gitDir  string // absolute git dir of the clone ("" outside a clone)
	view    *engine.RemoteView
	// listed is what `list` showed, by branch: the head each ref was shown at.
	listed  map[string]string
	didList bool
	dryRun  bool
	// changed is set once a push moved a ref.
	changed  bool
	progress bool
	verbose  int
	// remote is set when the URL names a server (clade::https://host/project)
	// instead of a project of a local store.
	remote *remoteSession
}

// Run serves one git session. args are git's: the remote's name, then its URL.
// The result is the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if len(args) != 2 {
		fmt.Fprintf(env.Err, "usage: %s <remote> <clade::project>\n", Name)
		return 2
	}
	h := &helper{Env: env, ctx: ctx, name: args[0], listed: map[string]string{}}
	err := h.serve(args[1])
	if err != nil {
		clierr.Print(env.Err, err)
	}
	h.autoMaintain()
	if err != nil {
		return clierr.ExitCode(err)
	}
	return 0
}

// autoMaintain is the automatic maintenance every write command ends with,
// after a push that moved a ref. It runs when the session is over: every
// answer git waits for was written, every command lock is released, and
// whatever happens here cannot change the push's result. A note goes to stderr
// (never stdout, which is the protocol).
func (h *helper) autoMaintain() {
	if !h.changed || h.store == nil || h.Getenv("CLADE_AUTO_MAINTAIN") == "0" {
		return
	}
	if note := h.store.AutoMaintain(h.ctx); note != "" {
		fmt.Fprintf(h.Err, "note: %s\n", note)
	}
}

func (h *helper) serve(url string) error {
	project := strings.TrimPrefix(url, engine.RemoteScheme)
	if serveproto.IsServerURL(project) {
		target, err := serveproto.Parse(project)
		if err != nil {
			return err
		}
		h.remote = &remoteSession{target: target}
		h.project = target.Project
		if err := validate.ProjectID(h.project); err != nil {
			return err
		}
	} else {
		h.project = strings.TrimSuffix(project, "/")
	}
	reader := bufio.NewReader(h.In)
	for {
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		command, rest, _ := strings.Cut(line, " ")
		switch command {
		case "":
			// A blank line between commands: nothing to do.
		case "capabilities":
			h.reply("fetch\npush\noption\n\n")
		case "option":
			h.reply(h.option(rest) + "\n")
		case "list":
			listing := h.list
			if h.remote != nil {
				listing = h.remoteList
			}
			if err := listing(); err != nil {
				return err
			}
		case "fetch":
			fetch := h.fetch
			if h.remote != nil {
				fetch = h.remoteFetch
			}
			if err := fetch(reader, rest); err != nil {
				return err
			}
		case "push":
			push := h.push
			if h.remote != nil {
				push = h.remotePush
			}
			if err := push(reader, rest); err != nil {
				return err
			}
		default:
			return &clierr.Error{Code: clierr.InvalidArgument, Message: "unknown remote-helper command " + fmt.Sprintf("%q", command)}
		}
		if err != nil {
			return nil
		}
	}
}

func (h *helper) reply(text string) { _, _ = io.WriteString(h.Out, text) }

func (h *helper) option(rest string) string {
	name, value, _ := strings.Cut(rest, " ")
	switch name {
	case "verbosity":
		var n int
		if _, err := fmt.Sscanf(value, "%d", &n); err != nil {
			return "error invalid verbosity"
		}
		h.verbose = n
		return "ok"
	case "progress":
		h.progress = value == "true"
		return "ok"
	case "dry-run":
		h.dryRun = value == "true"
		return "ok"
	default:
		return "unsupported"
	}
}

// open reads the clone's settings and opens the store, once.
func (h *helper) open() error {
	if h.store != nil {
		return nil
	}
	gitDir := h.Getenv("GIT_DIR")
	root := h.Getenv("CLADE_ROOT")
	if gitDir != "" {
		abs, err := filepath.Abs(gitDir)
		if err != nil {
			return err
		}
		h.gitDir = abs
		config := git.New(git.Config{GitDir: abs})
		if value, err := cloneConfig(h.ctx, config, engine.ConfigRoot); err != nil {
			return err
		} else if value != "" {
			root = value
		}
		if h.clone, err = cloneConfig(h.ctx, config, engine.ConfigProject); err != nil {
			return err
		}
		if h.opts.Actor, err = h.actor(config); err != nil {
			return err
		}
	} else if actor := h.Getenv("CLADE_ACTOR"); actor != "" {
		var err error
		if h.opts.Actor, err = engine.ParseActor(actor); err != nil {
			return err
		}
	}
	if root == "" {
		return &clierr.Error{Code: clierr.StoreNotFound, Message: "no store root is known to " + Name,
			Hints: []clierr.Hint{clierr.Say("Clone with `clade clone` (it records the root), or set CLADE_ROOT=/path/to/store.")}}
	}
	h.opts.Root = root
	h.opts.Session = h.Getenv("CLADE_SESSION")
	h.opts.Now = h.Now
	h.opts.LockTimeout = 30 * time.Second
	if value := h.Getenv("CLADE_LOCK_TIMEOUT"); value != "" {
		timeout, err := time.ParseDuration(value)
		if err != nil || timeout < 0 {
			return &clierr.Error{Code: clierr.InvalidArgument, Message: "CLADE_LOCK_TIMEOUT must be a non-negative duration"}
		}
		h.opts.LockTimeout = timeout
	}
	if err := engine.ValidateSession(h.opts.Session); err != nil {
		return err
	}
	store, err := engine.OpenStore(h.ctx, h.opts)
	if err != nil {
		return err
	}
	h.store = store
	return nil
}

// actor is who a push is made as: CLADE_ACTOR, else the clone's user.name when
// that is a valid actor. A clone made without an actor, and no CLADE_ACTOR, is
// fine for reading; only a push needs one, and says so then.
func (h *helper) actor(config *git.Executor) (engine.Actor, error) {
	if value := h.Getenv("CLADE_ACTOR"); value != "" {
		return engine.ParseActor(value)
	}
	name, err := cloneConfig(h.ctx, config, "user.name")
	if err != nil || name == "" {
		return engine.Actor{}, err
	}
	actor, err := engine.ParseActor(name)
	if err != nil {
		return engine.Actor{}, nil
	}
	return actor, nil
}

func cloneConfig(ctx context.Context, config *git.Executor, key string) (string, error) {
	out, err := config.Run(ctx, []string{"config", "--local", "--get", key}, git.RunOptions{ReadOnly: true, AllowedExitCodes: []int{1}})
	if err != nil {
		return "", git.Failure(err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (h *helper) loadView() error {
	if err := h.open(); err != nil {
		return err
	}
	view, err := h.store.RemoteView(h.ctx, h.project, h.clone)
	if err != nil {
		return err
	}
	h.view = &view
	return nil
}

func (h *helper) list() error {
	if err := h.loadView(); err != nil {
		return err
	}
	h.remember()
	var out strings.Builder
	for _, ref := range h.view.Branches {
		fmt.Fprintf(&out, "%s refs/heads/%s\n", ref.SHA, ref.Name)
	}
	if h.view.Head != "" {
		fmt.Fprintf(&out, "@refs/heads/%s HEAD\n", h.view.Head)
	}
	out.WriteString("\n")
	h.reply(out.String())
	return nil
}

// remember records the refs of the view as what this session has seen.
func (h *helper) remember() {
	h.listed = map[string]string{}
	for _, ref := range h.view.Branches {
		h.listed[ref.Name] = ref.SHA
	}
	h.didList = true
}

// readBatch reads the lines of one command batch ("fetch <sha> <ref>" or
// "push <refspec>" lines, up to the blank line). first is the first line
// without its command; the others are returned without it as well.
func readBatch(reader *bufio.Reader, first, command string) ([]string, error) {
	lines := []string{first}
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			return lines, nil
		}
		lines = append(lines, strings.TrimPrefix(line, command+" "))
		if err != nil {
			return lines, nil
		}
	}
}

func (h *helper) fetch(reader *bufio.Reader, first string) error {
	lines, err := readBatch(reader, first, "fetch")
	if err != nil {
		return err
	}
	if h.view == nil {
		if err := h.loadView(); err != nil {
			return err
		}
	}
	var shas []string
	for _, line := range lines {
		sha, _, _ := strings.Cut(line, " ")
		shas = append(shas, sha)
	}
	if err := h.store.CheckFetch(h.ctx, *h.view, shas); err != nil {
		return err
	}
	// The objects are the store's own, shared through alternates: nothing to copy.
	h.reply("\n")
	return nil
}

func (h *helper) push(reader *bufio.Reader, first string) error {
	lines, err := readBatch(reader, first, "push")
	if err != nil {
		return err
	}
	// git lists before it pushes. Without that, list now, so that every push is
	// held to what was there when it began.
	if !h.didList {
		if err := h.loadView(); err != nil {
			return err
		}
		h.remember()
	}
	// What the refs share is read once. A source without a commit here is asked
	// about alone by pushOne, which gives it its own error.
	var srcs, tips []string
	for _, spec := range lines {
		if src, _, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":"); src != "" {
			srcs = append(srcs, src)
		}
	}
	commits, _ := h.resolveAll(srcs)
	for _, src := range srcs {
		if commit := commits[src]; commit != "" {
			tips = append(tips, commit)
		}
	}
	refs := h.store.NewPush(tips)
	var out strings.Builder
	var pushed []string
	for _, spec := range lines {
		dst, moved, err := h.pushOne(refs, commits, spec)
		h.changed = h.changed || moved
		if moved {
			pushed = append(pushed, dst)
		}
		if engine.Interrupted(err) {
			err = engine.PushInterrupted(dst)
		}
		if err != nil {
			// The one line git shows, then the full text for the person.
			e := clierr.From(err)
			fmt.Fprintf(&out, "error %s %s: %s\n", dst, e.Code, firstLine(e.Message))
			clierr.Print(h.Err, err)
			continue
		}
		fmt.Fprintf(&out, "ok %s\n", dst)
	}
	// Ctrl-C reaches git too, which then dies without reading the answers: the
	// terminal is the only place left to say which branches moved. It is said
	// first, as writing to a git that is gone ends this process.
	if h.ctx.Err() != nil {
		for _, dst := range pushed {
			fmt.Fprintf(h.Err, "note: pushed %s before the interrupt\n", dst)
		}
	}
	out.WriteString("\n")
	h.reply(out.String())
	return nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// pushOne applies "[+]<src>:<dst>". It returns the destination ref git named.
// commits are the sources already resolved.
func (h *helper) pushOne(refs *engine.Push, commits map[string]string, spec string) (dst string, moved bool, err error) {
	spec = strings.TrimPrefix(spec, "+")
	src, dst, ok := strings.Cut(spec, ":")
	if !ok || dst == "" {
		return spec, false, &clierr.Error{Code: clierr.InvalidArgument, Message: "invalid push refspec " + fmt.Sprintf("%q", spec)}
	}
	req := engine.ReceiveRequest{Project: h.project, ReadOnly: h.view.ReadOnly, Dst: dst, CloneGitDir: h.gitDir, DryRun: h.dryRun, Listed: h.didList}
	if name, ok := strings.CutPrefix(dst, "refs/heads/"); ok {
		req.Expected = h.listed[name]
	}
	if src != "" {
		if req.Commit = commits[src]; req.Commit == "" {
			if req.Commit, err = h.resolve(src); err != nil {
				return dst, false, err
			}
		}
	}
	result, err := refs.Receive(h.ctx, h.opts, req)
	for _, note := range result.Notes {
		fmt.Fprintf(h.Err, "note: %s\n", note)
	}
	return dst, err == nil && result.Changed(), err
}

// resolve names a commit of the clone.
func (h *helper) resolve(src string) (string, error) {
	if strings.HasPrefix(src, "-") || h.gitDir == "" {
		return "", &clierr.Error{Code: clierr.InvalidArgument, Message: "can't push " + fmt.Sprintf("%q", src)}
	}
	clone := git.New(git.Config{GitDir: h.gitDir})
	out, err := clone.Run(h.ctx, []string{"rev-parse", "--verify", "--end-of-options", src + "^{commit}"}, git.RunOptions{ReadOnly: true})
	if err != nil {
		return "", &clierr.Error{Code: clierr.InvalidArgument, Message: "can't push " + fmt.Sprintf("%q", src) + ": it is not a commit", Cause: err}
	}
	return strings.TrimSpace(string(out)), nil
}
