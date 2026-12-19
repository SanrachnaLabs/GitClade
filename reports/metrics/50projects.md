# GitClade metrics: 50projects

The "50 Projects in 50 Days" course repo: small standalone HTML/CSS/JavaScript mini-apps (expanding cards, pokedex, todo list, and so on), one folder per app.

- Apps measured: 52 of 52 app folders imported as `apps/<id>` into one fresh shared store (the folder also holds LICENSE and README.md, which are not apps).
- Machine: 8 CPUs; git 2.50.1 (Apple Git-155); `git` on PATH is `/usr/bin/git`.
- Date: harness started 2026-12-11 23:57:12; elapsed 174.8 s (about 2 min 55 s).
- Harness run: 1067 clade invocations in total.

## Headline

| Metric | Result | Note |
| --- | --- | --- |
| Apps imported | 52 / 52 | 0 import failures |
| Content dedup ratio | 1.0 | No identical file contents across apps |
| Dedup + compression ratio | 1.212 | Tracked bytes / packed store bytes |
| Shared store vs separate repos | 0.841 | Shared store is about 16% smaller (see Storage) |
| Fork cost (store bytes) | 257 bytes mean (max 264) | Fork p50 latency 330.8 ms |
| Commit latency p50 / p95 | 216.4 ms / 256.8 ms | Spec target p95 < 150 ms: **missed** (see Performance) |
| Status latency p50 | 129.1 ms (all projects, after adopt) | 118.0 ms after history is built |
| Safety probes passed | **72 / 72** | Sum over 8 probe types |
| Fidelity checks | Import 52/52, fork 10/10, restore 20/20 | All byte-exact or clean |
| Same-project CAS race | 1 success, 7 HEAD_MOVED | `head_parent_is_expected`: true |
| Parallel scaling at N=32 | Efficiency 0.145; 20.53 commits/s | Throughput flat from N=8 (20.28/s) |
| Unexpected results | 0 | `unexpected_samples` is empty |

## Safety

No failures. Every probe and fidelity check passed.

| Check | Tried | Passed | What it shows |
| --- | --- | --- | --- |
| `import_fidelity` | 52 | 52 | `status` was clean right after adopting each project |
| `fork_fidelity` | 10 | 10 | Fork workspaces are byte-identical to the source tree |
| `restore_fidelity` | 20 | 20 | `restore --rev HEAD~3` gives the exact old tree, in commit and workspace |
| `status_reports_dirty` | 10 | 10 | Uncommitted edits are reported |
| `restore_refused_on_dirty` | 10 | 10 | Restore without `--discard` refused (DIRTY_WORKSPACE); no file or ref changed |
| `delete_refused_wrong_confirm` | 10 | 10 | Delete refused with a wrong `--confirm`; workspace untouched |
| `delete_refused_no_confirm` | 10 | 10 | Delete refused without `--confirm` (CONFIRMATION_REQUIRED) |
| `stale_expected_head_refused` | 10 | 10 | Commit with stale `--expected-head` failed with HEAD_MOVED (exit 3); nothing changed |
| `discarded_work_recoverable` | 10 | 10 | File dropped by `restore --discard` is still readable from the store |
| `discard_restored_head` | 10 | 10 | After discard, workspace equals HEAD |
| `delete_keeps_uncommitted_work` | 2 | 2 | Soft delete kept the uncommitted file in the tombstone ref |

Probe total: **72 passed of 72 tried** (10 x 7 probe types, plus 2 for `delete_keeps_uncommitted_work`).

Uncommitted exposure: 4 dirty files planted per probe, in all 10 probe runs.

**fsck:** exit 0. The only notice is "HEAD points to an unborn branch (clade-unused)", which is expected by design. No errors.

**Concurrency correctness:**
- `same_project_8_writers`: 8 commits on one project at once; all exited 0; 7 reported "nothing to commit" (expected, since one commit snapshots the whole workspace); `all_8_files_in_head` is true, so no lost update.
- `same_project_cas_race`: 8 commits with the same `--expected-head`. Exit codes: 1 x 0 (success), 7 x 3 (HEAD_MOVED). Exactly 1 success, as required; `head_parent_is_expected` is true.
- `different_projects_n1/n8/n32`: every commit succeeded (5/5, 40/40, 160/160).

