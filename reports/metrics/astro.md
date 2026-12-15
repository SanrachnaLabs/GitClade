# GitClade metrics: Astro

Astro is a website build tool (the repo README describes it as "powerful developer experience meets lightweight output"). The measured apps are the 25 example projects in `examples/` (advanced-routing, basics, blog, portfolio, ssr, with-tailwindcss, and others). Measured on an 8-CPU Mac (Darwin 25.6.0) with Apple Git 2.50.1 at `/usr/bin/git`. Harness run started 2026-12-12 00:00:07, elapsed 164.3 s. The harness was run once; its results are reported here as-is.

## Headline

| Metric | Result |
|---|---|
| Apps imported | 25 of 25 (0 failures) |
| Content dedup ratio | 1.01 (3.9 MiB tracked, 3.8 MiB unique content) |
| Shared store vs 25 separate repos | 0.974 (3.5 MiB vs 3.6 MiB) |
| Fork cost | +255 B mean store growth per fork (max 262 B); fork p50 337.9 ms |
| Commit p50 / p95 | 247.7 ms / 280.8 ms. Target p95 < 150 ms is **not met**, but the target is defined for a 300-file project and these projects have a median of 13 files (max 60) |
| Status p50 (clean) | 128.3 ms (all 25 projects); 130.8 ms after history |
| Safety probes passed | **72 of 72** (8 probe types) |
| Fidelity checks | Import 25/25 clean; fork 10/10 byte-exact; restore 20/20 exact |
| CAS race (8 commits, same expected HEAD) | 1 success, 7 `HEAD_MOVED`, parent is expected HEAD: correct |
| Parallel scaling at N=8 (different projects) | 0.623 efficiency; 20.22 commits/s vs 4.06 at N=1 |
| Unexpected results | 0 of 853 invocations |

## Safety

| Check | Tried | Passed | What it shows |
|---|---|---|---|
| Import fidelity (status clean after adopt) | 25 | 25 | Every imported app reports clean immediately after adoption |
| Fork fidelity (workspace byte-identical to source) | 10 | 10 | All forks are byte-exact copies |
| Restore fidelity (`restore --rev HEAD~3`) | 20 | 20 | Exact old tree, both in the new commit and in workspace files |
| `status_reports_dirty` | 10 | 10 | Uncommitted edits are reported |
| `restore_refused_on_dirty` | 10 | 10 | Restore without `--discard` refused (DIRTY_WORKSPACE); no file or ref changed |
| `delete_refused_wrong_confirm` | 10 | 10 | Delete refused with a wrong `--confirm`; workspace untouched |
| `delete_refused_no_confirm` | 10 | 10 | Delete refused without `--confirm` |
| `stale_expected_head_refused` | 10 | 10 | Commit with old `--expected-head` failed with HEAD_MOVED (exit 3); nothing changed |
| `discarded_work_recoverable` | 10 | 10 | File dropped by `restore --discard` is still readable from the store |
| `discard_restored_head` | 10 | 10 | After discard, workspace equals HEAD |
| `delete_keeps_uncommitted_work` | 2 | 2 | Soft delete kept the uncommitted file in the tombstone ref |
| **Total probes** | **72** | **72** | |

Uncommitted files planted per probe: 4, 4, 4, 4, 4, 4, 4, 4, 3, 4 (39 total).

**fsck:** exit 0. The only notice is `HEAD points to an unborn branch (clade-unused)`, which is expected by design.

**Concurrency correctness:**
- Same project, 8 writers: all 8 exited 0; 7 reported "nothing to commit" (expected, since one commit snapshots the whole workspace); `all_8_files_in_head` is true, so no update was lost.
- CAS race: exactly 1 success and 7 HEAD_MOVED (exit 3), with `head_parent_is_expected` true. Correct.

No safety check failed.

## Storage

