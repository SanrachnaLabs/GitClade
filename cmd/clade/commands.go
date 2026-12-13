package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
)

type command struct {
	name, summary, usage, description string
	examples                          []string
	flags                             *flag.FlagSet
	values                            *commandFlags
	minArgs, maxArgs                  int
	requiredFlags                     []string
	write                             bool
	handler                           func(context.Context, invocation) error
}

type invocation struct {
	options engine.Options
	store   *engine.Store
	args    []string
	flags   *commandFlags
	output  output
}

// Each invocation gets fresh flag storage; no parsed state survives a run.
type commandFlags struct {
	help, adopt, allowEmpty, full, stat, patch, binary bool
	recursive, long, discard, dryRun                   bool
	message, rev, prefix, cursor, path, confirm        string
	expectedHead, from, to                             string
	limit, context                                     int
	offset, maxBytes                                   int64
	patterns, metadata, paths                          stringList
	messageSet, prefixSet, limitSet                    bool
	expectedHeadSet                                    bool
	revSet, pathSet                                    bool
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ", ") }
func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func commandTable() []*command {
	commands := []*command{
		{
			name: "init", summary: "Initialize an empty store.",
			usage: "clade init [--pattern <line>]...", minArgs: 0, maxArgs: 0,
			description: `Create the store, shared bare repository, .cladeprojects and store ignore
rules under --root or CLADE_ROOT. The root must be absent or an empty directory;
do not use init to open or repair an existing store. Requires git 2.45 or newer.

Patterns use gitignore folder syntax and must end in /, including exclusions
such as !apps/archive/. Marker file patterns are not supported in this version.
With no --pattern, the default is apps/*/. Initialization does not need an actor.`,
			examples: []string{
				"clade --root /srv/clade init",
				"clade --root /srv/clade init --pattern 'apps/*/' --pattern 'teams/*/apps/*/'",
			},
		},
		{
			name: "create", summary: "Create an empty project or adopt an existing folder.",
			usage: "clade create <project> [-m <message>] [--adopt]", minArgs: 1, maxArgs: 1, write: true,
			description: `Create an independent history on main, snapshotting the entire folder.
The project path must be allowed by .cladeprojects folder rules and must neither
contain nor be inside another project. Paths have 1–8 lowercase letter, digit
or hyphen segments, each 1–63 characters, and at most 255 bytes in total;
segments cannot start or end with a hyphen.

Use --adopt to track a folder that already exists; without it, an existing
folder is an error. Use fork to start from another project's committed history.
The initial commit may be empty. An actor is required.`,
			examples: []string{"clade create apps/sales-dash", "clade create apps/legacy-crm --adopt -m 'Track existing app'"},
		},
		{
			name: "fork", summary: "Create a project from another project's committed history.",
			usage: "clade fork <source> <project> [--rev <rev>] [-m <message>]", minArgs: 2, maxArgs: 2, write: true,
			description: `Create a project on main from a committed revision of the source. History
and objects are shared; a template is just an ordinary project. The destination
must satisfy create's path, folder pattern and no-nesting rules, and its folder
must not already exist. There is no --adopt option for fork.

Uncommitted source workspace changes are not included. Commit them first if
they belong in the fork. Only committed revisions are accepted. The default
message is "Fork from <source>@<short>". An actor is required.`,
			examples: []string{"clade fork templates/react apps/sales-dash", "clade fork apps/sales-dash apps/sales-copy --rev HEAD~2"},
		},
		{
			name: "list", summary: "List projects in path order with bounded pagination.",
			usage: "clade list [--prefix <path-prefix>] [--limit <n>] [--cursor <cursor>]", minArgs: 0, maxArgs: 0,
			description: `List existing projects sorted by root-relative path with their head and
update time. Filter by path prefix and use the opaque cursor from a next-page
note to continue. The default limit is 100 projects, with a maximum of 1000.
Use info for one project's details; list does not discover untracked folders.`,
			examples: []string{"clade list", "clade list --prefix apps/ --limit 50"},
		},
		{
			name: "info", summary: "Show a project's workspace, origin and head.",
			usage: "clade info <project>", minArgs: 1, maxArgs: 1,
			description: `Show the project ID, absolute workspace path, fork origin when present,
update time and main head. Takes no lock. Use status to inspect uncommitted
workspace changes; info describes the committed project.`,
			examples: []string{"clade info apps/sales-dash", "clade info templates/react"},
		},
		{
			name: "delete", summary: "Soft-delete a project while preserving its work.",
			usage: "clade delete <project> --confirm <project> [-m <message>]", minArgs: 1, maxArgs: 1, write: true,
			description: `Soft-delete the project, capturing its workspace (including uncommitted
work) in a tombstone commit, moving the workspace to store trash and preserving
a deleted ref. The project path is then free to reuse. --confirm must exactly
match the project ID. An actor is required.

Use restore to undo changes while keeping the project. There is no undelete
command in this version; recovery from deleted refs is manual. Data remains
recoverable until an operator removes it.`,
			examples: []string{"clade delete apps/sales-dash --confirm apps/sales-dash", "clade delete apps/old-app --confirm apps/old-app -m 'Retire old app'"},
		},
		{
			name: "status", summary: "Compare a project's workspace with its head.",
			usage: "clade status <project> [--limit <n>]", minArgs: 1, maxArgs: 1,
			description: `Refresh the index cache and compare the entire workspace with main's head.
Report clean or dirty state, totals and a bounded list of changed files. Ignored
files are skipped. Renames appear as a deletion plus an addition. Takes the
workspace lock while staging and reports commit-blocking content errors early.

Status creates no commit. Use diff --patch for content changes, after reviewing
the summary. The default listing limit is 1000 files.`,
			examples: []string{"clade status apps/sales-dash", "clade status apps/sales-dash --limit 50"},
		},
		{
			name: "commit", summary: "Snapshot the entire workspace as a new commit.",
			usage: "clade commit <project> -m <message> [--meta <key=value>]...\n             [--expected-head <sha>] [--allow-empty]", minArgs: 1, maxArgs: 1,
			write: true, requiredFlags: []string{"m"},
			description: `Snapshot all workspace files, skipping .gitignore and store ignore matches.
There is no partial staging: use this command when the entire workspace is
ready. Rename detection is off, so renames appear as deletion plus addition.
An actor is required; actor, optional session and metadata are audited.

If nothing changed, print "nothing to commit" and exit 0 unless --allow-empty
is set. Retrying a successful commit is safe. Use --expected-head with the head
you last observed to detect concurrent commits (HEAD_MOVED, exit 3).

Messages are UTF-8, 1–16 KiB with no NUL; the subject is non-empty and at most
200 characters. Trailing whitespace is trimmed. Caller-written Clade-* audit
trailers are rejected. Metadata has at most 32 entries; keys match
[A-Za-z][A-Za-z0-9-]{0,63}, and values are single-line UTF-8 of at most 1 KiB.`,
			examples: []string{"clade commit apps/sales-dash -m 'Add revenue chart'", "clade commit apps/sales-dash -m 'Fix layout' --meta ticket=WB-12", "clade commit apps/sales-dash -m 'Update' --expected-head 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e"},
		},
		{
			name: "log", summary: "Read committed history, including inherited fork history.",
			usage: "clade log <project> [--rev <rev>] [--path <path>]\n          [--limit <n>] [--cursor <cursor>] [--full] [--stat]", minArgs: 1, maxArgs: 1,
			description: `Walk first parents from the selected committed revision, continuing into
inherited source history for a fork. The default is one line per commit: SHA,
UTC date, actor, operation and subject. --full shows messages and audit fields;
--stat adds changes against each commit's first parent. Takes no lock.

Use --path to keep commits touching a file or path prefix. The default limit
is 20 commits (maximum 200); continue with the cursor from the next-page note.
Use status or diff to inspect work that has not been committed.`,
			examples: []string{"clade log apps/sales-dash", "clade log apps/sales-dash --path src --full --stat --limit 10"},
		},
		{
			name: "diff", summary: "Summarize changes, optionally showing bounded patches.",
			usage: "clade diff <project> [--from <rev>] [--to <rev>] [--path <path>]...\n           [--patch] [--context <n>] [--max-bytes <n>]", minArgs: 1, maxArgs: 1,
			description: `Compare HEAD with WORKSPACE by default. Only --to accepts WORKSPACE;
that comparison locks the workspace and refreshes its index cache. Committed
revisions may also be compared. Renames appear as a deletion plus an addition.

Read the cheap summary first, then request --patch with --path narrowed down.
Patches use unified diff; binary files have no patch text. The patch budget
defaults to 64 KiB, maximum 1 MiB. Truncation is at file boundaries, and a note
lists omitted files. Context defaults to 3 lines, maximum 20.`,
			examples: []string{"clade diff apps/sales-dash", "clade diff apps/sales-dash --patch --path src/App.tsx", "clade diff apps/sales-dash --from HEAD~2 --to HEAD"},
		},
		{
			name: "cat", summary: "Print a bounded byte window of a committed file.",
			usage: "clade cat <project> <path> [--rev <rev>] [--offset <n>] [--max-bytes <n>] [--binary]", minArgs: 2, maxArgs: 2,
			description: `Print a file from a commit as raw bytes. Use normal file tools on the
workspace path to read live files; WORKSPACE is not an accepted revision here.
Paths are relative POSIX paths: no leading / or ./, trailing /, dot segments,
backslashes, .git segments, NUL, newlines or tabs (4096 bytes total, 255/segment).

The byte window defaults to 256 KiB (maximum 10 MiB); truncation notes give
the next offset. UTF-8 text is cut back to the last complete character. Binary
detection checks the first 8 KiB for NUL or invalid UTF-8; without --binary,
print a size notice instead. Directories fail with NOT_A_FILE; use ls for them.`,
			examples: []string{"clade cat apps/sales-dash src/App.tsx", "clade cat apps/sales-dash assets/logo.png --binary --max-bytes 1048576"},
		},
		{
			name: "ls", summary: "List files and directories from a commit.",
			usage: "clade ls <project> [<dir>] [--rev <rev>] [-r] [-l] [--limit <n>] [--cursor <cursor>]", minArgs: 1, maxArgs: 2,
			description: `List sorted entries from a committed tree, at the workspace root when
<dir> is omitted. Directories end in /. -r lists files recursively without
directory entries; -l adds byte size and the executable flag. Use normal file
tools for a live workspace listing; WORKSPACE is not accepted here.

The default limit is 1000 entries (maximum 10000). Continue with the opaque
cursor from the next-page note. Use cat to read a listed file.`,
			examples: []string{"clade ls apps/sales-dash", "clade ls apps/sales-dash src -r -l --rev HEAD~1"},
		},
		{
			name: "restore", summary: "Restore committed content without rewriting history.",
			usage: "clade restore <project> --rev <rev> [-m <message>]\n              [--expected-head <sha>] [--discard] [--dry-run]", minArgs: 1, maxArgs: 1,
			write: true, requiredFlags: []string{"rev"},
			description: `Make the workspace match a committed revision. If its tree differs from
the current head, record a new restore commit; history is never rewritten.
Ignored files remain untouched. An actor is required, including for --dry-run.

Uncommitted changes fail with DIRTY_WORKSPACE unless --discard is explicit.
Preview files that would change with --dry-run. Discarded work is retained as
a recoverable tree for at least two weeks. The default message is
"Restore to <short>". Use --expected-head to detect concurrent commits.

Use --rev HEAD --discard to drop uncommitted changes (no new commit) or recreate
a missing workspace. If a workspace update is interrupted, the ref is unchanged;
recover by running restore --rev HEAD --discard again. WORKSPACE is not accepted.`,
			examples: []string{"clade restore apps/sales-dash --rev HEAD~2 --dry-run", "clade restore apps/sales-dash --rev HEAD~2", "clade restore apps/sales-dash --rev HEAD --discard"},
		},
		{
			name: "maintain", summary: "Repack objects and remove expired store files.",
			usage: "clade maintain [--full]", minArgs: 0, maxArgs: 0,
			description: `Repack the shared object store, compact refs and prune unreachable objects
older than two weeks. The default uses incremental geometric repacking; --full
recompresses all objects with a 250-object window and depth 50. Recent discarded
workspace trees remain recoverable. Deleted project history stays reachable.

Remove trash entries older than seven days and temporary entries older than
24 hours, preserving the Git version cache and entries with newer contents.
Takes only the maintenance lock and fails immediately with LOCKED (exit 3)
if it is held. Runs alongside readers and writers. No actor is required.

Successful create, fork, commit, restore and delete commands automatically run
default maintenance when the estimated loose object count exceeds 6700, after
releasing their locks. A busy maintenance lock skips that automatic run. Set
CLADE_AUTO_MAINTAIN=0 to disable it. Automatic failures appear only as notes.`,
			examples: []string{"clade maintain", "clade maintain --full"},
		},
		{
			name: "help", summary: "Show general help or detailed help for one command.",
			usage: "clade help [command]", minArgs: 0, maxArgs: 1,
			description: `Show commands, usage, defaults, limits and examples. Help needs no root
or actor. clade <command> --help shows the same command help. Global flags work
before the command and anywhere among its arguments; later flags take precedence.
Use -- to stop flag parsing and treat everything after it as arguments.`,
			examples: []string{"clade help", "clade help commit", "clade diff --help"},
		},
	}
	for _, cmd := range commands {
		cmd.flags = newFlagSet(cmd.name)
		cmd.values = &commandFlags{}
		cmd.flags.BoolVar(&cmd.values.help, "help", false, "Show command help and exit successfully.")
		cmd.flags.BoolVar(&cmd.values.help, "h", false, "Show command help and exit successfully.")
		registerFlags(cmd)
		switch cmd.name {
		case "maintain":
			cmd.handler = runMaintain
		case "init":
			cmd.handler = runInit
		case "create":
			cmd.handler = runCreate
		case "fork":
			cmd.handler = runFork
		case "list":
			cmd.handler = runList
		case "info":
			cmd.handler = runInfo
		case "delete":
			cmd.handler = runDelete
		case "status":
			cmd.handler = runStatus
		case "commit":
			cmd.handler = runCommit
		case "log":
			cmd.handler = runLog
		case "diff":
			cmd.handler = runDiff
		case "cat":
			cmd.handler = runCat
		case "ls":
			cmd.handler = runLS
		case "restore":
			cmd.handler = runRestore
		}
	}
	return commands
}