## Storage

- **Logical tracked bytes:** 541896 (529.2 KiB) across 164 tracked files; the same figure is the unique blob bytes (164 unique blobs, 164 refs). Raw bytes on disk equal tracked bytes; ignored or untracked bytes: 0.
- **Content dedup ratio 1.0:** no file content is shared between apps in this repo, so the shared store gets no cross-app dedup benefit. Any saving comes from packing and compression only.
- **Packed store:** 447073 bytes (436.6 KiB) after `maintain --full`. Dedup + compression ratio 1.212.
- **Store vs separate repos 0.841:** the shared store is 447073 bytes vs 531846 bytes (519.4 KiB) for 52 separate repos repacked the same way. Derived saving: 84773 bytes (82.8 KiB), about 16%. Smaller than the 4x (0.25) figure the brief suggests for typical use, because these apps are tiny (p50 3 files, 3.0 KiB per project).
- **Store snapshots:**
  - After import: 270 loose objects, 1458176 loose bytes (1424.0 KiB, counted in 4 KiB disk blocks; real file bytes are in `objects_dir_bytes`), no packs.
  - After `maintain` (default): 1 pack, 445440 pack bytes (435.0 KiB), 0 loose objects.
  - After `maintain --full`: objects dir 447073 bytes (436.6 KiB), 1 pack, 0 loose objects.
- **Fork:** adds 257 bytes mean (max 264) to the object store per fork. Cheap in the store.
- **Workspace amplification 1.058:** all workspaces (including the 10 forks) hold 573305 bytes (559.9 KiB) vs 541896 unique bytes. Derived: about 31409 bytes (30.7 KiB) of extra on-disk copy across 10 forks, about 3.1 KiB per fork. Forks are full file copies.
- **Commit cost:** 200 commits appended 18130 bytes (17.7 KiB) of content and added 354675 bytes (346.4 KiB) to the store while still loose. That is 1773 bytes and 4.45 loose objects per commit (890 loose objects in total). This is maintenance debt until repack.
- **Final store:** 1957 loose objects (7.6 MiB loose vs 435.0 KiB packed); 65 refs (63 project refs, 2 deleted); 530 commits; 3 reftable tables; trash 8 files, 9160 bytes (8.9 KiB). The JSON does not say when the two `maintain` calls ran relative to the commit workload, and `auto_maintain_notes` is 0.

## Performance

### Latency (wall clock per clade process, ms)

| Command | n | p50 | p95 | max |
| --- | --- | --- | --- | --- |
| `create` (adopt) | 52 | 306.7 | 369.8 | 540.4 |
| `status` (clean, all projects) | 52 | 129.1 | 167.9 | 382.3 |
| `status` (clean, after history) | 60 | 118.0 | 129.6 | 139.2 |
| `commit` (small change) | 200 | 216.4 | 256.8 | 291.8 |
| `fork` | 10 | 330.8 | 424.6 | 443.2 |
| `log` | 60 | 96.3 | 117.1 | 140.6 |
| `diff` (workspace) | 60 | 165.0 | 220.1 | 405.4 |
| `diff` (commits) | 60 | 164.7 | 195.9 | 302.4 |
| `ls` (recursive) | 60 | 94.0 | 109.8 | 135.2 |
| `info` | 60 | 72.8 | 85.4 | 97.3 |
| `list` | 5 | 33.3 | 36.0 | 36.2 |
| `restore` | 20 | 330.1 | 363.4 | 372.4 |
| `delete` | 2 | 177.3 | 180.7 | 181.1 |

- `maintain` (default): 0.446 s; `maintain --full`: 0.204 s. The JSON gives one value each with no sample count, and the full run is faster than the default run, which is unexpected. Not explained by the data.
- **Commit target:** the spec target is p95 < 150 ms on a 300-file project with 5 changed files. The measured commits were on projects with p50 3 files, so this is not the same workload. On this run the p95 is 256.8 ms, so the target is missed even on much smaller projects. A 300-file run is needed for a fair verdict.

### Git subprocesses (mean per command)

