# GitClade metrics: TodoMVC

TodoMVC is one todo-list app re-implemented in 45 JavaScript, TypeScript, and other-language framework examples (angular, react, vue, svelte, elm, and so on). The 45 example folders were each imported as a GitClade project (`apps/<id>`) into one fresh shared store.

- Apps measured: 45 found, 45 imported (0 failures)
- Machine: 8 CPUs; git 2.50.1 (Apple Git-155); `git` on PATH is `/usr/bin/git`
- Date: 2026-12-12 (harness started 00:02:51)
- Harness run time: 211.9 s

## Headline

| Metric | Value |
|---|---|
| Apps imported | 45 / 45 |
| Content dedup ratio (tracked / unique blob bytes) | 1.001 |
| Packed shared store vs 45 separate repos | 0.934 (3,385,867 vs 3,625,607 bytes; 6.6% smaller) |
| Fork cost in object store | 254 B mean (max 260 B); fork latency p50 326.7 ms |
| `commit_small_change` p50 / p95 | 264.6 ms / 328.4 ms (target p95 < 150 ms: not met, but see Performance) |
| `status` (clean, all projects) p50 | 126.9 ms |
| Safety probes passed / tried | 72 / 72 |
| Fidelity checks | import 45/45, fork 10/10, restore 20/20 |
| CAS race (8 writers, same `--expected-head`) | 1 success, 7 HEAD_MOVED, parent is expected HEAD: correct |
| Parallel scaling at N=32 | efficiency 0.14 (18.58 commits/s vs 4.14 at N=1) |
| Unexpected results | 0 |

## Safety

| Check | Tried | Passed | What it shows |
|---|---|---|---|
| `import_fidelity` | 45 | 45 | Every project reported clean `status` right after adoption |
| `fork_fidelity` | 10 | 10 | Every fork workspace is byte-identical to its source tree |
| `restore_fidelity` | 20 | 20 | `restore --rev HEAD~3` gave the exact old tree in both commit and workspace |
| `status_reports_dirty` | 10 | 10 | Uncommitted edits were reported |
| `restore_refused_on_dirty` | 10 | 10 | Restore without `--discard` refused (DIRTY_WORKSPACE); no file or ref changed |
| `delete_refused_wrong_confirm` | 10 | 10 | Delete refused with wrong `--confirm` (CONFIRMATION_REQUIRED); workspace untouched |
| `delete_refused_no_confirm` | 10 | 10 | Delete refused with no `--confirm`; workspace untouched |
| `stale_expected_head_refused` | 10 | 10 | Commit with old `--expected-head` failed with HEAD_MOVED (exit 3); nothing changed |
| `discarded_work_recoverable` | 10 | 10 | After `restore --discard`, the dropped uncommitted file was still readable from the store |
| `discard_restored_head` | 10 | 10 | After discard, workspace equals HEAD |
| `delete_keeps_uncommitted_work` | 2 | 2 | Soft delete kept the uncommitted file in the tombstone ref |

Uncommitted files planted per probe: 3 to 4 (38 in total across the 10 probes).

**No probe or fidelity check failed.**

- `fsck`: exit 0. One notice only: `HEAD points to an unborn branch (clade-unused)`, which is expected by design.
- Concurrency correctness:
  - `same_project_8_writers`: all 8 exit 0; 7 reported "nothing to commit" (expected, since one commit snapshots the whole workspace); `all_8_files_in_head` = true, so no lost update.
  - `same_project_cas_race`: exactly 1 success and 7 HEAD_MOVED (exit 3); `head_parent_is_expected` = true.
- `invocations.error_codes_seen` reconciles with the probes: HEAD_MOVED 17 (7 from the CAS race + 10 from the stale-head probe), DIRTY_WORKSPACE 10, CONFIRMATION_REQUIRED 20 (10 + 10).

## Storage

