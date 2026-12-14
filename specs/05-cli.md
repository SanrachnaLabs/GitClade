# 05 — CLI Conventions

GitClade ships as one binary, `clade`. Its users are AI agents and scripts
running it from a shell, plus humans. There is no library API, no JSON
mode and no server. Whatever drives the agent (MCP, HTTP, a workbench backend)
is outside this project and just runs `clade`.

The output is **plain text designed to be read by an agent**. It is stable and
documented here and in 02. Changing it is a breaking change.

## 1. Global flags and environment

| Flag | Env | Meaning |
|---|---|---|
| `--root <dir>` | `CLADE_ROOT` | Store root. Required by one of the two. |
| `--actor <kind>:<id>` | `CLADE_ACTOR` | Who is writing, for example `agent:builder-7`. Required by write commands. |
| `--session <id>` | `CLADE_SESSION` | Optional session ID, recorded in commits. |
| `--lock-timeout <dur>` | `CLADE_LOCK_TIMEOUT` | How long to wait for a lock. Default `30s`. |
| `-q, --quiet` | | Suppress `note:` lines. Errors and hints are still printed. |
| `--version` | | Print the version line (same as `clade version`) and exit 0. |

- `kind` is `user`, `agent` or `system`. `id` and the session ID match
  `^[A-Za-z0-9._-]{1,64}$`.
- A missing actor on a write fails with `ACTOR_REQUIRED`, and the hint shows
  `export CLADE_ACTOR=agent:<your-id>`.
- A flag takes precedence over its environment variable.

## 2. Output streams

| Stream | Contains |
|---|---|
| stdout | The command's result, in the formats shown in 02. |
| stderr | `error:` lines, `hint:` lines and `note:` lines. |

Line prefixes on stderr:

- `error: <CODE>: <message>` is the first line of every failure.
- `hint: <text>` gives the next step, usually as an exact, copy-pasteable
  `clade` command with the caller's own project, branch and flags filled in.
- `note: <text>` is non-fatal information: truncation, more pages, a
  skipped binary file. It is suppressed by `-q`.
- Indented lines after `error:` carry details, such as file lists, at most 50
  lines followed by `  … and N more`.

Formatting rules for stdout:

- Records are `key: value` lines, and lists are indented two spaces.
- Tables have a header row and whitespace-aligned columns. No value contains
  whitespace, except a commit subject, which is always the **last** column.
- Times are RFC 3339 UTC: `2026-12-11T09:14:52Z`.
- SHAs are 12 hex characters in lists and 40 in `head:` and `commit` headers.
- Paths are workspace-relative POSIX paths (01 §4). Project IDs are
  root-relative paths such as `apps/sales-dash`.
- Paths are never quoted or escaped. A path containing a newline or a tab is
  rejected at staging (`INVALID_PATH`), so every line stays unambiguous.
- No colour, no spinners and no progress bars. Output is identical whether or
  not stdout is a terminal.

## 3. Exit codes

| Code | Meaning |
|---|---|
| 0 | Success, including "nothing to commit" and "already up to date". |
| 1 | Failed with an error code (03). |
| 2 | Wrong usage: unknown command or flag, missing argument. Usage is printed to stderr. |
| 3 | Failed with a **retryable** error (`LOCKED`, `HEAD_MOVED`). The same command may succeed later. |
| 4 | Action needed: `merge` stopped with conflicts. Resolve them and `commit`, or abort. |

## 4. Error example

```text
$ clade restore apps/sales-dash --rev HEAD~2
error: DIRTY_WORKSPACE: branch main of apps/sales-dash has 3 uncommitted changes
  M src/App.tsx
  A src/chart.tsx
  D src/old.ts
hint: keep them:  clade commit apps/sales-dash -m "<message>"
hint: drop them:  clade restore apps/sales-dash --rev HEAD~2 --discard
$ echo $?
1
```

## 5. Help

- `clade help` lists the commands, each with a one-line summary.
- `clade help <command>` and `clade <command> --help` print:
  - usage
  - what the command does
  - **when not to use it** and common mistakes
  - every flag with its default and limits
  - two or three examples

  The help text is part of the spec and is reviewed like code. It is the
  agent's main way of discovering the tool.
- `clade version` and `clade --version` print one line to stdout, for example
  `clade 0.1.0 (commit abc1234, built 2026-12-12)`. Release builds get the
  values from the build; source builds without a tag say `dev`. Like help, it
  needs no root or actor and does not run git.

Example, `clade help commit`:

```text
usage: clade commit <project> [-b <branch>] -m <message> [--meta key=value]...
                    [--expected-head <sha>] [--allow-empty] [--allow-conflict-markers]

Snapshot the entire workspace of a branch as a new commit. Files matched by
.gitignore or the store ignore list are skipped. You can't commit only some
files.

If there is nothing to commit, prints "nothing to commit" and exits 0, so it
is always safe to retry. If `clade status` shows "merging", this commit
finishes the merge, after you remove every conflict marker.

Use --expected-head with the head you last saw, so you never build on top of
someone else's commit without noticing (fails with HEAD_MOVED, exit 3).

examples:
  clade commit apps/sales-dash -m "Add revenue chart"
  clade commit apps/sales-dash -b region-filter -m "Fix layout" --meta ticket=WB-12
```

## 6. Design checklist each command must meet

1. **One obvious way.** No two commands do the same job. For example,
   "discard changes" and "abort merge" are both `restore --rev HEAD --discard`,
   and "update my branch from main" is `merge <p> main --into <branch>`.
2. **Safe retries.** Running a command again after a timeout never duplicates
   work.
3. **Bounded output.** Default limits keep output under about 64 KiB. Every
   cut is announced with a `note:` that gives the command to continue.
4. **Cheap first, detailed second.** The diff summary before `--patch`,
   one-line log before `--full`, `cat` with a byte window.
5. **Errors suggest the next command.** Every `hint:` is a concrete,
   runnable command where one exists.
6. **No hidden state.** No current project, no staging area, no checked-out
   branch. Every command names its project and branch. The one piece of state
   kept between commands, a merge in progress, is always visible in `status`
   and `info`.
7. **Dangerous means explicit.** Deleting requires `--confirm <name>`. Losing
   changes requires `--discard`. Preview with `--dry-run`.
8. **Audit by default.** Every write records the actor and session in the
   commit trailers, shown by `log --full`.
