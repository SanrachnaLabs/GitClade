---
title: Actors and trailers
description: Who made a change is recorded in every commit. How actors, sessions and Clade trailers work, and why callers cannot fake them.
---

## Actors

An **actor** says who performed a write: a person, an agent or the system. It has the form `<kind>:<id>`.

- `kind` is `user`, `agent` or `system`.
- `id` (and a session ID) match `^[A-Za-z0-9._-]{1,64}$`.

Examples: `agent:builder-7`, `user:sahil`, `system:nightly`.

Set it with `--actor` or `CLADE_ACTOR`. A flag beats the environment variable. The commands that need an actor are `create`, `fork`, `delete`, `undelete`, `commit`, `restore`, `merge`, `update`, `emancipate`, `rejoin`, `branch create` and `branch delete`, and also `push`, because it writes to the outside world. Reading commands, `export`, `clone`, `init` and `maintain` do not need one.

A missing actor is `ACTOR_REQUIRED`, and the hint shows `export CLADE_ACTOR=agent:<your-id>`.

An optional **session** (`--session` or `CLADE_SESSION`) groups the writes of one agent run. It is recorded in commits.

## How a commit encodes it

| Git field | Value |
|---|---|
| author name | `<kind>:<id>`, for example `agent:builder-7` |
| author email | `<id>@<kind>.clade.invalid` |
| committer | `clade <clade@system.clade.invalid>` |
| dates | UTC wall-clock time at commit |
| message | The `-m` message, a blank line, then the trailers |

The `.invalid` email domain is reserved, so GitHub shows commits that are pushed out with `clade push` as unlinked authors.

## Trailers

Every write adds trailers to its commit, in this order:

```text
Clade-Actor: agent:builder-7
Clade-Session: sess_123                       # only if a session is set
Clade-Op: commit
Clade-Branch: region-filter                   # the branch the commit was made on
Clade-Restored-From: <sha>                    # restore only
Clade-Forked-From: <project>@<branch>@<sha>   # fork only
Clade-Eligible-By: line 1 "apps/*/"           # create and fork only
Clade-Merged-From: <branch>@<sha>             # merge only
Clade-Updated-From: <project>@<branch>@<sha>  # update and update-skip only
Clade-Emancipated-From: <project>@<branch>    # emancipate only
Clade-Meta-<key>: <value>                     # one per --meta entry, keys sorted
```

`Clade-Op` is one of `create`, `fork`, `commit`, `restore`, `merge`, `delete`, `update`, `update-skip`, `emancipate` or `rejoin`.

`clade log` reads the trailers back into readable fields; `clade log --full` shows them all. Lineage ([forks, upstream, emancipation](/concepts/templates-and-forks/)) is also read from them.

## Callers can not fake them

A `Clade-*` line in your own commit message is rejected with `INVALID_ARGUMENT`. Through git, the same lines are refused with `TRAILER_NOT_ALLOWED`. Only clade writes them.

## Metadata

`--meta key=value` (repeatable) adds notes to a commit, or on `branch create` records why a branch exists. Keys match `[A-Za-z][A-Za-z0-9-]{0,63}`, values are one line of UTF-8 up to 1 KiB, at most 32 entries.

```bash
clade commit apps/sales-dash -m "Fix layout" --meta ticket=WB-12
clade log apps/sales-dash --full
```

## Commits that came through git

A commit pushed with plain git has no `Clade-*` trailers. Its author may have any name (only an empty one is refused, `INVALID_AUTHOR`), and `clade log` shows it as written, with control characters escaped. Who pushed it is an actor, recorded apart from the author. `clade log` shows the commit with op `commit`, and appends `(pushed by <actor>)` when the branch's reflog says someone else pushed it. `clade changes` shows the move with op `push`.

## The reflog

Every ref update also records `clade <op> <kind>:<id>` in the repo's reflog. Ref-only operations (creating a branch, a fast-forward merge) are audited there. `clade changes` reads these messages to say who did what. See [agents and concurrency](/concepts/agents-and-concurrency/).
