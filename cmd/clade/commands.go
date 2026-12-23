package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/serve"
)

type command struct {
	name, summary, usage, description string
	examples                          []string
	flags                             *flag.FlagSet
	values                            *commandFlags
	minArgs, maxArgs                  int
	requiredFlags                     []string
	write                             bool
	// actor makes the command refuse to run without an actor, though it is not
	// a store write: it acts on the outside world.
	actor   bool
	handler func(context.Context, invocation) error
}

type invocation struct {
	options engine.Options
	store   *engine.Store
	args    []string
	flags   *commandFlags
	output  output
	getenv  func(string) string
	// helperDir is where git-remote-clade is expected, next to the clade
	// binary; clone puts it in front of PATH for the git it runs.
	helperDir string
}

// Each invocation gets fresh flag storage; no parsed state survives a run.
type commandFlags struct {
	help, adopt, allowEmpty, full, stat, patch, binary bool
	recursive, long, discard, dryRun, gitDir           bool
	noFF, allowConflictMarkers                         bool
	message, rev, prefix, cursor, path, confirm        string
	expectedHead, from, to, branch, into, at, as       string
	format, remote                                     string
	timeout                                            time.Duration
	limit, context                                     int
	offset, maxBytes                                   int64
	patterns, metadata, paths, projects                stringList
	allBranches                                        bool
	since                                              string
	wait                                               time.Duration
	messageSet, prefixSet, limitSet                    bool
	// forks (roadmap spec 20)
	behind, includeEmancipated, includeDeleted bool
	all, templates, missingSet                 bool
	missing                                    string
	expectedHeadSet                            bool
	revSet, pathSet, branchSet                 bool
	// update (roadmap spec 21)
	skip                  bool
	takeUpstream, keepOwn stringList
	// update --all-forks-of (roadmap spec 22)
	allForksOf, conflictsToBranch string
	only                          stringList
	jobs                          int
	leaveConflicts                bool
	// serve (roadmap spec 31)
	listen, tlsCert, tlsKey, maxBody, expires string
	maxConcurrent                             int
	requestTimeout                            time.Duration
	readOnly                                  bool
	// set names the flags that were given on the command line.
	set map[string]bool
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

By default the store never saves .env files (except .env.example). Which other
files belong in a project is set in its .gitignore. Edit .store/ignore to change
the store-wide rules.

Patterns use gitignore folder syntax and must end in /, including exclusions
such as !apps/archive/. Marker file patterns are not supported in this version.
With no --pattern, the default is apps/*/. Initialization does not need an actor.

Two settings may be changed in .store/config, a file in git's config format
that init doesn't create:

  [limits]
          maxFileSize = 100m   # the largest file the store accepts; k, m or g
  [trash]
          keepDays = 7         # days a deleted workspace stays; 0 removes it
                               # at the next clade maintain

Those are the defaults. Another key, or a value that can't be read, is an
INVALID_CONFIG error.`,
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
			usage: "clade fork <source> <project> [--branch <source-branch>] [--rev <rev>] [-m <message>]", minArgs: 2, maxArgs: 2, write: true,
			description: `Create a project on main from a committed revision of the source. History
and objects are shared; a template is just an ordinary project. --branch picks
the source branch (default main); --rev is resolved on it. The destination
must satisfy create's path, folder pattern and no-nesting rules, and its folder
must not already exist. There is no --adopt option for fork.

Uncommitted source workspace changes are not included. Commit them first if
they belong in the fork. Only committed revisions are accepted. The default
message is "Fork from <source>@<short>". An actor is required.`,
			examples: []string{"clade fork templates/react apps/sales-dash", "clade fork apps/sales-dash apps/sales-copy --rev HEAD~2", "clade fork templates/react apps/beta --branch next"},
		},
		{
			name: "list", summary: "List projects in path order with bounded pagination.",
			usage: "clade list [--prefix <path-prefix>] [--limit <n>] [--cursor <cursor>]", minArgs: 0, maxArgs: 0,
			description: `List existing projects sorted by root-relative path with their main head,
number of branches and update time. Filter by path prefix and use the opaque cursor from a next-page
note to continue. The default limit is 100 projects, with a maximum of 1000.
Use info for one project's details; list does not discover untracked folders.`,
			examples: []string{"clade list", "clade list --prefix apps/ --limit 50"},
		},
		{
			name: "info", summary: "Show a project's workspace, origin, head and branches.",
			usage: "clade info <project> [-b <branch>]", minArgs: 1, maxArgs: 1,
			description: `Show the project ID, the absolute workspace path and head of the selected
branch (default main), fork origin when present, and the branch table (see
branch list). Takes no lock. Use status to inspect uncommitted workspace
changes; info describes the committed project.`,
			examples: []string{"clade info apps/sales-dash", "clade info apps/sales-dash -b region-filter"},
		},
		{
			name: "delete", summary: "Soft-delete a project while preserving its work.",
			usage: "clade delete <project> --confirm <project> [-m <message>]", minArgs: 1, maxArgs: 1, write: true,
			description: `Soft-delete the project and all its branches, capturing each workspace
(including uncommitted work and merges in progress) in a tombstone commit, moving the workspace to store trash and preserving
a deleted ref. The project path is then free to reuse. --confirm must exactly
match the project ID. An actor is required. A branch ref that plain git made
with a name clade can't read is not deleted, and a note names it (see verify).

Use restore to undo changes while keeping the project. clade deleted lists
deleted projects and clade undelete brings one back. Workspaces stay in store
trash for 7 days, or trash.keepDays of .store/config, until clade maintain
removes older ones; after that, undelete rebuilds them from the tombstone
commits, without ignored files.`,
			examples: []string{"clade delete apps/sales-dash --confirm apps/sales-dash", "clade delete apps/old-app --confirm apps/old-app -m 'Retire old app'"},
		},
		{
			name: "deleted", summary: "List soft-deleted projects that undelete can bring back.",
			usage: "clade deleted [--prefix <path-prefix>] [--limit <n>] [--cursor <cursor>]", minArgs: 0, maxArgs: 0,
			description: `List projects removed with clade delete, by project path and then oldest
deletion first: when each was deleted, by which actor, and how many branches
it had. A path deleted more than once has one line per deletion; pass its
DELETED AT time to clade undelete --at. Branches deleted on their own with
clade branch delete are not listed. Reads refs only and takes no lock.`,
			examples: []string{"clade deleted", "clade deleted --prefix apps/"},
		},
		{
			name: "undelete", summary: "Bring back a soft-deleted project and all its branches.",
			usage: "clade undelete <project> [--at <time>] [--as <project>]", minArgs: 1, maxArgs: 1, write: true,
			description: `Bring back a project removed with clade delete: every branch at the head it
had, every workspace with the uncommitted changes it had at the time, and any
merge in progress. Workspaces come back from store trash, ignored files
included; if the trash copy is gone (clade maintain removes trash after 7
days, or trash.keepDays of .store/config), the workspace is rebuilt from its
tombstone commit instead, without ignored files. No commit is written; the
reflog records the undelete.

If the path was deleted more than once, --at picks the deletion: a DELETED AT
time from clade deleted, or the unixNano suffix of its deleted refs. If the
path is in use again, --as restores under another project ID, which must be
eligible like any new project. An actor is required.`,
			examples: []string{"clade undelete apps/sales-dash", "clade undelete apps/sales-dash --at 2026-12-11T09:20:00Z --as apps/sales-dash-restored"},
		},
		{
			name: "export", summary: "Write one commit's tracked files to a folder or archive.",
			usage: "clade export <project> [-b <branch>] [--rev <rev>] --to <path>\n             [--format dir|tar|tgz]", minArgs: 1, maxArgs: 1,
			requiredFlags: []string{"to"},
			description: `Write exactly the tracked files of one committed revision (default: the head
of main) so a build or deploy can use them. Uncommitted workspace changes,
ignored files and clade internals are never included; the output names the
exported commit so a deploy can record it. Takes no lock and needs no actor.

--format dir (the default) needs --to to be absent or an empty directory;
anything else fails with EXPORT_TARGET_EXISTS. Files are written to a sibling
<path>.clade-tmp-<random> folder and moved into place, so a reader never sees
half an export. --format tar or tgz writes one archive file, which must not
exist; it goes through a sibling <path>.clade-tmp-<random> file in the same
way. On a file system without hard links the archive is copied into <path>
instead, so a reader can see it grow and a killed export can leave it partial.
A killed export can also leave that folder or file behind: clade never deletes
it, and you can remove it yourself. --to - writes the archive to stdout and
the summary to stderr (--json cannot be combined with --to -). Any other --to
must be outside the store root: a path inside it would land in a project
workspace or in clade's own folder, and is refused with INVALID_ARGUMENT.

Files are 0644 (0755 when executable), folders 0755, and every time is the
commit's time. Symlinks are written as symlinks and never followed. Git's
export-ignore and export-subst attributes are not applied.`,
			examples: []string{"clade export apps/sales-dash --to /deploy/sales-dash", "clade export apps/sales-dash -b region-filter --rev HEAD~2 --to build/src --format dir", "clade export apps/sales-dash --format tgz --to sales-dash.tgz", "clade export apps/sales-dash --format tar --to - | tar -x -C out"},
		},
		{
			name: "clone", summary: "Make an ordinary git clone of a project, to work in with plain git.",
			usage: "clade clone <project|clade+https://host:port/project> <dir> [-b <branch>]", minArgs: 2, maxArgs: 2,
			description: `Make <dir> a git repository of a project, for tools and agents that work
with plain git: git status, git diff, git commit, git push all work in it.
<dir> must not exist, or be an empty folder, and must not be inside the store.
A clone never deletes or overwrites a file it did not make: a failed one removes
only what it made. It is built in <dir>/.clade-tmp-<random> and moved into <dir>;
a killed clone can leave that folder (or part of the clone) behind, and you can
delete it.

The clone copies no objects: it reads the store's own through git alternates,
so it is instant whatever the project's size. Its remote origin is
clade::<project>, which git serves through git-remote-clade (installed next to
clade): git fetch shows the project's branches; git push applies a commit to
the project's branch, with every rule of clade commit, as the actor named by
CLADE_ACTOR or, if unset, by git config user.name. A fork also gets a
read-only remote upstream, the one branch it follows. Branch -b (default
main) is checked out, tracking origin.

The clone's git config records the store (clade.root) and the project
(clade.project). If an actor is given (--actor or CLADE_ACTOR), it also sets
user.name to it and user.email to <id>@<kind>.clade.invalid, so commits made
there have it as their author. A commit may have any author name; who pushed
it is recorded separately.

Reading needs no actor and takes no lock. Pushes are what a push is: only
branches, no forced pushes, no tags; see "Working with plain git" in the
README for the rules and their hints.

For a machine without the store, give the address of a clade serve instead
of a project: clade+https://host:port/<project> (clade+http:// only for a
loopback address). The clone then holds its own copy of the objects, needs no
store and no --root, and its origin is clade::https://host:port/<project>,
which clone takes as the same address. A bare https:// or http:// URL is
refused with the command to type: clone a plain git repository with git clone.
The token comes from CLADE_TOKEN, is never written to the clone, and has to be
set for every later git fetch and git push. CLADE_CA_FILE names a PEM file of
the certificate authorities to trust instead of the system's. user.name is
the actor of the token unless --actor or CLADE_ACTOR says otherwise (a push is
recorded as the token's actor either way).`,
			examples: []string{"clade clone apps/sales-dash ~/work/sales-dash", "clade --actor agent:fixer clone apps/sales-dash /tmp/fix -b region-filter", "CLADE_TOKEN=… clade clone clade+https://clade.internal:8417/apps/sales-dash ~/work/sales-dash"},
		},
		{
			name: "ref", summary: "Print the git ref of a branch, or the store's git directory.",
			usage: "clade ref <project> [-b <branch>]\n          clade ref --git-dir", minArgs: 0, maxArgs: 1,
			description: `Print the stable ref name of a project branch (default main), so CI can read
the store with plain git. The project and branch must exist. With --git-dir,
print the path of the store's bare repository instead; that form takes no
project and no branch. The ref layout is part of the CLI contract: if it ever
changes, ref keeps printing a name that works.

Reading the store with plain git is fine. Writing to it with plain git is not
supported: that skips every check. Takes no lock.`,
			examples: []string{"clade ref apps/sales-dash", "clade ref apps/sales-dash -b region-filter", "clade ref --git-dir", `git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out`},
		},
		{
			name: "forks", summary: "List a project's forks, who is behind, and who lacks a fix.",
			usage: "clade forks <project> [-b <branch>] [--recursive] [--behind] [--include-emancipated]\n             [--include-deleted] [--limit <n>] [--cursor <cursor>]\n       clade forks <project> --missing <rev> [-b <branch>] [--recursive] [--all]\n             [--limit <n>] [--cursor <cursor>]\n       clade forks --templates [--limit <n>] [--cursor <cursor>]", minArgs: 0, maxArgs: 1,
			description: `Answer "who came from this project, and who is out of date?". A fork keeps a
parent: the project and branch it was forked from, read from its own history
(its fork commit), so the answer never goes out of date. Lists the children
whose parent branch is -b (default main), one line each: the commit the fork
started from, how many commits the parent branch has that the fork's main
lacks (BEHIND, shown 1000+ past a thousand), its state and when its main last
changed. Takes no lock and needs no actor.

STATE is follows, updating (an update from the parent is in progress),
emancipated (it stopped following its parent; hidden unless
--include-emancipated and never behind) or deleted (soft-deleted; only with
--include-deleted). --behind keeps the forks with BEHIND above zero.
--recursive adds forks of forks, and deeper, with a DEPTH column; each is
behind its own parent, not the top template. Output is paged like list: the
default limit is 200 (1–1000) and the cursor comes from the next-page note.

--missing <rev> asks who still lacks one commit of the project. Each child is
has it (not listed unless --all), skipped (an update skipped it on the
record), updating, on branch <b>, emancipated or not updated, so every fork
shows until it has the commit or declined it. --templates lists every project
with at least one fork: its forks, how many are up to date, behind, updating
and emancipated.

Reading may refresh the lineage cache (.store/lineage), which only saves
walking history; it is never trusted over history.`,
			examples: []string{"clade forks templates/react", "clade forks templates/react --behind --recursive", "clade forks templates/react --missing e5f6a7b8", "clade forks --templates"},
		},
		{
			name: "push", summary: "Push a project's history to an outside git repository.",
			usage: "clade push <project> --remote <url> [-b <branch>] [--as <remote-branch>]\n           [--timeout <dur>]", minArgs: 1, maxArgs: 1,
			requiredFlags: []string{"remote"}, actor: true,
			description: `Copy the committed head of a branch (default main) to refs/heads/<remote-branch>
of an ordinary git repository, so an app can move out to GitHub or another
host with its full history, including the template history it was forked from.
It is a one-way copy: the project stays in the store.

Fast-forward only, never forced. If the remote branch has commits this branch
doesn't, the push fails with REMOTE_REJECTED and nothing changes on either
side; use --as to push to a new branch instead. Running it again is safe: a
remote already at the head prints "already up to date" and exits 0, and a
later run sends only newer commits. Uncommitted changes, tags, notes and other
branches are never pushed. The store is not changed and no lock is taken, but
an actor is required because it writes to the outside world, and the output
names it.

The URL must be https://host/path, ssh://user@host/path or user@host:path.
Anything else (file://, a local path, http://, ext:: and other helpers, a
leading -) is INVALID_ARGUMENT, and nothing is started. Credentials in the
URL are ignored: for HTTPS set CLADE_REMOTE_TOKEN (sent as a Basic header
that never appears on a command line and is removed from git's messages); for
SSH load a key into ssh-agent (SSH_AUTH_SOCK and GIT_SSH_COMMAND are passed
through).

Behind a proxy or with a private certificate authority, set what git reads:
HTTP_PROXY, HTTPS_PROXY and NO_PROXY (in either case), and GIT_SSL_CAINFO,
GIT_SSL_CAPATH, SSL_CERT_FILE or SSL_CERT_DIR. A proxy password is removed
from git's messages. Certificates are always checked. CLADE_CA_FILE is not
used here: it is for clade serve.

git runs with no credential helpers, no ~/.gitconfig, no terminal prompts and
no other part of your environment. A remote that asks for credentials fails
with REMOTE_AUTH_FAILED, a network failure or --timeout (default 2m, for the
whole push) with REMOTE_UNREACHABLE, which can be retried.`,
			examples: []string{"clade push apps/sales-dash --remote git@github.com:acme/sales-dash.git", "CLADE_REMOTE_TOKEN=$TOKEN clade push apps/sales-dash --remote https://github.com/acme/sales-dash.git", "clade push apps/sales-dash -b release --as main --remote ssh://git@git.example.com/acme/sales-dash.git --timeout 30s"},
		},
		{
			name: "status", summary: "Compare a project's workspace with its head.",
			usage: "clade status <project> [-b <branch>] [--limit <n>]", minArgs: 1, maxArgs: 1,
			description: `Refresh the index cache and compare the branch's entire workspace with its
head (default branch main). Report clean or dirty state, totals and a bounded
list of changed files. While a merge is in progress, also show what is being
merged and which conflicted files still contain conflict markers. Ignored
files are skipped. Renames appear as a deletion plus an addition. Takes the
workspace lock while staging and reports commit-blocking content errors early.

Status creates no commit. Use diff --patch for content changes, after reviewing
the summary. The default listing limit is 1000 files.`,
			examples: []string{"clade status apps/sales-dash", "clade status apps/sales-dash -b region-filter --limit 50"},
		},
		{
			name: "commit", summary: "Snapshot the entire workspace as a new commit.",
			usage: "clade commit <project> [-b <branch>] -m <message> [--meta <key=value>]...\n             [--expected-head <sha>] [--allow-empty] [--allow-conflict-markers]", minArgs: 1, maxArgs: 1,
			write: true, requiredFlags: []string{"m"},
			description: `Snapshot all workspace files of a branch (default main), skipping
what .store/ignore or the workspace's .gitignore files ignore. .store/ignore
wins: a .gitignore can add ignores but not re-include what the store ignores.
There is no partial staging: use this command when the entire workspace is
ready. Rename detection is off, so renames appear as deletion plus addition.
An actor is required; actor, optional session and metadata are audited.

If nothing changed, print "nothing to commit" and exit 0 unless --allow-empty
is set. Retrying a successful commit is safe. Use --expected-head with the head
you last observed to detect concurrent commits (HEAD_MOVED, exit 3).

While a merge is in progress, commit finishes it with a merge commit, even if
nothing changed. It fails with UNRESOLVED_CONFLICTS while a conflicted file
still has a conflict marker line, unless --allow-conflict-markers is set.

Messages are UTF-8, 1–16 KiB with no NUL, and the subject (first line) is
non-empty. Trailing whitespace is trimmed. log shortens long subjects to 100
characters; log --full shows the whole message. Caller-written Clade-* audit
trailers are rejected. Metadata has at most 32 entries; keys match
[A-Za-z][A-Za-z0-9-]{0,63}, and values are single-line UTF-8 of at most 1 KiB.`,
			examples: []string{"clade commit apps/sales-dash -m 'Add revenue chart'", "clade commit apps/sales-dash -m 'Fix layout' --meta ticket=WB-12", "clade commit apps/sales-dash -m 'Update' --expected-head 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e", "clade commit apps/sales-dash -b region-filter -m 'Add region filter'"},
		},
		{
			name: "log", summary: "Read committed history, including inherited fork history.",
			usage: "clade log <project> [-b <branch>] [--rev <rev>] [--path <path>]\n          [--limit <n>] [--cursor <cursor>] [--full] [--stat]", minArgs: 1, maxArgs: 1,
			description: `Walk first parents from the selected committed revision (default: the
branch's HEAD; on main that gives one entry per merge), continuing into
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
			usage: "clade diff <project> [-b <branch>] [--from <rev>] [--to <rev>] [--path <path>]...\n           [--patch] [--context <n>] [--max-bytes <n>]", minArgs: 1, maxArgs: 1,
			description: `Compare HEAD with WORKSPACE of the branch (default main) by default. Only
--to accepts WORKSPACE; that comparison locks the workspace and refreshes its
index cache. Committed revisions may also be compared, including other branches:
--from @main --to HEAD shows what a branch would bring into main. Renames appear
as a deletion plus an addition.

Read the cheap summary first, then request --patch with --path narrowed down.
Patches use unified diff; binary files have no patch text. The patch budget
defaults to 64 KiB, maximum 1 MiB. Truncation is at file boundaries, and a note
lists omitted files. Context defaults to 3 lines, maximum 20.`,
			examples: []string{"clade diff apps/sales-dash", "clade diff apps/sales-dash --patch --path src/App.tsx", "clade diff apps/sales-dash --from HEAD~2 --to HEAD", "clade diff apps/sales-dash -b region-filter --from @main --to HEAD"},
		},
		{
			name: "cat", summary: "Print a bounded byte window of a committed file.",
			usage: "clade cat <project> <path> [-b <branch>] [--rev <rev>] [--offset <n>] [--max-bytes <n>] [--binary]", minArgs: 2, maxArgs: 2,
			description: `Print a file from a commit as raw bytes. Use normal file tools on the
workspace path to read live files; WORKSPACE is not an accepted revision here.
Paths are relative POSIX paths: no leading / or ./, trailing /, dot segments,
backslashes, .git segments, NUL, newlines or tabs (4096 bytes total, 255/segment).

The byte window defaults to 256 KiB (maximum 10 MiB); truncation notes give
the next offset. UTF-8 text is cut back to the last complete character; a
character longer than --max-bytes is printed whole, so a page can be up to 3
bytes over.
Binary detection checks the first 8 KiB for NUL or invalid UTF-8; without
--binary, print a size notice instead. Directories fail with NOT_A_FILE; use ls
for them.`,
			examples: []string{"clade cat apps/sales-dash src/App.tsx", "clade cat apps/sales-dash assets/logo.png --binary --max-bytes 1048576"},
		},
		{
			name: "ls", summary: "List files and directories from a commit.",
			usage: "clade ls <project> [<dir>] [-b <branch>] [--rev <rev>] [-r] [-l] [--limit <n>] [--cursor <cursor>]", minArgs: 1, maxArgs: 2,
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
			usage: "clade restore <project> --rev <rev> [-b <branch>] [-m <message>]\n              [--expected-head <sha>] [--discard] [--dry-run]", minArgs: 1, maxArgs: 1,
			write: true, requiredFlags: []string{"rev"},
			description: `Make a branch's workspace (default main) match a committed revision, which
may be on another branch (@main). If its tree differs from
the current head, record a new restore commit; history is never rewritten.
Ignored files remain untouched. An actor is required, including for --dry-run.

Uncommitted changes fail with DIRTY_WORKSPACE unless --discard is explicit.
Preview files that would change with --dry-run. Discarded work is retained as
a recoverable tree for at least two weeks. The default message is
"Restore to <short>". Use --expected-head to detect concurrent commits.

Use --rev HEAD --discard to drop uncommitted changes (no new commit), abort a
merge in progress, or recreate a missing workspace. If a workspace update is interrupted, the ref is unchanged;
recover by running restore --rev HEAD --discard again. WORKSPACE is not accepted.`,
			examples: []string{"clade restore apps/sales-dash --rev HEAD~2 --dry-run", "clade restore apps/sales-dash --rev HEAD~2", "clade restore apps/sales-dash --rev HEAD --discard"},
		},
		{
			name: "branch create", summary: "Create a branch with its own workspace.",
			usage: "clade branch create <project> <branch> [--from <rev>] [--meta <key=value>]...", minArgs: 2, maxArgs: 2, write: true,
			description: `Create a branch of a project at a committed revision (default @main), with
its own workspace and index under .store/branches. No commit is written. The
output gives the workspace path: edit files there, then commit with -b.

Name branches however you like: letters, digits, . _ and -, with / to group,
up to 200 bytes (for example release/v1.2, Feature_x or agent/run-12). Git's
own rules apply, and a name can't start with - or be HEAD or HEAD/... . Only
main is reserved. A name can't be both a branch and a group (agent and
agent/x), and names can't differ only in capitals (fix and Fix).
There is no limit on the number of branches.

Who created the branch and why live beside the name, not in it: the actor
(required), the session and any --meta notes are recorded and shown by branch
list (--full for notes).`,
			examples: []string{"clade branch create apps/sales-dash region-filter", "clade branch create apps/sales-dash agent/run-12 --from HEAD~1 --meta ticket=WB-12 --meta reason='region filter for sales'"},
		},
		{
			name: "branch list", summary: "List a project's branches against main.",
			usage: "clade branch list <project> [--full]", minArgs: 1, maxArgs: 1,
			description: `List branches with main first, then by name: head, last update, commits
ahead of and behind main (capped at 1000, shown as 1000+), the branch being
merged in while a merge is in progress, who created it, and its workspace
path (the last column, which may contain spaces). "-" marks an empty cell.
--full prints a block per branch that adds the creation time, session,
starting revision and --meta notes. Takes no lock.`,
			examples: []string{"clade branch list apps/sales-dash", "clade branch list apps/sales-dash --full"},
		},
		{
			name: "branch delete", summary: "Soft-delete a branch while preserving its work.",
			usage: "clade branch delete <project> <branch> --confirm <branch> [-m <message>]", minArgs: 2, maxArgs: 2, write: true,
			description: `Soft-delete one branch other than main. If its workspace has uncommitted
changes or a merge in progress, a tombstone commit captures them first. The
workspace moves to store trash and the head is kept under a deleted ref.
--confirm must exactly match the branch name. Use delete for a whole project.
An actor is required.`,
			examples: []string{"clade branch delete apps/sales-dash region-filter --confirm region-filter"},
		},
		{
			name: "merge", summary: "Merge one branch's committed head into another.",
			usage: "clade merge <project> <from> [--into <branch>] [-m <message>]\n            [--expected-head <sha>] [--no-ff] [--dry-run]", minArgs: 2, maxArgs: 2, write: true,
			description: `Merge the committed head of branch <from> into --into (default main) with
git's merge. Uncommitted changes of <from> are not merged, and the target
workspace must be clean (DIRTY_WORKSPACE). The result is "already up to date",
a fast-forward (unless --no-ff), or a merge commit. Use --expected-head with
the target head you reviewed; it fails with HEAD_MOVED if the target moved.

Conflicts are not an error: the target workspace gets diff3 conflict markers,
status shows the merge, and the command exits 4. Resolve the files and run
commit on the target to finish, or abort with restore --rev HEAD --discard.
--dry-run reports the outcome and changes nothing. To update a branch from
main, merge in the other direction: merge <project> main --into <branch>.
An actor is required.`,
			examples: []string{"clade merge apps/sales-dash region-filter", "clade merge apps/sales-dash region-filter --dry-run", "clade merge apps/sales-dash main --into region-filter"},
		},
		{
			name: "update", summary: "Bring the project's upstream (template) changes into a branch, or into every fork.",
			usage: "clade update <project> [-b <branch>] [--rev <rev>] [--expected-head <sha>]\n             [-m <message>] [--dry-run]\n             [--take-upstream <path>]... [--keep-own <path>]...\n       clade update <project> [-b <branch>] [--rev <rev>] --skip -m <reason>\n       clade update --all-forks-of <template> [-b <template-branch>] [--rev <rev>]\n             [--recursive] [--only <pattern>]... [--jobs <n>] [--dry-run]\n             [--conflicts-to-branch <name> | --leave-conflicts]\n             [-m <message>] [--limit <n>]", minArgs: 0, maxArgs: 1, write: true,
			description: `Merge the committed head of the project's upstream (the project and branch
it was forked from, see clade info) into branch -b (default main), with the
same merge as clade merge. There is no --from: the source is always the
upstream. A project that wasn't forked has NO_UPSTREAM; one that stopped
following its parent has EMANCIPATED. A non-main branch is updated from main's
upstream. --rev takes an older upstream commit: it must be on the upstream
branch (REVISION_NOT_FOUND).

The branch's workspace must be clean (DIRTY_WORKSPACE). The result is "already
up to date", or a merge commit with Clade-Op: update and Clade-Updated-From. An
update is never a fast-forward. Paths matched by the project's .clade-own
(read from the branch head) keep the project's version and are reported as kept
(owned); they never conflict. --take-upstream and --keep-own take the
upstream's or the project's version of a file, or a folder when the path ends
in /, for this update only; the same path in both is INVALID_ARGUMENT, and a
path that is nowhere is PATH_NOT_FOUND.

While an update is in progress, update <project> --take-upstream <path> or
--keep-own <path> settles just those files in place (the other files, markers
and your edits stay); --rev must then be omitted or name the update's own
upstream commit. It exits 4 while conflicts remain, 0 once none do (then run
commit).

Conflicts are not an error: the workspace gets diff3 markers, status shows
"updating from <upstream>", and the command exits 4. The output lists what the
upstream changed. Resolve the files and run commit on the branch to finish
(Clade-Op: update), or abort with restore --rev HEAD --discard. --dry-run
reports the outcome and changes nothing; a would-be conflict exits 4.
--expected-head fails with HEAD_MOVED if the branch moved.

--skip -m <reason> declines the upstream change on the record: a commit with
the branch's own files, parents [head, upstream commit] and Clade-Op:
update-skip. The change counts as merged, so forks --behind stops counting it,
the next update doesn't raise it again, and forks --missing shows it as
skipped with the reason. The workspace is not touched and may be dirty.
An actor is required.

--all-forks-of <template> rolls the template's head (or --rev on -b, default
main) out to every fork: F is resolved once and printed, every project gets
that same F even if the template moves, and each project is updated exactly as
above, up to --jobs (default 4, at most 32) at a time with only that project's
locks. --recursive adds forks of forks after their parent, updating from the
parent's new head; --only keeps projects matching gitignore-style patterns;
emancipated and deleted forks are left out and counted. Conflicts are found
before anything is touched, so by default a conflicting project is left
exactly as it was. --conflicts-to-branch <name> instead updates it on a new
branch <name> made from its main (markers in the branch's workspace, main
untouched); --leave-conflicts leaves markers in main like a single update. The
two can't be combined. A project that can't be updated is skipped with
DIRTY_WORKSPACE, MERGE_IN_PROGRESS, LOCKED (after --lock-timeout),
WORKSPACE_MISSING, IGNORED_FILES_IN_THE_WAY, BRANCH_EXISTS or
INVALID_OWN_FILE; the others go on. One line per project is printed as it
finishes (at most --limit, default 1000, problems first when cut), then a
summary. Exit 1 with ROLLOUT_INCOMPLETE when a skip isn't retryable, 3 when
every skip was LOCKED, else 4 if any project conflicted, else 0. --dry-run
classifies every project (would update, up-to-date, would conflict, would
skip) and changes nothing. Running it again retries only what is left. Each
real run writes .store/rollouts/<template>/<time>.json, which forks --missing
uses to explain a project that wasn't updated.`,
			examples: []string{"clade update apps/hr-portal", "clade update apps/hr-portal --dry-run", "clade update apps/hr-portal --take-upstream package-lock.json", "clade update apps/hr-portal --skip -m 'uses webpack, not Vite'", "clade update --all-forks-of templates/react --dry-run", "clade update --all-forks-of templates/react --conflicts-to-branch react-fix"},
		},
		{
			name: "emancipate", summary: "Stop following the parent project, on the record.",
			usage: "clade emancipate <project> -m <reason> [--expected-head <sha>]", minArgs: 1, maxArgs: 1, write: true,
			description: `Make a project stop following the project it was forked from. Use it when
the project has changed so much that template updates only get in the way. It
writes one commit on main with Clade-Op: emancipate: the head's own tree, so
no file changes, and -m as its message body. -m is required: the reason is the
point (INVALID_ARGUMENT without it). The reason is what clade info, forks
--include-emancipated and forks --missing show later.

History is never rewritten. The fork commit and the template's history stay in
the project, and log still shows them; only what happens from now on changes.
While emancipated the project is hidden from forks (add --include-emancipated),
update refuses it with EMANCIPATED, and rollouts leave it out. Forks of this
project are unaffected: it is still their parent. clade rejoin undoes it.

A project that wasn't forked has NO_UPSTREAM. An update or merge in progress
on main is MERGE_IN_PROGRESS: finish or abort it first. The workspace is not
touched and may be dirty. Running it again prints "already emancipated since
<date> by <actor>" and writes nothing (exit 0). Use --expected-head with the
head you reviewed; it fails with HEAD_MOVED if main moved. An actor is
required.`,
			examples: []string{"clade emancipate apps/tiny-tool -m 'full redesign, the template no longer fits'"},
		},
		{
			name: "rejoin", summary: "Follow the parent project again after emancipate.",
			usage: "clade rejoin <project> [-m <message>] [--expected-head <sha>]", minArgs: 1, maxArgs: 1, write: true,
			description: `Make an emancipated project follow its original parent again. It writes one
commit on main with Clade-Op: rejoin and the head's own tree, so no file
changes; -m, when given, is the commit's message body (the subject is
"Rejoin <parent>"). Afterwards forks shows how far behind the project is, and
the output says how many parent commits it lacks. Catching up is a normal
clade update. A project can only rejoin its original parent.

A project that isn't emancipated prints "already follows <parent>" and writes
nothing (exit 0). A project that wasn't forked has NO_UPSTREAM; an update or
merge in progress on main is MERGE_IN_PROGRESS. The workspace is not touched
and may be dirty. Use --expected-head with the head you reviewed; it fails
with HEAD_MOVED if main moved. An actor is required.`,
			examples: []string{"clade rejoin apps/tiny-tool", "clade rejoin apps/tiny-tool -m 'the redesign shipped; back on the template'"},
		},
		{
			name: "maintain", summary: "Repack objects and remove expired store files.",
			usage: "clade maintain [--full]", minArgs: 0, maxArgs: 0,
			description: `Repack the shared object store, compact refs and prune unreachable objects
older than two weeks. The default uses incremental geometric repacking; --full
recompresses all objects with a 250-object window and depth 50. Recent discarded
workspace trees remain recoverable. Deleted project history stays reachable.

Remove trash entries older than 7 days (trash.keepDays in .store/config; 0
removes all of them) and temporary entries older than 24 hours, preserving the
Git version cache and entries with newer contents. Trash that a delete or
undelete is using stays. With a .store/config that can't be read, maintain
removes nothing and fails with INVALID_CONFIG.
Read-only folders in an expired entry are made writable so it can be removed.
What still can't be inspected or removed stays, a note says why, and the rest
of the cleanup carries on.
Takes only the maintenance lock and fails immediately with LOCKED (exit 3)
if it is held. Runs alongside readers and writers. No actor is required.

Successful create, fork, commit, restore and delete commands automatically run
default maintenance when the estimated loose object count exceeds 6700, after
releasing their locks. A busy maintenance lock skips that automatic run. Set
CLADE_AUTO_MAINTAIN=0 to disable it. Automatic failures appear only as notes.`,
			examples: []string{"clade maintain", "clade maintain --full"},
		},
		{
			name: "stats", summary: "Show store size figures for capacity planning.",
			usage: "clade stats", minArgs: 0, maxArgs: 0,
			description: `Show how many projects, branches, deleted projects and branches and merges
in progress the store holds; its object count, pack and loose object sizes;
the tracked files at every branch head (what the workspaces hold, ignored
files aside); and what store trash holds. Notes suggest clade maintain when
loose objects pass 6700, or maintain --full when packs pass 50. Reads only and
takes no lock; with writers running, figures are a snapshot over a short time.`,
			examples: []string{"clade stats"},
		},
		{
			name: "verify", summary: "Check the store for problems without repairing them.",
			usage: "clade verify [--full]", minArgs: 0, maxArgs: 0,
			description: `Check refs, workspaces, merge states, index caches, ref locks and the
project layout, printing one line per issue (severity, kind, subject, detail)
and then a summary. Exit 1 (STORE_UNHEALTHY) if any issue is an error, else 0,
so a nightly job can alert on the exit code. Warnings and info never fail.

Errors: missing_workspace, nested_projects, stale_ref_lock,
invalid_pattern_file, fsck, bad_ref (a ref made with plain git whose name clade
can't read, which every other command leaves out, or two branches that differ
only in capitals; the detail says what to do). Warnings: orphan_workspace, orphan_project_dir,
stale_merge_state, corrupt_index, bad_snapshot, unknown_file (a file among
the merge states or branch records that clade doesn't read). Info: project_excluded,
untracked_candidate (at most 100 listed), stale_lineage (a lineage cache that
disagrees with history; forks and maintain rewrite it). --full also runs git fsck --connectivity-only, which
reads every object and is slow on a large store.

Verify never repairs anything and takes no lock. A finding that a write in
flight could cause is checked twice before it is reported.`,
			examples: []string{"clade verify", "clade verify --full"},
		},
		{
			name: "changes", summary: "List which branches changed since a cursor.",
			usage: "clade changes [--since <cursor>] [--project <pattern>]... [--all-branches]\n              [--limit <n>] [--wait <dur>]", minArgs: 0, maxArgs: 0,
			description: `Answer "what changed since I last asked?" so a deploy service can learn when
main moves without running hooks. With no --since, print only a fresh cursor:
the starting point. With --since <cursor>, print one line per changed branch,
oldest change first, then the next cursor to pass to the next call:

  time  project  branch  old..new  op  actor

old and new are 12-character SHAs; - means the branch did not exist (created)
or no longer exists (deleted). The time, op and actor are those of the branch's
latest update; when several happened since the cursor the line adds (+N
earlier), and --json lists every one under updates. op is what clade recorded
(create, fork, commit, merge, restore, branch-create, delete, undelete). A
branch moved by something other than clade, such as git update-ref, has op
external and no actor; one whose log entry is missing has op unknown. The
change itself is never lost: it is read from the refs, and the reflog only
explains it. A delete and an undelete between two calls that leave the branch
at the same commit show nothing, because nothing differs.

Only main branches are listed unless --all-branches is given. --project keeps
projects that match a gitignore-style pattern such as apps/* (repeatable; a
project matching any one is kept). --limit (default 1000, at most 10000) cuts
the list and says how many were left out on stderr (omitted in --json); the
cursor leaves them pending, so the next call continues with them and does not
repeat lines. --wait <dur>
(at most 5m) holds the call open, re-checking every second, until a listed
change appears or the time is up; call again with the cursor to keep waiting.

A cursor names a snapshot of all heads under .store/changes. One whose
snapshot is gone, because clade maintain removed it after 7 days unused or it
never existed, gives CURSOR_EXPIRED; a malformed one is INVALID_ARGUMENT.
Takes no lock and needs no actor.`,
			examples: []string{"clade changes", "clade changes --since 8f2c0d1e9a7b4c3d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5", "clade changes --since $CURSOR --project 'apps/*' --wait 30s", "clade changes --since $CURSOR --all-branches --limit 100 --json"},
		},
		{
			name: "serve", summary: "Serve the store over HTTPS, so remote agents can clone and push.",
			usage: "clade serve --listen <addr:port> [--tls-cert <file> --tls-key <file>]\n            [--max-body <size>] [--max-concurrent <n>]\n            [--request-timeout <duration>]", minArgs: 0, maxArgs: 0,
			requiredFlags: []string{"listen"},
			description: `Run in the foreground and answer the API of git-remote-clade (clone, fetch
and push of projects) for clients that can't read the store's disk. Every
operation is the same engine code as the CLI, with the same locks; the server
keeps no state beyond open connections.

TLS is required unless --listen is a loopback address (127.0.0.0/8, ::1 or
localhost); behind a TLS proxy, listen on loopback. Clients authenticate with a
token from "clade serve token add", sent as Authorization: Bearer. A token acts
as one actor, sees only the projects it was issued for (a project it can't see
doesn't exist: PROJECT_NOT_FOUND), and may be read-only. Removing a token takes
effect on the next request.

One JSON line per request goes to stderr: time, token id, actor, project,
operation, result code and duration; tokens are never logged. --max-body (default
512MiB) bounds a push, --max-concurrent (default 32) the requests in flight
(more get SERVER_BUSY, which is retryable), and --request-timeout (default 1h)
the time of one request, its whole transfer included: a clone or push that
takes longer is cut off, and its log line says so. A push whose time runs out
after some refs moved or were refused is still answered ref by ref: the ones not
reached are INTERRUPTED and unchanged.
A push is answered before the automatic maintenance it may call for, which the
server runs in the background, one at a time.
On SIGTERM the server stops accepting connections, lets running requests and
maintenance finish for up to 30 seconds, and exits 0.

Clients: export CLADE_TOKEN=<token>; clade clone clade+https://host:port/<project> <dir>.`,
			examples: []string{"clade --root /srv/clade serve --listen 127.0.0.1:8417", "clade --root /srv/clade serve --listen 0.0.0.0:8417 --tls-cert cert.pem --tls-key key.pem --max-body 1GiB"},
		},
		{
			name: "serve token add", summary: "Issue a token for clade serve; it is printed once.",
			usage: "clade serve token add <id> --actor <kind>:<id> --project <pattern>...\n                       [--read-only] [--expires <time>]", minArgs: 1, maxArgs: 1, actor: true,
			requiredFlags: []string{"project"},
			description: `Make a token for a client of clade serve and print it, alone, on stdout. Only
its SHA-256 is stored, in .store/serve/tokens.json (mode 0600): the secret can't
be shown again, so keep it in the client's CLADE_TOKEN.

--actor is who the token acts as: every push made with it is recorded in the
reflog and in changes as this actor, whoever the authors of the pushed
commits are. --project is a gitignore-style pattern of the
projects the token may see, such as 'apps/sales-*'; repeat it for several.
A project the pattern doesn't select doesn't exist for the token. A fork's
upstream is readable with its fork, whatever the patterns say.
--read-only allows clone and fetch only. --expires is a time (RFC 3339), a
date, or a span from now such as 30d or 12h; without it the token doesn't expire.
The running server notices the new token at its next request.`,
			examples: []string{"clade serve token add builder-7 --actor agent:builder-7 --project 'apps/sales-*' --project apps/hr-portal", "clade serve token add ci --actor system:ci --project '*' --read-only --expires 30d"},
		},
		{
			name: "serve token list", summary: "List the tokens of clade serve, without their secrets.",
			usage: "clade serve token list", minArgs: 0, maxArgs: 0,
			description: `List each token's id, actor, project patterns, access and expiry. Secrets
and hashes are never shown. Reads the token file only.`,
			examples: []string{"clade serve token list"},
		},
		{
			name: "serve token remove", summary: "Remove a token; a running server stops accepting it at once.",
			usage: "clade serve token remove <id>", minArgs: 1, maxArgs: 1,
			description: `Remove the token with this id from .store/serve/tokens.json. A running
clade serve reads the file again when it changes, so the token's next request
fails with UNAUTHENTICATED.`,
			examples: []string{"clade serve token remove builder-7"},
		},
		{
			name: "version", summary: "Show the clade version.",
			usage: "clade version", minArgs: 0, maxArgs: 0,
			description: `Print one line: the clade version, plus the commit and build date when the
build recorded them, for example "clade 0.1.0 (commit abc1234, built
2026-12-12)". Builds made from source without a release tag print "dev" as the
version. Needs no root or actor and does not run git; use it in bug reports.
clade --version prints the same line.`,
			examples: []string{"clade version", "clade --version"},
		},
		{
			name: "help", summary: "Show general help or detailed help for one command.",
			usage: "clade help [command]", minArgs: 0, maxArgs: 3,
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
		case "stats":
			cmd.handler = runStats
		case "verify":
			cmd.handler = runVerify
		case "changes":
			cmd.handler = runChanges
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
		case "deleted":
			cmd.handler = runDeleted
		case "undelete":
			cmd.handler = runUndelete
		case "export":
			cmd.handler = runExport
		case "clone":
			cmd.handler = runClone
		case "ref":
			cmd.handler = runRef
		case "forks":
			cmd.handler = runForks
		case "push":
			cmd.handler = runPush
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
		case "branch create":
			cmd.handler = runBranchCreate
		case "branch list":
			cmd.handler = runBranchList
		case "branch delete":
			cmd.handler = runBranchDelete
		case "merge":
			cmd.handler = runMerge
		case "update":
			cmd.handler = runUpdate
		case "emancipate":
			cmd.handler = runEmancipate
		case "rejoin":
			cmd.handler = runRejoin
		case "serve":
			cmd.handler = runServe
		case "serve token add":
			cmd.handler = runTokenAdd
		case "serve token list":
			cmd.handler = runTokenList
		case "serve token remove":
			cmd.handler = runTokenRemove
		}
	}
	return commands
}

func registerFlags(cmd *command) {
	f, v := cmd.flags, cmd.values
	switch cmd.name {
	case "maintain":
		f.BoolVar(&v.full, "full", false, "Recompress all objects; preserve unreachable objects younger than two weeks.")
	case "verify":
		f.BoolVar(&v.full, "full", false, "Also run git fsck --connectivity-only (slow on large stores).")
	case "changes":
		f.StringVar(&v.since, "since", "", "Cursor from an earlier call; without it only a fresh cursor is printed.")
		f.Var(&v.projects, "project", "Keep projects matching this gitignore-style pattern, such as apps/*; repeatable.")
		f.BoolVar(&v.allBranches, "all-branches", false, "List every branch, not only main.")
		f.IntVar(&v.limit, "limit", 1000, "Maximum changes to list; 1–10000. The next call continues with the rest.")
		f.DurationVar(&v.wait, "wait", 0, "With --since: wait up to this long, at most 5m, for a change.")
	case "init":
		f.Var(&v.patterns, "pattern", "Folder pattern ending in /; repeatable (default: apps/*/ when none given).")
	case "create":
		f.StringVar(&v.message, "m", "Create project", "Initial commit message; 1–16 KiB with a non-empty subject.")
		f.BoolVar(&v.adopt, "adopt", false, "Track an existing eligible folder.")
	case "fork":
		f.StringVar(&v.branch, "branch", "main", "Source branch to fork from.")
		revisionFlag(f, &v.rev)
		f.StringVar(&v.message, "m", "", "Commit message (default: Fork from <source>@<short>); normal message limits apply.")
	case "list":
		f.StringVar(&v.prefix, "prefix", "", "Restrict results to this root-relative path prefix.")
		f.IntVar(&v.limit, "limit", 100, "Maximum projects to show; 1–1000.")
		cursorFlag(f, &v.cursor)
	case "delete":
		f.StringVar(&v.confirm, "confirm", "", "Required confirmation: must exactly match the project ID.")
		f.StringVar(&v.message, "m", "Delete project", "Tombstone commit message; 1–16 KiB with a non-empty subject.")
	case "deleted":
		f.StringVar(&v.prefix, "prefix", "", "Restrict results to projects whose path starts with this prefix.")
		f.IntVar(&v.limit, "limit", 100, "Maximum deletions to show; 1–1000.")
		cursorFlag(f, &v.cursor)
	case "undelete":
		f.StringVar(&v.at, "at", "", "Deletion to restore when there are several: a DELETED AT time from clade deleted, or the refs' unixNano stamp.")
		f.StringVar(&v.as, "as", "", "Restore under this project ID instead of the original one.")
	case "info":
		branchFlag(f, &v.branch)
	case "clone":
		branchFlag(f, &v.branch)
	case "export":
		branchFlag(f, &v.branch)
		revisionFlag(f, &v.rev)
		f.StringVar(&v.to, "to", "", "Required target: a new or empty folder (dir), a new archive file, or - for an archive on stdout.")
		f.StringVar(&v.format, "format", "dir", "Output format: dir, tar or tgz.")
	case "push":
		branchFlag(f, &v.branch)
		f.StringVar(&v.remote, "remote", "", "Required URL to push to: https://…, ssh://… or user@host:path.")
		f.StringVar(&v.as, "as", "", "Branch name on the remote (default: the branch being pushed).")
		f.DurationVar(&v.timeout, "timeout", engine.DefaultPushTimeout, "Give up on the whole push after this long, killing git.")
	case "ref":
		branchFlag(f, &v.branch)
		f.BoolVar(&v.gitDir, "git-dir", false, "Print the path of the store's bare git repository instead; takes no project.")
	case "forks":
		branchFlag(f, &v.branch)
		f.BoolVar(&v.recursive, "recursive", false, "Also list forks of forks, with a DEPTH column.")
		f.BoolVar(&v.behind, "behind", false, "Only forks that are behind their parent branch.")
		f.BoolVar(&v.includeEmancipated, "include-emancipated", false, "Also list forks that stopped following their parent.")
		f.BoolVar(&v.includeDeleted, "include-deleted", false, "Also list soft-deleted forks.")
		f.StringVar(&v.missing, "missing", "", "List the forks that lack this commit of the project (a rev of the project).")
		f.BoolVar(&v.all, "all", false, "With --missing: also list the forks that have the commit.")
		f.BoolVar(&v.templates, "templates", false, "List every project that has forks, with counts; takes no project.")
		f.IntVar(&v.limit, "limit", forksPageDefault, "Maximum rows to show; 1–1000.")
		cursorFlag(f, &v.cursor)
	case "status":
		branchFlag(f, &v.branch)
		f.IntVar(&v.limit, "limit", 1000, "Maximum changed files to list; 1–10000.")
	case "commit":
		branchFlag(f, &v.branch)
		f.StringVar(&v.message, "m", "", "Required message; 1–16 KiB with a non-empty subject; no Clade-* trailers.")
		f.Var(&v.metadata, "meta", "Repeatable key=value audit metadata; max 32 entries, keys 1–64 characters, values at most 1 KiB.")
		expectedHeadFlag(f, &v.expectedHead)
		f.BoolVar(&v.allowEmpty, "allow-empty", false, "Create a commit even when the workspace tree is unchanged.")
		f.BoolVar(&v.allowConflictMarkers, "allow-conflict-markers", false, "Finish a merge even if conflicted files still contain conflict markers.")
	case "log":
		branchFlag(f, &v.branch)
		revisionFlag(f, &v.rev)
		f.StringVar(&v.path, "path", "", "Keep commits touching this relative path or prefix.")
		f.IntVar(&v.limit, "limit", 20, "Maximum commits to show; 1–200.")
		cursorFlag(f, &v.cursor)
		f.BoolVar(&v.full, "full", false, "Show complete messages and audit fields.")
		f.BoolVar(&v.stat, "stat", false, "Show file changes against each first parent.")
	case "diff":
		branchFlag(f, &v.branch)
		f.StringVar(&v.from, "from", "HEAD", "Source committed revision; WORKSPACE is not allowed.")
		f.StringVar(&v.to, "to", "WORKSPACE", "Target revision or WORKSPACE.")
		f.Var(&v.paths, "path", "Restrict to a literal relative path or prefix; repeatable, at most 100 (default: all paths).")
		f.BoolVar(&v.patch, "patch", false, "Append unified patches after the summary; no binary patch text.")
		f.IntVar(&v.context, "context", 3, "Lines of unified diff context; 0–20.")
		f.Int64Var(&v.maxBytes, "max-bytes", 64*1024, "Patch byte budget; 1024–1048576; cut at file boundaries.")
	case "cat":
		branchFlag(f, &v.branch)
		revisionFlag(f, &v.rev)
		f.Int64Var(&v.offset, "offset", 0, "Starting byte offset; non-negative.")
		f.Int64Var(&v.maxBytes, "max-bytes", 256*1024, "Byte window size; 1–10485760.")
		f.BoolVar(&v.binary, "binary", false, "Permit raw binary output.")
	case "ls":
		branchFlag(f, &v.branch)
		revisionFlag(f, &v.rev)
		f.BoolVar(&v.recursive, "r", false, "List files recursively, without directory entries.")
		f.BoolVar(&v.long, "l", false, "Include byte size and executable flag.")
		f.IntVar(&v.limit, "limit", 1000, "Maximum entries to show; 1–10000.")
		cursorFlag(f, &v.cursor)
	case "restore":
		branchFlag(f, &v.branch)
		f.StringVar(&v.rev, "rev", "", "Required committed revision; HEAD, HEAD~N (1–10000), @<branch>[~N], or a 7–64 lowercase hex SHA.")
		f.StringVar(&v.message, "m", "", "Commit message (default: Restore to <short>); normal message limits apply.")
		expectedHeadFlag(f, &v.expectedHead)
		f.BoolVar(&v.discard, "discard", false, "Explicitly allow dropping uncommitted workspace changes.")
		f.BoolVar(&v.dryRun, "dry-run", false, "Preview changed files without modifying workspace or refs.")
	case "branch create":
		f.StringVar(&v.from, "from", "@main", "Committed revision the branch starts at.")
		f.Var(&v.metadata, "meta", "Repeatable key=value note on why the branch exists; max 32 entries, keys 1–64 characters, values at most 1 KiB.")
	case "branch list":
		f.BoolVar(&v.full, "full", false, "Print a block per branch, with creation details and --meta notes.")
	case "branch delete":
		f.StringVar(&v.confirm, "confirm", "", "Required confirmation: must exactly match the branch name.")
		f.StringVar(&v.message, "m", "", "Tombstone commit message (default: Delete branch <branch>); normal message limits apply.")
	case "merge":
		f.StringVar(&v.into, "into", "main", "Target branch to merge into.")
		f.StringVar(&v.message, "m", "", "Merge commit message (default: Merge <from> into <into>); normal message limits apply.")
		expectedHeadFlag(f, &v.expectedHead)
		f.BoolVar(&v.noFF, "no-ff", false, "Always write a merge commit, even when a fast-forward is possible.")
		f.BoolVar(&v.dryRun, "dry-run", false, "Report the outcome without changing the workspace, refs or merge state.")
	case "emancipate":
		f.StringVar(&v.message, "m", "", "Required reason the project stops following its parent; normal message limits apply, no Clade-* trailers.")
		expectedHeadFlag(f, &v.expectedHead)
	case "rejoin":
		f.StringVar(&v.message, "m", "", "Optional note, the body of the rejoin commit; normal message limits apply.")
		expectedHeadFlag(f, &v.expectedHead)
	case "serve":
		f.StringVar(&v.listen, "listen", "", "Required address to listen on, host:port; TLS is required unless it is loopback (127.0.0.1, ::1, localhost).")
		f.StringVar(&v.tlsCert, "tls-cert", "", "PEM certificate chain file for TLS; needs --tls-key.")
		f.StringVar(&v.tlsKey, "tls-key", "", "PEM private key file for TLS; needs --tls-cert.")
		f.StringVar(&v.maxBody, "max-body", "512MiB", "Largest push body; bytes, or KiB, MiB or GiB.")
		f.IntVar(&v.maxConcurrent, "max-concurrent", 32, "Most requests in flight; more get SERVER_BUSY (retryable).")
		f.DurationVar(&v.requestTimeout, "request-timeout", serve.DefaultTimeout, "Longest one request may take, the whole transfer included, such as 90m or 2h.")
	case "serve token add":
		f.Var(&v.projects, "project", "Required gitignore-style pattern of projects the token may see, such as apps/sales-*; repeatable.")
		f.BoolVar(&v.readOnly, "read-only", false, "The token can clone and fetch, not push.")
		f.StringVar(&v.expires, "expires", "", "When the token stops working: an RFC 3339 time, a date, or a span such as 30d or 12h (default: never).")
	case "update":
		branchFlag(f, &v.branch)
		f.StringVar(&v.rev, "rev", "", "Upstream commit to bring in instead of its head: HEAD, HEAD~N (1–10000) or a 7–64 lowercase hex SHA on the upstream branch.")
		f.StringVar(&v.message, "m", "", "Commit message (default: Update from <upstream> (<short>)); with --skip, the required reason.")
		expectedHeadFlag(f, &v.expectedHead)
		f.BoolVar(&v.dryRun, "dry-run", false, "Report the outcome without changing the workspace, refs or merge state.")
		f.BoolVar(&v.skip, "skip", false, "Decline the upstream change on the record (needs -m <reason>); changes no files.")
		f.Var(&v.takeUpstream, "take-upstream", "Take the upstream's version of this file, or folder if it ends in /, for this update only; repeatable.")
		f.Var(&v.keepOwn, "keep-own", "Keep the project's version of this file, or folder if it ends in /, for this update only; repeatable.")
		f.StringVar(&v.allForksOf, "all-forks-of", "", "Update every fork of this template to its head (or --rev); -b names the template branch.")
		f.BoolVar(&v.recursive, "recursive", false, "With --all-forks-of: also update forks of forks, after their parent.")
		f.Var(&v.only, "only", "With --all-forks-of: only projects matching this gitignore-style pattern; repeatable.")
		f.IntVar(&v.jobs, "jobs", engine.DefaultRolloutJobs, "With --all-forks-of: projects updated at once; 1–32.")
		f.StringVar(&v.conflictsToBranch, "conflicts-to-branch", "", "With --all-forks-of: update a conflicting project on a new branch of this name, leaving main untouched.")
		f.BoolVar(&v.leaveConflicts, "leave-conflicts", false, "With --all-forks-of: leave conflict markers in main, like a single update.")
		f.IntVar(&v.limit, "limit", 1000, "With --all-forks-of: most project lines to print, 1–10000; problems come first.")
	}
}