| Measure | Value | Interpretation |
|---|---|---|
| Logical tracked bytes | 4,057,739 B (3.9 MiB), 437 files | Total tracked content across 25 apps |
| Unique blob bytes | 4,017,735 B (3.8 MiB), 311 unique blobs | 126 blob refs are duplicates, saving only 40,004 B (39.1 KiB) |
| `content_dedup_ratio` | 1.01 | Apps share almost no file content, so deduplication is not a storage win here |
| Packed store after `maintain --full` | 3,712,079 B (3.5 MiB) | Pack is 3,709,952 B; the rest is store overhead |
| `dedup_plus_compression_ratio` | 1.093 | Modest gain; compression of unique content is about 8% (pack vs unique bytes) |
| `store_vs_separate_ratio` | 0.974 (3.5 MiB vs 3.6 MiB separate) | Shared store is only 2.6% smaller than separate repos; the benefit here is organizational, not storage |
| Maintenance: default vs full | 3,726,923 B vs 3,712,079 B | `--full` saves 14,844 B (14.5 KiB) |
| Fork store growth | mean 255 B, max 262 B (n=10) | Forks add almost nothing to the object store |
| Workspace amplification | 4,399,446 B (4.2 MiB) across all workspaces incl. 10 forks; ratio 1.095 | Forks are full on-disk copies, so workspace size scales with fork count |
| Commit cost (200 commits) | 21,423 B (20.9 KiB) appended; 467,209 B (456.3 KiB) added to the store while loose; 2,336 B (2.3 KiB) per commit; 1,464 loose objects (7.3 per commit) | Each commit writes new tree objects for the whole project, so store growth is about 21.8x the appended bytes |
| Size distribution | p50 5,419 B (5.3 KiB), max project 1,636,308 B (1.6 MiB); largest file 498,339 B (486.6 KiB) | Largest file is far below the 10 MiB per-file limit |

**Loose-object accounting caveat:** `loose_bytes` in the store snapshots (5,468,160 and 8,368,128) are exact multiples of 4096, which suggests block-allocated sizes. `objects_dir_bytes` is smaller than loose plus pack bytes in the final snapshot (4,353,815 vs 8,368,128 + 3,709,952). The two figures are not directly additive, so loose sizes are reported as the JSON gives them. The harness should be checked to see which measure each field uses.

**Store snapshots:**
- After import: 483 loose objects (5.2 MiB loose), no pack.
- After `maintain`: 0 loose, 1 pack (3.5 MiB).
- Final (after the full workload): 2,043 loose objects (8.0 MiB as reported), 1 pack (3.5 MiB), trash 514,779 B (502.7 KiB) in 25 files. Maintenance debt accumulates during the workload. `auto_maintain_notes` is 0, so automatic maintenance never ran.

## Performance

### Latency (wall clock per `clade` process)

| Command | n | p50 (ms) | p95 (ms) | max (ms) |
|---|---|---|---|---|
| create (adopt) | 25 | 345.9 | 534.8 | 716.1 |
| status (clean, all projects) | 25 | 128.3 | 149.4 | 150.7 |
| status (clean, after history) | 60 | 130.8 | 139.1 | 151.9 |
| commit (small change) | 200 | 247.7 | 280.8 | 335.9 |
| fork | 10 | 337.9 | 493.5 | 567.7 |
| restore | 20 | 365.0 | 413.7 | 427.0 |
| log | 60 | 104.5 | 115.6 | 130.0 |
| diff (workspace) | 60 | 180.1 | 194.8 | 216.6 |
| diff (commits) | 60 | 182.8 | 192.5 | 205.2 |
| ls (recursive) | 60 | 104.9 | 113.3 | 132.1 |
| info | 60 | 80.5 | 93.2 | 99.3 |
| list | 5 | 36.3 | 36.8 | 36.9 |
| delete | 2 | 198.2 | 206.0 | 206.8 |
| maintain (default) | 1 | 844 (0.844 s) | not measured | not measured |
| maintain (full) | 1 | 396 (0.396 s) | not measured | not measured |

The full maintain run was faster than the default run, which ran first, so it may have benefited from the store state the default run left behind. Commit p95 (280.8 ms) is above the 150 ms target, but the target applies to a 300-file project and this run did not measure one.

### Git subprocesses per command (mean)

| Command | Git processes |
|---|---|
| list | 1 |
| info | 3 |
| log | 4 |
| status (clean) | 5.3 |
| commit (small) | 7 |
| diff (workspace) | 7 |
| fork | 12 |
| restore | 13 |

