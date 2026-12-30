---
title: Clone one app with plain Git
description: Give an agent an ordinary git clone of one app with clade clone. How the clade remote works, which pushes are accepted, and exactly what is refused and why.
---

Use `clade clone` when you want a normal Git checkout of one app on the store machine. GitClade applies writes pushed through the clone’s `origin`. If you are editing the original project folder, use [the local clade workflow](/start/quick-start/). For a checkout on another machine, see [Serve projects over HTTPS](/guides/serving/).

```bash
clade clone apps/sales-dash ~/work/sales-dash
cd ~/work/sales-dash
git branch -a        # main, remotes/origin/*, and remotes/upstream/main for a fork
git checkout -b fix && …edit… && git commit -am "Fix chart" && git push -u origin fix
git fetch upstream && git merge upstream/main && git push      # take the template's fixes
```

```text
cloned apps/sales-dash@main into /home/agent/work/sales-dash
origin clade::apps/sales-dash
upstream clade::templates/react
```

## What the clone is

- `<dir>` must not exist or must be an empty folder, and must not be inside the store (`CLONE_TARGET_EXISTS`, `CLONE_TARGET_NOT_ALLOWED`). A clone inside a project folder would be versioned as a nested repository. A clone that fails never deletes files it did not make.
- **No objects are copied.** The clone reads the store's objects directly through git alternates, so it is instant and takes no space, whatever the project's size.
- `origin` is the app (`clade::apps/sales-dash`), with its plain branch names. **No other app is visible.**
- `upstream` is the branch the app was forked from, **read-only**. It is missing for an app that is not a fork, one that is emancipated, and one whose parent branch no longer exists.
- `-b <branch>` (default `main`) is checked out and tracks `origin`.
- The clone's config records the store (`clade.root`) and the project (`clade.project`).
- If an actor is given (`--actor` or `CLADE_ACTOR`), `user.name` is set to it and `user.email` to `<id>@<kind>.clade.invalid`, so commits made there have it as their author. A commit may have any author name. With no actor, set `CLADE_ACTOR=agent:<your-id>` before you push; it records who pushed.
- Cloning reads only. It needs no actor and takes no lock.

The `git-remote-clade` helper must be found next to `clade` or on `PATH` ([install](/start/install/)).

## How a push is applied

A push to `clade::` is handled by the helper, which is the `clade` binary itself. clade applies it under its own locks, as a write:

| You push | Meaning | Rule |
|---|---|---|
| `git push origin main` | Update `main` | Fast-forward only |
| `git push origin <branch>` of an existing branch | Update that branch | Fast-forward only |
| `git push -u origin <new>` | Same as `clade branch create` | Branch-name rules (`INVALID_BRANCH_NAME`) |
| `git push origin :<branch>` or `--delete` | Same as `clade branch delete` | Soft, with a tombstone. Not `main` (`CANNOT_DELETE_MAIN`) |
| anything to `upstream` | | Refused: `UPSTREAM_READ_ONLY` |
| tags, notes, any ref outside `refs/heads/` | | Refused: `REF_NOT_ALLOWED` |

**Who pushed** comes from `CLADE_ACTOR`, else the clone's `user.name` (it must be a valid actor, otherwise `ACTOR_REQUIRED`). `CLADE_SESSION` and `CLADE_LOCK_TIMEOUT` apply as for the CLI. `clade log` shows pushed commits with op `commit` and their author name as written, and `(pushed by …)` when someone else pushed them. `clade changes` shows the move with op `push`.

## What gets refused, and why

**Every new commit is checked**, not just the last one, because a secret committed and then deleted would otherwise stay in history. The checks run **before any object is copied**, so a refused push leaves the store without a single new object. The first rule that fails is the error:

