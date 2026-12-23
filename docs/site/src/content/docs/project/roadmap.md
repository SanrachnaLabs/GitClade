---
title: Roadmap
description: What GitClade has built, what was dropped, and which ideas are written down but not planned.
---

GitClade's roadmap was built in order, one spec per feature. Each feature's text has been folded into the main specs and the docs. This page shows where things stand.

## Done

Phase 1 (the 22 original commands) and all of these roadmap specs are built, tested and documented:

| # | Feature | What it gives you |
|---|---|---|
| 10 | **Export and `clade ref`** | Deploys and CI can read any project at any version. See [getting apps out](/guides/getting-apps-out/). |
| 12 | **Change feed: `clade changes`** | Deploy services learn when `main` moves, without hooks. |
| 11 | **Push to an outside repo: `clade push`** | A project can move out to GitHub with its history. |
| 20 | **Lineage and `clade forks`** | Who came from whom; who is behind; who lacks a fix. See [templates and forks](/guides/forks/). |
| 21 | **`clade update`** | One project takes its template's changes. `--skip` declines one on the record. See [taking template updates](/guides/taking-updates/). |
| 22 | **Rollout to every fork** | One command updates a whole family, safely. See [rollouts](/guides/rollouts/). |
| 23 | **Emancipation** | Owned paths with `.clade-own`; stop following a parent; rejoin. See [leaving and rejoining](/guides/leaving-and-rejoining/). |
| 30 | **`clade clone` and the `clade::` remote** | Agents use plain git; every push passes clade's checks. See [plain git](/guides/plain-git/). |
| 31 | **`clade serve`** | Agents on other machines, with real per-project isolation. See [serving](/guides/serving/). |

Also built: a release pipeline (GoReleaser, `install.sh`, signed provenance) with `clade version`. See [install](/start/install/).

## Open questions in the built features

These were left open on purpose when spec 31 shipped:

- **Plain git clients over HTTPS.** Supporting `git clone https://…` without the `clade` binary would need git's smart-HTTP protocol with renamed refs. Possible, but larger. To be decided after the helper-based version has users.
- **A remote CLI.** Whether `clade forks`, `update` and the like should talk to a server (a `CLADE_URL`) instead of running where the store is. Probably yes, later.
- Not built in `serve`: a per-token rate limit, and a token rotation command (add a new token, remove the old).
- Stores with SHA-256 object names are not supported, in `serve` or elsewhere.

## Not planned

Four hardening specs were dropped on 2026-12-19 and are **not planned**. They are not features, and nothing in these docs depends on them:

- A protected `main` for sensitive projects (changes only through reviewed branches).
- Symlinks that stay inside a project (today symlinks are refused with `SYMLINK_NOT_ALLOWED`).
- A performance push (commit p95 and fewer git processes).
- A Linux and hosting spec (Linux CI, refusing network filesystems).

The specs stay in the repository for reference only.

## Ideas, not planned

These are written down so they are not lost. None is scheduled, and each needs its own spec first.

- **Genes flowing up: `clade propose`.** A child finds a fix every sibling needs. Today it has to be copied into the template by hand. The idea: create a branch on the parent holding the child's change, applied on the parent's head, review and merge it there, and let it reach every sibling through a normal rollout.
- **Spotting shared changes.** Every project's files live in one object store, so finding the same change in many forks is a lookup. The idea: `clade forks <template> --common-changes` grouping identical blobs across children, and suggesting to propose it upstream.
- **New parents (re-parenting).** Switching a project to a different template. The result is confusing (two unrelated histories in one project). Today's answer: fork the new template and move the work over.
- **Remote CLI (`CLADE_URL`).** Let every `clade` command run against a `clade serve` server, so fleet commands work from anywhere. Needs per-token rights for fleet operations.
- **Plain git over HTTPS.** Serve git's own smart-HTTP protocol so `git clone https://…` works without the clade binary.
- **Backup and restore commands.** Listed under "planned for later" in the README. Until then, `git push --mirror` from the store's repository to a backup remote works, because everything is ordinary git data.

## Known limitations today

See [known issues](/project/known-issues/) for open findings from the repository review.

- **Commits to one busy app can wait unevenly.** Waiting commands retry a lock rather than queue, so under heavy load on a single app an unlucky commit can wait several seconds.
- **Example env files are ignored.** The default `.env.*` rule also skips files like `.env.local.example`. Only `.env.example` is let through. Add `!.env.local.example` to `.store/ignore` to keep one.
- **Most testing so far was on macOS.** Linux should work. Windows is not supported (use WSL2).
- **Folder patterns only.** Marker-file patterns in `.cladeprojects` are specified but not built.
- **A store must be on a local disk.** Network filesystems are not supported.
- **Fixes do not flow up** from a fork to its template without manual work.