- **Content dedup 1.001.** 708 tracked file references map to 682 unique blobs (16.2 MiB tracked, 16.2 MiB unique). Only 26 references are duplicates, so the apps share almost no content. The TodoMVC examples are different frameworks, so this is expected.
- **Packed store 3.2 MiB vs 3.5 MiB for separate repos (0.934).** The shared store is 234.1 KiB (6.6%) smaller. Most of the compression (dedup plus compression ratio 5.032, i.e. 16.2 MiB tracked to 3.2 MiB packed) is already achieved per-repo; sharing adds little here.
- **Dedup plus compression 5.032.** Tracked bytes / packed store bytes after `maintain --full`: 17,036,421 / 3,385,867.
- **Fork store cost 254 B mean (max 260 B).** A fork adds almost nothing to the object store.
- **Workspace amplification 1.472.** All workspaces (including 10 forks) hold 23.9 MiB of tracked bytes vs 16.2 MiB unique. Forks are full on-disk copies, so the extra 7.6 MiB is the cost of forking.
- **Commit cost: 667x loose amplification.** 200 commits appended 20.6 KiB of content (21,053 B) but added 13.4 MiB (14,047,196 B) of loose store bytes, 68.6 KiB and 7.1 loose objects per commit. Repacking reclaims this (see Optimization).
- **Maintenance debt at end.** After the workload the store had 2,943 loose objects (`loose_bytes` 40,828,928; `objects_dir_bytes` 33,456,042, i.e. 31.9 MiB) vs 3,381,248 packed bytes (3.2 MiB). `auto_maintain_notes` = 0: automatic maintenance did not run because it triggers only above about 6,700 estimated loose objects, and the store had 2,943. That threshold counts objects, not bytes, so 31.9 MiB of loose data stayed below it.
- **Import and maintain snapshots.** After import: 982 loose objects, 0 packs. After `maintain` (default): 0 loose, 1 pack of 3,375,104 B (3.2 MiB). After `maintain --full`: 3,385,867 B total, 1 pack.
- **Trash:** 36 files, 960.8 KiB at the end (deleted refs are kept in the store, as designed).
- **Note on the JSON:** `loose_bytes` comes from `git count-objects` and counts disk blocks (each small loose file rounds up to 4 KiB), while `objects_dir_bytes` is the real file size. Use `objects_dir_bytes` when comparing sizes.

## Performance

### Latency (wall clock per `clade` process, ms)

| Command | n | p50 | p95 | max |
|---|---|---|---|---|
| create (adopt) | 45 | 446.3 | 659.6 | 1025.1 |
| status (clean, all projects) | 45 | 126.9 | 140.3 | 271.9 |
| status (clean, after history) | 60 | 135.7 | 148.2 | 159.0 |
| commit (small change) | 200 | 264.6 | 328.4 | 648.7 |
| fork | 10 | 326.7 | 369.1 | 386.0 |
| log | 60 | 107.8 | 120.5 | 129.6 |
| diff (workspace) | 60 | 185.5 | 228.9 | 326.4 |
| diff (commits) | 60 | 188.6 | 219.2 | 230.8 |
| ls (recursive) | 60 | 108.0 | 124.3 | 126.0 |
| info | 60 | 83.1 | 91.9 | 112.1 |
| list | 5 | 35.3 | 38.4 | 38.9 |
| restore | 20 | 372.2 | 404.5 | 426.7 |
| delete | 2 | 206.0 | 206.7 | 206.8 |
| maintain (default) | 1 | 2.361 s | n/a | n/a |
| maintain --full | 1 | 1.019 s | n/a | n/a |

**Commit target.** The spec target is commit p95 < 150 ms on a 300-file project with 5 changed files. No TodoMVC project has 300 files (max 57; p50 13), so this is not the spec workload. The measured commit p95 of 328.4 ms is 2.2x the 150 ms figure, and the comparison is not like-for-like. The status p95 values (140 to 148 ms) are close to the same figure but are a different command.

### Git subprocesses per command (mean)

| Command | Git spawns |
|---|---|
| list | 1 |
| info | 3 |
| log | 4 |
| status (clean) | 5.3 |
| commit (small) | 7 |
| diff (workspace) | 7 |
| fork | 12 |
| restore | 13 |

Most frequent git subcommands (counts as reported): rev-parse 33, write-tree 15, add 12, ls-files 12, diff-tree 12, cat-file 12, merge-base 12, commit-tree 9, update-ref 9, log 9, read-tree 6, for-each-ref 4. `ls`, `delete`, and `diff --commits` spawn counts are not reported.

### PATH git vs direct git binary

