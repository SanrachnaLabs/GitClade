# GitClade metrics: vercel/examples

The repo is a collection of example apps. This run measured the 45 app folders under `solutions` (2 dirs) and `starter` as found in the scratchpad checkout. Each app was imported into one fresh shared store as `apps/<id>`, then a fixed seeded workload ran.

- Apps measured: 45 found, 45 imported (0 failures)
- Machine: 8 CPUs; git 2.50.1 (Apple Git-155); PATH git is `/usr/bin/git`
- Run date: 2026-12-12, started 00:06:23
- Harness run time: 222.7 s (elapsed_s)

## Headline

| Metric | Result | Notes |
|---|---|---|
| Apps imported | 45 / 45 | 0 import failures |
| Content dedup ratio | 1.08 | 14452459 tracked / 13385980 unique blob bytes |
| Dedup + compression ratio | 1.92 | tracked / packed store (7529222 bytes) |
| Store vs separate repos | 0.858 | 7.2 MiB shared vs 8.4 MiB separate |
| Fork cost (store bytes) | mean 257 B, max 268 B | 10 forks |
| Commit p50 / p95 | 251.9 ms / 308.4 ms | Spec target p95 < 150 ms: **missed** (see Performance) |
| Status p50 (clean, all projects) | 130.1 ms | n = 45 |
| Safety probes passed | 72 / 72 | sum over 8 probe types |
| Fidelity checks | import 45/45, fork 10/10, restore 20/20 | all exact |
| CAS race (same expected head, 8 writers) | 1 success, 7 HEAD_MOVED | parent is expected head: true |
| Parallel scaling at N=32 | efficiency 0.084 (10.74 commits/s) | N=1 baseline 4.0 commits/s |
| Unexpected results | 0 | of 1053 invocations |

## Safety

Probes (tried / passed):

| Check | Tried | Passed | What it shows |
|---|---|---|---|
| status_reports_dirty | 10 | 10 | Uncommitted edits are reported |
| restore_refused_on_dirty | 10 | 10 | Restore without `--discard` refused (DIRTY_WORKSPACE); no file or ref changed |
| delete_refused_wrong_confirm | 10 | 10 | Delete refused without exact `--confirm`; workspace untouched |
| delete_refused_no_confirm | 10 | 10 | Delete refused with no confirm; workspace untouched |
| stale_expected_head_refused | 10 | 10 | Commit with old `--expected-head` failed with HEAD_MOVED; nothing changed |
| discarded_work_recoverable | 10 | 10 | File dropped by `restore --discard` still readable from the store |
| discard_restored_head | 10 | 10 | After discard, workspace equals HEAD |
| delete_keeps_uncommitted_work | 2 | 2 | Soft delete kept the uncommitted file in the tombstone ref |
| **Total** | **72** | **72** | |

Uncommitted files planted per probe: 4 in each of the 10 probes.

Fidelity checks:

| Check | Tried | Exact | What it shows |
|---|---|---|---|
| import_fidelity | 45 | 45 | Status clean right after adopting each project |
| fork_fidelity | 10 | 10 | Fork workspace byte-identical to source tree |
| restore_fidelity | 20 | 20 | `restore --rev HEAD~3` gave the exact old tree in commit and workspace |

fsck: exit 0. The only notice is "HEAD points to an unborn branch (clade-unused)", which is by design. No errors.

Concurrency correctness:
- different_projects (N = 1, 8, 32): 5/5, 40/40, 160/160 commits OK, exit 0 for all.
- same_project_8_writers: all 8 exit 0; 7 reported "nothing to commit" (expected, since one commit snapshots the whole workspace); `all_8_files_in_head` true, so no lost update.
- same_project_cas_race: exactly 1 success (exit 0), 7 HEAD_MOVED (exit 3), `head_parent_is_expected` true. Correct.

No safety check failed.

## Storage

- Logical tracked bytes: 14452459 (13.8 MiB) across 1045 files; unique blob bytes 13385980 (12.8 MiB) across 855 unique blobs. Interpretation: identical files are shared, but only modestly (1.08x).
- Store after import (loose): objects dir 8654793 bytes (8.3 MiB), 1244 loose objects, `loose_bytes` 13123584. Loose bytes overstate small files because they count 4 KiB blocks.
- Store after `maintain` (default): 7566087 bytes (7.2 MiB), 1 pack of 7524352 bytes, 0 loose objects.
- Store after `maintain --full`: 7529222 bytes (7.2 MiB), 1 pack of 7523328 bytes. Interpretation: packing takes the store from loose debt to about the size of the unique content plus overhead.
- Shared store vs separate repos: 7529222 vs 8778701 bytes (ratio 0.858). Interpretation: the shared store is about 14% smaller than 45 separate repos, a modest saving because most apps have little duplicated content.
- Fork store cost: mean 257 bytes, max 268 bytes per fork. Interpretation: forks add almost nothing to the store; their cost is in workspace copies.
- Workspace amplification: 16478314 bytes in all workspaces (incl. 10 forks) vs 13385980 unique bytes, ratio 1.231. Interpretation: forks are full on-disk copies, so disk use grows with workspaces.
- Commit cost: 200 commits appended 20128 bytes total (about 100 bytes per commit). Store bytes added while loose: 3115167 (3.0 MiB), or 15576 bytes per commit, with 1355 loose objects added. Interpretation: while loose, each small commit costs about 150x its appended bytes; repack recovers this.
- Trash: 427228 bytes in 34 files after the probes (417.2 KiB), from soft-delete tombstones (2 deleted refs).
- Final state: 523 commits, 58 refs (56 project, 2 deleted), 3 reftable tables, store 12629690 bytes with 2796 loose objects and 1 pack.
- Ignored or untracked bytes: 718 (raw 14453177 vs tracked 14452459).

