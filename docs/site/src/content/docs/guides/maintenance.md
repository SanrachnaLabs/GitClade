---
title: Maintenance
description: Keep a store healthy with clade maintain, clade verify and clade stats. Automatic repacking, trash, backups and a nightly check.
---

Three commands look after a store. None needs an actor, and none blocks agents.

## `clade stats`: how big is it?

```bash
clade stats
```

```text
projects:           2
branches:           2
deleted projects:   0
deleted branches:   1
merges in progress: 0
objects:            10 (loose 10)
packs:              0, 0 B
loose:              40.0 KiB
workspaces:         189 B in 5 files (tracked files at heads)
trash:              1 entry, 112 B
```

It only reads, so figures are a snapshot over a short time while writers run. `workspaces` sums the tracked files at every branch head, without ignored files such as `.env`. A `note:` suggests `clade maintain` above 6700 loose objects, and `clade maintain --full` above 50 packs.

## `clade maintain`: repack and clean up

```bash
clade maintain           # incremental geometric repack
clade maintain --full    # recompress everything (window 250, depth 50)
```

```text
maintained store (default)
objects: 49 loose, 0 packs, 0.2 MiB -> 0 loose, 1 pack, 0.0 MiB
trash removed: 0
tmp removed: 0
snapshots removed: 0
rollouts removed: 0
lineage refreshed: 1
took: 200ms
```

It:

- repacks objects, compacts refs and prunes unreachable objects **older than two weeks**,
- removes **trash** entries older than 7 days, or [`trash.keepDays`](/reference/storage-layout/#settings) (after that, `undelete` rebuilds workspaces from history, without ignored files),
- removes temporary entries (`.store/tmp/`) older than 24 hours,
- removes change-feed snapshots unused for 7 days and evicts the least recently used snapshots until they total at most 256 MiB. A cursor whose snapshot is gone returns `CURSOR_EXPIRED`,
- removes rollout records older than 90 days,
- rewrites missing or wrong lineage caches.

Read-only folders, such as Go's module cache, don't block the cleanup: `maintain` makes them writable inside an expired entry and removes it. Links are never followed. If something still can't be inspected or removed, `maintain` leaves it, prints a `note:` with the path and the reason, carries on with the rest and exits 0. `--json` lists these under `notes`. The automatic run only says how many there are.

Soft-deleted history stays reachable, so it is never pruned. A deleted branch's or app's workspace, ignored files such as `.env` included, stays in trash for 7 days (or `trash.keepDays`) from the delete, however old its files are. `maintain` fails at once with `LOCKED` (exit 3) if another run holds the maintenance lock. Snapshot eviction shares a separate lock with snapshot writes.

### Automatic repacking

After a successful `create`, `fork`, `commit`, `restore` or `delete`, and after a push that moved a ref, clade runs the default maintenance when the estimated loose-object count passes **6700** (or, for pushes, there are more than 50 packs). It happens after locks are released, and a busy maintenance lock skips it. `clade serve` answers a push first and runs it in the background, one at a time. Failures appear only as notes. Disable it with `CLADE_AUTO_MAINTAIN=0`.

## `clade verify`: is it healthy?

```bash
clade verify           # refs, workspaces, merge states, indexes, locks, layout
clade verify --full    # also git fsck --connectivity-only (slow on big stores)
```

```text
error    missing_workspace     apps/hr-portal@old-idea     .store/branches/apps/hr-portal/_b/old-idea
warning  orphan_project_dir    apps/new-thing           has .clade-pending file
info     untracked_candidate   apps/legacy-crm          eligible by folder (line 1 "apps/*/")
1 errors, 1 warnings, 1 info
```

A clean store prints `0 errors, 0 warnings, 0 info`. `verify` exits **1** (`STORE_UNHEALTHY`) when any issue is an error, otherwise 0, so a nightly job can alert on the exit code. Warnings and info never fail. It **never repairs** anything and takes no lock. A finding that a write in flight could cause is checked a second time before it is reported.

| Kind | Severity | Meaning and fix |
|---|---|---|
| `missing_workspace` | error | A branch ref exists but its folder does not. Fix: `clade restore <project> -b <branch> --rev HEAD --discard`. |
| `stale_ref_lock` | error | A reftable `*.lock` file older than 10 minutes. |
| `nested_projects` | error | Two projects nest. Only possible if refs were edited by hand. |
| `invalid_pattern_file` | error | `.cladeprojects` can not be parsed. |
| `fsck` | error | `git fsck` reported a problem (`--full` only). |
| `bad_ref` | error | A ref made with plain git that clade can not work with: a name it can not read, so every other command leaves it out, or two branches that differ only in capitals. The line says how to rename or remove it. |
| `orphan_workspace` | warning | A folder under `.store/branches/` belongs to no live branch. |
| `orphan_project_dir` | warning | A folder with `.clade-pending`: an interrupted `create` or `fork`. Fix: `clade create <project> --adopt`, or remove the folder. |
| `stale_merge_state` | warning | A merge state file for a branch that is gone, or does not match its head. |
| `corrupt_index` | warning | A branch's index cache is damaged. Rebuilt on next use. |
| `bad_snapshot` | warning | A change-feed snapshot does not parse. A cursor naming it gets `CURSOR_EXPIRED`. |
| `unknown_file` | warning | A file under `.store/merges/` or `.store/branch-created/` that clade does not read, so it may hold a merge or a branch record nothing uses. Look at it, then remove it. |
| `project_excluded` | info | An existing project no longer matches `.cladeprojects`. It keeps working. |
| `untracked_candidate` | info | An eligible folder exists that is not a project (at most 100 listed). Track it with `clade create <path> --adopt`. |
| `stale_lineage` | info | A lineage cache disagrees with history. `forks` and `maintain` rewrite it. |

Marker-file kinds from the spec (`blocked_candidate`, `marker_missing`, `inner_marker`) can not occur yet, because this version supports folder patterns only.

## A nightly job

```bash
clade verify || echo "store unhealthy" | mail -s clade ops@example.com
clade maintain
clade stats
```

## Backups

It is ordinary git data, so plain git backs it up. `git push --mirror` from the store's repository to a backup remote works:

```bash
git --git-dir="$(clade ref --git-dir)" push --mirror <backup-remote>
```

Workspaces (including uncommitted work and ignored files) are plain folders, so back them up like any other folder if you need that state. Backup and restore commands are on the [roadmap](/project/roadmap/) as an idea.

## When things go wrong

| Symptom | What to do |
|---|---|
| `LOCKED` (exit 3) | Another command holds the lock. Retry. Locks die with their process, so stale locks do not exist. |
| A workspace looks half-updated after a kill | `clade restore <project> -b <branch> --rev HEAD --discard` |
| `WORKSPACE_MISSING` | `clade restore <project> -b <branch> --rev HEAD --discard` recreates it. |
| `WORKSPACE_EXISTS` after an interrupted `create` | `clade create <project> --adopt`, or remove the folder. |
| `stale_ref_lock` | `clade` does not remove it automatically. Make sure no clade process is running before you remove the named lock file. |
| `UNSUPPORTED_FORMAT`, `GIT_UNSUPPORTED` | The store has a format this `clade` does not know, or Git is older than 2.45. |

See [history and safety](/concepts/history-and-safety/) for the recovery model.
