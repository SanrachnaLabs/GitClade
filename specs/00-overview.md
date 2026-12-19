# 00 — Overview (Phase 1)

**One repository. Independent histories. Shared storage.**

GitClade is a command-line tool, `clade`, written in Go. It versions many
small, similar projects ("mini-apps") inside **one bare Git repository**.

- Each project has its own branches and its own working directory on disk.
- Projects can live anywhere under the store root. A gitignore-style pattern
  file decides which folders may be projects.
- Projects and branches never share a working tree, an index or a ref, so
  commits to different projects, or to different branches of the same
  project, run in parallel.

The main users are **AI agents running `clade` from a shell**, along with
scripts and humans. How agents are hosted or connected (MCP, HTTP, a workbench
backend) is not this project's concern: they simply run the CLI. Every design
choice below favours a CLI that an agent can use correctly on the first try:

- few commands
- predictable plain-text output
- bounded output
- errors that print the next command to run

## Spec index

| File | Contents |
|---|---|
| [00-overview.md](00-overview.md) | Goals, scope, glossary |
| [01-storage.md](01-storage.md) | Layout, project pattern file, ref naming, validation, Git invocation, ignore rules |
| [02-commands.md](02-commands.md) | Every command: arguments, behaviour, output |
| [03-errors.md](03-errors.md) | Error codes |
| [04-concurrency.md](04-concurrency.md) | Locking, compare-and-swap, crash recovery, maintenance |
| [05-cli.md](05-cli.md) | Global flags, output format, exit codes, help text |
| [06-testing.md](06-testing.md) | Test plan, acceptance criteria, benchmarks |

Key words **MUST**, **MUST NOT**, **SHOULD** and **MAY** are used as in RFC 2119.

## Goals

1. **Independent histories.** Every project has its own history and never sees
   another project's commits, except the history it inherits when forked.
2. **Branches per project.** Agents work on branches they name themselves, each with its own
   workspace, and merge back when done. Conflicts are surfaced using git's own
   conflict markers.
3. **Parallel by default.** Commands on different projects, or on different
   branches of one project, never block each other, even when run as separate
   processes at the same time.
4. **Shared storage.** All projects share one object store, so identical files
   are stored once and similar files delta-compress together.
5. **Filesystem first.** Workspaces are ordinary directories. Agents, editors,
   dev servers and build tools use them directly. Versioning only happens when
   `clade` is run.
6. **Flexible layout.** Teams choose where projects live using familiar
   gitignore syntax: by folder (`apps/*/`, `teams/*/apps/*/`) or by a marker
   file (`f1/**/index.json`). When markers exist at several levels, the
   outermost wins.
7. **Safe by default.** Silent overwrites and silent data loss are impossible.
   Destructive commands require explicit confirmation and are soft by default.
8. **Agent-friendly CLI.** Stable text output, bounded by default, with
   `hint:` lines and distinct exit codes for "retry" and "action needed".

## Out of scope for Phase 1

**Git features not wrapped yet.** Git can do these, but `clade` doesn't offer
a command for them, so agents can't use them. Operators can still run plain
git against `.store/repo.git`. For example, `git push --mirror` to a backup
remote works because everything is ordinary git data.

- Rebase, cherry-pick, octopus merges, partial merges and squash merges.
- Pull, fetch and sync between machines. (On one machine, plain git reaches a
  project through `clade clone` and the `clade::` remote; `clade push` sends a
  project to an outside git remote. For other machines, `clade serve` lets
  `clade clone clade+https://…` clone and push through the same checks; the
  store itself never leaves its machine.)

**Not this project's job.** Git has no say over these:

- **How agents connect.** No library API or MCP server. Programs can ask for
  JSON output (`--json`, 05 §7). Whatever hosts the agent runs `clade`, or,
  from another machine, plain git through the `clade` helper against
  `clade serve` (02): the one HTTP interface, with its own tokens, made for that
  helper and not for other programs.
- **Access control.** Git has no per-folder or per-branch permissions. The
  caller decides who may run what. The one exception is `clade serve`: a token
  sees only the projects it was issued for, and a server never exposes the objects
  of another project (02, `clade serve`). Everyone with a shell on the store's
  machine still reads all of it.
