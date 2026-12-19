# GitClade metrics: nextjs

Repo: Next.js, the `examples/` folder of the Next.js monorepo (202 self-contained example apps). Apps measured: 202 (all imported as `apps/<id>`). Machine: 8 CPUs, git 2.50.1 (Apple Git-155) on PATH at `/usr/bin/git`. Harness started 2026-12-12 02:03:25; harness run time 391.6 s (about 6.5 min). Harness and `clade` were run once; these numbers are not re-run.

## Headline

| Metric | Result |
|---|---|
| Apps imported | 202 of 202 (0 failures) |
| Content dedup ratio (tracked / unique blob bytes) | 1.166 |
| Store vs separate git repos (packed) | 0.883 (13.0 MiB vs 14.7 MiB) |
| Fork cost | p50 365.4 ms; 257 bytes mean added to store per fork |
| Commit small change | p50 251.8 ms, p95 323.8 ms (target p95 < 150 ms: not met) |
| Status (clean, all projects) | p50 137.3 ms, p95 238.8 ms |
| Safety probes passed / tried | 72 / 72 |
| Fidelity checks | import 202/202, fork 10/10, restore 20/20 |
| CAS race (8 writers, same expected head) | 1 success, 7 HEAD_MOVED, parent is expected head: true |
| Parallel scaling at max N (32 processes) | efficiency 0.094; 10.57 commits/s |
| Unexpected results | 0 |

## Safety

| Check | Tried | Passed | What it shows |
|---|---|---|---|
| status_reports_dirty | 10 | 10 | Uncommitted edits are reported by `status`. |
| restore_refused_on_dirty | 10 | 10 | `restore` without `--discard` refused (DIRTY_WORKSPACE); no file or ref changed. |
| delete_refused_wrong_confirm | 10 | 10 | Delete with a wrong `--confirm` refused; workspace untouched. |
| delete_refused_no_confirm | 10 | 10 | Delete without `--confirm` refused; workspace untouched. |
| stale_expected_head_refused | 10 | 10 | Commit with an old `--expected-head` failed with HEAD_MOVED (exit 3); nothing changed. |
| discarded_work_recoverable | 10 | 10 | After `restore --discard`, the dropped uncommitted file is still readable from the store. |
| discard_restored_head | 10 | 10 | After discard, workspace equals HEAD. |
| delete_keeps_uncommitted_work | 2 | 2 | Soft delete kept the uncommitted file in the tombstone ref. |
| **Total probes** | **72** | **72** | No failures. 40 dirty files planted in total (4 per probe). |

Fidelity checks:

| Check | Tried | Passed | What it shows |
|---|---|---|---|
| import_fidelity | 202 | 202 | Every project's `status` was clean right after adopting. |
| fork_fidelity | 10 | 10 | Every fork is byte-identical to its source tree. |
| restore_fidelity | 20 | 20 | `restore --rev HEAD~3` produced the exact old tree, in both the commit and the workspace. |

fsck: exit 0. The only notice is "HEAD points to an unborn branch (clade-unused)", which is by design and not an error.

Concurrency correctness:
- different_projects (N = 1, 8, 32): 5, 40 and 160 commits, all exit 0, 0 lost.
- same_project_8_writers: all 8 exit 0; 7 reported "nothing to commit", which is correct because the first commit snapshots the whole workspace. `all_8_files_in_head` = true, so no lost update.
- same_project_cas_race: exactly 1 success (exit 0), 7 HEAD_MOVED (exit 3), `head_parent_is_expected` = true. Correct.

No failures to call out.

## Storage

| Metric | Value | Interpretation |
|---|---|---|
| logical tracked bytes | 21085864 (20.1 MiB) across 3720 files | Total tracked content. |
| unique blob bytes | 18089201 (17.3 MiB) in 2821 unique blobs | 899 blob refs are duplicates shared across apps. |
| content_dedup_ratio | 1.166 | Modest sharing: example apps share few identical files. |
| packed store after `maintain --full` | 13630054 (13.0 MiB) | Packing adds compression on top of dedup. |
| dedup_plus_compression_ratio | 1.547 | Compression, not dedup, gives most of the saving. |
| separate repos (same settings) | 15435162 (14.7 MiB) | Baseline for comparison. |
| store_vs_separate_ratio | 0.883 | Shared store is about 1.7 MiB (11.7%) smaller than separate repos, not 4x. Small apps have little per-repo overhead to share. |
| objects dir: after import | 13947565 bytes, 4240 loose objects | Maintenance debt before packing. |
| objects dir: after `maintain` / `--full` | 13682389 / 13630054 bytes | Packing reclaims most of the loose debt. |
| fork store bytes added | mean 257, max 270 (n = 10) | Forks cost almost nothing in the store. |
| workspace amplification | 1.216 (21999251 bytes of workspaces) | Workspaces (including the 10 forks) are full on-disk copies. |
| commit cost (loose, before repack) | 2182 bytes per commit (436488 bytes over 200 commits; 1454 loose objects) | About 7.3 loose objects per commit; 112 bytes of appended text per commit on average (22459 bytes over 200). |
| per-project size | p50 21360.5 bytes (20.9 KiB), max 3496690 bytes (3.3 MiB) | Most apps are tiny: median 12 files. |

Final store state (after the whole workload): objects dir 14541711 bytes (13.9 MiB) with 2976 loose objects, 1 pack, 88182 bytes (60 files) in trash, 215 refs (213 project, 2 deleted), 680 commits total, 4 reftable tables. The 911657 bytes (0.9 MiB) gap between the final objects dir and the post-`maintain --full` size is loose-object debt. Auto-maintenance did not run (`auto_maintain_notes` = 0), which is expected below about 6,700 loose objects.

