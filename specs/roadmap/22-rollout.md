# 22 — Rollout: update every fork of a template

Status: **done** · Size: **L** · Depends on: 20, 21 · Milestone 2 (genes)

**What is built.** Everything below. The merged text is in `02-commands.md`
(`clade update`, "`--all-forks-of`"), with `01` (`.store/rollouts/`), `03`
(`ROLLOUT_INCOMPLETE`), `04` and `06`. The code is `internal/engine/rollout.go`
(the run), `rollout_record.go` (records, `maintain`'s pruning and the two
seams) and `cmd/clade/rollout.go` (output). Decisions where the first plan was
silent:

- A rollout runs each project through the same code as a single update
  (`Store.update`, which `Update` calls), with two additions: a pinned upstream
  commit `F` instead of the upstream's head, and a read-only-on-conflict mode of
  `mergeInto` that reports conflicts before anything is written. Nothing in
  `update` or `merge` changed otherwise.
- Only direct children of the template are pinned to `F`. With `--recursive`
  deeper projects run through the same update with no pin, so they take their
  own parent's head as it is when they start: after the parent's own update
  finished (a parent that was skipped or conflicted hasn't moved, and the child
  then finds nothing new). Forks of an emancipated child are still processed,
  from that child's head; the emancipated child itself isn't.
- `--only` is applied to every selected project (all depths) with the same
  matcher as `changes --project`. Emancipated and deleted counts are of the
  projects `--only` left in.
- Jobs are scheduled as a graph: a child becomes ready when its parent has
  finished, so the parent-first rule needs no waiting between generations.
- A project with a bad `.clade-own` is skipped with `INVALID_OWN_FILE` and the
  run goes on (the spec's list of reasons didn't have it). Any other failure of
  a single project (for example `GIT_FAILED`, or `EMANCIPATED` for a project
  emancipated while the run was going) is also a skip, with its own code,
  printed with its message; they count as non-retryable.
- Lines are printed as projects finish. When the number of projects planned is
  more than `--limit`, nothing is printed until the end, so "problems first"
  can be kept; the header is printed at once. `--limit` is 1–10000.
- `conflict` lines read `(N files, left unchanged)` for the default policy and
  `markers left (N files)` for `--leave-conflicts`. Exit 4 with `MERGE_CONFLICT`
  (not a new code) so `--json` and the hints behave as for a single update;
  skips take priority over conflicts, as the spec orders.
- The branch of `--conflicts-to-branch` is created from `main` after the
  conflict was found (two steps, no lock held between them), through the same
  code as `branch create`, with `--meta rollout=<template>@<branch>@<F>`. If
  the update on the new branch then fails, the empty branch stays; a rerun
  reports it `BRANCH_EXISTS`. `forks --missing`'s `on branch` is any branch of
  the child, not main, that holds `F` and isn't merged into `main`, or has
  an update from a source containing `F` in progress.
- The record's `policy` is `default`, `conflicts-to-branch` or
  `leave-conflicts`; a conflict is recorded as `conflict` with a `conflicts`
  count, and `forks --missing` shows it as `not updated (conflict in rollout …)`.
  The record file name uses the real clock (made unique), its times the
  command's clock. The record covers `F` when `F` is an ancestor of the
  record's commit on the same template branch; the newest such record that
  lists the project decides.
- `maintain` reports `rollouts removed: N` (`rollouts_removed` in JSON) and
  removes old `.tmp-*` files of an interrupted record write and empty template
  folders.
- A dry run never compares a fork of a fork with its parent's current head,
  which the real run moves first. If the parent would update the child is
  `would update (after <parent>; not checked for conflicts)` (counted as
  would-update, JSON `would_update` with `after`); if the parent would
  conflict, be skipped or wait, the child is `would wait (<parent> would
  conflict)` (JSON `would_wait` with `after` and `message`), counted apart in
  `would_wait` and adding nothing to the exit status. A child of an up-to-date
  parent is classified as before. Nothing is predicted for such a child; a
  merge-tree against the parent's would-be tree was left out to keep dry runs
  free of any writes.
- The JSON summary always has every count key of the run kind (real: `total`,
  `updated`, `up_to_date`, `conflicts`, `skipped`, `emancipated`, `deleted`;
  dry run: `would_update`, `would_conflict`, `would_skip`, `would_wait` in
  place of the three), zero or not.
- Deleted forks are found like `forks --include-deleted` does (their tombstone
  history is walked), so a store with thousands of deletions pays for that walk
  once per rollout.

## Why

After a template fix, 80 forks should be brought up to date with one
command, with a per-project report. A bulk run must never drop conflict
markers into live apps that agents may be working in right now.

## Command

```text
clade update --all-forks-of <template> [-b <template-branch>] [--rev <rev>]
             [--recursive] [--only <pattern>]... [--jobs <n>] [--dry-run]
             [--conflicts-to-branch <name> | --leave-conflicts]
             [-m <message>] [--limit <n>]
```

1. Resolve the template commit `F` once (`--rev`, default the head of `-b`,
   default `main`) and print it. Every project in the run is updated to the
   **same `F`**, even if the template moves during the run.
2. Select the children of `<template>@<branch>` (spec 20). `--recursive`
   adds deeper generations; they're processed **after** their parent, and
   update from their own parent's new head. `--only` filters by gitignore-
   style patterns. Emancipated and deleted projects are left out and counted.
3. Run each project as `clade update <project>` (spec 21) with these
   differences, at most `--jobs` (default 4, max 32) at a time.