func registerFlags(cmd *command) {
	f, v := cmd.flags, cmd.values
	switch cmd.name {
	case "maintain":
		f.BoolVar(&v.full, "full", false, "Recompress all objects; preserve unreachable objects younger than two weeks.")
	case "init":
		f.Var(&v.patterns, "pattern", "Folder pattern ending in /; repeatable (default: apps/*/ when none given).")
	case "create":
		f.StringVar(&v.message, "m", "Create project", "Initial commit message; 1–16 KiB, subject 1–200 characters.")
		f.BoolVar(&v.adopt, "adopt", false, "Track an existing eligible folder.")
	case "fork":
		revisionFlag(f, &v.rev)
		f.StringVar(&v.message, "m", "", "Commit message (default: Fork from <source>@<short>); normal message limits apply.")
	case "list":
		f.StringVar(&v.prefix, "prefix", "", "Restrict results to this root-relative path prefix.")
		f.IntVar(&v.limit, "limit", 100, "Maximum projects to show; 1–1000.")
		cursorFlag(f, &v.cursor)
	case "delete":
		f.StringVar(&v.confirm, "confirm", "", "Required confirmation: must exactly match the project ID.")
		f.StringVar(&v.message, "m", "Delete project", "Tombstone commit message; 1–16 KiB, subject 1–200 characters.")
	case "status":
		f.IntVar(&v.limit, "limit", 1000, "Maximum changed files to list; 1–10000.")
	case "commit":
		f.StringVar(&v.message, "m", "", "Required message; 1–16 KiB, subject 1–200 characters; no Clade-* trailers.")
		f.Var(&v.metadata, "meta", "Repeatable key=value audit metadata; max 32 entries, keys 1–64 characters, values at most 1 KiB.")
		expectedHeadFlag(f, &v.expectedHead)
		f.BoolVar(&v.allowEmpty, "allow-empty", false, "Create a commit even when the workspace tree is unchanged.")
	case "log":
		revisionFlag(f, &v.rev)
		f.StringVar(&v.path, "path", "", "Keep commits touching this relative path or prefix.")
		f.IntVar(&v.limit, "limit", 20, "Maximum commits to show; 1–200.")
		cursorFlag(f, &v.cursor)
		f.BoolVar(&v.full, "full", false, "Show complete messages and audit fields.")
		f.BoolVar(&v.stat, "stat", false, "Show file changes against each first parent.")
	case "diff":
		f.StringVar(&v.from, "from", "HEAD", "Source committed revision; WORKSPACE is not allowed.")
		f.StringVar(&v.to, "to", "WORKSPACE", "Target revision or WORKSPACE.")
		f.Var(&v.paths, "path", "Restrict to a literal relative path or prefix; repeatable, at most 100 (default: all paths).")
		f.BoolVar(&v.patch, "patch", false, "Append unified patches after the summary; no binary patch text.")
		f.IntVar(&v.context, "context", 3, "Lines of unified diff context; 0–20.")
		f.Int64Var(&v.maxBytes, "max-bytes", 64*1024, "Patch byte budget; 1024–1048576; cut at file boundaries.")
	case "cat":
		revisionFlag(f, &v.rev)
		f.Int64Var(&v.offset, "offset", 0, "Starting byte offset; non-negative.")
		f.Int64Var(&v.maxBytes, "max-bytes", 256*1024, "Byte window size; 1–10485760.")
		f.BoolVar(&v.binary, "binary", false, "Permit raw binary output.")
	case "ls":
		revisionFlag(f, &v.rev)
		f.BoolVar(&v.recursive, "r", false, "List files recursively, without directory entries.")
		f.BoolVar(&v.long, "l", false, "Include byte size and executable flag.")
		f.IntVar(&v.limit, "limit", 1000, "Maximum entries to show; 1–10000.")
		cursorFlag(f, &v.cursor)
	case "restore":
		f.StringVar(&v.rev, "rev", "", "Required committed revision; HEAD, HEAD~N (1–10000), or a 7–64 lowercase hex SHA.")
		f.StringVar(&v.message, "m", "", "Commit message (default: Restore to <short>); normal message limits apply.")
		expectedHeadFlag(f, &v.expectedHead)
		f.BoolVar(&v.discard, "discard", false, "Explicitly allow dropping uncommitted workspace changes.")
		f.BoolVar(&v.dryRun, "dry-run", false, "Preview changed files without modifying workspace or refs.")
	}
}

