package main

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

func runCLI(ctx context.Context, args []string, env map[string]string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	a := newApp(&stdout, &stderr, func(key string) string { return env[key] })
	code := a.run(ctx, args)
	return code, stdout.String(), stderr.String()
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"--help"}, {"-h"}} {
		code, stdout, stderr := runCLI(context.Background(), args, nil)
		if code != 0 || stderr != "" || !strings.Contains(stdout, "usage: clade") {
			t.Fatalf("%v = %d, %q, %q", args, code, stdout, stderr)
		}
		for _, cmd := range commandTable() {
			if !strings.Contains(stdout, cmd.name+" ") {
				t.Fatalf("%s absent from help", cmd.name)
			}
		}
	}
	for _, cmd := range commandTable() {
		t.Run(cmd.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(context.Background(), []string{"help", cmd.name}, nil)
			if code != 0 || stderr != "" {
				t.Fatalf("help = %d, %q", code, stderr)
			}
			for _, arg := range []string{"--help", "-h"} {
				code, alias, stderr := runCLI(context.Background(), []string{cmd.name, arg}, nil)
				if code != 0 || alias != stdout || stderr != "" {
					t.Fatalf("%s %s differs from help: %d, %q", cmd.name, arg, code, stderr)
				}
			}
			for _, fragment := range []string{"usage: " + cmd.usage, cmd.description, "flags:", "examples:", "global flags (before or after the command"} {
				if !strings.Contains(stdout, fragment) {
					t.Fatalf("help missing %q", fragment)
				}
			}
			cmd.flags.VisitAll(func(f *flag.Flag) {
				if !strings.Contains(stdout, "-"+f.Name) || !strings.Contains(stdout, f.Usage) {
					t.Errorf("help missing flag %s", f.Name)
				}
			})
			if strings.Count(stdout, "  -h, --help\n") != 1 {
				t.Errorf("help aliases must appear together exactly once: %s", stdout)
			}
			for _, forbidden := range []string{"marker file pattern;", "(default: false)", `(default: "")`, "<string>", "<int>", "<int64>"} {
				if strings.Contains(stdout, forbidden) {
					t.Errorf("help advertises excluded feature %q", forbidden)
				}
			}
		})
	}
}

func TestInitInvalidPattern(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	code, stdout, stderr := runCLI(context.Background(), []string{"--root", root, "init", "--pattern", "marker.json"}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "error: INVALID_PATTERN_FILE:") || !strings.Contains(stderr, ".cladeprojects line 3") || !strings.Contains(stderr, "marker file patterns are not supported in this version") || !strings.Contains(stderr, "hint: Fix line 3") {
		t.Fatalf("invalid pattern = %d, %q, %q", code, stdout, stderr)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("invalid pattern created root: %v", err)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		nil, {"no-such-command"}, {"--bogus"}, {"status", "apps/demo", "--bogus"},
		{"help", "no-such-command"}, {"help", "status", "extra"}, {"create"},
		{"info", "apps/demo", "extra"}, {"commit", "apps/demo"}, {"restore", "apps/demo"},
		{"--root"}, {"commit", "apps/demo", "-m"}, {"cat", "apps/demo"},
		{"list", "--root"}, {"branch"}, {"branch", "rename"}, {"branch", "create", "apps/demo"},
		{"branch", "delete", "apps/demo"}, {"branch", "list"}, {"merge"}, {"merge", "apps/demo"},
		{"verify", "extra"}, {"verify", "--bogus"}, {"stats", "extra"}, {"stats", "--full"},
		{"maintain", "extra"}, {"maintain", "--prune=now"}, {"maintain", "--expire=1.day.ago"},
		{"status", "apps/demo", "-b"}, {"fork", "apps/a", "apps/b", "-b", "main"},
		{"merge", "apps/demo", "x", "--bogus"}, {"help", "branch"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := runCLI(context.Background(), args, nil)
			if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT:") || !strings.Contains(stderr, "usage: clade") {
				t.Fatalf("%v = %d, %q, %q", args, code, stdout, stderr)
			}
			if strings.Contains(stderr, "flags:") || strings.Contains(stderr, "examples:") || strings.Contains(stderr, "commands:") || !strings.Contains(stderr, "hint: run 'clade help") || strings.Count(stderr, "\n") > 4 {
				t.Fatalf("usage error must be short: %q", stderr)
			}
		})
	}
}

