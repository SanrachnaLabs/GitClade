---
title: How it is tested
description: How GitClade is tested against real Git, with golden output, security and concurrency tests, crash injection, benchmarks and measured results.
---

All tests run against **real git** (2.45 or newer) in temporary stores. Git itself is never mocked, because a fake would hide exactly the behaviour this project depends on.

## Layers

| Where | What it covers |
|---|---|
| `internal/git` | The hardened executor's environment and flags, output parsers, the revision grammar. |
| `internal/patterns` | `.cladeprojects` conformance, checked against `git check-ignore`. |
| `internal/engine` | The behaviour of each command, called in-process. |
| `cmd/clade` | The CLI: argument parsing, golden output, exit codes, help text. |
| `test/integration` | Tests that run the **built binary**: multi-process concurrency, crashes, maintenance, and real git against the `clade::` remote. |
| `benchmarks` | Storage and latency benchmarks, including a fleet-scale one (`benchmarks/extreme`). |

CI runs `go vet` and `go test -race` on Linux and macOS, and fails early if Git is older than 2.45. It also builds with the minimum Go from `go.mod`, checks the release configuration, builds a snapshot for all targets and runs `install.sh` against it.

## What is required for every command

- A happy-path test and a test for **each error code the command can return**.
- A golden-output test: every output example in the specs exists as a golden file, and the real output must match byte for byte. Any output change shows up as a golden diff in review.
- Exit codes: 0 for "nothing to commit" and "up to date", 1 for every non-retryable error, 2 for a bad flag or missing argument, 3 for `LOCKED` and `HEAD_MOVED`, 4 for a merge conflict.
- Streams: errors, hints and notes only on stderr, results only on stdout. `-q` hides notes but never errors or hints.
- **Hints are runnable:** for every error with a command in its hint, a test runs that exact command and checks it does what the hint says.
- Help: every command has `--help` with usage, a description, every flag and at least two examples, and each example runs successfully in a fixture store.
- `--json`: every command runs with `--json` in one workflow and its stdout is kept as a golden file. The test fails when a command has no JSON coverage, so a new command can not ship without it.
- Output is identical with and without a terminal.

## Security tests

| Attack | Expected |
|---|---|
| `cat` path `../other/secret`, `/etc/passwd`, `a/../../b`, `.git/config` | `INVALID_PATH` |
| `cat`, `log`, `fork --rev` with a SHA from another project's history | `REVISION_NOT_FOUND` |
| A revision of `--output=/tmp/x`, `HEAD^{tree}`, `@{-1}`, `main` | `INVALID_REVISION` |
| A project path of `../x`, `A`, `-x`, `a//b`, `a/_b/c`, `.store/x`, `node_modules/x`, a 64-character segment, nine segments | `INVALID_PROJECT_ID` |
| A workspace `.gitattributes` naming a filter or merge driver | `commit` and `merge` succeed and no driver runs |
| A workspace containing `sub/.git/hooks/pre-commit` | `NESTED_REPOSITORY`, and the hook never runs |
| A symlink in the workspace pointing outside it | `SYMLINK_NOT_ALLOWED` |
| `$HOME/.gitconfig` with `core.hooksPath` or an alias set | Ignored |
| A commit message containing a `Clade-Op:` trailer | `INVALID_ARGUMENT` |

For `clade serve`, tests build each cross-project attack twice (a tree entry, a commit parent, a delta base, the tip) and compare the response bodies, so that an object another project has and one nobody has answer identically.

## Concurrency tests (separate `clade` processes)

