# 42 — Performance work

Status: **not planned** (dropped 2026-12-19) · Size: **M** (several small pieces) · Depends on: nothing · Any time

## Why

The Vite benchmark (`reports/metrics/vite.md`, backup branch) measured:

| Measure | Now | Target (04 §7) |
|---|---|---|
| `commit` p95, one writer | 316 ms | 150 ms |
| git processes per `commit` / `restore` | 7 / 13 | ≤ 4 / ≤ 7 |
| Cost added to every git spawn by a PATH shim | ~14 ms | ~0 |
| Wait with 8 writers on one project, p50 | 1,091 ms | ≤ 400 ms |
| Fork workspaces on disk vs unique content | 7.4× | lower where the filesystem allows |
| Loose objects left after the run; automatic maintenance runs | 1,455; 0 | under the repack threshold; ≥ 1 |

Each item below is independent and lands with a benchmark before and after.

## 42a. Call git directly

- Resolve the git binary **once per process**: `CLADE_GIT` if set, else the
  first `git` on `PATH`, then follow it to the real binary when it's a known
  shim (it runs `git --exec-path`, and if `<exec-path>/git` exists and
  reports the same version, use that).
- Cache the result and `git version` in `.store/cache/git.json`, keyed by the
  resolved path, its size and its mtime, so later processes skip both
  lookups. A mismatch re-resolves.
- The minimum-version check (≥ 2.45) uses the cache too.

## 42b. Fewer processes per command

- Batch lookups: one `rev-parse` with every name a command needs, or one
  long-running `cat-file --batch-check` per command, instead of one process
  per ref.
- Read refs once per command with `for-each-ref` and pass the values down.
- Don't re-run the git version check per command (42a).
- Record per-command spawn counts in a debug log (`CLADE_TRACE=1`) and assert
  them in a test, so regressions are caught.

## 42c. Many writers on one branch

Commits to one branch serialize on its lock (04 §2), and each holds it for
a full staging pass. Measure first, then pick:

- **Cheaper staging:** keep the index stat cache warm (`core.untrackedCache`,
  `index.version=4`, `feature.manyFiles`-style settings on the per-branch
  index) so a second staging pass is mostly `lstat`s.
- **Fair queueing:** replace poll-and-backoff (10→250 ms) with a ticket file
  per waiter, so waiters are served in order and nobody starves. Fixes the
  "slowest 5% wait 7–10 s" tail in the README.
- **Commit coalescing** (only if the two above aren't enough): a waiter that
  gets the lock and finds the workspace already committed by the previous
  holder returns `nothing to commit` immediately (already true). Merging
  several callers' messages into one commit is **not** planned: each commit
  must keep one actor.

## 42d. Copy-on-write workspaces

Hardlinks are unsafe: editing one workspace file would change the other.
Use **filesystem clones** instead when building fork and branch workspaces:
`clonefile(2)` on APFS, `ioctl(FICLONE)` (reflink) on Btrfs and XFS with
reflink, else a normal copy. Same content, no shared writes, much less disk.
`stats` reports which mode the store's filesystem supports.

## 42e. Automatic maintenance that actually runs

The benchmark ended with 1,455 loose objects and no automatic maintenance.
Check the trigger (02 `maintain`, "runs automatically"): count loose objects
cheaply after writes, use a threshold that a heavy session reaches (for
example 1,000 loose objects or 50 packs), and run geometric repack in the
background of the command that crosses it, never blocking that command's
result.

## Done when

The benchmark meets every target in the table on the reference machine,
and a spawn-count test guards 42b.
