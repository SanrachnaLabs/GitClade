# 04 — Concurrency, Atomicity and Recovery

Many `clade` processes run against the same store at once: one or more per
agent, plus the workbench's own scripts. All coordination therefore happens
through **file locks and git's atomic ref updates**. Nothing relies on
in-process state.

## 1. Model

`clade serve` (02) runs the same operations, in one process, for many clients. It
adds no lock and no state of its own: every request takes the locks the CLI
command would, in the same order (§2), so a server and CLI processes on the same
store coordinate exactly like two CLI processes. What it adds is bounded work: at
most `--max-concurrent` requests in flight (the next gets `SERVER_BUSY` at once, it
doesn't queue), a body of at most `--max-body`, a request time of at most
`--request-timeout` (default 1 h)
(a request that waits longer for a lock is `LOCKED`, retryable, as with
`--lock-timeout`), and a pushed pack goes to a private quarantine folder before
it may touch the store (§6). The token file is rewritten under its own lock
(`.store/locks/_serve-tokens.lock`) and replaced atomically, so a server never
reads half a file.

Each **branch** is its own small, separate world, with its own:

- ref
- index cache
- workspace
- merge state
- lock

The only things branches share are the **object store**, which is
append-only and content-addressed, so concurrent writers can't conflict, and
the **ref database**, where every update is a compare-and-swap.

| Command pair | Same branch | Other branch, same project | Different projects |
|---|---|---|---|
| read ↔ read (`log`, `cat`, `ls`, `diff` between revs, `info`, `list`, `branch list`, `changes`, `forks`) | concurrent | concurrent | concurrent |
| read ↔ write | concurrent (reads see a committed snapshot) | concurrent | concurrent |
| workspace command ↔ workspace command (`status`, `commit`, `restore`, `merge` into, `update`, `emancipate`, `rejoin`, `diff --to WORKSPACE`) | **serialized** | concurrent | concurrent |
| `branch create` / `branch delete` ↔ the above | serialized on that branch | concurrent | concurrent |
| `delete` (project) ↔ anything writing to that project | **serialized** | **serialized** | concurrent |
| `create` / `fork` / `delete` ↔ each other | serialized (creation lock, held briefly) | | |
| anything ↔ `maintain` | concurrent | concurrent | concurrent |

## 2. Locks

All locks are **`flock(2)` advisory locks** on files under `.store/locks/`.

- Lock files are created on demand and never deleted.
- The kernel releases a lock when its process dies, so **stale locks can't
  happen**.
- `flock` locks belong to the open file description, so they also work
  between goroutines in one test process, as long as each one opens the file
  itself.

| Lock | File | Modes | Taken by |
|---|---|---|---|
| Creation | `_create.lock` | exclusive | `create`, `fork`, `delete` and `undelete`, only across the nesting check and the ref creation or deletion |
| Project | `<project>/_p.lock` | shared / exclusive | Shared: every branch-level write, including a push through git. Exclusive: `create`, `fork`, `delete`, `undelete`. |
| Branch | `<project>/_b/<branch>.lock` | exclusive | Every workspace command on that branch |
| Branch name | `<project>/_n/<first-part>.lock`, in lower case | exclusive | `branch create` and `branch delete`, so `agent` and `agent/x`, or `fix` and `Fix`, can't be created or removed at the same time |
| Maintenance | `_maintenance.lock` | exclusive, no waiting | `maintain` |

**Lock order is always creation → project → branch name → branch.** `delete` takes all
branch locks in sorted order. No command takes locks in any other order, so
**deadlock is impossible**.

`merge` locks only the target (`--into`) branch. The source is read through
its committed head, which is an immutable commit. `update` locks the same
way: its target branch, never the upstream, whose commit it reads by SHA.
`update --skip` takes the same locks but doesn't touch the workspace.

`update --all-forks-of` is that same `update`, once per project, so a rollout
takes **only per-project locks and never holds one across projects**: each
project's locks are taken, its update finishes, they are released, and only
then does the worker start another project. `--jobs` (default 4, at most 32)
bounds how many run at once, and so how many git processes. Because no project
has two parents, two rollouts of **different** templates touch disjoint
projects and never wait for each other; two of the **same** template
serialize per project, and the second finds each project up to date (or
skipped `LOCKED` after `--lock-timeout`). A project that conflicts under the
default policy is found out by `merge-tree` while its locks are held, and
nothing is written. A rollout never blocks `maintain`, and its record is written without
a lock (temp file, `fsync`, rename); two rollouts write separate files named by
the time.

Acquisition: poll with non-blocking `flock`, backing off from 10 ms and
doubling up to 250 ms, until `--lock-timeout` (default 30 s). Then fail with
`LOCKED` (exit 3).

The creation lock serializes only project creation and deletion. It makes
the no-nesting check and the ref creation atomic, so two concurrent creates
of `f1/f2` and `f1/f2/unique1` can't both succeed. It is held for
milliseconds, not during fork workspace builds: the workspace is built in
`tmp/` before the lock is taken.

## 3. Compare-and-swap on refs

Every ref write states the value it expects to replace:

| Command | Ref update |
|---|---|
| `create` / `fork` | `update-ref <main> <new> 0000000…` (must not exist) |
| `branch create` | `create <branch> <from>` (main is not verified; the shared project lock rules out a concurrent delete) |
| `commit` / `restore` / `merge` / `update` / `emancipate` / `rejoin` | `update-ref <branch> <new> <P>` |
| `branch delete` | transaction: `create <deleted-ref> <head or tombstone>`, then `delete <branch> <P>` |
| `delete` | one transaction covering every branch: create the deleted ref and delete the head |
| `undelete` | one transaction covering every branch: create the head (must not exist) and delete the deleted ref, checked against the tombstone |

The locks make a CAS failure impossible between `clade` processes. CAS is
the second line of defence against anything that skips `clade`, such as an
operator running raw git. A CAS failure is reported as `HEAD_MOVED`.

`--expected-head` (on `commit`, `restore`, `merge`, `update`, `emancipate` and `rejoin`) extends this guarantee
across the agent's own think-time. For example, an agent sees head `X`, edits
for a minute, then runs `commit --expected-head X`. If another agent
committed in between, it gets `HEAD_MOVED` (exit 3) instead of unknowingly
building on someone else's commit.

## 4. Workspace edits made outside `clade`

Agents and dev servers write workspace files directly. `clade` **can't stop**
a file being written while a commit is staging, so the snapshot may include a
half-written file.

The contract:

- Agents SHOULD run `commit` and `merge` at a quiet point, for example at the
  end of a turn, not while a write is in progress.
- A commit is always internally consistent: every staged file is complete
  content as it was read at that moment. Only consistency across files isn't
  guaranteed.
- **One writer per branch** is the recommended pattern: give each agent session
  its own branch. Branches are cheap, and this removes the problem entirely.

## 5. Maintenance during writes

A commit writes objects first and points the ref at them last. `maintain` is
safe while commits are running because:

- Pruning only removes unreachable objects older than **2 weeks**
  (`--expire=2.weeks.ago`). An in-flight commit's objects are seconds old.
- A conflicted merge's tree, and a discarded workspace's tree, aren't
  referenced by any ref. They are protected by the same 2-week grace period,
  which is longer than any merge should stay open.
- Geometric repack never deletes reachable objects and is designed to run
  alongside writers.
- `--prune=now` is **forbidden** in all code paths.
- **Empty `objects/xx` directories.** `repack -d` (through `prune-packed`) and
  `prune` remove every empty fanout directory, and git offers no way to turn
  that off. A writer that creates `objects/xx` for its first loose object can
  lose it to that `rmdir` before it opens its temporary file; git retries its
  `mkdir` only once, so the write fails with
  `unable to create temporary file: No such file or directory`, or, on macOS,
  `...: Invalid argument`. Writers don't take the maintenance lock, so `clade`
  does not prevent this; it recovers. `Executor.Run` runs the git command
  again, up to 10 times with a growing pause, when stderr has one of those two
  messages and stdin is absent or can be rewound. That is safe because the
  failure comes before anything of that object is written, loose objects are
  content-addressed (writing one twice is harmless), and the index and refs
  change only through lock files git has released when it exits. A small push
  writes its objects with `unpack-objects`, which reads a stream (02 "Applying
  a push"), so `clade` runs the pair again, `pack-objects` and
  `unpack-objects`: the same errors, the same 10 times. The commits it packs
  are still in the clone or the quarantine. `clade` never removes anything
  under `objects/` itself.
- Soft-deleted branches stay reachable through `refs/clade/deleted/*`, so their
  objects are never pruned.

## 6. Write ordering and crash recovery

Every write is ordered so that a crash or kill at any step leaves a state
that is either valid, or detectable by `clade verify` and fixable with a
documented command. **The ref update is always the commit point.**

**Interrupts** (`SIGINT`, `SIGTERM`, a server time limit). Everything slow or
harmless (reading, staging, writing commit objects, building in `tmp/`) stops at
once. The **point of no return** is just before the first change to files that
others can see. From there to the end of the ref update git runs without
cancellation: the command finishes and reports its result, so an interrupted
write either happened or didn't. Where the ref update is the only such change
(`commit`, `update --skip`, `emancipate`, `rejoin`), and in `create`, whose new
folder is removed again, the ref update itself is that point. A ref update is
never killed: it has 60 s, above git's 30 s wait for the reftable lock. A second
signal ends `clade` at once; that is a kill, as in the table. Git passes the
signal that ends it on to `git-remote-clade`, which so gets one Ctrl-C twice:
the helper takes signals within a second of the first as that one.

A push of several refs that is interrupted between them answers for each: what
moved, and `INTERRUPTED` (unchanged) for the refs not reached. In a terminal,
Ctrl-C ends git as well, so the helper also names on stderr the refs that moved;
the clone learns of them at its next fetch.

A push to `clade serve` is applied by another process, which the signal doesn't
reach. A server changes nothing before it has the whole request (a body that is
cut off is refused), so:

- **Before the last byte of the request is sent**, an interrupt ends the push at
  once: each ref is `INTERRUPTED`, "… before the server had all of it; `<ref>`
  was not changed". This includes the pause before trying a busy server again.
  A dry run changes nothing, so it always ends at once.
- **After that**, the helper says on stderr that it is waiting and gives the
  server's answer 10 s to come. With an answer, it reports each ref as usual and
  names on stderr the ones that moved. With none, each ref is `INTERRUPTED`, "…
  may or may not have been pushed", and `git fetch` shows the result.
- **A second signal** ends the helper at once, as everywhere. In a terminal, git
  has ended at the first Ctrl-C and the shell has its prompt back, so a further
  Ctrl-C no longer reaches the helper; the answer is printed there when it
  comes, or after the 10 s.

**A failed ref update** is judged by the refs, read back. With every ref at its
new value it is a success. Otherwise the command fails and puts the files back;
`restore` leaves its recovery hint instead, as it can be run again. If the refs
can't be read, nothing is undone or deleted, and the error says to run
`clade verify`.

| Command | Order | If killed before the ref update |
|---|---|---|
| `commit` | stage → write commit → CAS ref → (if merging) delete state file | Ref and workspace unchanged. Running `commit` again redoes it. A kill after the CAS but before the state file is deleted is handled by the stale-merge-state check below. |
| `restore` | stage → discard check → write commit → delete merge state → update workspace files → CAS ref | Ref unchanged, but the workspace may be partly restored. `status` shows it as dirty. Run `restore --rev HEAD --discard`. |
| `merge` (fast-forward or clean) | stage → (write commit) → update workspace files → CAS ref | The same: the workspace may be partly merged. Run `restore --rev HEAD --discard`, then merge again. |
| `merge` (conflict) | stage → write state file with `filesPending` → update workspace files → rewrite it without | No ref changes at all. The state exists, so `status` shows `merging`. While it has `filesPending`, files may be missing, so `commit` refuses (01 §6): abort with `restore --rev HEAD --discard` and merge again. |
| `update` | as `merge`, with the owned-path and `--take-upstream`/`--keep-own` edits applied to the merge result before the workspace changes; `--skip`: write commit → CAS ref | As `merge`; the state says `updating`. A `--skip` that is killed before the CAS changes nothing. Settling paths of an update in progress (`--take-upstream`/`--keep-own`): stage → update the named workspace files → rewrite the state file; if killed in between, the files are settled and `status` still lists them only while they hold markers. |
| `update --all-forks-of` | per project, as `update`; the record is rewritten after each project | Each finished project is updated (its ref update was the commit point) and every other one is untouched; a project killed mid-update is as for `update`. The record lists the finished projects and has no `finishedAt`. Run the same command again: finished projects are up to date, and a `--conflicts-to-branch` branch that was made but not updated is updated. |
| push through git (`clade::` remote, spec 30) | check new commits in the clone → project shared + branch exclusive → recheck head → stage (clean) → ignored files in the way → copy objects (`pack-objects` → `unpack-objects` for fewer than 100 objects, else `index-pack --fix-thin`, in the store) → update workspace (`read-tree -m -u`) → CAS ref | Ref and workspace unchanged. A refused push copies nothing; a kill or I/O error after the copy leaves unreferenced objects, which `gc` keeps for 2 weeks (§5). A kill between the workspace update and the CAS leaves the workspace as in `merge`: run `restore --rev HEAD --discard`. A retry is an ordinary push. A new branch runs as `branch create`, a deletion as `branch delete`. After the session, a push that moved a ref runs the automatic maintenance (02 "Applying a push"), with no lock held and no effect on the push's result. |
| push through `clade serve` | pack → quarantine folder (`index-pack --strict`, no `--fix-thin`) → object rule and the checks of a push (above), reading the quarantine with the store as alternate → as a push through git, per ref: shared project + exclusive branch lock → recheck → copy that ref's objects into the store → … → CAS ref | As a push through git, and the quarantine is removed whatever happens. A kill leaves a `.store/tmp/quarantine-*` folder, which `maintain` removes after 24 h; the store has no object of a refused ref. A client that goes away mid-push doesn't stop a push that has begun to be applied (it ends, or not, as an ordinary push); a fetch stops when the client goes away. |
| `create` | mkdir + `.clade-pending` → stage → commit → CAS create → remove `.clade-pending` | The folder has a `.clade-pending` file and no ref (`orphan_project_dir`). Retrying gives `WORKSPACE_EXISTS`, with a hint to use `--adopt`. |
| `fork` | build in `.store/tmp/x` with `.clade-pending` → rename into place → CAS create → remove `.clade-pending` | If before the rename: garbage in `tmp/`, removed by `maintain` after 24 h. If after: the same as `create`. If the CAS fails: the folder is removed. |
| `branch create` | build in tmp → rename into `.store/branches/...` → ref transaction | An orphan branch workspace. Harmless: the next `branch create` with that name moves it to trash, and `verify` reports it. |
| `branch delete` / `delete` | stage → tombstones → new folder in `trash/` → rename workspaces into it → ref transaction | If the transaction fails, the renames are undone and the empty folder removed. On a kill between the rename and the transaction: `missing_workspace`, with the files in that folder (`trash/<project>@<branch>-<stamp>/<branch>` for a branch). Recovery is manual (operator README). |
| `undelete` | rebuild missing workspaces in `tmp/` → move workspaces and records out of trash → ref transaction | If the transaction fails, every move is undone. On a kill between the moves and the transaction, the folders are in place but the deleted refs are unchanged, so a retry stops at `WORKSPACE_EXISTS`: move each folder back to `trash/<project>-<stamp>/<branch>` and run it again. |

- **Clone:** `clone` writes nothing in the store and takes no lock. It builds
  in `<dir>/.clade-tmp-<random>` and moves the result up without ever replacing
  a file, `.git` first, so of two clones into one `<dir>` only one gets further.
  A kill leaves that folder, and if it came during the move, part of the clone.
  `maintain` can't see it; the user deletes it (02, `clade clone`).
- **Export:** `export` takes no lock. It never replaces a file: a folder is
  renamed into place, and an archive is hard-linked, or where links don't work
  created exclusively and copied (02, `clade export`).
- **Index cache:** every snapshot starts from the branch head, or from the
  merge in progress, never from what an earlier command left in the index (01
  §7), so a command that was killed or refused affects no later one. A kill can leave a half-written `<branch>@.index.lock`. Git
  refuses to write while it exists. Because only the branch-lock holder
  touches the index, `clade` deletes a leftover `.index.lock` **after
  acquiring the branch flock**. A dead process left it, by construction.
- **Merge state file:** it is written atomically (temp file, fsync, rename), so
  it is either absent or complete.
- **Stale merge state check:** after acquiring a branch lock, if a merge state
  file exists and the branch head's parents are exactly `[base, fromCommit]`,
  the merge was already committed, so the file is deleted. If the head is
  neither `base` nor that merge commit, the state can't be trusted: the
  command fails with `INTERNAL` and `verify` reports `stale_merge_state`.
- **Ref database:** with reftable, a crash during a ref update leaves either
  the old or the new table list, never a mix. A leftover `tables.list.lock`
  older than 10 minutes is reported by `verify` as `stale_ref_lock`. Phase 1
  doesn't delete it automatically.
- **Change feed:** `clade changes` reads refs and waits for changes without
  locks. Snapshot writers and `maintain` take `_snapshots.lock` for writes and
  eviction so a delta cannot be added to a base being removed. Snapshots use a
  temporary file, `fsync` and rename. A reader sees a whole file or an expired
  cursor. The feed is computed from refs; a process killed after its ref update
  has still changed the ref seen by the next poll (`unknown` if the reflog
  entry is missing).
- **Rollout records:** `.store/rollouts/<template>/<unixNano>.json` is
  written temp file, `fsync`, rename, at the start of a rollout and after each
  project, by that rollout only (the name is made unique). `forks --missing`
  reads without a lock and ignores a file it can't parse; `maintain` removes
  old ones. Nothing is decided from a record, so a lost or stale one costs
  only an explanation.
- **Lineage cache:** `forks` and `info` take no lock. Cache writes
  (`.store/lineage/<project>.json`) use a temporary file and an atomic rename.
  Single-project writers such as `create` and `fork` use `fsync`. Fleet cache
  writes from `forks`, `info` and `maintain` skip `fsync`. If two writers
  race, whichever lands last wins. Each cache describes history at its own
  `checked_head`, which the next reader can validate with a bounded walk.
  Missing and unreadable caches are rebuilt from history.
- **Durability:** `core.fsync=committed`, so a commit that was reported
  survives power loss.

## 7. Performance targets (checked by benchmarks)

All times are wall-clock for the whole `clade` process, including startup.

- `commit` of a 300-file project with 5 changed files: **p95 < 150 ms** on a
  local SSD.
- 64 `clade commit` processes on different branches at once: throughput grows
  roughly linearly up to the CPU count, and none fails with `LOCKED`.
- A clean `merge` of two branches of a 300-file project: **p95 < 300 ms**.
- The ref database stays fast up to **10,000 projects × 5 branches**. This is
  the reason for reftable.
- `clade changes --since` on **10,000 branches** with one changed: **under
  200 ms** (spec 12; benchmark in `internal/engine`, 06 §8).
