---
title: FAQ
description: "Common questions about GitClade: why not submodules, worktrees or a monorepo, whether plain git works, what happens on mistakes, and where limits are."
---

## Why not git submodules or worktrees?

Submodules mean one repo per app, which is the problem being avoided. Worktrees share one repo but are tied to git's own branch checkout and locking. GitClade uses git's lower-level commands directly, so each app needs no checkout at all.

## Why not a regular monorepo?

In a monorepo every app shares one history and one main branch. Here every app has its own history and its own branch, so apps never block each other, and an app's log never shows another app's work.

## Why not one repo per app?

The same boilerplate and config files are stored hundreds of times, there are hundreds of repos to back up and manage, and nothing ties an app back to the app it was copied from. In the project's tests, 100 apps forked from 16 Vite templates took 5.7 MB as files and 0.26 MB in the store.

## Can I use plain git on the store?

Yes, for **reading** and for backups (for example `git push --mirror`). Changes should go through `clade`, so its safety checks apply: either its commands, or `clade clone` and `git push`, which apply the same checks. For CI, `clade ref` prints a stable ref. See [getting apps out](/guides/getting-apps-out/) and [plain git](/guides/plain-git/).

## Is it a security boundary between agents?

`clade clone` is **not**. It is a guardrail: anyone who can read the store's files can read every app. Real isolation needs `clade serve`, where a token sees only its apps and a push can only carry its own app's objects. Everyone with a shell on the store's machine still reads all of it. See [serving](/guides/serving/).

## Where do the files live?

An app's `main` is a plain folder at `<root>/<project>`. Other branches live under `<root>/.store/branches/<project>/_b/<branch>`. See [the store and projects](/concepts/store-and-projects/).

## Do I have to run `git add`?

No. There is no staging area. `clade commit` snapshots the whole workspace, skipping ignored files.

## What if I delete something by mistake?

Deletes are soft. `clade deleted` lists deleted projects and `clade undelete` brings them back with every branch and any uncommitted work. Trash holds workspace folders for 7 days (a [setting](/reference/storage-layout/#settings)). After that the work is rebuilt from history (without ignored files). `restore` records a mistake as a new commit instead of erasing it, and `restore --discard` keeps the dropped files recoverable for two weeks. See [history and safety](/concepts/history-and-safety/).

## What happens when two agents write at once?

Commands on different apps (or branches) run in parallel. Commands on the same branch take turns, and `--expected-head` stops an agent from building on a commit it has not seen. A lost race is `HEAD_MOVED` or `LOCKED`, both exit code 3, safe to retry. See [agents and concurrency](/concepts/agents-and-concurrency/).

## Why was my `.env` not committed?

`.store/ignore` skips `.env` and `.env.*` (except `.env.example`), because history is never rewritten and a committed secret can't be taken back. Everything else is up to the project's `.gitignore`, which can add ignores but can **not** bring back what the store ignores, because `.gitignore` files travel with merges and forks, and one arriving from someone else's branch must not expose your local secrets. To version something the store ignores, edit `.store/ignore`.

## Can I rename or move a project?

A project's ID is its path, so moving it is a `fork` followed by a `delete`.

## What happens to a fork if the template changes?

Nothing, until you ask. `clade forks <template>` shows who is behind. `clade update <project>` takes the change into one fork, and `clade update --all-forks-of <template>` into all of them. A fork can own files, decline a change, or stop following the template. See [templates and forks](/guides/forks/).

## Can a fork's fix go back into the template?

Not automatically. Copy it into the template by hand, and roll it out. A `propose` command is an idea on the [roadmap](/project/roadmap/).

## What is the difference between emancipating and exporting?

Emancipation keeps the app in the store and stops it following its parent. Export makes a copy that leaves. See [owned files and emancipation](/concepts/owned-files-and-emancipation/).

## How does an AI agent use it?

From a shell, like a person, or through plain git in a clone. Output is plain and stable, errors say what to run next, and `--json` gives machine-readable output. Whatever hosts the agent just runs `clade`. There is no library API and no MCP server. From another machine an agent uses plain git through the `clade` helper against `clade serve`. See [agents and concurrency](/concepts/agents-and-concurrency/).

## Which platforms are supported?

Linux and macOS (amd64 and arm64), Git 2.45 or newer, the store on a local disk. Windows is not supported (use WSL2). Most testing so far was on macOS.

## How big can it get?

The ref database is designed for 10,000 projects with 5 branches each. A file may be up to 100 MiB, a [setting](/reference/storage-layout/#settings) you can change. There is no limit on the number of files. Commits take 0.2 to 0.3 seconds when nothing else is running. See [how it is tested](/project/testing/).

## Where is the license?

Apache 2.0. See the `LICENSE` file in the repository.