## Performance

Latency per clade command (wall clock per process, ms; n in brackets):

| Command | p50 | p95 | max | n |
|---|---|---|---|---|
| create (adopt) | 416.4 | 1003.3 | 1679.1 | 45 |
| status (clean, all projects) | 130.1 | 144.7 | 159.1 | 45 |
| status (clean, after history) | 135.8 | 160.4 | 342.7 | 60 |
| commit (small change) | 251.9 | 308.4 | 481.4 | 200 |
| fork | 366.6 | 381.7 | 382.6 | 10 |
| restore | 402.6 | 692.3 | 881.9 | 20 |
| delete | 238.7 | 253.3 | 254.9 | 2 |
| log | 107.7 | 129.4 | 267.4 | 60 |
| diff (workspace) | 186.0 | 214.5 | 751.4 | 60 |
| diff (commits) | 191.4 | 209.3 | 240.0 | 60 |
| ls (recursive) | 107.7 | 118.3 | 138.7 | 60 |
| info | 83.1 | 106.1 | 493.5 | 60 |
| list | 41.2 | 47.1 | 48.3 | 5 |

Maintenance: `maintain` default 3.144 s; `maintain --full` 1.772 s (one run each, so the order is not a stable comparison).

Spec target: commit p95 < 150 ms on a 300-file project with 5 changed files. Measured commit p95 is 308.4 ms, which misses the target. This repo's largest project has 124 files (p50 17), so the measured project shape does not match the spec project, and the result is not a direct pass or fail.

Git subprocesses (mean per command): status 5.3, commit 7, log 4, diff 7, info 3, restore 13, fork 12, list 1. Most frequent subcommands across the run: rev-parse 33, write-tree 15, add 12, ls-files 12, diff-tree 12, cat-file 12, merge-base 12, commit-tree 9, update-ref 9, log 9.

PATH git vs direct git (15 runs each, p50):

| Command | PATH (`/usr/bin/git`) | Direct git | Gap |
|---|---|---|---|
| status | 137.2 ms | 62.0 ms | 75.2 ms (2.2x) |
| commit | 268.4 ms | 139.0 ms | 129.4 ms (1.9x) |

Derived: the gap is about 14 ms per spawn for status (75.2 / 5.3) and about 18 ms per spawn for commit (129.4 / 7). This is an estimate from the means above, not a direct measurement.

Concurrency throughput (different projects, 5 commits each per process):

| N | Commits OK | Wall (s) | Commits/s | Commit p50 / p95 (ms) | Scaling efficiency |
|---|---|---|---|---|---|
| 1 | 5 | 1.251 | 4.00 | 245.0 / 262.2 | 1.000 |
| 8 | 40 | 4.405 | 9.08 | 811.4 / 1045.7 | 0.284 |
| 32 | 160 | 14.898 | 10.74 | 3081.3 / 4598.0 | 0.084 |

Same project, 8 concurrent writers: lock wait p50 1098.0 ms, p95 1902.3 ms, max 1978.9 ms.

## Import issues

None. `import_failures` is empty, `failed_apps` is empty, and all 45 apps imported. Largest tracked file is 869976 bytes (849.6 KiB), well under the 10 MiB per-file limit. Import errors such as symlinks or oversized files were not hit in this repo, so no symlink-handling evidence comes from this run.

## Optimization opportunities

- Commit spawns 7 git processes; on PATH the commit p50 is 268.4 ms against 139.0 ms direct, a 129.4 ms gap (about 18 ms per spawn, derived). Calling the real git binary, or cutting the 33 rev-parse spawns, should bring commit p50 near the direct figure, which is inside the 150 ms target in this measurement only if the spec project shape is similar.
- Restore spawns 13 git processes and has the highest p95 of the write paths (692.3 ms, max 881.9 ms). It is the next target after commit.
- Concurrency throughput plateaus near 10 commits/s: efficiency is 0.284 at N=8 and 0.084 at N=32, with p50 latency rising from 245 ms to 3081 ms. The JSON does not isolate the cause. The same-project lock wait does not apply here, since each worker commits to its own project. With 8 CPUs, efficiency at N=32 cannot exceed 0.25, so the N=8 figure (0.284) is the meaningful one. Likely candidates are CPU saturation from git spawns and the shared reftable lock taken on every ref update; this needs instrumentation.
- Loose objects are the storage cost during writes: each small commit adds about 15.2 KiB while loose (15576 bytes) for about 100 appended bytes. Maintenance clears this, but the final store still holds 2796 loose objects (15.4 MB loose bytes). Consider a lower auto-maintain threshold or per-commit packing for small commits.
- Forks copy full workspaces (amplification 1.231) and take p50 366.6 ms with 12 git spawns. Hardlinks or sparse workspaces would cut both the disk and the spawn count.
- Soft-deleted tombstones keep 427228 bytes (34 files) after only 2 deletes. A tombstone GC policy would reclaim this.

## Not measured

- Branches and merge (not implemented in the CLI yet).
- `stats` and `verify` (not implemented).
- Per-phase timing and index cache hit rate (needs instrumentation).
- Crash recovery (needs fault injection).