- **Several hosts.** A store lives on one machine's local disk. Network
  filesystems are **not supported**, because git's locking isn't safe on them.
  Other machines reach it through `clade serve`, not by mounting it.
- **Windows.** Linux is the production target and macOS is for development.
- **Cross-project search and analysis.** Agents can use `grep` and similar tools
  directly on the workspace folders.
- **Moving or renaming a project.** The project ID is its path, so moving it
  is a `fork` followed by a `delete`.

## Glossary

| Term | Meaning |
|---|---|
| **Store** | One GitClade root directory: the bare repo, internal state and all workspaces. |
| **Pattern file** | `<root>/.cladeprojects`. Gitignore-syntax rules that decide which folders may be projects: folder patterns (`apps/*/`) and marker file patterns (`f1/**/index.json`). |
| **Marker** | A file whose presence makes its folder eligible to be a project, under a marker pattern. Only checked when a project is created. |
| **Project** | One independently versioned mini-app. Its **ID is its path** relative to the root, for example `f1/f2/unique1`. |
| **Parent** | The project and branch a project was forked from, read from its fork commit. A fork has one parent, forever. The parent that a fork follows is its **upstream** (02, `clade forks`). A project that stopped following its parent is **emancipated** (02, `clade emancipate`); it keeps its parent in its history. |
| **Template** | Any project that has at least one fork. Templates are ordinary projects. |
| **Branch** | A line of development inside a project. Every project has `main`, and may have more. |
| **Workspace** | A branch's directory on disk. `main` lives at `<root>/<project>`. Other branches live under `.store/branches/`. |
| **Head** | The latest commit on a branch. |
| **Revision (rev)** | A reference to one commit of a project (grammar in 01). |
| **Merge in progress** | A branch whose workspace holds a merge result with conflict markers, waiting for the agent to resolve them and commit. |
| **Actor** | Who performed a write: a user, an agent or the system. Required on every write. |
| **Dirty** | A workspace differs from its branch head, ignoring ignored files. |

## Phase 1 commands

| Group | Commands |
|---|---|
| Store | `init`, `stats`, `verify`, `maintain`, `changes`, `serve`, `serve token add`, `serve token list`, `serve token remove` |
| Projects | `create`, `fork`, `list`, `info`, `delete`, `deleted`, `undelete`, `export`, `clone`, `ref`, `push`, `forks`, `emancipate`, `rejoin` |
| Branches | `branch create`, `branch list`, `branch delete`, `merge`, `update` |
| Versions | `status`, `commit`, `log`, `diff`, `cat`, `ls`, `restore` |

There are 35 commands, plus `help`. Every version command takes
`-b <branch>`, which defaults to `main`.

## Typical agent session

```bash
export CLADE_ROOT=/srv/clade CLADE_ACTOR=agent:builder-7 CLADE_SESSION=sess_123

clade fork templates/react apps/sales-dash          # or: clade create apps/sales-dash
clade branch create apps/sales-dash region-filter        # work away from main
# ... edit files in the printed workspace path with normal tools ...
clade status apps/sales-dash -b region-filter
clade diff   apps/sales-dash -b region-filter --patch
clade commit apps/sales-dash -b region-filter -m "Add revenue chart"
clade merge  apps/sales-dash region-filter               # into main
#   exit 0: fast-forward or merged
#   exit 4: conflicts → edit the marked files in main's workspace, then:
clade commit apps/sales-dash -m "Merge region-filter into main"
clade branch delete apps/sales-dash region-filter --confirm region-filter
# on a mistake:
clade log apps/sales-dash
clade restore apps/sales-dash --rev 5d0e7b19c2aa
```

## Code layout

```text
cmd/clade/          main: argument parsing, help text, output formatting, exit codes
internal/engine/    the commands' logic (one file per command group)
internal/git/       hardened git executor, output parsers, rev grammar
internal/patterns/  .cladeprojects evaluation
internal/lock/      flock-based locks
integration/        multi-process, crash and concurrency tests
benchmarks/         storage and latency benchmarks
```

`internal/` packages exist for structure and testing only. They are not a
public API.

## Requirements

- Go ≥ 1.21 to build. The result is a single static binary.
- Git ≥ 2.45 at runtime. Phase 1 relies on `reftable` and on
  `merge-tree --write-tree`.
- Linux or macOS, with a local filesystem that supports `flock(2)`.