| Command | `/usr/bin/git` (PATH) p50 / p95 | Direct git p50 / p95 | Gap at p50 | Per spawn |
|---|---|---|---|---|
| status | 145.5 / 165.0 ms | 77.3 / 100.5 ms | 68.2 ms (88%) | about 12.9 ms (68.2 / 5.3) |
| commit | 266.4 / 309.9 ms | 185.6 / 250.1 ms | 80.8 ms (44%) | about 11.5 ms (80.8 / 7) |

The gap is per-spawn shim overhead on this Mac (Apple's xcrun shim). Each sample is n = 15.

### Concurrency

| Scenario | Commits | Wall (s) | Commits/s | Scaling efficiency | Latency p50 / p95 / max (ms) |
|---|---|---|---|---|---|
| Different projects, N=1 | 5 / 5 | 1.209 | 4.14 | 1.0 | 237.2 / 263.2 / 267.9 |
| Different projects, N=8 | 40 / 40 | 2.536 | 15.77 | 0.476 | 355.5 / 658.8 / 791.8 |
| Different projects, N=32 | 160 / 160 | 8.613 | 18.58 | 0.14 | 781.7 / 3812.0 / 7624.6 |
| Same project, 8 writers | 8 / 8 exit 0 | n/a | n/a | n/a | lock wait 1098.1 / 1881.2 / 1962.9 |

All commits succeeded (exit 0) in the different-project runs. The machine has 8 CPUs, and throughput nearly stops growing past 8 processes (15.77 to 18.58 commits/s from N=8 to N=32) while p95 latency goes from 659 ms to 3812 ms. The JSON does not identify the bottleneck.

## Import issues

None. `inventory.import_failures` is empty and `failed_apps` is empty: 45 of 45 apps imported. The largest tracked file is 2.8 MiB (2,898,343 B), under the 10 MiB per-file limit, so no FILE_TOO_LARGE. No SYMLINK_NOT_ALLOWED or other import error codes were reported.

Context: raw bytes on disk are 82.0 MiB, of which 65.7 MiB (68,936,073 B) is ignored or untracked (node_modules, dist, build, and similar). Tracked content is 16.2 MiB across 708 files (p50 13 files and 64.3 KiB per project; max 57 files and 4.4 MiB).

## Optimization opportunities

1. **Add a byte-based trigger for automatic maintenance.** Automatic maintenance exists but counts objects (about 6,700). Here 2,943 loose objects already took 31.9 MiB on disk, about 10x the 3.2 MiB packed size, because each commit writes whole new copies of the files it touches (68.6 KiB per commit for about 105 bytes appended). A loose-bytes threshold would catch stores with large files.
2. **Cut git spawns on commit.** A commit spawns 7 git processes; at about 11.5 ms shim overhead each (80.8 ms gap at p50), it accounts for roughly 81 of the 266 ms p50. Calling the real git binary directly brings commit p50 to 185.6 ms, still above the 150 ms target, so spawn reduction is also needed (e.g. fewer rev-parse and ls-files calls).
3. **Avoid the PATH shim for git.** Status spends about 68 ms of its 146 ms p50 in shim overhead across 5.3 spawns. Invoking the real git binary directly (as the direct-git runs did) removes most of the gap; correctness of that path is not tested in this JSON.
4. **Make forks cheaper on disk.** Forks cost 254 B in the store, but workspaces add 8.0 MB (25,052,528 vs 17,036,421 B, ratio 1.472). Copy-on-write clones (APFS clonefile) for fork workspaces would remove most of this.
5. **Do not sell cross-app dedup for this kind of repo.** Content dedup is 1.001 and the shared store is only 6.6% smaller than 45 separate repos (0.934). For apps that share little content, the storage case rests on compression, not dedup. The safety results (72/72) are the stronger case here.
6. **Investigate same-project and high-N throughput before tuning.** Same-project lock wait p50 is 1,098 ms for 8 writers, and different-project throughput stops scaling after N=8 (efficiency 0.14 at N=32). Add per-phase timing (see Not measured) to find the bottleneck first.

## Not measured

- Branches and merge (not implemented in the CLI yet).
- `stats` and `verify` (not implemented).
- Per-phase timing and index cache hit rate (need instrumentation).
- Crash recovery (needs fault injection).
- Not reported in the JSON: `ls`, `delete`, and `diff --commits` git spawn counts; why 13 `fork` invocations were made when 10 forks were timed and fidelity-checked (`invocations.by_command.fork` = 13); the cause of the high loose-to-packed ratio beyond the observed numbers.
