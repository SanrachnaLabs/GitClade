---
title: Version commands
description: "Reference for status, commit, log, diff, cat, ls and restore."
---

Commands that read and write a branch's versions. All of them take `-b, --branch <branch>` (default `main`), and `HEAD` in a revision means that branch's head. Revision syntax is in [names and revisions](/reference/names-and-revisions/).

## `clade status`

Compare a branch's whole workspace with its head. Reports clean or dirty state, totals and a bounded list of changed files. During a merge or update it shows what is being merged and which files still hold conflict markers. Creates no commit. Takes the branch lock while it stages.

```text
clade status <project> [-b <branch>] [--limit <n>]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--limit <n>` | Maximum changed files to list; 1–10000. (default 1000) |

Examples:

```bash
clade status apps/sales-dash
clade status apps/sales-dash -b region-filter --limit 50
```

```text
project: apps/sales-dash
branch: region-filter
head: d9b2a676f116f1d920f4777854dfba92c31ac94b
state: dirty, 1 file changed (+1 -0)
  A regions.ts (+1 -0)
```

A clean workspace prints `state: clean`. During a merge these lines are added:

```text
merging: b (b00dc5ed7087)
unresolved:
  regions.ts
```

and stderr gets the hints to finish or abort. Once no conflicted file has a marker left, the `unresolved:` list is omitted and the hint says `all conflicts resolved; finish with: …`. During an update the first line reads `updating from templates/react (1aa7b96a15a2)`.

Renames appear as a deletion plus an addition. Ignored files are skipped. A `.clade-own` that does not parse is a `note:`, never an error. Staging problems (`NESTED_REPOSITORY`, `SYMLINK_NOT_ALLOWED`, `FILE_TOO_LARGE`, `INVALID_PATH`) are reported early as errors.


## `clade commit`

Snapshot the **entire** workspace of a branch as a new commit, skipping ignored files. There is no partial staging. Needs an actor. Safe to retry: if nothing changed it prints `nothing to commit` and exits 0.

```text
clade commit <project> [-b <branch>] -m <message> [--meta <key=value>]...
             [--expected-head <sha>] [--allow-empty] [--allow-conflict-markers]
```

| Flag | Meaning |
|---|---|
| `--allow-conflict-markers` | Finish a merge even if conflicted files still contain conflict markers. |
| `--allow-empty` | Create a commit even when the workspace tree is unchanged. |
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--expected-head <sha>` | Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3). |
| `-m <message>` | Required message; 1–16 KiB with a non-empty subject; no `Clade-*` trailers. |
| `--meta <key=value>` | Repeatable key=value audit metadata; max 32 entries, keys 1–64 characters, values at most 1 KiB. |

Examples:

```bash
clade commit apps/sales-dash -m 'Add revenue chart'
clade commit apps/sales-dash -m 'Fix layout' --meta ticket=WB-12
clade commit apps/sales-dash -m 'Update' --expected-head 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e
clade commit apps/sales-dash -b region-filter -m 'Add region filter'
```

```text
committed 5c4a1d830037bb62c97e3a351f4569856c2a32f5 on templates/react
previous: a42baae1e9e019231322974b87dba075b0da7ecf
2 files changed (+2 -0)
  A package.json (+1 -0)
  A vite.config.ts (+1 -0)
```

The target reads `<project>` for `main` and `<project>@<branch>` otherwise. Nothing changed:

```text
nothing to commit
head: 481098c1d9f9b19091b4413926659f382700946c
```

- **While a merge or update is in progress**, `commit` finishes it with a merge commit, even if nothing changed, and adds `merged: <from> (<short>)` or `updated from: <upstream> (<short>)`. It fails with `UNRESOLVED_CONFLICTS` while a conflicted file still has a marker line, unless `--allow-conflict-markers`.
- Messages are UTF-8, 1 to 16 KiB, with a non-empty first line, no NUL and no `Clade-*` trailers (`INVALID_ARGUMENT`).
- `--meta` entries: at most 32, keys `[A-Za-z][A-Za-z0-9-]{0,63}`, values one line of at most 1 KiB.
- `--expected-head` mismatch is `HEAD_MOVED` (exit 3):

```text
error: HEAD_MOVED: project head moved for apps/sales-dash
  expected: 0000000000000000000000000000000000000000
  head: d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c
