---
title: JSON output
description: The --json flag, the NDJSON streams, the schema field, the stability promise, the error object, and the result fields of every command.
---

`--json` is a global flag. It works before the command or among its arguments, like `-q`. It changes only the format: the command does the same work and exits with the same code. A program parses the result with a JSON parser alone, never by scraping text.

```bash
clade --json status apps/sales-dash
```

```json
{"schema":1,"project":"apps/sales-dash","branch":"main","head":"d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c","state":"clean","files_changed":0,"added":0,"removed":0,"changes":[]}
```

## Streams

| Stream | Contains |
|---|---|
| stdout | One JSON object per line (NDJSON). A command with one result prints one line. `list`, `log`, `ls`, `forks` and `branch list` print one line per item. When there is another page, the last line is `{"schema":1,"next_cursor":"…"}`. Pass that value to `--cursor`. |
| stderr | `{"schema":1,"note":"…"}` lines (dropped by `-q`), and on failure one final `{"schema":1,"error":{…}}` line. |

Notes that describe the result (more pages, a truncated window, files left out of a patch) are **fields of the result** instead, so a program never needs stderr when the exit code is 0 or 4.

## Stability

- Every top-level object has `"schema": 1`. Within schema 1, fields are only ever **added**: none is renamed, removed or changes type. A program must ignore fields it does not know. A breaking change would bump `schema`.
- Optional fields are left out when they do not apply (for example `forked_from` of a project that is not a fork). Lists that can be empty are printed as `[]`.
- Keys are `snake_case`. SHAs are full (40 hex characters). Times are RFC 3339 UTC strings. Counts and sizes are numbers.
- Strings are UTF-8. Paths, project IDs and messages are given verbatim. Bytes that are not valid UTF-8 (only possible in a `diff` patch) become U+FFFD. `cat` uses base64 instead.
- Help (`clade help`, `--help`) stays text even with `--json`.

## Errors

```json
{"schema":1,"error":{"code":"DIRTY_WORKSPACE","message":"project apps/sales-dash has 1 uncommitted change","retryable":false,"exit_code":1,
 "details":["M src/App.tsx (+2 -1)"],
 "files":[{"status":"M","path":"src/App.tsx","added":2,"removed":1,"binary":false}],
 "hints":[{"text":"keep them:  clade commit apps/sales-dash -m <message>","argv":["clade","commit","apps/sales-dash","-m","<message>"]},
          {"text":"drop them:  clade restore apps/sales-dash --rev HEAD --discard","argv":["clade","restore","apps/sales-dash","--rev","HEAD","--discard"]}]}}
```

(shown on several lines here; it is one line)

| Field | Meaning |
|---|---|
| `code`, `message` | As in text mode. |
| `retryable`, `exit_code` | Whether the same command may succeed later (exit 3 or 130), and the process's exit code. |
| `details` | The detail lines of text mode, at most 1000, with `details_omitted` counting the rest. Left out when there are none. |
| `hints` | Always present, possibly `[]`. Each has `text` (the `hint:` line) and `argv` when the hint is a command. |
| `usage` | Usage errors (exit 2) only: the command's usage line. |

`argv` starts with `"clade"` and has no global flags: add your own `--root`, `--actor` and so on. An element in angle brackets, like `"<message>"`, is a placeholder. Everything else can be run as is, with no shell quoting.

Some codes add fields with the same facts as their detail lines:

| Code | Extra fields |
|---|---|
| `DIRTY_WORKSPACE` | `files`: `{status, path, added, removed, binary}`, at most 1000, then `files_omitted`. |
| `HEAD_MOVED` | `expected`, `head` (full SHAs). |
| `LOCKED` | `lock` (path), `waited_ms`, `timeout_ms`. |
| `PROJECT_EXISTS` | `head`. |
| `PROJECT_NESTED` | `existing_project`. |
| `BRANCH_EXISTS` | `head`, `workspace` (when the branch is not `main`). |
| `MERGE_IN_PROGRESS` | `merging` (branch), `merging_commit`, `started_at`, `started_by`. |
| `UNRESOLVED_CONFLICTS`, `SYMLINK_NOT_ALLOWED`, `INVALID_PATH`, `FILE_TOO_LARGE`, `NESTED_REPOSITORY` | `paths`. |
| `IGNORED_FILES_IN_THE_WAY` | `paths` (at most 20), `paths_omitted`, `workspace`. |
| `AMBIGUOUS_REVISION` | `candidates` (SHAs). |
| `CURSOR_EXPIRED` | `cursor`. |
| `MERGE_CONFLICT` | None. The conflicts are in the result on stdout. The exit code is 4. |

