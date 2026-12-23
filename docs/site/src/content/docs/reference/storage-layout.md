---
title: Storage layout
description: Every file and folder in a store, the git refs, the repository settings, merge state and branch records, and the files only the operator edits.
---

## On disk

An example store with the pattern file `apps/*/` and `teams/*/apps/*/`:

```text
<root>/
├── .cladeprojects                      # project pattern file (which folders may be apps)
├── .store/
│   ├── clade.json                      # store format version; created by `clade init`, never rewritten
│   ├── repo.git/                       # bare repository (reftable ref format)
│   ├── ignore                          # store-wide file ignore rules (core.excludesFile)
│   ├── config                          # optional settings; you create it
│   ├── branches/<project>/_b/<branch>/ # workspaces of non-main branches
│   ├── indexes/<project>/_b/<branch>@.index  # per-branch git index (a cache)
│   ├── merges/<project>/_b/<branch>@.json    # merge or update in progress
│   ├── branch-created/<project>/_b/<branch>@.json  # who created a branch and why
│   ├── changes/<id>.snap               # change-feed snapshots; <id> is the cursor
│   ├── lineage/<project>.json          # lineage cache: a project's parent and whether it follows it
│   ├── rollouts/<template>/<unixNano>.json   # one record per update --all-forks-of run
│   ├── serve/tokens.json               # tokens of clade serve (operator-edited, mode 0600)
│   ├── locks/_create.lock              # project creation and deletion lock
│   ├── locks/_maintenance.lock
│   ├── locks/_serve-tokens.lock        # held while serve token add or remove rewrites the file
│   ├── locks/<project>/_p.lock         # project lock
│   ├── locks/<project>/_b/<branch>.lock      # branch lock
│   ├── locks/<project>/_n/<first-segment>.lock   # branch-name lock (create and delete)
│   ├── tmp/                            # scratch space for in-flight operations
│   └── trash/                          # soft-deleted workspaces, merge states and branch records
├── apps/
│   ├── sales-dash/                     # project "apps/sales-dash", main workspace
│   └── hr-portal/
└── teams/finance/apps/budget/          # project "teams/finance/apps/budget"
```

- The **main workspace** of project `<p>` is always `<root>/<p>`.
- The workspace of any other branch `<b>` is `<root>/.store/branches/<p>/_b/<b>`. It lives outside the project area, so a branch folder can never match a pattern and look like a new project.
- Everything internal sits under `.store/` with keys of the form `<project>/_b/<branch>`. The `_b` segment can never appear in a project path, so these keys are unambiguous.
- **There is no project registry file.** The set of projects and branches is exactly the set of refs under `refs/heads/projects/`.

