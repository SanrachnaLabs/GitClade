---
title: History and safety
description: Why work is never silently lost. History is never rewritten, every update is compare-and-swap, deletes are soft, and failed commands change nothing.
---

GitClade is built so that a mistake, a crash or two writers at once can not silently lose work. These are the rules every command keeps.

## History is never rewritten

There are no force pushes, no amended commits, no rebases in the store. Going back is a new commit:

- `clade restore --rev <rev>` makes the workspace match an earlier version and records that as a **new** commit.
- Even [emancipation](/concepts/owned-files-and-emancipation/) adds a commit instead of editing history.
- A push through git must be a fast-forward. `+` and `--force` do not help (`NON_FAST_FORWARD`).

## Uncommitted work is never thrown away silently

Commands that would overwrite uncommitted changes (`restore`, `merge`, `update`) fail with `DIRTY_WORKSPACE` and list the files. Dropping changes needs an explicit `--discard`, and even then the dropped files are kept as a stored tree for at least two weeks. `restore` prints the exact command that gets them back.

## Compare-and-swap on every ref

Every branch head update states the value it expects to replace. Two writers can never silently overwrite each other. A failed swap is reported as `HEAD_MOVED`.

`--expected-head <sha>` extends the guarantee across an agent's think time. An agent sees head `X`, edits for a minute, then runs `clade commit --expected-head X`. If someone else committed in between, the commit fails with `HEAD_MOVED` (exit 3) instead of building unknowingly on their work. It is accepted by `commit`, `restore`, `merge`, `update`, `emancipate` and `rejoin`.

## The ref update is the commit point

Each write command works in this order: build objects and workspaces first, then move the ref last. A crash or kill at any step leaves a state that is either valid, or detectable by `clade verify` and fixable with a documented command. If a write fails, **every ref is unchanged**, and so are workspaces. The exception is a kill, or git or the disk failing, in the middle of a workspace update. Recovery for that is:

```bash
clade restore <project> -b <branch> --rev HEAD --discard
```

See [agents and concurrency](/concepts/agents-and-concurrency/) for locks, and the [storage layout](/reference/storage-layout/) for the files involved.

## Deletes are soft

`clade delete` and `clade branch delete` need `--confirm <name>`, and they keep everything:

1. Each workspace is captured in a **tombstone commit**, including uncommitted work and any merge in progress.
2. The workspace folder moves to `.store/trash/`.
3. The head is kept under a deleted ref, `refs/clade/deleted/…`, so its objects are never pruned.

`clade deleted` lists deleted projects and `clade undelete` brings one back, with every branch and its uncommitted work. The workspace folders stay in trash for **7 days** ([`trash.keepDays`](/reference/storage-layout/#settings) changes this) (`clade maintain` removes older ones). After that, `undelete` rebuilds workspaces from the tombstone commits, but without ignored files such as `.env`.

Branches deleted on their own with `branch delete` are not listed by `deleted`. Their refs stay under `refs/clade/deleted/`.

## Safe to retry

- Committing twice does not create two commits. The second run prints `nothing to commit` and exits 0.
- `emancipate` and `rejoin` repeated print `already emancipated since …` or `already follows …` and write nothing.
- `clade push` to a remote that is already at the head prints `already up to date`.
- A rollout run again retries only what is left.

## Hardened git

Every git call `clade` makes goes through one executor:

- Arguments are always an array, never a shell string.
- System and global git config are ignored, `HOME` points at an empty folder, hooks never run (`core.hooksPath=/dev/null`), and there are no terminal prompts.
- A `.gitattributes` file in a workspace that names a filter or merge driver has no effect.
- Revisions follow a small grammar and are never passed to git unvalidated. A commit is only readable if it is reachable from a live branch of the **same project**, so one project can not read another's content by SHA.
- On `SIGINT` or `SIGTERM`, `clade` stops and exits `INTERRUPTED` (exit 130) with nothing changed. A write that has already started to change files finishes instead and reports its result. A second signal ends `clade` at once.

The only command that talks to the network is `clade push` (and `clade serve` with its clients), through a separate, tighter runner. See [getting apps out](/guides/getting-apps-out/).

## Maintenance never deletes live data

`clade maintain` prunes only unreachable objects older than two weeks, and `--prune=now` is never used. Soft-deleted branches stay reachable, so their objects are never pruned. See [maintenance](/guides/maintenance/).