| Check | Error | Why |
|---|---|---|
| A new commit is another project's | `CROSS_PROJECT_HISTORY` | Nothing may build on another app's history. |
| Author name is empty | `INVALID_AUTHOR` | Any other name is fine. Who pushed is recorded separately. |
| A message line looks like `Clade-…` | `TRAILER_NOT_ALLOWED` | Only clade writes audit trailers. |
| Empty subject, too long, NUL, not UTF-8 | `INVALID_ARGUMENT` | Same message rules as `commit`. |
| A changed path fails the path rules | `INVALID_PATH` | |
| A changed file is ignored by the store | `IGNORED_FILE_PUSHED` | By default only `.env` files, which may hold secrets. See `.store/ignore`. |
| A symlink | `SYMLINK_NOT_ALLOWED` | |
| A nested git repository | `NESTED_REPOSITORY` | |
| A new file over 100 MiB | `FILE_TOO_LARGE` | Every version is kept. `limits.maxFileSize` in [`.store/config`](/reference/storage-layout/#settings) changes the limit. |
| A merge makes the upstream its base | `CROSS_PROJECT_HISTORY` | Merge the upstream **into** your branch, not the reverse. |
| A merge from the upstream changes an owned path | `OWNED_PATH_CHANGED` | `.clade-own` paths keep the project's version. |

Then, with locks held:

| Situation | Error |
|---|---|
| Not a fast-forward, even with `+` or `--force` | `NON_FAST_FORWARD`. Run `git pull --no-rebase`, then push again. History is never rewritten. |
| The branch moved during your push | `HEAD_MOVED` (retryable). `git pull --no-rebase`, then push. |
| Someone has uncommitted changes in that branch's folder | `DIRTY_WORKSPACE`. The workspace is never touched. |
| A merge or update is in progress there | `MERGE_IN_PROGRESS` |
| A file the push adds would land on an ignored local file | `IGNORED_FILES_IN_THE_WAY` |

git shows each refused ref as:

```text
To clade::apps/sales-dash
 ! [remote rejected] main -> main (IGNORED_FILE_PUSHED: 1 pushed commit adds files the store ignores)
```

and the helper prints the full text, with the commits, the paths and the **fix commands**, on stderr:

```text
error: IGNORED_FILE_PUSHED: 1 pushed commit adds files the store ignores
  40cd711ec580  .env
hint: The store never versions these files (see .store/ignore). Keep them out of git too: add them to .gitignore.
hint: If it is in your last commit: git rm --cached -- .env && git commit --amend --no-edit
hint: If it is in older commits, make one clean commit out of your unpushed ones: git reset --soft origin/main && git rm --cached --ignore-unmatch -- .env && git commit -m <message>
```

The fixes rewrite **local, unpushed** history in the clone. That is yours to do. The store only receives clean commits. At most 50 detail lines are listed.

For `OWNED_PATH_CHANGED` the hint is `git checkout HEAD^1 -- <paths> && git commit --amend --no-edit`. For `INVALID_AUTHOR`, it is `git config user.name '<your name>'`, then `git commit --amend --reset-author`.

## Taking the template's fixes in git

```bash
git fetch upstream
git merge upstream/main
git push
```

A pushed merge of the upstream counts as an update: `clade forks --behind` and `--missing` see the fork as up to date, because lineage uses ancestry. A merge may not have the upstream as its **first** parent: `git checkout -b x upstream/main && git merge main` is refused (`CROSS_PROJECT_HISTORY`), while `git merge upstream/main` on your own branch is right.

## Safe housekeeping

- A push of fewer than 100 objects is written as loose objects, so many small pushes add no packs. 100 or more are kept as one new pack.
- After a push that moved a ref, the helper runs the same automatic maintenance as every write command (about 6700 loose objects, or more than 50 packs), unless `CLADE_AUTO_MAINTAIN=0`. It never changes the push's result; a note goes to stderr.
- `git gc` in a clone and `clade maintain` in the store are both safe. The clone keeps working and can still push.

## What this is not

This is a convenience and a **guardrail, not a security boundary**: anyone who can read the store's files can read every app in it. For real isolation between agents use [`clade serve`](/guides/serving/).

Reading the store with plain git (without a clone) is also fine: see [getting apps out](/guides/getting-apps-out/). Writing to the store with plain git, bypassing `clade clone`, is not supported.