| Command | Git processes |
| --- | --- |
| `status` (clean) | 5.3 |
| `commit` (small) | 7 |
| `log` | 4 |
| `diff` (workspace) | 7 |
| `info` | 3 |
| `restore` | 13 |
| `fork` | 12 |
| `list` | 1 |

Not reported for `create`, `ls`, or `delete`. Most frequent git subcommands (totals across the run): rev-parse 33, write-tree 15, add 12, ls-files 12, diff-tree 12, cat-file 12, merge-base 12, commit-tree 9, update-ref 9, log 9, read-tree 6, for-each-ref 4. The JSON does not give per-command splits for these.

### PATH git vs direct git (same status and commit runs, n=15 each)

| Operation | PATH (`/usr/bin/git`) p50 / p95 | Direct git p50 / p95 | Gap at p50 |
| --- | --- | --- | --- |
| status | 107.2 / 154.2 ms | 47.2 / 55.2 ms | +60.0 ms (2.3x) |
| commit | 213.5 / 280.7 ms | 105.6 / 115.1 ms | +107.9 ms (2.0x) |

Derived per-spawn overhead of the shim: about 11.3 ms per status spawn (60.0 / 5.3) and about 15.4 ms per commit spawn (107.9 / 7).

### Concurrency throughput

| Scenario | Commits ok / attempts | Wall (s) | Commits/s | p50 / p95 / max (ms) | Scaling efficiency |
| --- | --- | --- | --- | --- | --- |
| Different projects, N=1 | 5 / 5 | 1.133 | 4.41 | 212.2 / 250.8 / 254.9 | 1.0 |
| Different projects, N=8 | 40 / 40 | 1.973 | 20.28 | 341.8 / 569.8 / 650.4 | 0.575 |
| Different projects, N=32 | 160 / 160 | 7.794 | 20.53 | 744.2 / 3433.5 / 6877.6 | 0.145 |

Same project, 8 writers: lock wait p50 1085.6 ms, p95 1875.7 ms, max 1960.5 ms. Writes serialize on the project.

Throughput rises from 4.41 to about 20 commits/s by N=8 and then stays flat to N=32, on an 8-CPU machine. p95 latency grows about 6x from N=8 to N=32. The JSON does not identify the bottleneck. It is consistent with CPU saturation or a shared lock, but neither is proven here.

## Import issues

None. `import_failures` is empty, `failed_apps` is empty, and all 52 apps imported. No symlink, file-size, or file-count errors occurred. The JSON carries no stderr, so there is nothing further to explain.

## Optimization opportunities

- **Use the real git binary, not the PATH shim.** Commit spawns 7 git processes and status spawns 5.3. On this Mac that is about 15 ms and 11 ms of shim overhead per spawn (derived), which accounts for the 107.9 ms commit gap and the 60.0 ms status gap. Resolving git once to the real binary would bring commit p50 from 213.5 ms toward the 105.6 ms direct figure.
- **Cut commit latency to the 150 ms p95 target.** Commit p95 is 256.8 ms. Fewer git spawns per commit (7 today) and the shim fix above are the two obvious levers. Re-measure on a 300-file project to get a fair verdict.
- **Repack on a threshold.** Commits leave 4.45 loose objects each (890 loose objects added in 200 commits, 346.4 KiB), and the final store holds 1957 loose objects (7.6 MiB) vs 435.0 KiB packed. `auto_maintain_notes` is 0, so nothing triggered maintenance. An automatic repack threshold would remove this debt.
- **Find the scaling ceiling.** Throughput is flat at about 20.5 commits/s from N=8 to N=32, and the same-project lock wait is 1085.6 ms p50. Profiling the lock and the git spawn path at N=8 and N=32 would show whether the limit is CPU or serialization.
- **Expect little dedup from this repo.** Content dedup is 1.0 and the shared store saves only 16% (0.841) against separate repos. The shared store is still worth it for compression and per-fork cost (257 bytes), but cross-app dedup gains depend on the repo, so do not assume it for every repo.

## Not measured

- Branches and merge (not implemented in the CLI yet).
- `stats` and `verify` (not implemented).
- Per-phase timing and index cache hit rate (need instrumentation).
- Crash recovery (needs fault injection).
- Sample count and split of the two `maintain` timings; per-command git spawn counts for `create`, `ls`, `delete`.