Note: `loose_bytes` values (for example 29650944 after import) count 4 KiB disk blocks, so they overstate real bytes. Use `objects_dir_bytes` for real size.

## Performance

Latency per whole `clade` process, wall-clock ms. Samples per command are shown.

| Command | n | p50 | p95 | max |
|---|---|---|---|---|
| create (adopt) | 202 | 404.8 | 670.1 | 1729.9 |
| status (clean, all projects) | 202 | 137.3 | 238.8 | 409.9 |
| status (clean, after history) | 60 | 162.5 | 533.6 | 2020.6 |
| fork | 10 | 365.4 | 450.6 | 492.0 |
| commit (small change) | 200 | 251.8 | 323.8 | 525.0 |
| log | 60 | 135.1 | 381.1 | 519.4 |
| diff (workspace) | 60 | 213.4 | 639.3 | 2453.6 |
| diff (commits) | 60 | 212.8 | 595.4 | 750.5 |
| ls (recursive) | 60 | 125.0 | 345.1 | 480.1 |
| info | 60 | 95.8 | 237.7 | 347.2 |
| list | 5 | 53.3 | 56.4 | 56.8 |
| restore | 20 | 408.0 | 531.0 | 533.1 |
| delete | 2 | 205.3 | 223.3 | 225.3 |

Maintenance: `maintain` (default) 7.201 s; `maintain --full` 2.965 s.

Commit target: the spec target is p95 < 150 ms on a 300-file project with 5 changed files. The `commit_small_change` samples cover all apps (median 12 files) and the JSON does not record each sample's file count, so this is not a like-for-like test of the target. Measured p95 is 323.8 ms, above the target.

Git subprocesses per command (mean): status 5.3, commit 7, log 4, diff 7, info 3, restore 13, fork 12, list 1. Most frequent git subcommands across the run: rev-parse 33, write-tree 15, add 12, ls-files 12, diff-tree 12, cat-file 12, merge-base 12, commit-tree 9, update-ref 9, log 9, read-tree 6, for-each-ref 4.

PATH git vs direct git (n = 15 each):

| Operation | PATH (`/usr/bin/git`) p50 / p95 | Direct git p50 / p95 | Gap at p50 |
|---|---|---|---|
| status | 143.2 / 172.2 ms | 77.9 / 103.8 ms | 65.3 ms over 5.3 spawns (about 12 ms per spawn, derived) |
| commit | 245.7 / 319.3 ms | 151.1 / 197.6 ms | 94.6 ms over 7 spawns (about 13.5 ms per spawn, derived) |

Concurrency throughput (8 CPUs):

| Scenario | Commits | Wall (s) | Commits/s | Latency p50 / p95 | Scaling efficiency |
|---|---|---|---|---|---|
| different projects, N = 1 | 5 | 1.426 | 3.51 | 247.3 / 340.3 ms | 1.0 |
| different projects, N = 8 | 40 | 4.114 | 9.72 | 794.6 / 924.0 ms | 0.346 |
| different projects, N = 32 | 160 | 15.132 | 10.57 | 2783.1 / 4094.5 ms | 0.094 |
| same project, 8 writers | 1 real commit (7 "nothing to commit") | n/a | n/a | lock wait 1101.0 / 1892.7 ms | n/a |

Throughput levels off near 10 commits/s from N = 8 onward, so adding processes beyond 8 does not help. No N = 2 or N = 4 points were measured.

## Import issues

None. `import_failures` is empty and `failed_apps` is empty: all 202 apps imported. The largest tracked file is 1616108 bytes (1.5 MiB), under the 10 MiB per-file limit. The JSON has no stderr, symlink, or size-limit detail to report beyond this. Implication: none of the Next.js examples hit the symlink or file-size limits in this sample. Real monorepos with symlinks or large assets may still hit them.

## Optimization opportunities

- Resolve the real git binary at startup instead of the PATH shim. Commit p50 is 245.7 ms on PATH vs 151.1 ms direct, a 94.6 ms gap over 7 spawns (about 13.5 ms each, derived). Status shows the same pattern (about 12 ms per spawn, derived). This is the cheapest latency win available.
- Cut git spawns on commit and restore. Commit spawns 7 processes and restore spawns 13 (restore p50 408.0 ms). `rev-parse` (33 calls) and `write-tree` (15) are the most frequent subcommands; batching or caching them would reduce spawn count and cut the roughly 13 ms per spawn cost.
- Close the commit p95 gap. Measured commit p95 is 323.8 ms vs the 150 ms target. Spawn reduction above is the main lever. Record file count per sample so the 300-file target can be checked directly.
- Find the shared bottleneck behind the throughput plateau. Commits/s rises from 3.51 (N = 1) to 9.72 (N = 8) and then stays near 10.57 at N = 32, with efficiency 0.094. (With 8 CPUs, efficiency at N = 32 cannot exceed 0.25, so N = 8 at 0.346 is the meaningful figure; the same-project lock wait does not apply, since each worker commits to its own project.) The data suggests a shared serialization point (store lock or reftable writes), but this is not confirmed by the JSON; it needs profiling.
- Schedule `maintain` after bulk work. The final store carries 2976 loose objects, about 0.9 MiB (911657 bytes) above the post-`maintain --full` size. Reclaiming it is cheap (`maintain --full` took 2.965 s here).

## Not measured

- Branches and merge (not implemented in the CLI yet).
- `stats` and `verify` (not implemented).
- Per-phase timing and index cache hit rate (needs instrumentation).
- Crash recovery (needs fault injection).
- Commit latency on a 300-file project (sample file counts not recorded).
- Concurrency at N = 2 and N = 4.