func TestEnvironmentAndFlagPrecedence(t *testing.T) {
	env := map[string]string{
		"CLADE_ROOT": "/env", "CLADE_ACTOR": "user:env", "CLADE_SESSION": "env_session", "CLADE_LOCK_TIMEOUT": "5s",
	}
	a := newApp(&bytes.Buffer{}, &bytes.Buffer{}, func(key string) string { return env[key] })
	fs, globals := a.globals()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	options, err := globals.options()
	if err != nil || options.Root != "/env" || options.Actor.String() != "user:env" || options.Session != "env_session" || options.LockTimeout != 5*time.Second {
		t.Fatalf("environment options = %+v, %v", options, err)
	}
	fs, globals = a.globals()
	if err := fs.Parse([]string{"--root", "/flag", "--actor", "agent:flag", "--session", "flag_session", "--lock-timeout", "2m", "-q"}); err != nil {
		t.Fatal(err)
	}
	options, err = globals.options()
	if err != nil || options.Root != "/flag" || options.Actor.String() != "agent:flag" || options.Session != "flag_session" || options.LockTimeout != 2*time.Minute || !globals.quiet {
		t.Fatalf("flag options = %+v, %v", options, err)
	}
	fs, globals = a.globals()
	if err := fs.Parse([]string{"--actor=", "--session=", "--root=", "--lock-timeout=0"}); err != nil {
		t.Fatal(err)
	}
	options, err = globals.options()
	if err != nil || options.Actor.String() != "" || options.Session != "" || options.Root != "" || options.LockTimeout != 0 {
		t.Fatalf("explicit empty overrides = %+v, %v", options, err)
	}
	_, globals = newApp(&bytes.Buffer{}, &bytes.Buffer{}, func(string) string { return "" }).globals()
	options, err = globals.options()
	if err != nil || options.LockTimeout != 30*time.Second {
		t.Fatalf("default timeout = %v, %v", options.LockTimeout, err)
	}
}

func TestIdentityValidationAndRequiredActor(t *testing.T) {
	env := map[string]string{"CLADE_ROOT": cliStore(t)}
	for _, args := range [][]string{
		{"--actor", "robot:x", "list"}, {"--actor", "agent:", "list"},
		{"--session", "bad session", "list"}, {"--lock-timeout", "bad", "list"}, {"--lock-timeout", "-1s", "list"},
	} {
		code, _, stderr := runCLI(context.Background(), args, env)
		if code != 1 || !strings.HasPrefix(stderr, "error: INVALID_ARGUMENT:") {
			t.Fatalf("%v = %d, %q", args, code, stderr)
		}
	}
	for _, args := range [][]string{{"create", "apps/demo"}, {"fork", "apps/a", "apps/b"}, {"delete", "apps/demo", "--confirm", "apps/demo"}, {"commit", "apps/demo", "-m", "subject"}, {"restore", "apps/demo", "--rev", "HEAD"}, {"update", "apps/demo"}, {"emancipate", "apps/demo", "-m", "why"}, {"rejoin", "apps/demo"}} {
		code, _, stderr := runCLI(context.Background(), args, env)
		if code != 1 || !strings.Contains(stderr, "ACTOR_REQUIRED") || !strings.Contains(stderr, "hint: export CLADE_ACTOR=agent:<your-id>") {
			t.Fatalf("%v = %d, %q", args, code, stderr)
		}
	}
	code, _, stderr := runCLI(context.Background(), []string{"--actor", "agent:good", "--session", "good_session", "create", "apps/demo"}, env)
	if code != 0 || stderr != "" {
		t.Fatalf("valid actor = %d, %q", code, stderr)
	}
	code, _, stderr = runCLI(context.Background(), []string{"list"}, nil)
	if code != 1 || !strings.Contains(stderr, "STORE_NOT_FOUND") {
		t.Fatalf("missing root = %d, %q", code, stderr)
	}
	// Help remains available even with a broken environment.
	code, _, stderr = runCLI(context.Background(), []string{"commit", "--help"}, map[string]string{"CLADE_ACTOR": "bad", "CLADE_LOCK_TIMEOUT": "bad"})
	if code != 0 || stderr != "" {
		t.Fatalf("help with bad environment = %d, %q", code, stderr)
	}
	code, _, stderr = runCLI(context.Background(), []string{"--actor", "system:ok", "--session=", "--lock-timeout", "1s", "create", "apps/other"}, map[string]string{"CLADE_ROOT": env["CLADE_ROOT"], "CLADE_ACTOR": "bad", "CLADE_SESSION": "bad session", "CLADE_LOCK_TIMEOUT": "bad"})
	if code != 0 || stderr != "" {
		t.Fatalf("override invalid environment = %d, %q", code, stderr)
	}
}

