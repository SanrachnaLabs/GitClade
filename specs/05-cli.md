# 05 — CLI Conventions

GitClade ships as one binary, `clade`. Its users are AI agents and scripts
running it from a shell, plus humans, and backends that call it as a
program. There is no library API. The only server is `clade serve` (02), which
exists for the `clade` helper on machines without the store. Whatever drives the
agent (MCP, HTTP, a workbench backend) is outside this project and just runs
`clade`.

The default output is **plain text designed to be read by an agent**. It is
stable and documented here and in 02. Changing it is a breaking change.
Programs pass `--json` instead (§7) and parse the result with a JSON parser
alone.

## 1. Global flags and environment

| Flag | Env | Meaning |
|---|---|---|
| `--root <dir>` | `CLADE_ROOT` | Store root. Required by one of the two. |
| `--actor <kind>:<id>` | `CLADE_ACTOR` | Who is writing, for example `agent:builder-7`. Required by write commands and by `push`. |
| `--session <id>` | `CLADE_SESSION` | Optional session ID, recorded in commits. |
| `--lock-timeout <dur>` | `CLADE_LOCK_TIMEOUT` | How long to wait for a lock. Default `30s`. |
| `-q, --quiet` | | Suppress `note:` lines. Errors and hints are still printed. |
| `--json` | | Print results, notes and errors as JSON lines (§7). `--json=false` turns it off again. Help stays text. |
| `--version` | | Print the version line (same as `clade version`) and exit 0. |

- `kind` is `user`, `agent` or `system`. `id` and the session ID match
  `^[A-Za-z0-9._-]{1,64}$`.
- A missing actor on a write fails with `ACTOR_REQUIRED`, and the hint shows
  `export CLADE_ACTOR=agent:<your-id>`.
- A flag takes precedence over its environment variable.
- Two variables belong to clients of `clade serve` and have no flag: `CLADE_TOKEN`
  (the bearer token; never written to a clone, never printed, never logged) and
  `CLADE_CA_FILE` (a PEM file of the only certificate authorities to trust). git
  passes both on to the helper.

## 2. Output streams

| Stream | Contains |
|---|---|
| stdout | The command's result, in the formats shown in 02. |
| stderr | `error:` lines, `hint:` lines and `note:` lines. |

Line prefixes on stderr:

- `error: <CODE>: <message>` is the first line of every failure.
- `hint: <text>` gives the next step, usually as an exact, copy-pasteable
  `clade` command with the caller's own project, branch and flags filled in.
  Arguments are shell-quoted where needed. An argument in angle brackets,
  like `<message>`, is a placeholder to fill in.
- `note: <text>` is non-fatal information: truncation, more pages, a
  skipped binary file. It is suppressed by `-q`.
- Indented lines after `error:` carry details, such as file lists, at most 50
  lines followed by `  … and N more`.

Formatting rules for stdout:

- Records are `key: value` lines, and lists are indented two spaces.
- Tables have a header row and whitespace-aligned columns. No value contains
  whitespace, except a commit subject, which is always the **last** column, and
  the author of a commit that came through git in `log` (any name, 01 §5);
  programs read `--json`.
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
| 3 | Failed with a **retryable** error (`LOCKED`, `HEAD_MOVED`, `REMOTE_UNREACHABLE`, or `ROLLOUT_INCOMPLETE` when every skipped project was `LOCKED`). The same command may succeed later. |
| 4 | Action needed: `merge` or `update` stopped with conflicts (also `--dry-run`, when it would), or an `update --all-forks-of` had conflicting projects and no skips. Resolve them and `commit`, or abort. |

## 4. Error example

