package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/serveproto"
)

type output struct {
	stdout io.Writer
	stderr io.Writer
	quiet  bool
	// json selects --json output: results are JSON lines on stdout, and
	// stderr carries only JSON note and error objects.
	json bool
}

func (o output) Result(format string, args ...any) { fmt.Fprintf(o.stdout, format, args...) }

// JSON writes one result object, or one record of a list, as a line.
func (o output) JSON(value any) error { return clierr.WriteJSON(o.stdout, value) }

// Hint writes a next-step line to stderr; unlike notes, -q keeps it.
func (o output) Hint(format string, args ...any) {
	fmt.Fprintf(o.stderr, "hint: "+format+"\n", args...)
}

func (o output) Note(format string, args ...any) {
	if o.quiet {
		return
	}
	if o.json {
		_ = clierr.WriteJSON(o.stderr, noteJSON{Schema: schemaVersion, Note: fmt.Sprintf(format, args...)})
		return
	}
	fmt.Fprintf(o.stderr, "note: "+format+"\n", args...)
}

type app struct {
	output
	getenv func(string) string
	now    func() time.Time
	// remoteTest is set by tests only; the clade binary never sets it, so it
	// never gets the local-repository path of push.
	remoteTest *engine.RemoteTestHooks
	// helperDir is set by tests; the binary looks next to itself.
	helperDir string
}

func newApp(stdout, stderr io.Writer, getenv func(string) string) *app {
	return &app{output: output{stdout: stdout, stderr: stderr}, getenv: getenv}
}

type globalFlags struct {
	root, actor, session, lockTimeout string
	quiet, help, json, version        bool
}

func (a *app) globals() (*flag.FlagSet, *globalFlags) {
	g := &globalFlags{
		root: a.getenv("CLADE_ROOT"), actor: a.getenv("CLADE_ACTOR"),
		session: a.getenv("CLADE_SESSION"), lockTimeout: a.getenv("CLADE_LOCK_TIMEOUT"),
	}
	if g.lockTimeout == "" {
		g.lockTimeout = "30s"
	}
	fs := newFlagSet("clade")
	fs.StringVar(&g.root, "root", g.root, "Store root directory (CLADE_ROOT; required except for help).")
	fs.StringVar(&g.actor, "actor", g.actor, "Writer kind:id (CLADE_ACTOR); kind is user, agent or system; ID is 1–64 letters, digits, dots, underscores or hyphens.")
	fs.StringVar(&g.session, "session", g.session, "Optional session ID (CLADE_SESSION); 1–64 letters, digits, dots, underscores or hyphens.")
	fs.StringVar(&g.lockTimeout, "lock-timeout", g.lockTimeout, "Lock wait duration (CLADE_LOCK_TIMEOUT); non-negative, 0 means do not wait.")
	fs.BoolVar(&g.quiet, "q", false, "Suppress note: lines; errors and hints remain visible.")
	fs.BoolVar(&g.quiet, "quiet", false, "Suppress note: lines; errors and hints remain visible.")
	fs.BoolVar(&g.json, "json", false, "Print results and errors as JSON lines (see clade help).")
	fs.BoolVar(&g.help, "help", false, "Show help and exit successfully.")
	fs.BoolVar(&g.help, "h", false, "Show help and exit successfully.")
	fs.BoolVar(&g.version, "version", false, "Show the clade version and exit successfully.")
	return fs, g
}

func (g globalFlags) options() (engine.Options, error) {
	actor, err := engine.ParseActor(g.actor)
	if err != nil {
		return engine.Options{}, err
	}
	if err := engine.ValidateSession(g.session); err != nil {
		return engine.Options{}, err
	}
	timeout, err := time.ParseDuration(g.lockTimeout)
	if err != nil || timeout < 0 {
		return engine.Options{}, &clierr.Error{
			Code: clierr.InvalidArgument, Message: "lock timeout must be a non-negative duration",
			Hints: []clierr.Hint{clierr.Say("Use --lock-timeout 30s (0 means do not wait).")}, Cause: err,
		}
	}
	return engine.Options{Root: g.root, Actor: actor, Session: g.session, LockTimeout: timeout}, nil
}

