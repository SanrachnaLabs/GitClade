# 12 — Change feed: `clade changes`

Status: **planned** · Size: **M** · Depends on: nothing · Milestone 1

## Why

A deploy service needs to know when `main` moves. `clade` runs no hooks,
and polling `clade list` and diffing heads by hand is wasteful. One command
should answer "what changed since I last asked?"

## Design: refs are the source of truth

There is **no new event log to keep in sync**. The feed is computed from
what the store already records:

- the current refs (`for-each-ref refs/heads/projects/ refs/clade/deleted/`),
- each ref's reflog (`core.logAllRefUpdates=always`, 01 §3), whose messages
  are `clade <op> <kind>:<id>`.

A **cursor** names a saved snapshot of all heads. `changes --since <cursor>`
compares that snapshot with the current refs, then reads the reflog only of
the refs that differ. A crash can't lose an event, because there is no
second write that could be skipped.

### Snapshots

- Stored as `.store/changes/<id>.snap`: sorted `<ref> <sha>` lines, gzip.
  `<id>` is the SHA-256 of the content, so identical states share one file
  and a poll with no changes returns the same cursor without writing.
- Written with temp file, `fsync`, rename. Readers need no lock.
- `maintain` deletes snapshots older than **7 days** (`--keep` in
  `.store/clade.json` later if needed). A cursor whose snapshot is gone is
  `CURSOR_EXPIRED`.
- Size: about 80 bytes per branch before gzip; 10,000 branches ≈ 200 KiB.

## Command

```text
clade changes [--since <cursor>] [--project <pattern>]... [--all-branches]
              [--limit <n>] [--wait <dur>]
```

- Without `--since`: prints nothing but a fresh cursor (the starting point).
- With `--since`: one line per **changed branch**, oldest change first, then
  the next cursor.
- `--project` filters with gitignore-style patterns (`apps/*`), repeatable.
- Only `main` branches by default; `--all-branches` includes every branch.
- `--limit` (default 1000) bounds the lines. When cut, the cursor still
  covers everything (the next call doesn't repeat lines) and a `note:` says
  how many were left out; with `--json`, `omitted` counts them.
- `--wait <dur>` (max 5 min): if nothing changed, re-check every second
  until something does or the time is up. Lets a deploy service long-poll.
- Read-only, no lock, no actor.

Each line describes one branch:

```text
2026-12-11T09:14:52Z  apps/sales-dash  main  5d0e7b19c2aa..c4d1e2f3a4b5  commit   agent:builder-7
2026-12-11T09:15:03Z  apps/hr-portal   main  a81c03f2e9d1..0c9d2e4f1a7b  merge    user:sahil
2026-12-11T09:20:41Z  apps/new-board   main  -..77ab01c3d9e0             fork     agent:builder-2
2026-12-11T09:31:00Z  apps/old-crm     main  3f90b2a11c0d..-             delete   user:sahil
cursor: 8f2c…(64 hex)
```

- The time, op and actor are from the **latest** reflog entry of that ref.
  When the reflog shows several updates since the snapshot, `updates` (JSON)
  lists them all; the text line shows the last op and `(+N earlier)`.
- `-` means the branch didn't exist (created) or no longer exists (deleted).
- An undelete shows as `undelete`. A ref changed by something other than
  `clade` (raw git) has op `external` and no actor.
- If a reflog entry is missing (expired, or written by a tool that skipped
  it), the line still shows `old..new` with op `unknown`. The change itself
  is never lost, because it comes from the refs.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `CURSOR_EXPIRED` | | The cursor's snapshot was deleted (older than 7 days) or never existed | "Start again: `clade changes` prints a new cursor. Use `clade list` once to catch up." |

## JSON

One object per changed branch: `project`, `branch`, `old` (null when
created), `new` (null when deleted), `time`, `op`, `actor`, `updates`:
`[{time, op, actor, old, new}]` oldest first. The last line is
`{"schema":1,"cursor":"…"}` (and `omitted` when cut).

## Changes to existing specs

- 00: command table gains `changes` (group "Store").
- `maintain` (02): also expires old snapshots; result gains
  `snapshots_removed`.
- `verify`: reports a snapshot file that fails to parse (`bad_snapshot`,
  warning).

## Tests

- No changes: same cursor returned, no new file written.
- Commit, merge, fork, delete, undelete, branch create: each shows once with
  the right op and actor.
- Two commits between polls: one line, `updates` has both.
- A ref updated by raw `git update-ref`: op `external`.
- Kill `clade commit` after its ref update: the next `changes` still reports it.
- 10,000 branches, one changed: a poll finishes in under 200 ms on the
  benchmark machine.

## Done when

A deploy service learns about every change to `main` by polling one
command, can never miss one, and pays almost nothing when nothing changed.