func branchFlag(f *flag.FlagSet, value *string) {
	f.StringVar(value, "b", "main", "Branch to use; HEAD refers to its head.")
	f.StringVar(value, "branch", "main", "Branch to use; HEAD refers to its head.")
}

func revisionFlag(f *flag.FlagSet, value *string) {
	f.StringVar(value, "rev", "HEAD", "Committed revision: HEAD, HEAD~N (1–10000), @<branch>[~N], or a 7–64 lowercase hex SHA reachable from this project.")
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
                        undelete, commit, restore, merge, update and
                        branch create/delete).
                        Kind: user, agent or system.
  --session <id>        Optional audit session (CLADE_SESSION; default: unset).
  --lock-timeout <dur>  Lock wait (CLADE_LOCK_TIMEOUT; default: 30s; minimum: 0).
  -q, --quiet           Suppress note: lines; keep errors/hints.
  --json                Print JSON instead of text (help stays text).
  -h, --help            Show help.
  --version             Show the clade version.
  Actor IDs and sessions: 1–64 letters, digits, dots, underscores or hyphens.

environment:
  CLADE_AUTO_MAINTAIN=0 Disable automatic repacking after successful writes
                        (default: enabled above 6700 estimated loose objects).

Results go to stdout; errors, hints and notes go to stderr. No color or progress.
With --json, stdout has one JSON object per line: the result, or one per list
item and then {"next_cursor": ...} when there is more. stderr has JSON notes
and, on failure, one {"error": ...} object with code, message, details and
hints, each hint with the argv of its command. Every object has "schema": 1;
later versions only add fields.
Exit codes: 0 success, 1 error, 2 usage, 3 retryable (LOCKED, HEAD_MOVED, or
ROLLOUT_INCOMPLETE when every skipped project was LOCKED),
4 merge or update stopped with conflicts (resolve and commit, or abort),
130 interrupted (INTERRUPTED; retryable).
`

func (a *app) printHelp(w io.Writer, commands []*command) {
	fmt.Fprintln(w, "usage: clade [global flags] <command> [args] [flags]")
	fmt.Fprintln(w, "\nIndependent project histories in one shared Git store. Each project has main")
	fmt.Fprintln(w, "and any number of named branches, each with its own workspace.")
	fmt.Fprintln(w, "\ncommands:")
	for _, cmd := range commands {
		fmt.Fprintf(w, "  %-18s %s\n", cmd.name, cmd.summary)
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
		if valueName := flagPlaceholder(cmd.name, f.Name); valueName != "" {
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
	case "root", "actor", "session", "lock-timeout", "q", "quiet", "json", "version":
		return true
	}
	return false
}

func flagPlaceholder(command, name string) string {
	if command == "export" && name == "to" {
		return "path"
	}
	if command == "push" {
		switch name {
		case "remote":
			return "url"
		case "as":
			return "remote-branch"
		}
	}
	switch name {
	case "m":
		return "message"
	case "rev", "from", "to", "missing":
		return "rev"
	case "all-forks-of":
		return "template"
	case "only":
		return "pattern"
	case "jobs":
		return "n"
	case "conflicts-to-branch":
		return "name"
	case "b", "branch", "into":
		return "branch"
	case "expected-head":
		return "sha"
	case "meta":
		return "key=value"
	case "limit", "context", "offset", "max-bytes":
		return "n"
	case "cursor", "since":
		return "cursor"
	case "project":
		if command == "changes" || command == "serve token add" {
			return "pattern"
		}
	case "listen":
		return "addr:port"
	case "tls-cert", "tls-key":
		return "file"
	case "max-body":
		return "size"
	case "max-concurrent":
		return "n"
	case "request-timeout":
		return "duration"
	case "expires":
		return "time"
	case "wait":
		return "dur"
	case "path", "take-upstream", "keep-own":
		return "path"
	case "prefix":
		return "path-prefix"
	case "confirm":
		return "name"
	case "pattern":
		return "line"
	case "format":
		return "format"
	case "at":
		return "time"
	case "as":
		return "project"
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
	if inv.output.json {
		return inv.output.JSON(initJSON{Schema: schemaVersion, Root: store.Root, Patterns: patterns})
	}
	inv.output.Result("initialized store at %s\npatterns: %s\n"+
		"never saved by default: .env files, except .env.example (change in .store/ignore)\n"+
		"everything else: up to each project's .gitignore\n", store.Root, strings.Join(patterns, " "))
	return nil
}