1. 50 projects with 20 commits each, 50 processes at once: every project ends with exactly 21 commits in linear order, with no `LOCKED`.
2. 10 processes commit to the same branch: history is linear and no commit is lost.
3. Two processes race with `--expected-head`: exactly one succeeds and the other exits 3 with `HEAD_MOVED`.
4. `maintain --full` loops while writers run: all commits succeed and `verify --full` is clean afterwards.
5. A held branch lock and `--lock-timeout 100ms`: exit 3 with `LOCKED`.
6. One project with 10 branches committed in parallel: no `LOCKED`, and each branch has exactly its own commits.
7. Merges while committing: every merge is consistent, and `main` contains every merged commit.
8. Many processes create `f1/f2` and `f1/f2/unique1`: exactly one of each nested pair succeeds.
9. `delete` while `branch create` and `commit` run on the same project: either the writes finish first, or they fail with `PROJECT_NOT_FOUND` or `BRANCH_NOT_FOUND`. No branch is left without a `main`.

## Crash tests

The binary is built with a fault-injection tag. An environment variable names an injection point, and the process kills itself there. After each kill: every ref is either its old or its new value, `verify` reports only the issue kinds predicted for that step, the documented recovery command brings the project back to clean, and a leftover index lock does not block the next command. Every row of the write-ordering table is covered, plus `SIGINT` during each write: every ref unchanged, no lock left held.

## Git-native view

The clone and push tests build `clade`, put a `git-remote-clade` link beside it, and drive **real git** against it with `HOME` and git's global and system config isolated. They cover what a clone shows, every refusal in [plain git](/guides/plain-git/), lineage through pushed merges, object handling (loose objects below 100, one pack above), and `git gc --prune=now` in the clone with `clade maintain --full` in the store.

## Benchmarks

Each benchmark uses a fixture template of about 40 files and about 300 KB. Timings are for the whole `clade` process. Targets from the specs include:

| Target | Value |
|---|---|
| `commit` of a 300-file project with 5 changed files | p95 under 150 ms (a target, not yet met; see below) |
| A clean `merge` of two branches of a 300-file project | p95 under 300 ms |
| `clade changes --since` on 10,000 branches with one changed | under 200 ms |
| `forks` on a template with 100 children | under 1 s with current caches |
| Storage: 1,000 similar forks | at least 10 times less space than 1,000 separate repos |

## Measured results

Measured on an 8-core Apple Silicon laptop (macOS, Git 2.50) with real open-source example apps. Every app imported, every command worked, and `git fsck --strict` passed on every store, across about 540 imported apps, 200 forks and over 1,500 commits, with no failed or lost commit.

| Dataset | Apps | Folders | Store |
|---|---:|---:|---:|
| Vite templates plus 100 forks | 116 | 5.7 MB | **0.26 MB** |
| Astro templates plus 100 forks | 125 | 20.3 MB | 3.9 MB |
| TodoMVC | 45 | 17.0 MB | 3.5 MB |
| vercel/examples | 45 | 14.5 MB | 7.7 MB |
| next.js examples | 202 | 21.1 MB | 13.8 MB |

"Folders" is the size of the app files themselves (dependency folders excluded). "Store" is after `clade maintain`. Apps forked from shared templates compress best. Unrelated apps shrink only 1.5 to 2 times, mostly because their images and lockfiles differ.

| Scenario | Result |
|---|---|
| One commit, nothing else running | 0.2 to 0.3 s |
| Importing an existing app (`create --adopt`) | 0.5 to 1.1 s per app |
| 45 agents committing to 45 different apps, 5 commits each | 225 commits in 13 to 19 s |
| 10 agents committing to the same app, 5 commits each | 50 commits in about 13 s |

Each commit runs 7 short git processes, so with dozens of agents at once the limit is CPU, not locking. The p95 commit target above was **not met** in the project's metrics runs (p95 of roughly 260 to 320 ms on small apps with a few files, against the 150 ms target, which is defined for a 300-file project). Fleet-scale measurements (10,000 projects, 500 concurrent agents, random SIGKILLs) are described in `benchmarks/extreme/README.md` in the repository.

## What is not covered

Most testing so far ran on macOS. Linux CI exists in the pipeline and its first run is the next milestone. Marker-file patterns are specified but not built, so they have no tests.