## Shared shapes

- A **change list** is these fields inside a result: `files_changed`, `added`, `removed` (complete totals), `changes` (a list of `{status, path, added, removed, binary}`) and `changes_omitted` when `changes` stops early.
- A **branch** is `{name, head, workspace, updated, ahead, ahead_capped, behind, behind_capped, merging, created}`. `ahead` and `behind` count commits against `main` and are left out for `main`. Past 1000 they stay at 1000 and `ahead_capped` or `behind_capped` is `true`. `created` is `{at, actor, session, from, from_commit, meta}`, `meta` being an object of the `--meta` notes.

## Result fields by command

| Command | Fields |
|---|---|
| `init` | `root`, `patterns`. |
| `create` | `project`, `branch` (`main`), `head`, `workspace`, `notes`. |
| `fork` | As `create`, plus `forked_from`: `{project, branch, commit}`. |
| `list` | Per project: `project`, `head`, `branches` (count), `updated`. Then `next_cursor`. |
| `info` | `project`, `branch`, `workspace`, `head`, `updated`, `forked_from`, `workspace_missing`, `branches` (a list of branches, main first), `hints`. Lineage fields, each left out when it does not apply: `parent` `{project, branch}`, `upstream` (same, while it follows), `emancipated` `{commit, time, actor, reason}`, `forks` (a count, left out when 0), `owned` (the patterns of the branch head's `.clade-own`; `[]` when none) and `owned_error`. |
| `delete` | `project`, `branches`: `{branch, ref, tombstone, trash}` for each, `notes`. |
| `deleted` | Per deletion: `project`, `deleted_at`, `actor`, `branches`: `{branch, ref, tombstone}`. Then `next_cursor`. |
| `undelete` | `project` (the restored ID), `source` (the deleted ID), `deleted_at`, `actor`, `head`, `workspace`, `branches`: `{branch, head, workspace, uncommitted, rebuilt}`, `notes`. |
| `export` | `project`, `branch`, `commit` (full SHA), `format`, `to`, `files`, `bytes`. |
| `clone` | `project`, `branch`, `dir` (absolute), `origin`, `upstream` (left out when none), `actor` (left out when none was given). |
| `ref` | `project`, `branch`, `ref`, `head`. With `--git-dir`: `git_dir` only. |
| `push` | `project`, `branch`, `remote` (as shown: no password), `as`, `outcome` (`pushed` or `up_to_date`), `head`, `previous_remote_head` (a SHA or `null` on a first push), `commits_sent`, `actor`. |
| `emancipate` | `project`, `outcome` (`emancipated` or `already`), `head`, `parent` `{project, branch}`, `reason`, `since`, `actor`, `notes`. |
| `rejoin` | `project`, `outcome` (`rejoined` or `already`), `head`, `parent`, `behind` (a count up to 1000, with `behind_capped: true`), `notes`. |
| `changes` | Without `--since`: one line with `cursor`. With it: one object per changed branch with `project`, `branch`, `old` and `new` (full SHAs, `null` when created or deleted), `time`, `op`, `actor`, `updates`: `{time, op, actor, old, new}`. The last line is `{"schema":1,"cursor":"…"}`, with `omitted` (a count) when `--limit` cut lines. |
| `forks` | One object per fork: `project`, `depth`, `parent`, `forked_at`, `behind` (with `behind_capped`), `state` (`follows`, `updating`, `emancipated`, `deleted`), `updated`, and `emancipated` for an emancipated fork. With `--missing <rev>`: per child `project`, `depth`, `state` (`has_it`, `skipped`, `updating`, `on_branch`, `emancipated`, `not_updated`) and, where they apply, `since`, `actor`, `reason`, `branch`, `conflicts`; then `{"summary":{"missing","total"},"commit":…}`. With `--templates`: `project`, `forks`, `up_to_date`, `behind`, `updating`, `emancipated`. Ends with `next_cursor` when more is left. |
| `status` | `project`, `branch`, `head`, `state` (`clean` or `dirty`), a change list, `notes`, and while a merge is in progress `merging`: `{from, from_commit, base, started_at, started_by, conflicts: [{path, kind}], unresolved: [paths]}` (an update adds `op: "update"` and `source`), with `hints`. |
| `commit` | `project`, `branch`, `committed` (`false` for nothing to commit), `head`, `previous`, `merged` `{branch, commit}` or `updated` `{project, branch, commit}` when it finished one, a change list, `notes`. |
| `log` | Per commit: `sha`, `parents`, `time`, `actor`, `session`, `op`, `pushed`, `pushed_by`, `branch`, `subject`, `body`, `meta`, and by operation `forked_from`, `restored_from`, `merged_from`, `updated_from` or `emancipated_from`. With `--stat`, a change list. `--full` changes nothing: JSON always has every field. Then `next_cursor`. For a commit that came through git (`pushed`), `actor` is its author name as written, any name at all. |
| `diff` | `from`, `to` (a SHA or `WORKSPACE`), a change list, `patch` with `--patch`, and `patch_omitted`. |
| `cat` | `path`, `size`, `offset`, `end`, `truncated`, `binary`, and unless a binary file was left out, `encoding` (`utf-8` or `base64`) and `content`. |
| `ls` | Per entry: `path`, `type` (`blob`, `tree` or `commit`), `mode`, `sha`, `size`, `executable`. Then `next_cursor`. |
| `restore` | `project`, `branch`, `target`, `outcome` (`already_at`, `restored` or `reset`), `dry_run`, `new_commit`, `head`, a change list, `merge_aborted`, `discarded_tree`, `recover`. |
| `branch create` | `project`, `branch`, `head`, `workspace`, `notes`. |
| `branch list` | Per branch: `project` and a branch. |
| `branch delete` | `project`, `branch`, `merged`, `ref`, `tombstone`, `trash`, `notes`. |
| `merge` | `project`, `from`, `into`, `from_commit`, `outcome` (`up_to_date`, `fast_forward`, `merged` or `conflict`), `dry_run`, `previous`, `head`, a change list, and for a conflict `conflicts`: `[{path, kind, message}]` and `workspace`. |
| `update` | As `merge` (`outcome` is `up_to_date`, `merged`, `conflict`, `skipped` or, when settling files, `resolved`; never `fast_forward`), plus `source` `{project, branch, commit}`, `merge_base`, `upstream_changes` `[{sha, subject}]`, `upstream_changes_omitted`, `kept_owned`, `taken_upstream`, `kept_own`. |
| `update --all-forks-of` | One object per project: `project`, `depth`, `result` (`updated`, `up_to_date`, `conflict`, `skipped`; a dry run: `would_update`, `would_conflict`, `would_skip`, `would_wait`), `head`, `previous`, `conflicts`, `branch`, `already`, `code`, `message`, `after`. The last line is `{"schema":1,"summary":{"total","updated","up_to_date","conflicts","skipped","emancipated","deleted"},"commit":"<F>","record":"<path>"}`. A dry run has `would_*` keys and no `record`. |
| `maintain` | `mode`, `before` and `after` (`{loose, packs, bytes}`), `trash_removed`, `tmp_removed`, `snapshots_removed`, `snapshot_bytes_removed`, `rollouts_removed`, `lineage_refreshed`, `duration_ms`, `notes` (what couldn't be cleaned up; left out when empty). |
| `stats` | `projects`, `branches`, `deleted_projects`, `deleted_branches`, `merges_in_progress`, `objects` (`{loose, in_pack, packs, loose_bytes, pack_bytes}`), `workspace_files`, `workspace_bytes`, `trash_entries`, `trash_bytes`, `notes`. |
| `verify` | `errors`, `warnings`, `infos`, `issues`: `{severity, kind, subject, detail}`, and `omitted`. A store with errors exits 1 after the result is printed. |
| `version` | `version`, `commit` and `date` when recorded, and `line`. |
| `serve token add` | `id`, `actor`, `projects`, `write`, `expires`, `token` (the secret, shown only this once). |
| `serve token list` | Per token: `id`, `actor`, `projects`, `write`, `expires`. Never a secret or hash. |
| `serve token remove` | `id`, `removed`: `true`. |
| `serve` | No result. With `--json` stderr carries the events (`listening`, `shutting_down`, `stopped`) and the per-request log, one JSON object each. |

## Paging

`list`, `deleted`, `log`, `ls`, `forks` and `changes --limit` are paged. In text mode a `note:` on stderr names the next command. In JSON mode the last stdout line is `{"schema":1,"next_cursor":"…"}`. Pass the value to `--cursor`.
