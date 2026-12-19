---
title: Agents and concurrency
description: How many clade processes and agents work on one store at once with file locks and compare-and-swap, and how to design an agent session around them.
---

Many `clade` processes run against one store at once: one or more per agent, plus scripts. All coordination happens through **file locks and git's atomic ref updates**. Nothing relies on in-process state.

## The model

Each **branch** is its own small world, with its own ref, index cache, workspace, merge state and lock. The only things branches share are the object store (append-only and content-addressed, so concurrent writers can not conflict) and the ref database, where every update is a compare-and-swap.

| Pair of commands | Same branch | Other branch, same project | Different projects |
|---|---|---|---|
| read and read (`log`, `cat`, `ls`, `info`, `list`, `forks`, `changes`, …) | concurrent | concurrent | concurrent |
| read and write | concurrent (reads see a committed snapshot) | concurrent | concurrent |
| workspace command and workspace command (`status`, `commit`, `restore`, `merge`, `update`, `emancipate`, `rejoin`) | **serialized** | concurrent | concurrent |
| `delete` (project) and anything writing to that project | **serialized** | **serialized** | concurrent |
| anything and `maintain` | concurrent | concurrent | concurrent |

## Locks

All locks are `flock(2)` advisory locks on files under `.store/locks/`. The kernel releases a lock when its process dies, so **stale locks can not happen**.

| Lock | Taken by |
|---|---|
| Creation | `create`, `fork`, `delete`, `undelete`, briefly |
| Project (shared or exclusive) | Shared: every branch-level write. Exclusive: `create`, `fork`, `delete`, `undelete` |
| Branch name | `branch create` and `branch delete` |
| Branch | Every workspace command on that branch |
| Maintenance | `maintain`, without waiting |

Lock order is always creation, then project, then branch name, then branch, so deadlock is impossible. `merge` and `update` lock only the target branch. A rollout takes only per-project locks and never holds one across projects.

A command that can not get a lock polls with back-off until `--lock-timeout` (default `30s`), then fails with `LOCKED` (exit 3, retryable). `maintain` fails at once if another run holds its lock.

## Staying consistent

- **Compare-and-swap:** every ref write names the value it replaces. See [history and safety](/concepts/history-and-safety/).
- **`--expected-head`:** detects that someone committed during your think time (`HEAD_MOVED`, exit 3).
- **Files edited outside clade:** agents and dev servers write workspace files directly, and `clade` can not stop a write during staging. A commit is always internally consistent per file, but not necessarily across files. Commit at a quiet point, for example at the end of a turn.

## Recommended patterns for agents

- **One writer per branch.** Give each agent session its own branch. Branches are cheap, and it removes the problem of files changing under a commit.

  ```bash
  clade branch create apps/sales-dash agent/run-12 --meta ticket=WB-12
  ```

- **Read first, then act on what you saw.** Record `head:` from `status` or `info`, then commit or merge with `--expected-head`.
- **Treat exit 3 as "try again".** `LOCKED`, `HEAD_MOVED` and `REMOTE_UNREACHABLE` are retryable. Exit 4 means "conflicts, resolve then commit". Exit 130 is an interrupt and is retryable too. See [exit codes](/reference/exit-codes/).
- **Follow the `hint:` lines.** Every error prints the next command with your own arguments filled in. With `--json`, each hint also has an `argv` array to run without shell quoting.
- **Use `--json` from programs.** Fields are only ever added within a schema version. See [JSON output](/reference/json-output/).
- **Expect bounded output.** Long diffs, logs, listings and files are cut with a `note:` that names the command to continue. Start with `diff` (summary), then `diff --patch --path <file>`.
- **Poll with `clade changes`** to learn when `main` moves, rather than diffing `clade list`.
- **Let `merge` take the conflicts.** A conflict is exit 4, not a crash: edit the marked files, then `commit`. Abort with `clade restore <project> -b <branch> --rev HEAD --discard`.

## Parallel throughput

Measured on an 8-core Apple Silicon laptop:

| Scenario | Result |
|---|---|
| One commit, nothing else running | 0.2 to 0.3 s |
| 45 agents committing to 45 different apps, 5 commits each | 225 commits in 13 to 19 s |
| 10 agents committing to the same app, 5 commits each | 50 commits in about 13 s; a typical commit waits 0.25 to 1 s, the slowest 5% wait 7 to 10 s |

A commit runs about seven short git processes, so with dozens of agents at once the limit is CPU, not locking. Waiting commands retry a lock rather than queue, so on one very busy app an unlucky commit can wait several seconds. Use separate branches to avoid it.

## When it goes wrong

Each write is ordered so a kill at any step leaves a valid or detectable state. Run `clade verify` to find leftovers (a stale ref lock, a missing workspace, a stale merge state). It never repairs anything; its output names the recovery command. See [maintenance](/guides/maintenance/).

## Over the network

[`clade serve`](/guides/serving/) runs the same operations in one process for many clients, under the same locks, so a server and CLI processes on one store coordinate exactly like several CLI processes.