```text
$ clade restore apps/sales-dash --rev HEAD~2
error: DIRTY_WORKSPACE: branch main of apps/sales-dash has 3 uncommitted changes
  M src/App.tsx
  A src/chart.tsx
  D src/old.ts
hint: keep them:  clade commit apps/sales-dash -m <message>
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
   "update my branch from main" is `merge <p> main --into <branch>`, and "take my template's changes" is `update <p>`.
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

## 7. JSON output

`--json` is a global flag, so it works before the command or among its
arguments, like `-q`. It changes only the format: the command does the same
work and exits with the same code (§3).

### Streams

| Stream | Contains |
|---|---|
| stdout | One JSON object per line (NDJSON). A command with one result prints one line. `list`, `log`, `ls` and `branch list` print one line per item; when there is another page, the last line is `{"schema":1,"next_cursor":"…"}`. Pass that value to `--cursor`. |
| stderr | `{"schema":1,"note":"…"}` lines (dropped by `-q`), and on failure one final `{"schema":1,"error":{…}}` line. |

Notes that describe the result, such as more pages, a truncated window or
files left out of a patch, are fields of the result instead, so a program
never needs stderr when the exit code is 0 or 4.

### Stability

- Every top-level object has `"schema": 1`. Within schema 1, fields are only
  ever **added**: none is renamed, removed or changes type. A program must
  ignore fields it doesn't know. A breaking change would bump `schema`.
- Optional fields are left out when they don't apply (for example
  `forked_from` of a project that isn't a fork). Lists that can be empty are
  printed as `[]`.
- Keys are `snake_case`. SHAs are full (40 hex characters, 64 for SHA-256
  stores). Times are RFC 3339 UTC strings. Counts and sizes are numbers.
- Strings are UTF-8. Paths, project IDs and messages are given verbatim,
  never quoted or shortened. Bytes that aren't valid UTF-8 (only possible in
  a `diff` patch) become U+FFFD; `cat` uses base64 instead (below).
- Help (`clade help`, `--help`) stays text even with `--json`.

### Errors

```json
{"schema":1,"error":{"code":"DIRTY_WORKSPACE","message":"project apps/sales-dash has 1 uncommitted change","retryable":false,"exit_code":1,
 "details":["M src/App.tsx (+2 -1)"],
 "files":[{"status":"M","path":"src/App.tsx","added":2,"removed":1,"binary":false}],
 "hints":[{"text":"keep them:  clade commit apps/sales-dash -m <message>","argv":["clade","commit","apps/sales-dash","-m","<message>"]},
          {"text":"drop them:  clade restore apps/sales-dash --rev HEAD --discard","argv":["clade","restore","apps/sales-dash","--rev","HEAD","--discard"]}]}}