func (a *app) run(ctx context.Context, args []string) int {
	if err := ctx.Err(); err != nil {
		return a.fail(ctx, err, nil)
	}
	commands := commandTable()
	// Errors found while parsing flags must already use the right format.
	a.json = wantsJSON(args)
	globalSet, globals := a.globals()
	if err := globalSet.Parse(args); err != nil {
		return a.fail(ctx, flagError(err), nil)
	}
	a.quiet, a.json = globals.quiet, globals.json
	if globals.help {
		a.printHelp(a.stdout, commands)
		return a.fail(ctx, nil, nil)
	}
	remaining := globalSet.Args()
	if globals.version && len(remaining) == 0 {
		return a.fail(ctx, a.printVersion(), nil)
	}
	if len(remaining) == 0 {
		return a.fail(ctx, clierr.Usage("a command is required"), nil)
	}
	cmd := findCommand(commands, remaining[0])
	if remaining[0] == "branch" {
		// Branch commands are two words: clade branch <create|list|delete>.
		if len(remaining) > 1 {
			cmd = findCommand(commands, "branch "+remaining[1])
		}
		if cmd == nil {
			return a.fail(ctx, clierr.Usage("branch needs a subcommand: create, list or delete"), nil)
		}
		remaining = remaining[1:]
	}
	if remaining[0] == "serve" && len(remaining) > 1 && remaining[1] == "token" {
		// Token commands are three words: clade serve token <add|list|remove>.
		if len(remaining) > 2 {
			cmd = findCommand(commands, "serve token "+remaining[2])
		}
		if cmd == nil {
			return a.fail(ctx, clierr.Usage("serve token needs a subcommand: add, list or remove"), nil)
		}
		remaining = remaining[2:]
	}
	if cmd == nil {
		return a.fail(ctx, clierr.Usage(fmt.Sprintf("unknown command %q", remaining[0])), nil)
	}
	// Share values with the global parser so flags after the command override
	// earlier flags, which already override the environment. Keep command help.
	globalSet.VisitAll(func(f *flag.Flag) {
		if cmd.flags.Lookup(f.Name) == nil {
			cmd.flags.Var(f.Value, f.Name, f.Usage)
		}
	})
	positional, err := parseCommandFlags(cmd.flags, remaining[1:])
	cmd.values.set = map[string]bool{}
	cmd.flags.Visit(func(f *flag.Flag) {
		cmd.values.set[f.Name] = true
		switch f.Name {
		case "m":
			cmd.values.messageSet = true
		case "prefix":
			cmd.values.prefixSet = true
		case "limit":
			cmd.values.limitSet = true
		case "expected-head":
			cmd.values.expectedHeadSet = true
		case "rev":
			cmd.values.revSet = true
		case "path":
			cmd.values.pathSet = true
		case "b", "branch":
			cmd.values.branchSet = true
		case "missing":
			cmd.values.missingSet = true
		}
	})
	a.quiet, a.json = globals.quiet, globals.json
	if err != nil {
		return a.fail(ctx, err, cmd)
	}
	if cmd.values.help {
		a.printCommandHelp(a.stdout, cmd)
		return a.fail(ctx, nil, cmd)
	}
	if globals.version {
		return a.fail(ctx, a.printVersion(), cmd)
	}
	if len(positional) < cmd.minArgs || len(positional) > cmd.maxArgs {
		return a.fail(ctx, clierr.Usage("wrong number of arguments for "+cmd.name), cmd)
	}
	if cmd.name == "version" {
		return a.fail(ctx, a.printVersion(), cmd)
	}
	if cmd.name == "help" {
		if len(positional) == 0 {
			a.printHelp(a.stdout, commands)
			return a.fail(ctx, nil, cmd)
		}
		name := strings.Join(positional, " ")
		target := findCommand(commands, name)
		if target == nil {
			return a.fail(ctx, clierr.Usage(fmt.Sprintf("unknown command %q", name)), cmd)
		}
		a.printCommandHelp(a.stdout, target)
		return a.fail(ctx, nil, cmd)
	}
	for _, name := range cmd.requiredFlags {
		found := false
		cmd.flags.Visit(func(f *flag.Flag) { found = found || f.Name == name })
		if !found {
			return a.fail(ctx, clierr.Usage("missing required flag -"+name), cmd)
		}
	}
	options, err := globals.options()
	options.Now = a.now
	options.RemoteTest = a.remoteTest
	if err != nil {
		return a.fail(ctx, err, cmd)
	}
	// A clone of a server's project (clade+https://…) reads no store: the server
	// does. A bare https:// address reads none either: clone says what to type.
	remoteClone := cmd.name == "clone" && len(positional) > 0 && (serveproto.IsUserURL(positional[0]) || serveproto.IsServerURL(positional[0]))
	if options.Root == "" && !remoteClone {
		return a.fail(ctx, &clierr.Error{
			Code: clierr.StoreNotFound, Message: "no store root is set",
			Hints: []clierr.Hint{clierr.Say("Set CLADE_ROOT=/path/to/store, or pass --root /path/to/store.")},
		}, cmd)
	}
	var store *engine.Store
	if cmd.name != "init" && !remoteClone {
		store, err = engine.OpenStore(ctx, options)
		if err != nil {
			return a.fail(ctx, err, cmd)
		}
	}
	if cmd.write || cmd.actor {
		if err := options.RequireActor(); err != nil {
			return a.fail(ctx, err, cmd)
		}
	}
	if err := ctx.Err(); err != nil {
		return a.fail(ctx, err, cmd)
	}
	err = cmd.handler(ctx, invocation{options: options, store: store, args: positional, flags: cmd.values, output: a.output, getenv: a.getenv, helperDir: a.helperDir})
	failCtx := ctx
	if err == nil && (cmd.write || cmd.name == "serve") {
		// The command finished: an interrupt that came too late to stop a
		// write, or the SIGTERM that stops a server, is not a failure.
		failCtx = context.Background()
	}
	code := a.fail(failCtx, err, cmd)
	// Engine handlers have returned, releasing all command locks. Maintenance
	// errors (including cancellation during maintenance) cannot undo this result.
	// After a Ctrl-C that the write finished through, don't start more work.
	if code == 0 && ctx.Err() == nil && cmd.write && !cmd.values.dryRun && a.getenv("CLADE_AUTO_MAINTAIN") != "0" {
		if note := store.AutoMaintain(ctx); note != "" {
			a.Note("%s", note)
		}
	}
	return code
}

