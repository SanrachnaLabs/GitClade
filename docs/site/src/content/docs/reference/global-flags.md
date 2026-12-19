---
title: Global flags
description: The flags and environment variables every clade command accepts, how output streams work, and the help and version commands.
---

```text
clade [global flags] <command> [args] [flags]
```

Global flags can come **before or after** the command. Later flags override earlier flags and environment variables. A flag always beats its environment variable.

| Flag | Environment | Meaning |
|---|---|---|
| `--root <dir>` | `CLADE_ROOT` | Store root. Required (by flag or variable) by every command except `help`, `version` and `clone` of a `clade+https://` address. |
| `--actor <kind>:<id>` | `CLADE_ACTOR` | Who is writing, for example `agent:builder-7`. Required by `create`, `fork`, `delete`, `undelete`, `commit`, `restore`, `merge`, `update`, `emancipate`, `rejoin`, `branch create`, `branch delete` and `push`. Kind is `user`, `agent` or `system`. |
| `--session <id>` | `CLADE_SESSION` | Optional session ID, recorded in commits. |
| `--lock-timeout <dur>` | `CLADE_LOCK_TIMEOUT` | How long to wait for a lock. Default `30s`, minimum `0`. |
| `-q`, `--quiet` | | Suppress `note:` lines. Errors and hints are still printed. |
| `--json` | | Print results, notes and errors as JSON lines. `--json=false` turns it off again. Help stays text. See [JSON output](/reference/json-output/). |
| `-h`, `--help` | | Show help. |
| `--version` | | Print the version line (same as `clade version`) and exit 0. |

Actor IDs and session IDs are 1 to 64 letters, digits, dots, underscores or hyphens.

One more variable has no flag: `CLADE_AUTO_MAINTAIN=0` disables the automatic repacking that runs after successful writes. See [environment variables](/reference/environment/) for all of them.

## Output streams

| Stream | Contains |
|---|---|
| stdout | The command's result. |
| stderr | `error:` lines, `hint:` lines and `note:` lines. |

On stderr:

- `error: <CODE>: <message>` is the first line of every failure. Indented lines after it carry details, such as file lists: at most 50, then `  … and N more`.
- `hint: <text>` gives the next step, usually an exact `clade` command with your own project, branch and flags filled in. An argument in angle brackets, like `<message>`, is a placeholder.
- `note: <text>` is non-fatal information: truncation, more pages, a skipped binary file. `-q` suppresses it.

Formatting of stdout:

- Records are `key: value` lines. Lists are indented two spaces.
- Tables have a header row and whitespace-aligned columns. No value contains whitespace, except a commit subject, which is always the last column.
- Times are RFC 3339 UTC (`2026-12-11T09:14:52Z`).
- SHAs are 12 hex characters in lists and 40 in `head:` and `commit` headers. Both forms are accepted as input.
- Paths are workspace-relative POSIX paths. They are never quoted or escaped. A path containing a newline or tab is rejected at staging, so every line stays unambiguous.
- File changes are printed git-style: `  A path (+12 -0)`, `  M path (+30 -5)`, `  D path (+0 -2)`, and `(binary)` for binary files. Rename detection is off for `status`, `diff` and `commit`, so a rename shows as `D` plus `A`.
- No colour, no spinners, no progress bars. Output is identical whether or not stdout is a terminal.

Anything that can grow has a default limit. When output is cut, a `note:` on stderr says so and gives the exact command to continue.

## `clade help`

```bash
clade help                 # every command with a one-line summary
clade help commit          # usage, flags with defaults and limits, examples
clade help branch create   # subcommands work too
clade commit --help        # same as clade help commit
```

Help is always text, even with `--json`. It is the discovery path for agents: every command's help lists every flag with its default and limits, and two or three examples.

## `clade version`

```bash
clade version
```

```text
clade 0.1.0 (commit abc1234, built 2026-12-12)
```

Prints one line: the version, plus the commit and build date when the build recorded them. Builds made from source without a tag print `dev` as the version (or the module version Go recorded). It needs no root or actor and does not run git. `clade --version` prints the same line. With `--json` it prints `version`, `commit`, `date` and `line`.

## Safe by design

Every command follows the same checklist, which is why agents can use them without surprises:

1. One obvious way: no two commands do the same job. "Discard changes" and "abort a merge" are both `restore --rev HEAD --discard`.
2. Safe retries: running a command again after a timeout never duplicates work.
3. Bounded output, with the command to continue.
4. Cheap first, detailed second: `diff` summary before `--patch`, one-line `log` before `--full`.
5. Errors suggest the next command.
6. No hidden state: no current project, no staging area, no checked-out branch. The one piece of state kept between commands, a merge in progress, is visible in `status` and `info`.
7. Dangerous means explicit: `--confirm <name>` to delete, `--discard` to lose changes, `--dry-run` to preview.
8. Audit by default: every write records the actor and session.