```

(Shown on several lines here; it is one line.)

| Field | Meaning |
|---|---|
| `code`, `message` | As in text mode (03). |
| `retryable`, `exit_code` | Whether the same command may succeed later (exit 3 or 130), and the process's exit code. |
| `details` | The detail lines of text mode, at most 1000, with `details_omitted` counting the rest. Left out when there are none. |
| `hints` | Always present, possibly `[]`. Each has `text`, the `hint:` line, and `argv` when the hint is a command. `argv` starts with `"clade"` and has no global flags: add your own `--root`, `--actor` and so on. An element in angle brackets, like `"<message>"`, is a placeholder; everything else can be run as is, with no shell quoting. |
| `usage` | Usage errors (exit 2) only: the command's usage line. |

Some codes add fields with the same facts as their detail lines:

| Code | Fields |
|---|---|
| `DIRTY_WORKSPACE` | `files`: `{status, path, added, removed, binary}`, at most 1000, then `files_omitted`. |
| `HEAD_MOVED` | `expected`, `head` (full SHAs). |
| `LOCKED` | `lock` (path), `waited_ms`, `timeout_ms`. |
| `PROJECT_EXISTS` | `head`. |
| `PROJECT_NESTED` | `existing_project`. |
| `BRANCH_EXISTS` | `head`, `workspace` (when the branch is not `main`). |
| `MERGE_IN_PROGRESS` | `merging` (branch), `merging_commit`, `started_at`, `started_by`. |
| `UNRESOLVED_CONFLICTS`, `SYMLINK_NOT_ALLOWED`, `INVALID_PATH` (workspace names), `FILE_TOO_LARGE`, `NESTED_REPOSITORY` | `paths`. |
| `IGNORED_FILES_IN_THE_WAY` | `paths` (at most 20), `paths_omitted`, `workspace`. |
| `AMBIGUOUS_REVISION` | `candidates` (SHAs). |
| `CURSOR_EXPIRED` | `cursor`. |
| `MERGE_CONFLICT` | None; the conflicts are in the result on stdout. The exit code is 4. |

### Results

A *change list* is these fields, inside the result object:
`files_changed`, `added`, `removed` (complete totals), `changes` (a list of
`{status, path, added, removed, binary}`) and `changes_omitted` when
`changes` stops early, at the same limit as the text output. A *branch* is
`{name, head, workspace, updated, ahead, ahead_capped, behind, behind_capped,
merging, created}`: `ahead` and `behind` count commits against main, and are
left out for main; past 1000 they stay at 1000 and `ahead_capped` or
`behind_capped` is `true`. `created` is `{at, actor, session, from,
from_commit, meta}`, `meta` being an object of the `--meta` notes.

| Command | Fields |
|---|---|
| `init` | `root`, `patterns`. |
| `create` | `project`, `branch` (`main`), `head`, `workspace`, `notes`. |
| `fork` | As `create`, plus `forked_from`: `{project, branch, commit}`. |
| `list` | Per project: `project`, `head`, `branches` (count), `updated`. Then `next_cursor`. |
| `info` | `project`, `branch`, `workspace`, `head`, `updated`, `forked_from`, `workspace_missing`, `branches` (a list of branches, main first), and `hints` with the command that recreates a missing workspace. Lineage fields, each left out when it doesn't apply: `parent` `{project, branch}`, `upstream` (same, while the project follows its parent), `emancipated` `{commit, time, actor, reason}` (when it doesn't) and `forks` (a count, left out when 0), `owned` (the patterns of the branch head's `.clade-own`, as written; `[]` when there are none) and `owned_error` (when the file doesn't parse). |
| `delete` | `project`, `branches`: `{branch, ref, tombstone, trash}` for each, `notes`. |
| `deleted` | Per deletion: `project`, `deleted_at`, `actor` (left out when unknown), `branches`: `{branch, ref, tombstone}` for each. Then `next_cursor`. |
| `undelete` | `project` (the restored ID), `source` (the deleted ID), `deleted_at`, `actor`, `head`, `workspace`, `branches`: `{branch, head, workspace, uncommitted, rebuilt}` for each, `notes`. |
| `export` | `project`, `branch`, `commit` (full SHA), `format`, `to`, `files`, `bytes`. |
| `clone` | `project`, `branch`, `dir` (absolute), `origin` (`clade::<project>`, or `clade::https://host:port/<project>` for a server), `upstream` (`clade::<parent>`; left out when there is none), `actor` (left out when none was given). A note about a missing parent branch goes to stderr as a note object. |
| `serve token add` | `id`, `actor`, `projects` (the patterns), `write`, `expires` (left out when it never does), `token` (the secret, the only time it is shown). |
| `serve token list` | Per token: `id`, `actor`, `projects`, `write`, `expires`. Never a secret or hash. |
| `serve token remove` | `id`, `removed`: `true`. |
| `serve` | Prints no result. With `--json` stderr carries the events (`listening`, `shutting_down`, `stopped`) and the per-request log as one JSON object each; they are always JSON, with or without `--json`. `listening` carries the limits (`max_body`, `max_concurrent`, `request_timeout`), and a request that ran out of `--request-timeout` says so in the `cause` of its line. |
| `ref` | `project`, `branch`, `ref`, `head`; with `--git-dir`: `git_dir` only. |
| `push` | `project`, `branch`, `remote` (the URL as shown: no password, and for https no user), `as`, `outcome` (`pushed` or `up_to_date`), `head` (full SHA), `previous_remote_head` (full SHA, or `null` on a first push), `commits_sent` (0 when up to date), `actor`. A rejected, unreachable or unauthorised push is an error object on stderr (03). |
| `emancipate` | `project`, `outcome` (`emancipated` or `already`), `head` (full SHA), `parent` `{project, branch}`, `reason`, `since`, `actor` (the emancipation's own, also for `already`), `notes`. |
| `rejoin` | `project`, `outcome` (`rejoined` or `already`), `head` (full SHA), `parent` `{project, branch}`, `behind` (a count up to 1000, with `behind_capped: true` when cut; left out when the parent's branch is gone), `notes`. |
| `changes` | Without `--since`, one line: `cursor`. With it, one object per changed branch: `project`, `branch`, `old` and `new` (full SHAs; `null` when the branch was created or deleted), `time`, `op`, `actor` (left out when there is none), `updates`: `{time, op, actor, old, new}` for each update, oldest first. The last line is `{"schema":1,"cursor":"…"}`, with `omitted` (a count) when `--limit` cut lines; that cursor leaves the omitted changes pending, so the next call continues with them. The same fact is also a note on stderr. |
| `forks` | A list: one object per fork: `project`, `depth`, `parent` `{project, branch}`, `forked_at` (full SHA), `behind` (a count up to 1000, with `behind_capped: true` when cut; left out when it doesn't apply), `state` (`follows`, `updating`, `emancipated`, `deleted`), `updated`, and for an emancipated fork `emancipated` `{commit, time, actor, reason}`. With `--missing <rev>`: per child `project`, `depth`, `state` (`has_it` with `--all`, `skipped`, `updating`, `on_branch`, `emancipated`, `not_updated`) and where they apply `since`, `actor`, `reason`, `branch`, `conflicts`; then `{"summary":{"missing","total"},"commit"}` (the full SHA of `<rev>`). With `--templates`: per project `project`, `forks`, `up_to_date`, `behind`, `updating`, `emancipated`. Every form ends with `next_cursor` when more is left. |
| `status` | `project`, `branch`, `head`, `state` (`clean` or `dirty`), a change list cut at `--limit`, `notes` (warnings, such as a `.clade-own` that doesn't parse), and while a merge is in progress `merging`: `{from, from_commit, base, started_at, started_by, conflicts: [{path, kind}], unresolved: [paths]}` (an update adds `op: "update"` and `source: {project, branch}`) with `hints` to finish or abort it. |
| `commit` | `project`, `branch`, `committed` (`false` for nothing to commit), `head`, `previous`, `merged`: `{branch, commit}` when it finished a merge, `updated`: `{project, branch, commit}` when it finished an update, a change list cut at 1000, `notes`. |
| `log` | Per commit: `sha`, `parents`, `time`, `actor`, `session`, `op`, `pushed` (`true` for a commit that came through git: it has no `Clade-Op`, so `op` is `commit`), `pushed_by` (the pusher, when it isn't the actor), `branch`, `subject`, `body` (the rest of the message), `meta`, and by operation `forked_from` `{project, branch, commit}`, `restored_from` (SHA), `merged_from` `{branch, commit}`, `updated_from` `{project, branch, commit}` (`update`, `update-skip`) or `emancipated_from` `{project, branch}` (`emancipate`). With `--stat`, a change list. `--full` changes nothing: JSON always has every field. Then `next_cursor`. |
| `diff` | `from`, `to` (a SHA or `WORKSPACE`), a change list, `patch` with `--patch`, and `patch_omitted`: the paths cut from the patch by `--max-bytes`. |
| `cat` | `path`, `size`, `offset`, `end`, `truncated` (continue with `--offset <end>`), `binary`, and unless a binary file was left out (no `--binary`), `encoding` and `content`. `encoding` is `utf-8` when the bytes are valid UTF-8 and `base64` otherwise. |
| `ls` | Per entry: `path` (no trailing `/`), `type` (`blob`, `tree` or `commit`), `mode`, `sha`, `size` (files only), `executable`. `-l` changes nothing. Then `next_cursor`. |
| `restore` | `project`, `branch`, `target`, `outcome` (`already_at`, `restored`: a new commit, or `reset`: the workspace went back to the head without a commit), `dry_run`, `new_commit`, `head` (the branch's head afterwards; unchanged by a dry run), a change list, `merge_aborted`, `discarded_tree` and `recover` (the command that gets the discarded files back). |
| `branch create` | `project`, `branch`, `head`, `workspace`, `notes` (left out when there are none). |
| `branch list` | Per branch: `project` and a branch. `--full` changes nothing. |
| `branch delete` | `project`, `branch`, `merged`, `ref`, `tombstone`, `trash`, `notes`. |
| `merge` | `project`, `from`, `into`, `from_commit`, `outcome` (`up_to_date`, `fast_forward`, `merged` or `conflict`), `dry_run`, `previous`, `head`, a change list for a fast-forward or merge, and for a conflict `conflicts`: `[{path, kind, message}]` and `workspace`. A conflict exits 4, with the `MERGE_CONFLICT` error object on stderr. |
| `maintain` | `mode`, `before` and `after` (`{loose, packs, bytes}`), `trash_removed`, `tmp_removed`, `snapshots_removed`, `snapshot_bytes_removed`, `rollouts_removed`, `lineage_refreshed`, `duration_ms`, `notes` (what couldn't be cleaned up; left out when empty). |
| `update --all-forks-of` | One object per project: `project`, `depth`, `result` (`updated`, `up_to_date`, `conflict`, `skipped`; a dry run `would_update`, `would_conflict`, `would_skip`, `would_wait`), `head`, `previous`, `conflicts` `[{path, kind}]`, `branch`, `already`, `code`, `message`, `after` (dry run: the parent a `would_update` or `would_wait` depends on); the last line `{"schema":1,"summary":{"total","updated","up_to_date","conflicts","skipped","emancipated","deleted"},"commit":"<F>","record":"<path>"}` (every count key is always present; a dry run: `would_update`, `would_conflict`, `would_skip`, `would_wait` in place of `updated`, `conflicts`, `skipped`, no `record`; `lines_omitted` when `--limit` cut lines). Exit 1, 3 or 4 adds the `ROLLOUT_INCOMPLETE` or `MERGE_CONFLICT` error object on stderr. |
| `update` | As `merge` (`from` is the upstream project, with `@<branch>` unless main; `outcome` is `up_to_date`, `merged`, `conflict` or `skipped`; never `fast_forward`), plus `source` `{project, branch, commit}`, `merge_base`, `upstream_changes` `[{sha, subject}]` (newest first, at most 10) and `upstream_changes_omitted`, `kept_owned`, `taken_upstream` and `kept_own` (paths; always present). A conflict exits 4 with the `MERGE_CONFLICT` error object, whose hints carry `argv`. |
| `stats` | `projects`, `branches`, `deleted_projects`, `deleted_branches`, `merges_in_progress`, `objects` (`{loose, in_pack, packs, loose_bytes, pack_bytes}`), `workspace_files`, `workspace_bytes`, `trash_entries`, `trash_bytes`, `notes`. |
| `verify` | `errors`, `warnings`, `infos`, `issues`: `{severity, kind, subject, detail}` for each, and `omitted`: the issues cut from the list, counted by kind. A store with errors exits 1 after the result is printed, with the `STORE_UNHEALTHY` error object on stderr. |
| `version` | `version` (`dev` when the build recorded none), `commit` and `date` when recorded, and `line`, the text output. `--version` prints the same. |