4. Print one line per project as it finishes, then a summary.

Each project is independent: one project's conflict, dirty workspace or
lock never stops the others. A kill mid-run leaves every finished project
updated and every other one untouched (each is its own ref update).

### What happens to each project

| Result | When | What changes |
|---|---|---|
| `updated` | Clean merge | `main` gets the update commit. |
| `up-to-date` | `F` is already in `main` (including after a skip) | Nothing. |
| `conflict` | Conflicts, default policy | **Nothing.** The project is left exactly as it was. |
| `conflict → branch <name>` | Conflicts with `--conflicts-to-branch` | A branch `<name>` is created from `main`'s head and the update runs there, leaving markers in the **branch** workspace. `main` is untouched. |
| `conflict (markers left)` | Conflicts with `--leave-conflicts` | Markers in `main`'s workspace, like a single update. For operators who resolve right away. |
| `skipped` | `DIRTY_WORKSPACE`, `MERGE_IN_PROGRESS`, `LOCKED` (after `--lock-timeout`), `WORKSPACE_MISSING`, `IGNORED_FILES_IN_THE_WAY`, `BRANCH_EXISTS` | Nothing. The reason is printed and recorded. |

- Conflicts are detected with `merge-tree` **before** touching the
  workspace, so the default policy really changes nothing.
- `--conflicts-to-branch` with an existing branch of that name: if that
  branch already has this update in progress, or already contains `F`, the
  result is `conflict → branch <name> (already)` and nothing changes;
  otherwise `skipped (BRANCH_EXISTS)`.
- An agent resolves a conflict branch the normal way: fix the markers,
  `clade commit -b <name>`, review, `clade merge <project> <name>`.

### Output and exit code

```text
rolling out templates/react@main e5f6a7b8c9d0 to 82 forks (1 emancipated, left out)
updated            apps/sales-dash   new head c4d1e2f3a4b5
up-to-date         apps/churn-board
conflict → branch  apps/hr-portal    react-fix (2 files)
skipped            apps/old-crm      DIRTY_WORKSPACE (3 files)
…
82 forks: 74 updated, 1 up to date, 5 conflicts, 2 skipped
hint: see who still lacks it:  clade forks templates/react --missing e5f6a7b8
```

Exit code, in this order:

1. Any `skipped` for a reason that isn't retryable → **1** with
   `ROLLOUT_INCOMPLETE`.
2. Any `skipped` only for `LOCKED` → **3** with `ROLLOUT_INCOMPLETE`
   (retryable).
3. Any conflict → **4**.
4. Otherwise **0**.

The report is printed on stdout in every case. Lines are bounded by
`--limit` (default 1000) with non-`updated`/`up-to-date` lines first, and a
`note:` if cut.

**Dry run** (`--dry-run`) classifies every project without changing
anything: `would update`, `up-to-date`, `would conflict (N files)`,
`would skip (<reason>)`. It's the preview to show a human before a big
rollout ("applies cleanly to 74, conflicts in 6"). Same exit codes.

**Running it again** is safe and is how to retry: updated projects are now
up to date, so only the conflicted and skipped ones are tried again.

### Rollout record

Each non-dry run writes `.store/rollouts/<template>/<unixNano>.json`:

```json
{ "template": "templates/react", "branch": "main", "commit": "<F>",
  "startedAt": "…", "finishedAt": "…", "actor": "user:sahil", "session": "…",
  "policy": "conflicts-to-branch", "branchName": "react-fix",
  "results": [ {"project": "apps/old-crm", "result": "skipped", "code": "DIRTY_WORKSPACE"} ] }
```

- Written at the start (results empty) and rewritten after each project
  (temp, `fsync`, rename), so a killed run still has a record.
- Only advisory: `forks --missing` uses the latest record that covers `F` to
  explain `not updated` rows. Nothing reads it to decide what to change.
- `maintain` deletes records older than 90 days.

## Concurrency

- Each project's update takes that project's locks only, so two rollouts of
  **different** templates run safely side by side: no project has two parents.
- Two rollouts of the **same** template serialize per project; the second
  finds projects up to date.
- `--jobs` bounds parallel git work; locks are never held across projects.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `ROLLOUT_INCOMPLETE` | if only `LOCKED` | Some projects were skipped | "Fix the skipped projects (listed above), then run the same command again; finished projects are left alone." |

## JSON

One object per project: `project`, `depth`, `result` (`updated`,
`up_to_date`, `conflict`, `skipped`; dry run: `would_update`,
`would_conflict`, `would_skip`), `head`, `previous`, `conflicts`
(`[{path, kind}]`), `branch` (for conflict branches), `code` (skip reason).
Last line: `{"schema":1,"summary":{…counts…},"commit":"<F>","record":"<path>"}`.

## Tests

- 30 forks, 3 conflicting: default policy leaves the 3 byte-for-byte
  unchanged and updates the other 27.
- `--conflicts-to-branch`: branches exist with markers; `main` unchanged;
  rerun reports `(already)`.
- `--leave-conflicts`: markers in `main`.
- A dirty fork is skipped; exit 1; rerun after committing updates it.
- Template commit during the run: every project still gets the pinned `F`.
- Two rollouts of different templates at once: both complete, no lock waits
  between them.
- `--recursive`: grandchildren update after their parents, from the parent's
  new head.
- Kill mid-run: finished projects updated, record present, others untouched.

## Done when

A template fix reaches every fork with one command and a per-project
report; no bulk run leaves markers in `main` unless asked; rerunning retries
only what's left.
