# GitClade metrics: vite

Vite's `create-vite` package: the scaffolder behind `npm create vite`, with 16 `template-*` folders (vanilla, react, vue, svelte, solid, qwik, lit, preact, each with a TS variant). Source: `packages/create-vite` in the Vite monorepo.

- Apps measured: 16 template folders, imported as `apps/<id>` into one fresh shared store.
- Machine: 8 CPUs. Git: `git version 2.50.1 (Apple Git-155)`, on PATH at `/usr/bin/git`.
- Run started 2026-12-11 23:54:48 (local). Harness wall time 143.3 s.

## Headline

| Metric | Result |
|---|---|
| Apps imported | 16 of 16 (0 failures) |
| Content dedup ratio (tracked / unique blob bytes) | 4.568 (786458 / 172159 B) |
| Store vs separate repos (packed) | 0.151: 62599 B vs 413336 B, about 6.6x smaller |
| Fork cost (store bytes added per fork) | mean 256 B, max 259 B; fork p50 412.5 ms |
| Commit p50 / p95 (small change) | 248.7 ms / 316.3 ms. **Target p95 < 150 ms: missed** (see note) |
| Status p50 (clean, all projects) | 138.5 ms (p95 157.9 ms) |
| Safety probes passed / tried | 72 / 72 |
| Fidelity checks | import 16/16 clean; fork 10/10 byte-exact; restore 16/16 exact |
| CAS race (8 commits, same `--expected-head`) | 1 success, 7 HEAD_MOVED, head parent is expected: correct |
| Parallel scaling at N=8 | 0.643 (19.96 commits/s vs 3.88 at N=1) |
| Unexpected results | 0 |

Note on the commit target: the spec target is for a 300-file project with 5 changed files. These templates have 15 files at p50 (max 19), so the workload is not the spec workload. Even so, the measured p95 is above 150 ms.

## Safety

| Check | Tried | Passed | What it shows |
|---|---|---|---|
| import_fidelity | 16 | 16 | Status clean right after adopting each template |
| fork_fidelity | 10 | 10 | Forks are byte-identical to their source tree |
| restore_fidelity | 16 | 16 | `restore --rev HEAD~3` gave the exact old tree, in the commit and in the workspace |
| status_reports_dirty | 10 | 10 | Uncommitted edits (4 files per probe) are reported |
| restore_refused_on_dirty | 10 | 10 | Restore without `--discard` refused with DIRTY_WORKSPACE; no file or ref changed |
| delete_refused_wrong_confirm | 10 | 10 | Delete refused with CONFIRMATION_REQUIRED; workspace untouched |
| delete_refused_no_confirm | 10 | 10 | Delete refused with no confirm; workspace untouched |
| stale_expected_head_refused | 10 | 10 | Commit with old `--expected-head` failed with HEAD_MOVED (exit 3); nothing changed |
| discarded_work_recoverable | 10 | 10 | File dropped by `restore --discard` is still readable from the store |
| discard_restored_head | 10 | 10 | After discard, workspace equals HEAD |
| delete_keeps_uncommitted_work | 2 | 2 | Soft delete kept the uncommitted file in the tombstone ref |
| **Total probes** | **72** | **72** | |

**fsck:** exit 0. Only line is `notice: HEAD points to an unborn branch (clade-unused)`, which is by design.

**Concurrency correctness:**
- Different projects, N=8: 40 of 40 commits succeeded, exit 0 each.
- Same project, 8 writers: 8 of 8 exited 0; 7 reported "nothing to commit" (correct, since one commit snapshots the whole workspace); `all_8_files_in_head` true, so no lost update.
- CAS race: exactly 1 success, 7 HEAD_MOVED (exit 3), `head_parent_is_expected` true.

No failures in any safety check.

## Storage

- **Content dedup, 4.568.** Tracked bytes are 768.0 KiB, but unique content is 168.1 KiB across 116 unique blobs for 237 references. Identical template files are stored once.
- **Dedup plus compression, 12.563.** Tracked 768.0 KiB packs to 61.1 KiB after `maintain --full`.
- **Store vs separate repos, 0.151.** The shared packed store is 61.1 KiB; 16 separate repos repacked the same way total 403.6 KiB.
- **Fork store cost, 256 B mean.** A fork adds almost nothing to the store because objects are shared. Its cost is the workspace copy (see next line).
- **Workspace amplification, 7.379.** All workspaces including 10 forks hold 1240.6 KiB on disk for 168.1 KiB of unique content, because forks are full copies.
- **Commit cost, 2765 B per commit while loose.** 160 commits added 432.0 KiB of loose objects (941 objects) for 16.8 KiB of appended text. Repacking reclaims this.
- **Store snapshots:**
  - After import: 181 loose objects, 736.0 KiB loose, no packs.
  - After `maintain` (default): 0 loose, one 58.0 KiB pack (59392 B).
  - After `maintain --full`: one 60.0 KiB pack (61440 B); the objects dir is 61.1 KiB.

