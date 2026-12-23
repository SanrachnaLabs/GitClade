---
title: Project commands
description: "Reference for create, fork, list, info, delete, deleted, undelete, export, clone, ref, forks, push, emancipate and rejoin."
---

Commands that create, find, remove and move whole projects. `<project>` is always the project path, for example `apps/sales-dash`. Global flags are in [global flags](/reference/global-flags/).

## `clade create`

Create an empty project with a `main` branch, or adopt a folder that already exists. The path must be allowed by `.cladeprojects`. Needs an actor.

```text
clade create <project> [-m <message>] [--adopt]
```

| Flag | Meaning |
|---|---|
| `--adopt` | Track an existing eligible folder. |
| `-m <message>` | Initial commit message; 1–16 KiB with a non-empty subject. (default Create project) |

Examples:

```bash
clade create apps/sales-dash
clade create apps/legacy-crm --adopt -m 'Track existing app'
```

```text
created apps/sales-dash
head: 3f2a9c1e5b7d0a4c8e6f1b2d9a7c3e5f0b4d8a6c
workspace: /srv/clade/apps/sales-dash
eligible by: folder rule, line 1 "apps/*/"
```

- Without `--adopt`, a folder that exists is `WORKSPACE_EXISTS`. A project that exists is `PROJECT_EXISTS`.
- With `--adopt`, the folder's files become the first commit. Ignored files are left out.
- Use [`fork`](#clade-fork) to start from another project's history instead.

Errors: `INVALID_PROJECT_ID`, `PROJECT_PATH_NOT_ALLOWED`, `PROJECT_NESTED`, `PROJECT_EXISTS`, `WORKSPACE_EXISTS`, `INVALID_PATTERN_FILE`, `ACTOR_REQUIRED`, `LOCKED`, and the workspace content errors (`NESTED_REPOSITORY`, `SYMLINK_NOT_ALLOWED`, `FILE_TOO_LARGE`).


## `clade fork`

Create a project on `main` from a committed revision of another project. History and objects are shared, not copied. A template is just an ordinary project. Needs an actor.

```text
clade fork <source> <project> [--branch <source-branch>] [--rev <rev>] [-m <message>]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Source branch to fork from. (default main) |
| `-m <message>` | Commit message (default: Fork from &lt;source&gt;@&lt;short&gt;); normal message limits apply. |
| `--rev <rev>` | Committed revision: HEAD, HEAD~N (1–10000), @&lt;branch&gt;[~N], or a 7–40 lowercase hex SHA reachable from this project. (default HEAD) |

Examples:

```bash
clade fork templates/react apps/sales-dash
clade fork apps/sales-dash apps/sales-copy --rev HEAD~2
clade fork templates/react apps/beta --branch next
```

```text
forked templates/react (5c4a1d830037) to apps/sales-dash
head: d9b2a676f116f1d920f4777854dfba92c31ac94b
workspace: /srv/clade/apps/sales-dash
```

- The new project's first commit has the source commit as its parent, and records `Clade-Forked-From`. This is the project's **parent** for life.
- Only `main` is created. The source's other branches are not copied.
- **Uncommitted changes in the source workspace are not included.** Commit them first if they belong in the fork.
- The destination follows the rules of `create`. There is no `--adopt`.

Errors: those of `create`, plus `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND`.

Guide: [templates and forks](/guides/forks/).


## `clade list`

List existing projects sorted by path, with their `main` head, number of branches and update time. It does not discover untracked folders.

```text
clade list [--prefix <path-prefix>] [--limit <n>] [--cursor <cursor>]
```

| Flag | Meaning |
|---|---|
| `--cursor <cursor>` | Opaque continuation cursor from a next-page note. |
| `--limit <n>` | Maximum projects to show; 1–1000. (default 100) |
| `--prefix <path-prefix>` | Restrict results to this root-relative path prefix. |

Examples:

```bash
clade list
clade list --prefix apps/ --limit 50
```

```text
PROJECT                     HEAD          BRANCHES  UPDATED
apps/sales-dash             ae64559d3646  2         2026-12-19T11:02:28Z
templates/react             5c4a1d830037  1         2026-12-19T11:02:28Z
```

If there are more, stderr gets `note: more projects; next page: clade list --cursor <cursor>` (with the real cursor). With `--json` the last line is `{"schema":1,"next_cursor":"…"}`.


## `clade info`

Show a project's workspace, head, lineage and branch table. Takes no lock. Use `status` for uncommitted changes. `info` describes the committed project.

```text
clade info <project> [-b <branch>]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |

Examples:

```bash
clade info apps/sales-dash
clade info apps/sales-dash -b region-filter
```

```text
project: apps/sales-dash
workspace: /srv/clade/apps/sales-dash
head: ae64559d3646b53f85428ce0876e97e23e07a151
updated: 2026-12-19T11:02:28Z
forked from: templates/react@5c4a1d830037
parent: templates/react@main
upstream: templates/react@main
branches:
  BRANCH         HEAD          UPDATED               AHEAD  BEHIND  MERGING  CREATED_BY       WORKSPACE
  main           ae64559d3646  2026-12-19T11:02:28Z  -      -       -        -                /srv/clade/apps/sales-dash
  region-filter  ae64559d3646  2026-12-19T11:02:28Z  0      0       -        agent:builder-7  /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
```

`workspace`, `head` and `updated` describe the branch selected with `-b`. A `branch:` line is added when it is not `main`.

Lineage lines come from `main`'s history:

- `parent:` is the project and branch it was forked from. `upstream:` is the same while the project follows it, or `upstream: none (emancipated <date> by <actor>: "<reason>")`. A project that was not forked has neither.
- `forks: <n>` appears on a template.
- `owned (.clade-own):` and the patterns, when the branch head has a `.clade-own` with patterns, or `owned: invalid (…)` if it does not parse.

Errors: `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`.


## `clade delete`

Soft-delete a project and **all** its branches. Each workspace, including uncommitted work and merges in progress, is captured in a tombstone commit, then moved to the store's trash. The path is free to reuse afterwards. Needs an actor.

```text
clade delete <project> --confirm <project> [-m <message>]
```

| Flag | Meaning |
|---|---|
| `--confirm <name>` | Required confirmation: must exactly match the project ID. |
| `-m <message>` | Tombstone commit message; 1–16 KiB with a non-empty subject. (default Delete project) |

Examples:

```bash
clade delete apps/sales-dash --confirm apps/sales-dash
clade delete apps/old-app --confirm apps/old-app -m 'Retire old app'
```

```text
deleted apps/hr-portal
ref: refs/clade/deleted/apps/hr-portal/_b/main/1797678170638314000
tombstone: 819291b4ef8e3aa3ae7b7cd199d80f76557a4ee7
trash: /srv/clade/.store/trash/apps%2Fhr-portal-1797678170638314000/main
```

With several branches the first line is `deleted apps/sales-dash (3 branches)`.

`--confirm` must equal the project ID exactly (`CONFIRMATION_REQUIRED`). Workspaces stay in trash for 7 days, or [`trash.keepDays`](/reference/storage-layout/#settings). After that, `undelete` rebuilds them from the tombstone commits, without ignored files. Use `restore` to undo changes while keeping the project.

A branch ref that plain git made with a name clade can not read is not deleted. A note names it, and [`verify`](/reference/commands/store/) reports it.


## `clade deleted`

List project deletions that `undelete` can bring back, by project path and then oldest first. A path deleted more than once has one line per deletion. Branches deleted on their own with `branch delete` are not listed. Reads refs only.

```text
clade deleted [--prefix <path-prefix>] [--limit <n>] [--cursor <cursor>]
```

| Flag | Meaning |
|---|---|
| `--cursor <cursor>` | Opaque continuation cursor from a next-page note. |
| `--limit <n>` | Maximum deletions to show; 1–1000. (default 100) |
| `--prefix <path-prefix>` | Restrict results to projects whose path starts with this prefix. |

Examples:

```bash
clade deleted
clade deleted --prefix apps/
```

```text
PROJECT                     DELETED AT            BY                BRANCHES
apps/hr-portal              2026-12-19T11:02:50Z  agent:builder-7   1
```

Pass a `DELETED AT` time to `clade undelete --at`.


## `clade undelete`

Bring back a project removed with `clade delete`: every branch at the head it had, every workspace with the uncommitted changes it had, and any merge in progress. Needs an actor.

```text
clade undelete <project> [--at <time>] [--as <project>]
```

| Flag | Meaning |
|---|---|
| `--as <project>` | Restore under this project ID instead of the original one. |
| `--at <time>` | Deletion to restore when there are several: a DELETED AT time from clade deleted, or the refs' unixNano stamp. |

Examples:

```bash
clade undelete apps/sales-dash
clade undelete apps/sales-dash --at 2026-12-11T09:20:00Z --as apps/sales-dash-restored
```

```text
undeleted apps/sales-dash as apps/sales-dash-restored (2 branches)
deleted: 2026-12-11T09:20:00Z by agent:builder-7
head: 7fd51b73d17142f6124d2fc670bec2568025d0f8
workspace: /srv/clade/apps/sales-dash-restored
branches:
  BRANCH         HEAD          WORKSPACE
  main           7fd51b73d171  /srv/clade/apps/sales-dash-restored
  region-filter  7fd51b73d171  /srv/clade/.store/branches/apps/sales-dash-restored/_b/region-filter
note: uncommitted changes from before the delete are back in the workspace of main; review them: clade status apps/sales-dash-restored
```

- No commit is written. The reflog records `clade undelete <actor>`.
- If the trash copy is gone (removed by `maintain` after 7 days, or `trash.keepDays`), the workspace is rebuilt from its tombstone commit, **without ignored files**. A `note:` says so.
- A path deleted more than once needs `--at` (`AMBIGUOUS_DELETION` lists each `--at` value). If the path is in use again, use `--as <project>` (`PROJECT_EXISTS` suggests it).

Errors: `DELETION_NOT_FOUND`, `AMBIGUOUS_DELETION`, `PROJECT_EXISTS`, `WORKSPACE_EXISTS`, `PROJECT_PATH_NOT_ALLOWED`, `PROJECT_NESTED`.


## `clade export`

Write exactly the tracked files of one committed revision to a folder or an archive. Uncommitted changes, ignored files and clade internals are never included. Takes no lock and needs no actor.

```text
clade export <project> [-b <branch>] [--rev <rev>] --to <path>
             [--format dir|tar|tgz]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--format <format>` | Output format: dir, tar or tgz. (default dir) |
| `--rev <rev>` | Committed revision: HEAD, HEAD~N (1–10000), @&lt;branch&gt;[~N], or a 7–40 lowercase hex SHA reachable from this project. (default HEAD) |
| `--to <path>` | Required target: a new or empty folder (dir), a new archive file, or - for an archive on stdout. |

Examples:

```bash
clade export apps/sales-dash --to /deploy/sales-dash
clade export apps/sales-dash -b region-filter --rev HEAD~2 --to build/src --format dir
clade export apps/sales-dash --format tgz --to sales-dash.tgz
clade export apps/sales-dash --format tar --to - | tar -x -C out
```

```text
exported apps/sales-dash@main (7fd51b73d17142f6124d2fc670bec2568025d0f8) to /deploy/sales-dash
128 files, 1.4 MiB
```

An export never overwrites an existing file. On a file system without hard links, an archive is copied into a newly created file, so a reader there can see it grow.

The summary names the commit in full so a deploy can record it. With `--to -`, the archive goes to stdout and the summary to stderr (`--json` can not be combined with `--to -`).

Errors: `EXPORT_TARGET_EXISTS`, `INVALID_ARGUMENT` (a target inside the store root, `--format dir` with `--to -`), `REVISION_NOT_FOUND`, `NESTED_REPOSITORY` (a gitlink in the commit).

Guide: [getting apps out](/guides/getting-apps-out/).


## `clade clone`

Make `<dir>` an ordinary git repository of one project, for agents and tools that work with plain git. It copies no objects (it reads the store's through git alternates), so it is instant. Reading needs no actor and takes no lock.

```text
clade clone <project> <dir> [-b <branch>]
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |

Examples:

```bash
clade clone apps/sales-dash ~/work/sales-dash
clade --actor agent:fixer clone apps/sales-dash /tmp/fix -b region-filter
```

```text
cloned apps/sales-dash@main into /home/agent/work/sales-dash
origin clade::apps/sales-dash
upstream clade::templates/react
```

`origin` is `clade::<project>`. A fork that follows its parent also gets a read-only `upstream`. If an actor is given (`--actor` or `CLADE_ACTOR`), the clone's `user.name` and `user.email` are set, so commits there have it as their author.

`<dir>` must not exist or be empty. A clone never deletes or overwrites a file it did not make: if it fails or is cancelled, it removes only what it made, and if a name it needs was taken meanwhile it fails with `CLONE_TARGET_EXISTS`. It is built in `<dir>/.clade-tmp-<random>` first. A killed clone can leave that folder behind (or, if killed at the very end, part of the clone); delete it yourself before cloning there again.

A `clade+https://host:port/<project>` address in place of `<project>` clones from a [`clade serve`](/reference/commands/store/#clade-serve) server instead. That form needs no store, no `--root` and no `--actor`, and reads the token from `CLADE_TOKEN`. `clade+http://` is accepted only for a loopback address. The `clade::https://…` form that `git remote -v` shows in a clone is the same address.

A bare `https://` or `http://` URL is refused with `INVALID_ARGUMENT` and the command to run instead. A plain git repository is cloned with `git clone`, not `clade clone`.

Errors: `CLONE_TARGET_EXISTS`, `CLONE_TARGET_NOT_ALLOWED`, `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `INVALID_ARGUMENT` (a bare or unsafe server URL), `GIT_FAILED` (no `git-remote-clade` found).

Guide: [working with plain git](/guides/plain-git/).


## `clade ref`

Print the stable git ref of a project branch, or the path of the store's bare repository, so CI can read the store with plain git. Takes no lock and needs no actor.

```text
clade ref <project> [-b <branch>]
          clade ref --git-dir
```

| Flag | Meaning |
|---|---|
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--git-dir` | Print the path of the store's bare git repository instead; takes no project. |

Examples:

```bash
clade ref apps/sales-dash
clade ref apps/sales-dash -b region-filter
clade ref --git-dir
git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out
```

```text
refs/heads/projects/apps/sales-dash/_b/main
```

```bash
git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out
```

The ref layout is part of the CLI contract: if it ever changes, `ref` keeps printing a name that works. Reading with plain git is fine. Writing with plain git is not supported. Errors: `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`.


## `clade forks`

Answer "who came from this project, and who is out of date?". A fork's parent is read from its own history, so the answer never goes out of date. Takes no lock and needs no actor.

```text
clade forks <project> [-b <branch>] [--recursive] [--behind] [--include-emancipated]
             [--include-deleted] [--limit <n>] [--cursor <cursor>]
       clade forks <project> --missing <rev> [-b <branch>] [--recursive] [--all]
             [--limit <n>] [--cursor <cursor>]
       clade forks --templates [--limit <n>] [--cursor <cursor>]
```

| Flag | Meaning |
|---|---|
| `--all` | With --missing: also list the forks that have the commit. |
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--behind` | Only forks that are behind their parent branch. |
| `--cursor <cursor>` | Opaque continuation cursor from a next-page note. |
| `--include-deleted` | Also list soft-deleted forks. |
| `--include-emancipated` | Also list forks that stopped following their parent. |
| `--limit <n>` | Maximum rows to show; 1–1000. (default 200) |
| `--missing <rev>` | List the forks that lack this commit of the project (a rev of the project). |
| `--recursive` | Also list forks of forks, with a DEPTH column. |
| `--templates` | List every project that has forks, with counts; takes no project. |

Examples:

```bash
clade forks templates/react
clade forks templates/react --behind --recursive
clade forks templates/react --missing e5f6a7b8
clade forks --templates
```

```text
PROJECT          FORKED AT     BEHIND  STATE         UPDATED
apps/hr-portal   5c4a1d830037  1       follows       2026-12-19T11:02:37Z
apps/old-crm     5c4a1d830037  1       follows       2026-12-19T11:02:37Z
apps/sales-dash  5c4a1d830037  1       follows       2026-12-19T11:02:36Z
3 forks: 0 up to date, 3 behind
```

- `STATE` is `follows`, `updating`, `emancipated` (only with `--include-emancipated`, never behind) or `deleted` (only with `--include-deleted`).
- `--recursive` adds forks of forks with a `DEPTH` column. Each is behind **its own** parent.
- The last line counts every matching fork, not only the page. A `note:` says when emancipated forks are hidden.

`--missing <rev>` lists each fork that still lacks one commit of the project, with the reason:

```text
PROJECT       STATE
apps/old-crm  not updated (DIRTY_WORKSPACE in rollout 2026-12-19T11:02Z)
1 of 3 forks doesn't have b87d66ae6e63
```

States: `has it` (only with `--all`), `skipped`, `updating`, `on branch <b>`, `emancipated`, `not updated`. `--behind`, `--include-emancipated` and `--include-deleted` do not apply with `--missing` (usage error).

`--templates` lists every project that has forks:

```text
TEMPLATE         FORKS  UP TO DATE  BEHIND  UPDATING  EMANCIPATED
templates/react  3      0           3       0         0
```

Errors: `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND`. Guide: [templates and forks](/guides/forks/).


## `clade push`

Copy the committed head of a branch to an ordinary git repository, so an app can move out to GitHub or another host with its full history, including the template history it was forked from. A one-way, fast-forward-only copy. Needs an actor, because it writes to the outside world. Changes nothing in the store and takes no lock.

```text
clade push <project> --remote <url> [-b <branch>] [--as <remote-branch>]
           [--timeout <dur>]
```

| Flag | Meaning |
|---|---|
| `--as <remote-branch>` | Branch name on the remote (default: the branch being pushed). |
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--remote <url>` | Required URL to push to: https://…, ssh://… or user@host:path. |
| `--timeout` | Give up on the whole push after this long, killing git. (default 2m0s) |

Examples:

```bash
clade push apps/sales-dash --remote git@github.com:acme/sales-dash.git
CLADE_REMOTE_TOKEN=$TOKEN clade push apps/sales-dash --remote https://github.com/acme/sales-dash.git
clade push apps/sales-dash -b release --as main --remote ssh://git@git.example.com/acme/sales-dash.git --timeout 30s
```

```text
pushed apps/sales-dash@main (c4d1e2f3a4b5) to git@github.com:acme/sales-dash.git main
new on remote: 214 commits (first push)
actor: agent:builder-7
```

When the remote is already at the head:

```text
already up to date: apps/sales-dash@main (c4d1e2f3a4b5) is at git@github.com:acme/sales-dash.git main
actor: agent:builder-7
```

Only `https://host/path`, `ssh://user@host/path` and `user@host:path` URLs are accepted. Credentials come from `CLADE_REMOTE_TOKEN` (HTTPS) or ssh-agent (SSH), never from the URL.

Behind a proxy, or with a private certificate authority, set `HTTPS_PROXY`, `NO_PROXY` or `GIT_SSL_CAINFO` as you would for git; see [environment](/reference/environment/). Certificates are always checked.

Errors: `INVALID_ARGUMENT`, `INVALID_BRANCH_NAME`, `REMOTE_REJECTED`, `REMOTE_AUTH_FAILED`, `REMOTE_UNREACHABLE` (retryable), `GIT_FAILED`, `ACTOR_REQUIRED`.

Guide: [getting apps out](/guides/getting-apps-out/).


## `clade emancipate`

Make a project stop following the project it was forked from. Writes one commit on `main` with the head's own tree (no file changes), recording who and why. Needs an actor.

```text
clade emancipate <project> -m <reason> [--expected-head <sha>]
```

| Flag | Meaning |
|---|---|
| `--expected-head <sha>` | Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3). |
| `-m <message>` | Required reason the project stops following its parent; normal message limits apply, no `Clade-*` trailers. |

Examples:

```bash
clade emancipate apps/tiny-tool -m 'full redesign, the template no longer fits'
```

```text
emancipated apps/old-crm from templates/react: new head d540f39dd5d1d1c215497c1b8eb04e62743f4289
reason: full redesign
```

and on stderr `hint: to follow it again: clade rejoin apps/old-crm`.

- `-m` is required (the reason). Without it: `INVALID_ARGUMENT`.
- Repeating it prints `already emancipated since <date> by <actor>: "<reason>"`, writes nothing and exits 0. This check comes before `--expected-head`.
- The workspace is not touched and may be dirty.

Errors: `NO_UPSTREAM` (not a fork), `MERGE_IN_PROGRESS`, `HEAD_MOVED`, `INVALID_ARGUMENT`, `PROJECT_NOT_FOUND`, `ACTOR_REQUIRED`, `LOCKED`.

Guide: [leaving and rejoining](/guides/leaving-and-rejoining/).


## `clade rejoin`

Make an emancipated project follow its original parent again. Writes one commit on `main` with the head's own tree, and says how many parent commits the project lacks. Needs an actor.

```text
clade rejoin <project> [-m <message>] [--expected-head <sha>]
```

| Flag | Meaning |
|---|---|
| `--expected-head <sha>` | Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3). |
| `-m <message>` | Optional note, the body of the rejoin commit; normal message limits apply. |

Examples:

```bash
clade rejoin apps/tiny-tool
clade rejoin apps/tiny-tool -m 'the redesign shipped; back on the template'
```

```text
rejoined apps/old-crm to templates/react: new head e365611de839aa69bdb8069192203eb5dbc32a51
behind: 1 commit
```

and on stderr `hint: catch up: clade update apps/old-crm`. A project that is not emancipated prints `already follows <parent>` and writes nothing (exit 0).

Errors: `NO_UPSTREAM`, `MERGE_IN_PROGRESS`, `HEAD_MOVED`, `INVALID_ARGUMENT`, `ACTOR_REQUIRED`, `LOCKED`.