| Path | What it is |
|---|---|
| `.store/clade.json` | `{ "format": 1, "createdAt": "…" }`. Every command refuses a store with an unknown format (`UNSUPPORTED_FORMAT`). |
| `.store/repo.git/` | The one shared bare repository. All project histories live here. |
| `.store/ignore` | Store-wide ignore rules. They win over a project's `.gitignore`. |
| `.store/config` | Optional [settings](#settings): the largest file and the days in trash. |
| `.store/indexes/` | Per-branch git index. Purely a cache. Rebuilt with `read-tree` when missing or corrupt. |
| `.store/merges/` | Exists only while a merge or update is in progress on that branch. Equivalent of git's `MERGE_HEAD`. |
| `.store/branch-created/` | Who created a branch and why (`createdAt`, `actor`, `session`, `from`, `fromCommit`, `meta`). A branch made by a push also records what its new commits build on (`push.builtOn`), for `clade log`. `main` has none. |
| `.store/changes/` | Gzip snapshots of all heads. The snapshot's SHA-256 is the `changes` cursor. Removed by `maintain` after 7 days unused. |
| `.store/lineage/` | A cache of each project's parent and emancipation state. Never trusted over history. |
| `.store/rollouts/` | Advisory record of each rollout. Pruned by `maintain` after 90 days. |
| `.store/serve/tokens.json` | Tokens for `clade serve`. Only the SHA-256 of each is stored. Edited with `serve token`. |
| `.store/locks/` | Lock files. Created on demand and never deleted. |
| `.store/tmp/` | Scratch. Entries older than 24 hours are removed by `maintain`. A push through `serve` uses `quarantine-*` folders here. |
| `.store/trash/` | Soft-deleted workspaces, kept 7 days unless [settings](#settings) say otherwise. |

## Files that are never versioned

`.store/ignore`, `.store/config` and `.store/serve/tokens.json` are operator files. Store rules win over project files. `.clade-pending` (left by an interrupted `create` or `fork`) is ignored by a built-in rule that no `.gitignore` can re-include.

The only versioned file in a project that clade gives a meaning to is `.clade-own` (owned paths for `update`).

## Settings

`.store/config` is a file in git's config format. `clade init` doesn't create it; without it the defaults apply.

```text
[limits]
	maxFileSize = 100m   # the largest file the store accepts
[trash]
	keepDays = 7         # days a deleted workspace stays in trash
```

| Key | Value | Default |
|---|---|---|
| `limits.maxFileSize` | Bytes, above 0. `k`, `m` and `g` multiply by 1024. | 100 MiB |
| `trash.keepDays` | Days, 0 or more. `0` means the next `clade maintain` removes it. | 7 |

An edit takes effect at once, also for a running `clade serve`. An unknown key, an invalid value or a file that can't be read is [`INVALID_CONFIG`](/reference/errors/): commands that need the settings stop, and `clade maintain` removes nothing.

Lowering `maxFileSize` doesn't affect files that are already committed. Only new or changed content is checked.

## Refs

| Ref | Purpose |
|---|---|
| `refs/heads/projects/<project>/_b/<branch>` | A branch head. |
| `refs/clade/deleted/<project>/_b/<branch>/<unixNano>` | A soft-deleted branch's tombstone commit. A project deletion is every such ref of one project with one `<unixNano>`, `main` included. |

- **A project exists exactly when `.../<project>/_b/main` exists.**
- **Stability promise.** The ref layout is part of the CLI contract, because CI reads the store with plain git. If it ever changes, `clade ref` keeps printing a name that works, and the change is called out in the release notes.
- The repository's own `HEAD` points at `refs/heads/clade-unused`, which never exists and is never read.
- Every ref update passes `-m "clade <op> <kind>:<id>"` and the repo sets `core.logAllRefUpdates=always`, so ref-only operations are audited in the reflog. The ops are `create`, `fork`, `commit`, `restore`, `merge`, `branch-create`, `delete`, `undelete`, and `push` for a push through git. `clade changes` reads these messages.
- Under reftable, **deleting a ref also drops its reflog**, so a deleted branch leaves its record in the tombstone ref created in the same transaction.

## Repository settings

`clade init` creates the repository with:

```text
git init --bare --object-format=sha1 --ref-format=reftable --initial-branch=clade-unused <root>/.store/repo.git
gc.pruneExpire=2.weeks.ago
core.logAllRefUpdates=always
core.fsync=committed
core.fsyncMethod=fsync
pack.window=250
pack.depth=50
repack.writeBitmaps=false
merge.conflictStyle=diff3
```

A store is a SHA-1 repository, and object names are 40 hex characters. SHA-256 repositories are not supported: opening a store that is one fails with `UNSUPPORTED_FORMAT`.

`pack.window=250` trades repack CPU for better compression between similar files in different projects. `merge.conflictStyle=diff3` adds the common ancestor's text to each conflict, which helps agents resolve it correctly.

## The merge state file

`.store/merges/<project>/_b/<branch>@.json`:

```json
{
  "from": "region-filter",
  "fromCommit": "<sha>",
  "base": "<sha of the target branch head when the merge started>",
  "conflicts": [ { "path": "src/App.tsx", "kind": "content" } ],
  "startedAt": "2026-12-10T09:00:00Z",
  "actor": { "kind": "agent", "id": "builder-7" }
}
```

An update adds `"op": "update"` and `"source": {"project": "templates/react", "branch": "main"}`. The file is written with write-to-temp, `fsync`, then `rename`, and only touched while holding the branch lock.

## Rollout record

`.store/rollouts/<template>/<unixNano>.json`, written at the start of a rollout and after each project:

```json
{ "template": "templates/react", "branch": "main", "commit": "<F>",
  "startedAt": "2026-12-12T10:00:00Z", "finishedAt": "2026-12-12T10:01:30Z",
  "actor": "user:sahil", "session": "…", "policy": "conflicts-to-branch", "branchName": "react-fix",
  "results": [ {"project": "apps/old-crm", "result": "skipped", "code": "DIRTY_WORKSPACE"} ] }
```

`policy` is `default`, `conflicts-to-branch` or `leave-conflicts`. A killed run has `finishedAt` null. The record is advisory.

## Lineage cache

```json
{"fork_commit":"<sha>","parent":{"project":"templates/react","branch":"main","commit":"<sha>"},
 "emancipated":null,"checked_head":"<sha>"}
```

A project that was not forked has `"parent":null,"fork_commit":""`. The cache is valid while `checked_head` is still on the first-parent chain of `main` and none of the commits since has the op `fork`, `emancipate` or `rejoin`.

## How git is invoked

All git access goes through one internal executor:

- Arguments are an array, never a shell string.
- Machine-readable output (`-z`, `--porcelain`, explicit `--format=`).
- A hardened environment: `GIT_DIR=<root>/.store/repo.git`, plus `GIT_WORK_TREE` and `GIT_INDEX_FILE` for workspace operations, `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_ATTR_NOSYSTEM=1`, `GIT_TERMINAL_PROMPT=0`, `LC_ALL=C`, `HOME=<root>/.store/tmp`.
- Always-on config: `core.hooksPath=/dev/null`, `core.fsmonitor=false`, `core.autocrlf=false`, `core.safecrlf=false`, `core.quotePath=false`, `core.excludesFile=<root>/.store/ignore`, `gc.auto=0`, `maintenance.auto=false`, `pack.windowMemory=100m` (bounds the memory used to pack large files).
- Filter, diff and merge drivers are configured nowhere, so a `.gitattributes` file can not run code.
- **One exception: remote operations.** `clade push` is the only CLI command that talks to the network. It uses a second runner that opens only `https` and `ssh`, with no credential helpers and no redirects. See [getting apps out](/guides/getting-apps-out/).

## The staging algorithm

`status`, `commit`, `diff --to WORKSPACE`, `restore`, `merge`, `update` and the delete commands all stage a workspace the same way:

1. `git add -A -- .` with the branch's work tree and index (on macOS with `core.fsyncMethod=batch`: one disk flush for all new files).
2. Reject nested repositories (`NESTED_REPOSITORY`).
3. Reject symlinks (`SYMLINK_NOT_ALLOWED`) and paths with a newline or tab (`INVALID_PATH`).
4. Check the file size limit (`FILE_TOO_LARGE`). There is no limit on the number of files.
5. `git write-tree` produces the workspace tree.
6. Compare it with the head's tree: equal means clean.

New objects are first written to `.store/tmp/` and moved into the store after the checks, so a refused file is never stored.

Blobs written by staging but never committed are garbage, removed by maintenance after the prune grace period. See [history and safety](/concepts/history-and-safety/) for the write order of each command.
