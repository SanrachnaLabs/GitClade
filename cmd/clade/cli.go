package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

type output struct {
	stdout io.Writer
	stderr io.Writer
	quiet  bool
}

func (o output) Result(format string, args ...any) { fmt.Fprintf(o.stdout, format, args...) }

// Hint writes a next-step line to stderr; unlike notes, -q keeps it.
func (o output) Hint(format string, args ...any) {
	fmt.Fprintf(o.stderr, "hint: "+format+"\n", args...)
}

func (o output) Note(format string, args ...any) {
	if !o.quiet {
		fmt.Fprintf(o.stderr, "note: "+format+"\n", args...)
	}
}

type app struct {
	output
	getenv func(string) string
	now    func() time.Time
}

func newApp(stdout, stderr io.Writer, getenv func(string) string) *app {
	return &app{output: output{stdout: stdout, stderr: stderr}, getenv: getenv}
}

type globalFlags struct {
	root, actor, session, lockTimeout string
	quiet, help, version              bool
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
			Hints: []string{"Use --lock-timeout 30s (0 means do not wait)."}, Cause: err,
		}
	}
	return engine.Options{Root: g.root, Actor: actor, Session: g.session, LockTimeout: timeout}, nil
}

func (a *app) run(ctx context.Context, args []string) int {
	if err := ctx.Err(); err != nil {
		return a.fail(ctx, err, nil)
	}
	commands := commandTable()
	globalSet, globals := a.globals()
	if err := globalSet.Parse(args); err != nil {
		return a.fail(ctx, flagError(err), nil)
	}
	a.quiet = globals.quiet
	if globals.help {
		a.printHelp(a.stdout, commands)
		return a.fail(ctx, nil, nil)
	}
	remaining := globalSet.Args()
	if globals.version && len(remaining) == 0 {
		a.Result("%s\n", versionLine())
		return a.fail(ctx, nil, nil)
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
	cmd.flags.Visit(func(f *flag.Flag) {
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
		}
	})
	a.quiet = globals.quiet
	if err != nil {
		return a.fail(ctx, err, cmd)
	}
	if cmd.values.help {
		a.printCommandHelp(a.stdout, cmd)
		return a.fail(ctx, nil, cmd)
	}
	if globals.version {
		a.Result("%s\n", versionLine())
		return a.fail(ctx, nil, cmd)
	}
	if len(positional) < cmd.minArgs || len(positional) > cmd.maxArgs {
		return a.fail(ctx, clierr.Usage("wrong number of arguments for "+cmd.name), cmd)
	}
	if cmd.name == "version" {
		a.Result("%s\n", versionLine())
		return a.fail(ctx, nil, cmd)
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
	if err != nil {
		return a.fail(ctx, err, cmd)
	}
	if options.Root == "" {
		return a.fail(ctx, &clierr.Error{
			Code: clierr.StoreNotFound, Message: "no store root is set",
			Hints: []string{"Set CLADE_ROOT=/path/to/store, or pass --root /path/to/store."},
		}, cmd)
	}
	var store *engine.Store
	if cmd.name != "init" {
		store, err = engine.OpenStore(ctx, options)
		if err != nil {
			return a.fail(ctx, err, cmd)
		}
	}
	if cmd.write {
		if err := options.RequireActor(); err != nil {
			return a.fail(ctx, err, cmd)
		}
	}
	if err := ctx.Err(); err != nil {
		return a.fail(ctx, err, cmd)
	}
	err = cmd.handler(ctx, invocation{options: options, store: store, args: positional, flags: cmd.values, output: a.output})
	code := a.fail(ctx, err, cmd)
	// Engine handlers have returned, releasing all command locks. Maintenance
	// errors (including cancellation during maintenance) cannot undo this result.
	if code == 0 && cmd.write && !cmd.values.dryRun && a.getenv("CLADE_AUTO_MAINTAIN") != "0" {
		if note := store.AutoMaintain(ctx); note != "" {
			a.Note("%s", note)
		}
	}
	return code
}

func (a *app) fail(ctx context.Context, err error, cmd *command) int {
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		return 0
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