func revisionFlag(f *flag.FlagSet, value *string) {
	f.StringVar(value, "rev", "HEAD", "Committed revision: HEAD, HEAD~N (1–10000), or a 7–64 lowercase hex SHA reachable from this project.")
}

func cursorFlag(f *flag.FlagSet, value *string) {
	f.StringVar(value, "cursor", "", "Opaque continuation cursor from a next-page note.")
}

func expectedHeadFlag(f *flag.FlagSet, value *string) {
	f.StringVar(value, "expected-head", "", "Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3).")
}

func findCommand(commands []*command, name string) *command {
	for _, cmd := range commands {
		if cmd.name == name {
			return cmd
		}
	}
	return nil
}

const globalHelp = `global flags (before or after the command; later flags override earlier flags and environment):
  --root <dir>          Store root (CLADE_ROOT; required except for help).
  --actor <kind>:<id>   Writer (CLADE_ACTOR; required for create, fork, delete,
                        commit and restore). Kind: user, agent or system.
  --session <id>        Optional audit session (CLADE_SESSION; default: unset).
  --lock-timeout <dur>  Lock wait (CLADE_LOCK_TIMEOUT; default: 30s; minimum: 0).
  -q, --quiet           Suppress note: lines; keep errors/hints.
  -h, --help            Show help.
  Actor IDs and sessions: 1–64 letters, digits, dots, underscores or hyphens.

environment:
  CLADE_AUTO_MAINTAIN=0 Disable automatic repacking after successful writes
                        (default: enabled above 6700 estimated loose objects).

Results go to stdout; errors, hints and notes go to stderr. No color or progress.
Exit codes: 0 success, 1 error, 2 usage, 3 retryable (LOCKED or HEAD_MOVED),
130 interrupted (INTERRUPTED; retryable).
`

