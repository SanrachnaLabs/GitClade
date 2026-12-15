# GitClade metrics: summary across six real repos

Each repo's apps were copied into a fresh clade store (`apps/<id>`, `create --adopt`),
then the same seeded workload was run: 10 forks, 10 small commits on each of up to
20 sampled projects, reads, restores, parallel commits and safety probes. Runs were
sequential on one machine (Apple M1, 8 cores, macOS, git 2.50.1 via `/usr/bin/git`).
Per-repo detail is in the other files in this folder. Harness:
`clade_metrics.py`, results JSON in the session scratchpad.

## Results

| Repo | Apps | Tracked | Dedup | Store vs separate repos | Fork cost | Commit p50 / p95 | Commit p50, direct git | Status p50 | Safety probes |
|---|---|---|---|---|---|---|---|---|---|
| Vite templates | 16 | 0.75 MiB | 4.57x | **0.151** | 256 B | 249 / 316 ms | 132 ms | 134 ms | 72/72 |
| 50projects50days | 52 | 0.52 MiB | 1.00x | 0.841 | 257 B | 216 / 257 ms | 106 ms | 118 ms | 72/72 |
| Astro examples | 25 | 3.87 MiB | 1.01x | 0.974 | 255 B | 248 / 281 ms | 130 ms | 131 ms | 72/72 |
| TodoMVC | 45 | 16.25 MiB | 1.00x | 0.934 | 254 B | 265 / 328 ms | 186 ms | 136 ms | 72/72 |
| vercel/examples | 45 | 13.78 MiB | 1.08x | 0.858 | 257 B | 252 / 308 ms | 139 ms | 136 ms | 72/72 |
| next.js examples | 202 | 20.11 MiB | 1.17x | 0.883 | 257 B | 252 / 324 ms | 151 ms | 163 ms | 72/72 |

Store vs separate repos: packed shared store / N separate repos repacked with the
same settings (lower is better). Dedup: tracked bytes / unique file content.

## Safety: held everywhere

- 432/432 safety probes passed across all six repos, with 0 unexpected results.
  The probes cover restore on a dirty workspace, delete without the exact
  `--confirm`, a stale `--expected-head`, discarded work still in the store, and
  soft delete keeping uncommitted work.
- Fidelity was 100%: all 385 imports were clean, all 60 forks were byte-exact and
  all 116 restores were exact.
- Concurrency was correct in every repo:
  - **8 commits on one project:** no update was lost.
  - **8 commits with the same `--expected-head`:** exactly 1 succeeded and 7 got `HEAD_MOVED`.
- `git fsck` found no problems in any store.
- Import failures: 0 of 385 apps. No real app hit the symlink, file-size or file-count limits.

## Storage: large win only when apps share content

- Template-derived apps (Vite) give a 6.6x smaller store. Independently written
  apps give 3–16%.
- A fork costs about 256 bytes in the store, whatever the app size. Workspaces are
  still full copies on disk.
- The target workload (apps forked from templates, then edited) has not been
  measured directly. The spec's "1,000 forks x 20 commits" benchmark would settle it.

## Performance: misses the 150 ms target, mostly fixable

- Commit p95 was 257–328 ms against a 150 ms target. Note the target is for a
  300-file project; these apps are smaller.
- A commit spawns 7 git processes, and status spawns about 5. On this Mac
  `/usr/bin/git` is Apple's xcrun wrapper; calling the real git binary cut commit
  p50 to 106–186 ms.
- Parallel commits on different projects level off on 8 cores: 18–21 commits/s for
  the small repos, but only about 10.6–10.7 commits/s for vercel/examples and
  next.js at N=32 (scaling efficiency at N=8 was 0.28–0.35 against about 0.6 for the
  small repos). The cause is worth investigating.

## Not measured

Branches and merge (not in the CLI yet), `stats` and `verify` (not implemented),
per-phase timing and index cache hit rate (need instrumentation), crash recovery
(needs fault injection).
