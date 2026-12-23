---
title: Branch commands
description: "Reference for branch create, branch list, branch delete, merge and update."
---

Commands that work on branches, merges and template updates. Every branch except `main` has its own workspace under `.store/branches/`. Global flags are in [global flags](/reference/global-flags/).

## `clade branch create`

Create a branch at a committed revision (default `@main`), with its own workspace and index. No commit is written. Needs an actor, which is recorded with the session and any `--meta` notes.

```text
clade branch create <project> <branch> [--from <rev>] [--meta <key=value>]...
```

| Flag | Meaning |
|---|---|
| `--from <rev>` | Committed revision the branch starts at. (default @main) |
| `--meta <key=value>` | Repeatable key=value note on why the branch exists; max 32 entries, keys 1–64 characters, values at most 1 KiB. |

Examples:

```bash
clade branch create apps/sales-dash region-filter
clade branch create apps/sales-dash agent/run-12 --from HEAD~1 --meta ticket=WB-12 --meta reason='region filter for sales'
```

```text
created branch region-filter of apps/sales-dash at d9b2a676f116
head: d9b2a676f116f1d920f4777854dfba92c31ac94b
workspace: /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
```

Edit files in the printed workspace, then commit with `-b`.

If a folder with files but no branch is already where the workspace goes (left by an interrupted command, or made by hand), it is moved to `.store/trash/`, where it is kept for 7 days (or [`trash.keepDays`](/reference/storage-layout/#settings)), and a note gives its path. `undelete` does the same. Errors: `INVALID_BRANCH_NAME`, `BRANCH_EXISTS` (also for `main`), `BRANCH_NAME_CONFLICT`, `REVISION_NOT_FOUND`, `PROJECT_NOT_FOUND`.


## `clade branch list`

List branches, `main` first and then by name. Takes no lock. A `-` marks an empty cell, and the workspace path is the last column because it may contain spaces.

```text
clade branch list <project> [--full]
```

| Flag | Meaning |
|---|---|
| `--full` | Print a block per branch, with creation details and --meta notes. |

Examples:

```bash
clade branch list apps/sales-dash
clade branch list apps/sales-dash --full
```

```text
BRANCH         HEAD          UPDATED               AHEAD  BEHIND  MERGING  CREATED_BY       WORKSPACE
main           ae64559d3646  2026-12-19T11:02:28Z  -      -       -        -                /srv/clade/apps/sales-dash
region-filter  ae64559d3646  2026-12-19T11:02:28Z  0      0       -        agent:builder-7  /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
```

`AHEAD` and `BEHIND` count commits against `main`, capped at 1000 (`1000+`). `MERGING` names the branch being merged in. `--full` prints one block per branch with creation time, session, starting revision and `--meta` notes.


## `clade branch delete`

Soft-delete one branch other than `main`. If its workspace has uncommitted changes or a merge in progress, a tombstone commit captures them first. Needs an actor.

```text
clade branch delete <project> <branch> --confirm <branch> [-m <message>]
```

| Flag | Meaning |
|---|---|
| `--confirm <name>` | Required confirmation: must exactly match the branch name. |
| `-m <message>` | Tombstone commit message (default: Delete branch &lt;branch&gt;); normal message limits apply. |

Examples:

```bash
clade branch delete apps/sales-dash region-filter --confirm region-filter
```

```text
deleted branch region-filter of apps/sales-dash (merged into main)
ref: refs/clade/deleted/apps/sales-dash/_b/region-filter/1797678149775626000
trash: /srv/clade/.store/trash/apps%2Fsales-dash@region-filter-1797678149775626000/region-filter
```

The `trash:` folder holds the workspace as it was, ignored files such as `.env` included, for 7 days (or [`trash.keepDays`](/reference/storage-layout/#settings)) after the delete (`clade maintain` removes older ones).

If the branch was not merged, the first line ends `(NOT merged into main)`. If a tombstone was written, a `tombstone: <sha>` line is added. Errors: `CANNOT_DELETE_MAIN`, `CONFIRMATION_REQUIRED`, `BRANCH_NOT_FOUND`.


## `clade merge`

Merge the committed head of branch `<from>` into `--into` (default `main`) with git's merge. The target workspace must be clean. Needs an actor. Conflicts are **not an error**: they exit with code 4.

```text
clade merge <project> <from> [--into <branch>] [-m <message>]
            [--expected-head <sha>] [--no-ff] [--dry-run]
```

| Flag | Meaning |
|---|---|
| `--dry-run` | Report the outcome without changing the workspace, refs or merge state. |
| `--expected-head <sha>` | Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3). |
| `--into <branch>` | Target branch to merge into. (default main) |
| `-m <message>` | Merge commit message (default: Merge &lt;from&gt; into &lt;into&gt;); normal message limits apply. |
| `--no-ff` | Always write a merge commit, even when a fast-forward is possible. |

Examples:

```bash
clade merge apps/sales-dash region-filter
clade merge apps/sales-dash region-filter --dry-run
clade merge apps/sales-dash main --into region-filter
```

One of:

```text
already up to date: region-filter (77ab01c3d9e0) is in main
```

```text
fast-forward main d9b2a676f116..ae64559d3646 (merged region-filter)
1 file changed (+1 -0)
  A regions.ts (+1 -0)
```

```text
merged region-filter (77ab01c3d9e0) into main: new head c4d1e2f3a4b5
1 file changed (+30 -5)
  M src/App.tsx (+30 -5)
```

```text
CONFLICT merging b (b00dc5ed7087) into main
  content  regions.ts
workspace: /srv/clade/apps/sales-dash
```

On a conflict the hints go to stderr:

```text
hint: edit the files above to resolve the <<<<<<< ||||||| ======= >>>>>>> markers, then run:
hint:   clade commit apps/sales-dash -m 'Merge b into main'
hint: to abort: clade restore apps/sales-dash --rev HEAD --discard
```

Conflict kinds: `content`, `add_add`, `modify_delete`, `file_directory`, `binary`, `other`. A dry run prints `dry run: would fast-forward …`, `dry run: would merge … cleanly` or `dry run: CONFLICT merging …`, and a would-be conflict also exits 4.

Errors: `INVALID_ARGUMENT` (`<from>` equals `<into>`), `BRANCH_NOT_FOUND`, `DIRTY_WORKSPACE`, `HEAD_MOVED`, `MERGE_IN_PROGRESS`, `IGNORED_FILES_IN_THE_WAY`, `LOCKED`.

Guide: [branches and merges](/guides/branches-and-merges/).


## `clade update`

Bring the project's upstream (the template it follows) into a branch with the same merge as `clade merge`, or roll a template commit out to every fork with `--all-forks-of`. Needs an actor, also for `--dry-run`. There is no `--from`: the source is always the upstream.

```text
clade update <project> [-b <branch>] [--rev <rev>] [--expected-head <sha>]
             [-m <message>] [--dry-run]
             [--take-upstream <path>]... [--keep-own <path>]...
       clade update <project> [-b <branch>] [--rev <rev>] --skip -m <reason>
       clade update --all-forks-of <template> [-b <template-branch>] [--rev <rev>]
             [--recursive] [--only <pattern>]... [--jobs <n>] [--dry-run]
             [--conflicts-to-branch <name> | --leave-conflicts]
             [-m <message>] [--limit <n>]
```

| Flag | Meaning |
|---|---|
| `--all-forks-of <template>` | Update every fork of this template to its head (or --rev); -b names the template branch. |
| `-b, --branch <branch>` | Branch to use; HEAD refers to its head. (default main) |
| `--conflicts-to-branch <name>` | With --all-forks-of: update a conflicting project on a new branch of this name, leaving main untouched. |
| `--dry-run` | Report the outcome without changing the workspace, refs or merge state. |
| `--expected-head <sha>` | Require the last observed full 40-hex head SHA; mismatch gives HEAD_MOVED (exit 3). |
| `--jobs <n>` | With --all-forks-of: projects updated at once; 1–32. (default 4) |
| `--keep-own <path>` | Keep the project's version of this file, or folder if it ends in /, for this update only; repeatable. |
| `--leave-conflicts` | With --all-forks-of: leave conflict markers in main, like a single update. |
| `--limit <n>` | With --all-forks-of: most project lines to print, 1–10000; problems come first. (default 1000) |
| `-m <message>` | Commit message (default: Update from &lt;upstream&gt; (&lt;short&gt;)); with --skip, the required reason. |
| `--only <pattern>` | With --all-forks-of: only projects matching this gitignore-style pattern; repeatable. |
| `--recursive` | With --all-forks-of: also update forks of forks, after their parent. |
| `--rev <rev>` | Upstream commit to bring in instead of its head: HEAD, HEAD~N (1–10000) or a 7–40 lowercase hex SHA on the upstream branch. |
| `--skip` | Decline the upstream change on the record (needs -m &lt;reason&gt;); changes no files. |
| `--take-upstream <path>` | Take the upstream's version of this file, or folder if it ends in /, for this update only; repeatable. |

Examples:

```bash
clade update apps/hr-portal
clade update apps/hr-portal --dry-run
clade update apps/hr-portal --take-upstream package-lock.json
clade update apps/hr-portal --skip -m 'uses webpack, not Vite'
clade update --all-forks-of templates/react --dry-run
clade update --all-forks-of templates/react --conflicts-to-branch react-fix
```

Single project:

```text
updated apps/hr-portal from templates/react (b87d66ae6e63): new head 1f48242cb580ceaf60bd0d1891052994263840c2
kept (owned): src/theme.css
template changes (1):
  b87d66ae6e63  Fix build output path
1 file changed (+1 -1)
  M vite.config.ts (+1 -1)
```

`already up to date: templates/react (…) is in apps/hr-portal` when there is nothing new. A conflict exits 4:

```text
CONFLICT updating apps/shop from templates/react (b87d66ae..1aa7b96a)
  content  vite.config.ts
template changes (1):
  1aa7b96a15a2  Add plugins array
workspace: /srv/clade/apps/shop
```

- An update is never a fast-forward. The commit has `Clade-Op: update` and `Clade-Updated-From`.
- Paths in the project's `.clade-own` keep the project's version and are reported as `kept (owned)`.
- `--skip -m <reason>` writes a commit that declines the change (`Clade-Op: update-skip`), changing no files.
- `--take-upstream` and `--keep-own` settle single paths. During an update in progress they settle the named files in place.

Rollout, `--all-forks-of`:

```text
rolling out templates/react@main b87d66ae6e63 to 3 forks
up-to-date         apps/hr-portal
skipped            apps/old-crm     DIRTY_WORKSPACE (1 file)
updated            apps/sales-dash  new head ac66bd64d50f
3 forks: 1 updated, 1 up to date, 0 conflicts, 1 skipped
```

Usage rules: `--all-forks-of` takes no project and can not be combined with `--skip`, `--take-upstream`, `--keep-own` or `--expected-head`. `--recursive`, `--only`, `--jobs`, `--conflicts-to-branch`, `--leave-conflicts` and `--limit` need `--all-forks-of`. The two conflict policies can not be combined. Exit codes of a rollout: 1 or 3 (`ROLLOUT_INCOMPLETE`), 4 (conflicts), 0.

Errors: `NO_UPSTREAM`, `EMANCIPATED`, `INVALID_OWN_FILE`, `PATH_NOT_FOUND`, `REVISION_NOT_FOUND`, `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `ROLLOUT_INCOMPLETE`, and those of `merge`.

Guides: [taking template updates](/guides/taking-updates/), [rolling a fix out to every fork](/guides/rollouts/).