hint: clade diff apps/sales-dash --from 0000000000000000000000000000000000000000 --to d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c
hint: Retry with --expected-head d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c.
```


## `clade log`

Walk a branch's history along first parents, continuing into the template's history for a fork. One line per commit. Takes no lock.

```text
clade log <project> [-b <branch>] [--rev <rev>] [--path <path>]
          [--limit <n>] [--cursor <cursor>] [--full] [--stat]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--cursor <cursor>` | Opaque continuation cursor from a next-page note. |
| `--full` | Show complete messages and audit fields. |
| `--limit <n>` | Maximum commits to show; 1–200. (default 20) |
| `--path <path>` | Keep commits touching this relative path or prefix. |
| `--rev <rev>` | Committed revision: HEAD, HEAD~N (1–10000), @&lt;branch&gt;[~N], or a 7–64 lowercase hex SHA reachable from this project. (default HEAD) |
| `--stat` | Show file changes against each first parent. |

Examples:

```bash
clade log apps/sales-dash
clade log apps/sales-dash --path src --full --stat --limit 10
```

```text
ae64559d3646  2026-12-19T11:02:28Z  agent:builder-7  commit  Add region filter
d9b2a676f116  2026-12-19T11:02:28Z  agent:builder-7  fork    Fork from templates/react@5c4a1d830037
5c4a1d830037  2026-12-19T11:02:28Z  agent:builder-7  commit  Add starter app
a42baae1e9e0  2026-12-19T11:02:28Z  agent:builder-7  create  Create project
```

Columns: SHA, UTC date, actor, op, subject. A subject longer than 100 characters is cut to 99 plus `…`. On `main` you get one entry per merge. To see a branch's own commits, run `log -b <branch>`.

`--full` prints a block per commit:

```text
commit c4d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9
parents: 5d0e7b19c2aa 77ab01c3d9e0
op: merge   branch: main   merged from: region-filter@77ab01c3d9e0
actor: agent:builder-7   session: sess_123
date: 2026-12-11T09:14:52Z
meta: ticket=WB-12

    Merge region-filter into main
```

`--stat` adds the change list under each commit. The ops `update`, `update-skip`, `emancipate` and `rejoin` show in the op column. A commit that came through git shows op `commit` and its author name as written (any name; control characters are escaped), and ends `(pushed by <actor>)` when someone other than the author pushed it. This also holds for the commits that came with the push that made the branch. A commit the store already had before that push names nobody, and so does a push that built on more than 100 commits. More pages: a `note:` on stderr names the next `--cursor` command.


## `clade diff`

Summarize changes between two revisions, or between a branch's head and its live workspace (the default). Read the cheap summary first, then add `--patch` with `--path` narrowed down.

```text
clade diff <project> [-b <branch>] [--from <rev>] [--to <rev>] [--path <path>]...
           [--patch] [--context <n>] [--max-bytes <n>]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--context <n>` | Lines of unified diff context; 0–20. (default 3) |
| `--from <rev>` | Source committed revision; WORKSPACE is not allowed. (default HEAD) |
| `--max-bytes <n>` | Patch byte budget; 1024–1048576; cut at file boundaries. (default 65536) |
| `--patch` | Append unified patches after the summary; no binary patch text. |
| `--path <path>` | Restrict to a literal relative path or prefix; repeatable, at most 100 (default: all paths). |
| `--to <rev>` | Target revision or WORKSPACE. (default WORKSPACE) |

Examples:

```bash
clade diff apps/sales-dash
clade diff apps/sales-dash --patch --path src/App.tsx
clade diff apps/sales-dash --from HEAD~2 --to HEAD
clade diff apps/sales-dash -b region-filter --from @main --to HEAD
```

```text
from: d9b2a676f116
to: ae64559d3646
1 file changed (+1 -0)
  A regions.ts (+1 -0)