## Performance

### Latency (wall clock per `clade` process, ms)

| Command | n | p50 | p95 | max |
|---|---|---|---|---|
| create (adopt) | 16 | 395.3 | 584.9 | 615.9 |
| status (clean, all projects) | 16 | 138.5 | 157.9 | 176.6 |
| status (clean, after history) | 48 | 134.2 | 163.2 | 555.7 |
| fork | 10 | 412.5 | 497.1 | 529.5 |
| commit (small change) | 160 | 248.7 | 316.3 | 479.9 |
| log | 48 | 107.9 | 148.8 | 190.6 |
| diff (workspace) | 48 | 187.3 | 241.4 | 337.3 |
| diff (commits) | 48 | 190.5 | 262.8 | 290.4 |
| ls (recursive) | 48 | 108.8 | 141.5 | 177.5 |
| info | 48 | 83.2 | 114.7 | 159.6 |
| list | 5 | 34.8 | 37.0 | 37.5 |
| restore | 16 | 362.3 | 501.5 | 672.6 |
| delete | 2 | 203.7 | 210.3 | 211.0 |

Maintenance (single values, no per-run samples): `maintain` default 0.305 s; `maintain --full` 0.204 s.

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

Most frequent subcommands: `rev-parse` 33, `write-tree` 15, `add` 12, `ls-files` 12, `diff-tree` 12, `cat-file` 12, `merge-base` 12, `commit-tree` 9, `update-ref` 9, `log` 9, `read-tree` 6, `for-each-ref` 4.

### PATH git vs direct git (p50 / p95, ms)

| Operation | PATH (`/usr/bin/git`) | Direct git | Gap at p50 |
|---|---|---|---|
| status | 133.9 / 160.1 | 60.5 / 92.3 | 73.4 |
| commit | 234.9 / 322.9 | 132.4 / 150.8 | 102.5 |

Direct git commit p95 (150.8 ms) is at the 150 ms target; the PATH shim pushes it to 322.9 ms.

### Concurrency throughput

| Run | Commits | Wall (s) | Commits/s | p50 / p95 (ms) | Scaling efficiency |
|---|---|---|---|---|---|
| Different projects, N=1 | 5 | 1.29 | 3.88 | 246.5 / 297.5 | 1.0 |
| Different projects, N=8 | 40 | 2.004 | 19.96 | 362.1 / 545.1 | 0.643 |
| Same project, 8 writers | 8 | n/a | n/a | lock wait 1091.3 / 1882.5 | n/a |

## Import issues

None. `import_failures` is empty and `failed_apps` is empty. Tracked and raw bytes are equal (786458 B), with 0 bytes ignored or untracked. The largest file is 12.8 KiB, well under the 10 MiB limit, and no symlinks were found. Per project: 15 files at p50 (max 19); 47.6 KiB at p50 (max 52.3 KiB). Real-world Vite templates with `node_modules` or symlinks would be a different test; this run does not cover them.

## Optimization opportunities

1. **Cut the PATH git shim cost.** Status pays 73.4 ms and commit 102.5 ms at p50 over direct git. At about 14 ms per spawn (derived: 73.4 / 5.3 and 102.5 / 7, assuming the same spawn counts), this is the main reason commit p95 is 316.3 ms and misses the 150 ms target. Calling a resolved git binary directly would bring commit p95 near the 150.8 ms direct-git figure.
2. **Reduce spawns per command.** `rev-parse` is the most frequent subcommand (33 calls). Commit spawns 7 processes and restore 13. Batching `rev-parse` and `ls-files`/`write-tree` into fewer calls, or using a library, would cut the per-spawn cost multiplied across every command.
3. **Schedule automatic maintenance.** The final store holds 1455 loose objects (5820.0 KiB loose) against one 60.0 KiB pack. `auto_maintain_notes` is 0, so nothing ran during the workload. Commits add 2765 B each while loose, so auto-maintenance after N commits would keep the store compact.
4. **Serialize same-project writers more cheaply.** Eight writers on one project wait p50 1091.3 ms and p95 1882.5 ms for the lock, while different projects scale to 0.643 efficiency at N=8 (derived: 19.96 of about 31.0 ideal commits/s). Coalescing concurrent commits on one project would avoid most of that wait.
5. **Reduce fork workspace copies.** Forks add 256 B to the store, but workspaces total 1240.6 KiB for 168.1 KiB unique content (7.379x). Hardlinks or sparse checkouts would cut on-disk copies.
6. **Account for trash.** The final store holds 96.9 KiB of trash in 30 files after 2 deletes. The JSON does not break this down, so the source (deletes, discards, or both) is not established.

## Not measured

- Branches and merge (not implemented in the CLI yet).
- `stats` and `verify` (not implemented).
- Per-phase timing and index cache hit rate (need instrumentation).
- Crash recovery (needs fault injection).
- Per-sample n for `maintain`, and latency for `ls`-only and `delete`-only paths beyond the counts shown above.