func (a *app) fail(ctx context.Context, err error, cmd *command) int {
	if ctx.Err() != nil && !clierr.IsFinal(err) {
		err = ctx.Err()
	}
	if err == nil {
		return 0
	}
	if a.json {
		a.failJSON(err, cmd)
		return clierr.ExitCode(err)
	}
	clierr.Print(a.stderr, err)
	if clierr.IsUsage(err) {
		if cmd == nil {
			fmt.Fprintln(a.stderr, "usage: clade [global flags] <command> [args] [flags]")
			fmt.Fprintln(a.stderr, "hint: run 'clade help' for details")
		} else {
			fmt.Fprintf(a.stderr, "usage: %s\n", cmd.usage)
			fmt.Fprintf(a.stderr, "hint: run 'clade help %s' for details\n", cmd.name)
		}
	}
	return clierr.ExitCode(err)
}

// failJSON writes the error object. A usage error also gets the usage line
// and a hint to read the command's help.
func (a *app) failJSON(err error, cmd *command) {
	var extra map[string]any
	if clierr.IsUsage(err) {
		e := *clierr.From(err)
		help := []string{"help"}
		usage := "clade [global flags] <command> [args] [flags]"
		if cmd != nil {
			help = append(help, strings.Fields(cmd.name)...)
			usage = strings.Join(strings.Fields(cmd.usage), " ")
		}
		e.Hints = append(append([]clierr.Hint(nil), e.Hints...), clierr.Command("run for details: ", help...))
		err = &clierr.UsageError{Cause: &e}
		extra = map[string]any{"usage": usage}
	}
	clierr.PrintJSON(a.stderr, err, extra)
}

// wantsJSON finds --json among the arguments before they are parsed, so a
// flag error is reported in the format the caller asked for.
func wantsJSON(args []string) bool {
	want := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !strings.HasPrefix(arg, "-") || name != "json" {
			continue
		}
		want = true
		if hasValue {
			want, _ = strconv.ParseBool(value)
		}
	}
	return want
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func flagError(err error) error {
	message := err.Error()
	if strings.HasPrefix(message, "flag provided but not defined:") || strings.HasPrefix(message, "flag needs an argument:") {
		return clierr.Usage(message)
	}
	return &clierr.Error{Code: clierr.InvalidArgument, Message: message, Cause: err}
}

// The stdlib parser stops at the first positional argument. Move known flags
// and their values together, preserving their order and respecting --.
func parseCommandFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimPrefix(arg, "-"), "=")
		name = strings.TrimPrefix(name, "-")
		f := fs.Lookup(name)
		if f == nil || strings.HasPrefix(name, "-") {
			return nil, clierr.Usage("flag provided but not defined: " + arg)
		}
		flags = append(flags, arg)
		boolValue, isBool := f.Value.(interface{ IsBoolFlag() bool })
		if !hasValue && !(isBool && boolValue.IsBoolFlag()) {
			if i+1 == len(args) {
				return nil, clierr.Usage("flag needs an argument: " + arg)
			}
			i++
			flags = append(flags, args[i])
		}
	}
	if err := fs.Parse(flags); err != nil {
		return nil, flagError(err)
	}
	return positional, nil
}