```

`--to WORKSPACE` (the default) locks the branch and refreshes its index cache. Only `--to` accepts `WORKSPACE`. Compare branches with plain revision syntax: `--from @main --to HEAD` shows what a branch would bring into `main`.

`--patch` appends unified diffs. Binary files have no patch text. Truncation happens at **file boundaries**, and a `note:` lists the omitted files (`note: patch truncated; omitted: src/a.ts src/b.ts; rerun with --path to see them`).


## `clade cat`

Print a file from a commit as raw bytes, as a bounded window. To read live files, use normal file tools on the workspace path. Takes no lock.

```text
clade cat <project> <path> [-b <branch>] [--rev <rev>] [--offset <n>] [--max-bytes <n>] [--binary]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--binary` | Permit raw binary output. |
| `--max-bytes <n>` | Byte window size; 1–10485760. (default 262144) |
| `--offset <n>` | Starting byte offset; non-negative. (default 0) |
| `--rev <rev>` | Committed revision: HEAD, HEAD~N (1–10000), @&lt;branch&gt;[~N], or a 7–64 lowercase hex SHA reachable from this project. (default HEAD) |

Examples:

```bash
clade cat apps/sales-dash src/App.tsx
clade cat apps/sales-dash assets/logo.png --binary --max-bytes 1048576
```

```bash
clade cat apps/sales-dash src/App.tsx
clade cat apps/sales-dash assets/logo.png --binary --max-bytes 1048576
```

If the file is longer than the window, stderr gets `note: truncated at 262144 of 1048576 bytes; continue with --offset 262144`. UTF-8 text is cut back to the last complete character. A character longer than `--max-bytes` is printed whole, so a page can be up to 3 bytes over. A binary file (a NUL or invalid UTF-8 in the first 8 KiB) is not printed without `--binary`. stdout gets `binary file, 48213 bytes; use --binary to print it` instead.

Errors: `NOT_A_FILE` (a directory), `PATH_NOT_FOUND`, `INVALID_PATH`, `REVISION_NOT_FOUND`.


## `clade ls`

List sorted entries from a committed tree. Directories end in `/`. Takes no lock.

```text
clade ls <project> [<dir>] [-b <branch>] [--rev <rev>] [-r] [-l] [--limit <n>] [--cursor <cursor>]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--cursor <cursor>` | Opaque continuation cursor from a next-page note. |
| `-l` | Include byte size and executable flag. |
| `--limit <n>` | Maximum entries to show; 1–10000. (default 1000) |
| `-r` | List files recursively, without directory entries. |
| `--rev <rev>` | Committed revision: HEAD, HEAD~N (1–10000), @&lt;branch&gt;[~N], or a 7–64 lowercase hex SHA reachable from this project. (default HEAD) |

Examples:

```bash
clade ls apps/sales-dash
clade ls apps/sales-dash src -r -l --rev HEAD~1
```

```text
 3  -  a.txt
59  -  package.json
35  -  regions.ts
44  -  vite.config.ts
```

(that is `clade ls apps/sales-dash -l`). `-r` lists files recursively without directory entries, and `-l` adds the byte size and the executable flag. More pages: a `note:` names the next `--cursor` command. Errors: `PATH_NOT_FOUND`, `REVISION_NOT_FOUND`.


## `clade restore`

Make a branch's workspace match a committed revision and record that as a **new** commit. History is never rewritten. Also the way to discard uncommitted changes and to abort a merge or update. Needs an actor, including for `--dry-run`.

```text
clade restore <project> --rev <rev> [-b <branch>] [-m <message>]
              [--expected-head <sha>] [--discard] [--dry-run]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--discard` | Explicitly allow dropping uncommitted workspace changes. |
| `--dry-run` | Preview changed files without modifying workspace or refs. |
| `--expected-head <sha>` | Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3). |
| `-m <message>` | Commit message (default: Restore to &lt;short&gt;); normal message limits apply. |
| `--rev <rev>` | Required committed revision; HEAD, HEAD~N (1–10000), @&lt;branch&gt;[~N], or a 7–64 lowercase hex SHA. |

Examples:

```bash
clade restore apps/sales-dash --rev HEAD~2 --dry-run
clade restore apps/sales-dash --rev HEAD~2
clade restore apps/sales-dash --rev HEAD --discard
```

```text
restored apps/sales-dash@main to 9c41e07ab2d3: new head e1f2a3b4c5d6
discarded uncommitted changes: tree 4b5c6d7e8f90
  recover within 2 weeks: git --git-dir=/srv/clade/.store/repo.git archive 4b5c6d7e8f90 | tar -x -C <dir>
merge aborted: agent/run-12
  M src/App.tsx (+2 -30)
  D src/chart.tsx (+0 -12)
```

The `discarded` and `merge aborted` lines appear only when they apply. A preview:

```text
dry run: restore apps/sales-dash to ac66bd64d50f would make a new commit
1 file changed (+0 -1)
  D a.txt (+0 -1)
```

- Uncommitted changes fail with `DIRTY_WORKSPACE` unless `--discard`. Discarded work stays recoverable for at least two weeks.
- `--rev HEAD --discard` drops uncommitted changes with **no new commit** (`workspace reset to HEAD (no new commit)`), aborts a merge in progress, or recreates a missing workspace.
- An interrupt stops `restore` before it changes anything, or it finishes. If the command is killed or fails in the middle of the workspace update, the ref is unchanged. Recover with `restore --rev HEAD --discard`.
- Ignored files are untouched. A file the target adds on top of an ignored file is `IGNORED_FILES_IN_THE_WAY`.

Errors: `DIRTY_WORKSPACE`, `HEAD_MOVED`, `IGNORED_FILES_IN_THE_WAY`, `WORKSPACE_MISSING`, `REVISION_NOT_FOUND`, `ACTOR_REQUIRED`.

