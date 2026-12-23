---
title: The store and projects
description: How one bare Git repository holds many projects, where their folders live, and how branches get their own workspaces.
---

## The store

A **store** is one directory, the store root. Everything GitClade needs lives under it: one bare Git repository, some internal state, and a plain folder for every app.

```text wrap title="Store layout"
/srv/clade/
├── .cladeprojects      ← allowed project paths
├── apps/sales-dash/    ← plain files, no .git
├── apps/hr-portal/     ← another app
├── templates/react/    ← an app you can fork
└── .store/
    ├── repo.git/       ← all project histories
    ├── branches/       ← non-main workspaces
    ├── ignore          ← shared ignore rules
    └── …               ← indexes, locks, caches
```

Point `clade` at a store with `--root <dir>` or `CLADE_ROOT`. `clade init` creates a new one. The root must be absent or an empty directory.

A store lives on **one machine's local disk**. Network filesystems are not supported, because git's locking is not safe on them. Other machines reach a store through [`clade serve`](/guides/serving/), not by mounting it.

## Projects

A **project** is one independently versioned app. Its **ID is its path** relative to the store root, for example `apps/sales-dash` or `teams/finance/apps/budget`.

- Each project has its own branch in the shared repo, holding only that project's files. Git stores identical files once and compresses similar files against each other, so a hundred forks of one template cost little more than the template.
- A project's history never contains another project's commits, except the history it inherits when forked.
- Projects cannot be nested: a project cannot be inside another project, or contain one.
- There is no project registry file. A project exists exactly when its `main` ref exists in the repo.
- The ID is its path, so moving or renaming a project is a `fork` followed by a `delete`.

Project IDs have 1 to 8 segments of lowercase letters, digits and hyphens (see [names and revisions](/reference/names-and-revisions/)).

## Which folders may be apps: `.cladeprojects`

The pattern file `<root>/.cladeprojects` says which folders may become projects. It uses gitignore syntax, and every line ends in `/`:

```text
# every folder directly under apps/
apps/*/
# apps can also live inside team folders
teams/*/apps/*/
# but not this one
!apps/archive/
```

`clade init --pattern 'apps/*/' --pattern 'templates/*/'` writes such a file. With no `--pattern`, the default is `apps/*/`. The file is read by `create`, `fork`, `undelete` and `verify`, so edits take effect immediately. Changing it never affects existing projects: a project that a new rule excludes keeps working, and `verify` reports it as `project_excluded` (info).

:::note
The specs describe marker-file patterns (such as `f1/**/index.json`) too, but this version supports **folder patterns only**. `clade init` refuses such a pattern with `INVALID_PATTERN_FILE`.
:::

## Workspaces

Every branch of a project has a **workspace**: an ordinary directory on disk.

| Branch | Workspace |
|---|---|
| `main` | `<root>/<project>`, for example `/srv/clade/apps/sales-dash` |
| any other branch | `<root>/.store/branches/<project>/_b/<branch>` |

Editors, build tools, dev servers and agents work in these folders directly. Versioning only happens when `clade` is run: `clade commit` snapshots the whole folder.

Branch workspaces live under `.store/` on purpose. They sit outside the project area, so a branch folder can never match a pattern and be mistaken for a new project.

Each workspace has its **own git index**, kept as a cache under `.store/indexes/`. That is why git never has to switch branches or check anything out, and why commits to different projects (or different branches of one project) never wait for each other. The index is only a cache: if it is lost, it is rebuilt.

## What gets versioned

A commit snapshots every file in the workspace **except ignored files**. The ignore rules come from three places, and the store's rules win:

1. `.store/ignore`, the store-wide file. `clade init` writes only `.env`, `.env.*` and `!.env.example`, because history is never rewritten and a committed secret can't be taken back.
2. The project's own `.gitignore` files. This is where you leave out dependencies, build output and logs, such as `node_modules/` or `dist/`. npm puts symlinks in `node_modules`, so a project that uses it has to ignore it, or the commit is refused. These files can add ignores but can **never bring back** what the store ignores: a `!.env` line has no effect. `.gitignore` files are versioned content that travels through merges and forks, so one arriving from someone else's branch must not be able to expose your local secrets.
3. An internal rule for `.clade-pending`, the marker left by an interrupted `create` or `fork`.

To version something the store ignores, edit `.store/ignore`.

Ignored files stay in the workspace untouched by every operation. If a merge or restore would write a file over an ignored file, the command fails with `IGNORED_FILES_IN_THE_WAY` and changes nothing.

Other rules a workspace must satisfy at commit time:

| Rule | Error |
|---|---|
| No nested git repositories (a `.git` inside a folder) | `NESTED_REPOSITORY` |
| No symlinks | `SYMLINK_NOT_ALLOWED` |
| No file over 100 MiB ([`limits.maxFileSize`](/reference/storage-layout/#settings)) | `FILE_TOO_LARGE` |
| No path containing a newline or tab | `INVALID_PATH` |

## It is ordinary git underneath

There is no custom format. If `clade` disappeared, the repo would still be a normal git repository. Reading it with plain git is supported (`clade ref`, `git archive`, `git fetch`). Writing to it with plain git is not: that skips every check. For plain-git workflows use [`clade clone`](/guides/plain-git/).

See [storage layout](/reference/storage-layout/) for every file under `.store/`.
