# 12 — Change feed: `clade changes`

Status: **done** · Size: **M** · Depends on: nothing · Milestone 1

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
  `<id>` is the SHA-256 of the uncompressed content, so identical states
  share one file and a poll with no changes returns the same cursor without
  writing.
- Written with temp file (in `.store/tmp`), `fsync`, rename, then the folder
  is synced. Readers need no lock.
- `maintain` deletes snapshots **not written or used for 7 days** (`--keep`
  in `.store/clade.json` later if needed). Using a snapshot as `--since`
  refreshes its modification time, at most once an hour, so a service that
  keeps polling a quiet store never loses its cursor. (The first draft said
  "older than 7 days"; a cursor handed out once and polled for a week with no
  change would have expired under a poller.) A cursor whose snapshot is
  gone, or damaged, is `CURSOR_EXPIRED`.
- Size: about 90 bytes per ref before gzip. 10,000 branches are about
  860 KB, and about 280 KB gzipped (the first draft said 200 KiB; SHAs
  hardly compress). Every state a poll sees change leaves one file for a
  week. **What is built** (the first version stored every state in full, which
  could reach many GB in a week on a busy store): a state is stored as a
  **delta** against the snapshot of the cursor it was computed from, when it is
  at least 4 KiB, the delta is at most a quarter of it and the chain of deltas
  is under 32 long; otherwise in full. The id and the cursor are unchanged (the
  SHA-256 of the full state), so reading a cursor rebuilds the state from its
  chain and checks that hash: a gone or damaged link is `CURSOR_EXPIRED`, never
  a wrong answer. Using a cursor refreshes every file in its chain; `maintain`
  never removes a base before what stands on it. `.store/changes/` is also held
  under **256 MiB** (a constant): `maintain`, and a poll that stores a full
  snapshot, evict the least recently used first, dependents before bases, and
  an evicted cursor is `CURSOR_EXPIRED` as any other. `maintain --json` has
  `snapshot_bytes_removed`. Format: 01 §1. On the benchmark: polling 120 single
  changes on 400 branches takes about 60 KB instead of about 1.3 MB.

## Command

```text
clade changes [--since <cursor>] [--project <pattern>]... [--all-branches]
              [--limit <n>] [--wait <dur>]
```

- Without `--since`: prints nothing but a fresh cursor (the starting point).
- With `--since`: one line per **changed branch**, oldest change first, then
  the next cursor.
- `--project` filters with gitignore-style patterns (`apps/*`), repeatable.
  They are matched with git's own matcher (`patterns.Select`): a pattern
  that matches a folder takes everything below it, `!` excludes.
- Only `main` branches by default; `--all-branches` includes every branch.
- `--limit` (default 1000, 1–10000) bounds the lines, keeping the oldest.
  When cut, the returned cursor does not cover the cut changes: it is the
  refs now, except that each omitted branch keeps its value from the `--since`
  snapshot (absent if it didn't exist then), and the new tombstones of an
  omitted deletion are left out so the next call still finds the deletion and
  its actor. The next call therefore continues with the omitted changes, with
  no repeats and no gaps, and an omitted branch that changes again shows as
  one line covering all its updates. A `note:` says how many were left out and
  that the next call continues with them; with `--json`, `omitted` counts them.
- `--wait <dur>` (max 5 min, needs `--since`): if nothing that passes the
  filters changed, re-check every second until something does or the time is
  up. Lets a deploy service long-poll. Cancellation ends it at once.
- Read-only, no lock, no actor. (Its one write is the snapshot file.)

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
- The op is the one in the reflog message, verbatim: `create`, `fork`,
  `commit`, `restore`, `merge`, `branch-create`, `delete`, `undelete`. The
  actor is the message's `<kind>:<id>`.
- An undelete shows as `undelete`. A ref changed by something other than
  `clade` (raw git) has op `external` and no actor. That includes a message
  that only looks like clade's: the whole message must be
  `clade <op> <kind>:<id>`.
- If a reflog entry is missing (expired, or written by a tool that skipped
  it), the line still shows `old..new` with op `unknown`. The change itself
  is never lost, because it comes from the refs.

### How deletes show (found by experiment on reftable, git 2.50)

Deleting a ref **also deletes its reflog**: after `clade delete`, the
branch ref and its log are gone, and `git reflog list` shows only the
tombstone `refs/clade/deleted/<project>/_b/<branch>/<unixNano>`, whose log
has the single entry `clade delete <actor>`. `undelete` creates the branch
ref again (at the head it had) with a fresh log whose first entry is
`clade undelete <actor>`. So:

- A branch in the snapshot and absent now is a `delete`: op and actor come
  from the reflog of the newest tombstone of that branch that wasn't in the
  snapshot. No new tombstone: `external` (only raw git removes a branch
  without one). A tombstone with no log: `unknown`.
- An undelete is an ordinary creation whose reflog entry says `undelete`.
- The feed is the difference between two states. A branch created and then
  deleted between two polls, or deleted and undeleted back to the same
  commit, shows nothing, because nothing differs. A deleted ref's reflog is
  gone, so when a branch is deleted and created again under the same name the
  entries of the new life all count as newer than the cursor.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `CURSOR_EXPIRED` | | The cursor's snapshot was deleted (unused for more than 7 days), is damaged, or never existed | "Start again; this prints a new cursor: `clade changes`", then "Catch up once with: `clade list`" (two hints, so each has an `argv` in JSON). |

A cursor that isn't 64 lowercase hex characters is `INVALID_ARGUMENT`, as
are `--wait` without `--since`, a wait over 5 minutes, a `--limit` outside
1–10000 and an empty or `#` pattern.

## JSON

One object per changed branch: `project`, `branch`, `old` (null when
created), `new` (null when deleted), `time`, `op`, `actor` (left out when
there is none), `updates`: `[{time, op, actor, old, new}]` oldest first. The
last line is `{"schema":1,"cursor":"…"}` (and `omitted` when cut; that cursor leaves the omitted changes pending). Without
`--since` that line is the only one.

## Changes to existing specs

- 00: command table gains `changes` (group "Store").
- `maintain` (02): also expires old snapshots; result gains
  `snapshots_removed`.
- `verify`: reports a snapshot file that fails to parse (`bad_snapshot`,
  warning).
- 01: `.store/changes/` in the layout, and the reftable fact that deleting a
  ref drops its reflog. 03: `CURSOR_EXPIRED`. 04: the feed takes no lock.
  05 §7: the `changes` JSON rows, `snapshots_removed`. 06: tests and the
  benchmark.

## Tests

- No changes: same cursor returned, no new file written.
- Commit, merge, fork, delete, undelete, branch create: each shows once with
  the right op and actor.
- Two commits between polls: one line, `updates` has both.
- A ref updated by raw `git update-ref`: op `external`.
- Kill `clade commit` after its ref update: the next `changes` still reports
  it. (Tested as: a ref moved with its reflog entry gone, which reports
  `unknown`; the feed never looks at anything but refs and reflogs, so a
  kill at that point is exactly this state.)
- 10,000 branches, one changed: a poll finishes in under 200 ms on the
  benchmark machine. (`BenchmarkChangesPoll10000`, in-process: 28 ms with no
  change, 47 ms with one; a whole `clade` process takes about 30 and 50 ms,
  on an Apple M1.)

## Done when

A deploy service learns about every change to `main` by polling one
command, can never miss one, and pays almost nothing when nothing changed.