func TestCommandFlags(t *testing.T) {
	commands := commandTable()
	cmd := findCommand(commands, "commit")
	args, err := parseCommandFlags(cmd.flags, []string{"apps/demo", "--meta", "one=1", "-m", "subject with spaces", "--allow-empty", "--meta=two=2"})
	if err != nil || !reflect.DeepEqual(args, []string{"apps/demo"}) || cmd.values.message != "subject with spaces" || !cmd.values.allowEmpty || !reflect.DeepEqual(cmd.values.metadata, stringList{"one=1", "two=2"}) {
		t.Fatalf("interspersed flags = %v, %+v, %v", args, cmd.values, err)
	}
	cmd = findCommand(commands, "cat")
	args, err = parseCommandFlags(cmd.flags, []string{"--rev=HEAD~2", "apps/demo", "--", "-leading-dash"})
	if err != nil || !reflect.DeepEqual(args, []string{"apps/demo", "-leading-dash"}) || cmd.values.rev != "HEAD~2" {
		t.Fatalf("-- separator = %v, %v", args, err)
	}
	cmd = findCommand(commands, "diff")
	args, err = parseCommandFlags(cmd.flags, []string{"apps/demo", "--path", "src", "--path", "assets", "--patch=false"})
	if err != nil || len(args) != 1 || cmd.values.patch || !reflect.DeepEqual(cmd.values.paths, stringList{"src", "assets"}) {
		t.Fatalf("repeated paths = %v, %+v, %v", args, cmd.values, err)
	}
}

func TestMutationsRequireExistingProject(t *testing.T) {
	env := map[string]string{"CLADE_ROOT": cliStore(t), "CLADE_ACTOR": "agent:test"}
	for _, args := range [][]string{
		{"delete", "apps/demo", "--confirm", "apps/demo"},
		{"restore", "apps/demo", "--rev", "HEAD"},
	} {
		code, stdout, stderr := runCLI(context.Background(), args, env)
		if code != 1 || stdout != "" || stderr != "error: PROJECT_NOT_FOUND: project apps/demo does not exist\nhint: clade list\n" {
			t.Fatalf("missing project %v = %d, %q, %q", args, code, stdout, stderr)
		}
	}
}

func TestOutputAndCancellation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	o := output{stdout: &stdout, stderr: &stderr}
	o.Result("head: %s\n", "abc")
	o.Note("more %s", "files")
	o.quiet = true
	o.Note("hidden")
	if stdout.String() != "head: abc\n" || stderr.String() != "note: more files\n" {
		t.Fatalf("output = %q, %q", stdout.String(), stderr.String())
	}
	code, _, failure := runCLI(context.Background(), []string{"-q", "--root", cliStore(t), "create", "apps/demo"}, nil)
	if code != 1 || !strings.Contains(failure, "error: ACTOR_REQUIRED:") || !strings.Contains(failure, "hint:") {
		t.Fatalf("quiet suppressed errors or hints: %d, %q", code, failure)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, args := range [][]string{{"--root", "/store", "list"}, {"help"}} {
		code, result, failure := runCLI(ctx, args, nil)
		if code != 130 || result != "" || failure != "error: INTERRUPTED: command interrupted\n" {
			t.Fatalf("cancellation = %d, %q, %q", code, result, failure)
		}
	}
}

