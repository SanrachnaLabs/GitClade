# Extreme fleet benchmark

Simulates a fleet of scripted agents (no LLM) instead of a few developers, and
runs the same workload against GitClade and three plain-git layouts:

| System | Layout |
|---|---|
| `clade` | One GitClade store. Project 0 is created from the template, the rest are forked from it. |
| `repos` | One independent git repository per project. |
| `worktrees` | One git repository with one branch and one worktree per project. |
| `monorepo` | One git repository with one folder per project, everything on `main` (`feature.manyFiles` on). |

## Targets (`--preset extreme`)

| Metric | Target |
|---|---|
| Independent projects | 10,000 |
| Concurrent agents | 500 |
| Commits per agent | 100 |
| Total commits | 50,000 |
| Lost commits | 0 |
| Corrupted objects | 0 |
| Failed restorations | 0 |

## What one run does, per system

1. **Setup.** Create 10,000 projects from a deterministic ~40-file, ~120 KB
   React/Vite-like template.
2. **Commit phase.** 500 agent threads start at once. Each owns 20 projects
   and makes 100 commits, round-robin over them. Every commit edits 1–5
   files, sometimes adds or deletes a file, and appends a line to
   `bench-ledger.txt`. The edit stream is seeded per (project, commit), so
   every system gets byte-identical edits.
3. **Chaos.** By default 1% of operations are SIGKILLed: the whole process
   group, at a random moment within 250 ms of the operation starting. The
   agent then recovers and retries:
   - clade: re-read the head with `info`, then retry (restore adds `--discard`).
     No lock cleanup.
   - Plain git: the crashed agent deletes the lock files only it can hold (its
     own index, HEAD and branch locks), then retries. In the monorepo every
     lock is shared, so it can't do that. A janitor deletes any `*.lock` older
     than 10 s that blocks a command, in every git layout.
4. **Lost-commit check.** Every commit the tool reported as successful must be
   reachable from its project's head, and its ledger line must be in the
   head's tree.
5. **Restore phase.** Each agent restores some of its projects to random
   earlier commits, still with kills. Each restore is checked: the workspace
   is hashed and compared blob-for-blob with the target revision, and the new
   head's tree must equal it.
6. **`git fsck --full --strict`** on every repository (all 10,000 for `repos`).
7. **Maintenance.** `clade maintain --full` vs `git gc` with the same pack
   window and depth (250/50), then storage is measured again.

## Measurements

- **Throughput and latency.** Commits/s over the commit phase, P50/P95/P99/max
  latency per logical commit as the agent sees it (lock waits, retries and
  crash recovery included), and throughput by tenth of the run, which shows
  slowdown as history grows.
- **CPU.** User + system CPU of all child processes, per commit and as average
  cores busy.
- **Storage.** Bytes on disk for `.git`/`.store` after setup, after the
  commits and after maintenance, plus growth per commit and workspace bytes.
- **Recovery.** Kills landed, recovered, unrecovered, recovery-time
  percentiles, and locks that had to be deleted.
- **Integrity.** Lost commits, corrupted objects and failed restorations.

## Fairness

- Every system uses the same git binary. On macOS the harness uses the real
  git behind the `/usr/bin/git` shim (`xcrun -f git`) for all of them.
- The plain-git repos get the same durability as the clade store
  (`core.fsync=committed`, `core.fsyncMethod=fsync`) and run auto-gc in the
  foreground, so its CPU is counted, just as clade's auto-maintenance is.
- Personal and system git config are ignored, and hooks are off.
- Monorepo agents commit with a pathspec (`git commit -- apps/<id>`), so a
  commit never picks up another agent's staged files. They rely on git's own
  locks and retry with backoff when a lock is busy.

## Running

Needs Python 3.11+ (standard library only), Go to build `clade`, and git 2.45+.

```bash
python3 benchmarks/extreme/fleet_bench.py --preset smoke
```

```bash
python3 benchmarks/extreme/fleet_bench.py --preset extreme
```

```bash
python3 benchmarks/extreme/fleet_bench.py --preset extreme --systems clade,repos
```

Presets: `smoke` (100 projects, 10 agents, 10 commits each), `medium` (1,000,
100, 50) and `extreme` (10,000, 500, 100). Any count can be overridden with
`--projects`, `--agents`, `--commits` or `--restores`. Other useful flags:

- `--kill-rate 0.05`: kill more operations.
- `--time-budget 1800`: cap each phase per system, in seconds. The default is
  3600. A system that runs out of time is reported as FAIL on total commits,
  with what it finished.
- `--workdir DIR`: where the stores go. The default is the system temp folder.
- `--keep`: keep each system's data. By default it's deleted after that
  system's run, so peak disk use is one system at a time.

Results go to `benchmarks/extreme/results/<time>-<preset>/`: `report.md`, plus
`results.json` with every number. The exit status is 0 only if clade met every
target.

### Resources for the extreme preset

- **Disk.** The `repos` layout is the largest, at roughly 3× the template size
  per project (about 4–5 GB at 10,000 projects). Only one system's data
  exists at a time. The harness checks free space first; `--force` skips that
  check.
- **Processes.** 500 agents keep about 1,000–1,500 processes alive. macOS
  defaults to about 2,600 per user (`sysctl kern.maxprocperuid`). Spawn
  failures are retried and counted as `spawn_retries`.
- **Time.** The commit phase dominates. Divide 50,000 commits by the smoke or
  medium throughput to estimate it. The monorepo is the slowest by far, and
  usually hits the time budget.