func (a *app) printHelp(w io.Writer, commands []*command) {
	fmt.Fprintln(w, "usage: clade [global flags] <command> [args] [flags]")
	fmt.Fprintln(w, "\nIndependent project histories in one shared Git store. Each project uses main.")
	fmt.Fprintln(w, "\ncommands:")
	for _, cmd := range commands {
		fmt.Fprintf(w, "  %-9s %s\n", cmd.name, cmd.summary)
	}
	fmt.Fprintf(w, "\n%s\n", globalHelp)
	fmt.Fprintln(w, "Run clade help <command> or clade <command> --help for details and examples.")
}

func (a *app) printCommandHelp(w io.Writer, cmd *command) {
	fmt.Fprintf(w, "usage: %s\n\n%s\n\nflags:\n", cmd.usage, cmd.description)
	cmd.flags.VisitAll(func(f *flag.Flag) {
		if f.Name == "h" || isGlobalFlag(f.Name) {
			return
		}
		if f.Name == "help" {
			fmt.Fprintf(w, "  -h, --help\n      %s\n", f.Usage)
			return
		}
		prefix := "--"
		if len(f.Name) == 1 {
			prefix = "-"
		}
		name := prefix + f.Name
		if valueName := flagPlaceholder(f.Name); valueName != "" {
			name += " <" + valueName + ">"
		}
		fmt.Fprintf(w, "  %s\n      %s", name, f.Usage)
		if f.DefValue != "" && f.DefValue != "false" {
			fmt.Fprintf(w, " (default %s)", f.DefValue)
		}
		fmt.Fprintln(w)
	})
	fmt.Fprintf(w, "\n%s\nexamples:\n", globalHelp)
	for _, example := range cmd.examples {
		fmt.Fprintf(w, "  %s\n", example)
	}
}

func isGlobalFlag(name string) bool {
	switch name {
	case "root", "actor", "session", "lock-timeout", "q", "quiet":
		return true
	}
	return false
}

func flagPlaceholder(name string) string {
	switch name {
	case "m":
		return "message"
	case "rev", "from", "to":
		return "rev"
	case "expected-head":
		return "sha"
	case "meta":
		return "key=value"
	case "limit", "context", "offset", "max-bytes":
		return "n"
	case "cursor":
		return "cursor"
	case "path":
		return "path"
	case "prefix":
		return "path-prefix"
	case "confirm":
		return "project"
	case "pattern":
		return "line"
	}
	return ""
}

func runInit(ctx context.Context, inv invocation) error {
	store, err := engine.Init(ctx, inv.options, inv.flags.patterns)
	if err != nil {
		return err
	}
	patterns := []string(inv.flags.patterns)
	if len(patterns) == 0 {
		patterns = []string{engine.DefaultPattern}
	}
	inv.output.Result("initialized store at %s\npatterns: %s\n", store.Root, strings.Join(patterns, " "))
	return nil
}