func cliStore(t *testing.T) string {
	t.Helper()
	store, err := engine.Init(context.Background(), engine.Options{Root: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store.Root
}

func TestGlobalFlagsAfterCommand(t *testing.T) {
	root := cliStore(t)
	for _, args := range [][]string{
		{"commit", "apps/a", "-m", "hi", "--actor", "agent:b"},
		{"status", "apps/a", "--root", root},
		{"--root", "/before", "--actor", "bad", "--session", "bad session", "--lock-timeout", "bad", "-q", "commit", "--root", root, "apps/a", "--actor=agent:b", "-m", "hi", "--session", "after", "--lock-timeout=0", "--quiet=false"},
		{"--quiet", "commit", "apps/a", "--actor", "agent:b", "-m", "hi", "-q=false"},
	} {
		var stdout, stderr bytes.Buffer
		a := newApp(&stdout, &stderr, func(key string) string {
			if key == "CLADE_ROOT" {
				return root
			}
			return ""
		})
		if code := a.run(context.Background(), args); code != 1 || stdout.Len() != 0 || stderr.String() != "error: PROJECT_NOT_FOUND: project apps/a does not exist\nhint: clade list\n" || a.quiet {
			t.Fatalf("%v = %d, %q, %q; quiet=%v", args, code, stdout.String(), stderr.String(), a.quiet)
		}
	}
	for _, flag := range []string{"--quiet", "-q"} {
		var stdout, stderr bytes.Buffer
		a := newApp(&stdout, &stderr, func(key string) string {
			if key == "CLADE_ROOT" {
				return root
			}
			return ""
		})
		a.run(context.Background(), []string{"status", "apps/a", flag})
		if !a.quiet {
			t.Fatalf("%s after command did not set quiet", flag)
		}
	}
	// A flag-looking message is consumed as a command flag value, and -- ends
	// parsing for global flags as well as command flags.
	for _, args := range [][]string{
		{"commit", "apps/a", "-m", "--actor=bad", "--actor", "agent:b"},
		{"cat", "apps/a", "--", "--actor=bad"},
	} {
		code, _, stderr := runCLI(context.Background(), args, map[string]string{"CLADE_ROOT": root})
		want := "error: PROJECT_NOT_FOUND: project apps/a does not exist\nhint: clade list\n"
		if code != 1 || stderr != want {
			t.Fatalf("flag value or separator mishandled: %v = %d, %q", args, code, stderr)
		}
	}
}

func TestUsageOutputExact(t *testing.T) {
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"commit", "apps/a"}, "error: INVALID_ARGUMENT: missing required flag -m\nusage: clade commit <project> [-b <branch>] -m <message> [--meta <key=value>]...\n             [--expected-head <sha>] [--allow-empty] [--allow-conflict-markers]\nhint: run 'clade help commit' for details\n"},
		{[]string{"branch"}, "error: INVALID_ARGUMENT: branch needs a subcommand: create, list or delete\nusage: clade [global flags] <command> [args] [flags]\nhint: run 'clade help' for details\n"},
		{nil, "error: INVALID_ARGUMENT: a command is required\nusage: clade [global flags] <command> [args] [flags]\nhint: run 'clade help' for details\n"},
	} {
		code, stdout, stderr := runCLI(context.Background(), test.args, nil)
		if code != 2 || stdout != "" || stderr != test.want {
			t.Fatalf("%v = %d, %q, %q; want stderr %q", test.args, code, stdout, stderr, test.want)
		}
	}
}

func TestHelpPlaceholdersAndDefaults(t *testing.T) {
	for _, test := range []struct {
		command string
		flags   []string
	}{
		{"commit", []string{"-m <message>", "--expected-head <sha>", "--meta <key=value>"}},
		{"log", []string{"--rev <rev>", "--limit <n>", "--cursor <cursor>", "--path <path>", "(default 20)"}},
		{"diff", []string{"--from <rev>", "--to <rev>", "--path <path>", "--context <n>", "--max-bytes <n>"}},
		{"delete", []string{"--confirm <project>"}},
		{"cat", []string{"--offset <n>", "--max-bytes <n>"}},
		{"init", []string{"--pattern <line>"}},
		{"export", []string{"--to <path>", "--format <format>", "--rev <rev>", "-b <branch>", "(default dir)"}},
		{"ref", []string{"--git-dir", "-b <branch>"}},
	} {
		_, stdout, _ := runCLI(context.Background(), []string{"help", test.command}, nil)
		for _, flag := range test.flags {
			if !strings.Contains(stdout, flag) {
				t.Errorf("%s help missing %q", test.command, flag)
			}
		}
	}
	_, before, _ := runCLI(context.Background(), []string{"help", "commit"}, nil)
	_, after, _ := runCLI(context.Background(), []string{"commit", "--root", "/somewhere", "--help"}, nil)
	if before != after {
		t.Fatal("command help changed after parsing globals")
	}
}

func TestInitCLI(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "custom"}[custom], func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "absent store")
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(cwd, root)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--root", "/before", "init", "--root", relative}
			patterns := "apps/*/"
			if custom {
				args = append(args, "--pattern", "teams/*/apps/*/", "--pattern", "!teams/archive/")
				patterns = "teams/*/apps/*/ !teams/archive/"
			}
			code, stdout, stderr := runCLI(context.Background(), args, map[string]string{"CLADE_ROOT": "/env"})
			want := "initialized store at " + root + "\npatterns: " + patterns + "\n" +
				"never saved by default: .env files, except .env.example (change in .store/ignore)\n" +
				"everything else: up to each project's .gitignore\n"
			if code != 0 || stdout != want || stderr != "" {
				t.Fatalf("init = %d, %q, %q; want %q", code, stdout, stderr, want)
			}
		})
	}
}

func TestCommandsOpenStore(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"list"}, {"status", "apps/a"}, {"commit", "apps/a", "-m", "hi"}} {
		code, stdout, stderr := runCLI(context.Background(), args, map[string]string{"CLADE_ROOT": root, "CLADE_ACTOR": "agent:test"})
		if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "error: STORE_NOT_FOUND:") || !strings.Contains(stderr, "clade init") {
			t.Fatalf("%v = %d, %q, %q", args, code, stdout, stderr)
		}
	}
}