Not in the JSON: `ls`, `diff` (commits), `delete`, `create`, `maintain`. Most frequent subcommands across the run: rev-parse 33, write-tree 15, add 12, ls-files 12, diff-tree 12, cat-file 12, merge-base 12, commit-tree 9, update-ref 9, log 9, read-tree 6, for-each-ref 4.

### PATH git vs direct git (n=15 each)

| Command | PATH git p50 / p95 (ms) | Direct git p50 / p95 (ms) | Gap at p50 (ms) |
|---|---|---|---|
| status | 133.3 / 164.6 | 59.3 / 76.8 | 74.0 |
| commit | 238.3 / 252.6 | 129.6 / 150.7 | 108.7 |

Derived estimate of shim overhead per spawn (gap divided by mean spawns): about 14.0 ms per process for status (74.0 / 5.3) and 15.5 ms for commit (108.7 / 7).

### Concurrency

| Scenario | Commits | Wall (s) | Commits/s | p50 / p95 / max (ms) | Scaling efficiency |
|---|---|---|---|---|---|
| Different projects, N=1 | 5 | 1.23 | 4.06 | 249.1 / 249.7 / 249.7 | 1.0 |
| Different projects, N=8 | 40 | 1.979 | 20.22 | 334.0 / 555.4 / 613.5 | 0.623 |
| Same project, 8 writers | 8 (all exit 0) | not measured | not measured | lock wait 1101.3 / 1884.9 / 1972.5 | n/a |

N=2 and N=4 are not in the JSON and are not measured. The machine has 8 CPUs, so efficiency at N=8 is well below linear.

## Import issues

None. All 25 apps imported. `import_failures` is empty and `failed_apps` is empty. Implication: none of these example projects contains symlinks, files over 10 MiB, or more than 20,000 files, so the rejection paths were not exercised. `raw_bytes_on_disk` equals `tracked_bytes` and `ignored_or_untracked_bytes` is 0, so the ignore rules (node_modules, dist, .env and similar) were not exercised either. Real Astro checkouts with installed dependencies would test these paths.

## Optimization opportunities

- **Git shim overhead is the largest latency cost.** Using the Apple `/usr/bin/git` shim instead of the real binary adds 74.0 ms to status p50 (133.3 vs 59.3) and 108.7 ms to commit p50 (238.3 vs 129.6). Resolving the real git binary would bring status close to 60 ms and commit close to 130 ms.
- **Commit spawns 7 git processes and misses the p95 target.** At roughly 15 ms per spawn (derived), the spawns alone account for about 108 ms of commit p50. Batching `write-tree`, `commit-tree`, and `update-ref` into fewer calls would address most of the gap to the 150 ms target.
- **Fork and restore are spawn-bound, not storage-bound.** Fork takes 12 spawns (p50 337.9 ms) but adds only 255 B to the store. Restore takes 13 spawns (p50 365.0 ms). Reducing spawns here matters more than storage work.
- **The shared store gives little storage gain on these examples.** Dedup is 1.01 and the shared store is 0.974 of separate repos. The value here is safety and organization, not disk space. Storage benefits should be re-measured on larger monorepos before being claimed.
- **Loose-object debt builds up without automatic maintenance.** The final store has 2,043 loose objects and `auto_maintain_notes` is 0. Running maintenance automatically after N commits or a size threshold would keep loose objects in check; the commit cost is 2.3 KiB of loose store growth per commit.
- **Same-project writes serialize.** Eight writers to one project wait a median 1.1 s for the lock (p95 1.9 s). Different-project scaling is 0.623 at N=8. Both suggest contention on a shared lock; this is inferred from the timings and not instrumented.

## Not measured

- Branches and merge (not implemented in the CLI yet).
- `stats` and `verify` (not implemented).
- Per-phase timing and index cache hit rate (needs instrumentation).
- Crash recovery (needs fault injection).
- Concurrency at N=2 and N=4.
- Commit latency on a 300-file project (the 150 ms target basis).
- `ls`, `diff` (commits), `delete`, and `create` git subprocess counts.
- Real-world import failures (symlinks, oversize files, ignored build output).
