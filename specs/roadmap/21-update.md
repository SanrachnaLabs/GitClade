# 21 — `clade update`: bring an upstream change into one project

Status: **done** · Size: **L** · Depends on: 20 · Milestone 2 (genes)

**What is built.** Everything below, with these decisions where the first plan
was silent. The merged text of this spec is in `02-commands.md`, `clade
update`; `internal/ownfile` holds the `.clade-own` parser that spec 23 reuses.

- `merge` and `update` share one core (`mergeInto`); `merge` is unchanged.
- Owned paths and `INVALID_OWN_FILE` are implemented here, because `update`
  needs them; spec 23 (now built) added `emancipate`, `rejoin`, `info`'s owned
  list and the `status` warning about a bad file. In `.clade-own` the last matching
  line wins and a line that matches a folder matches what is in it, so the
  `!` re-include of spec 23's example works (gitignore itself can't do that).
- `--take-upstream` and `--keep-own` take the named side for every file at that
  path, also where nothing conflicted; the longest name wins, and a named path
  wins over `.clade-own`.
- After a conflict, `update <project> --take-upstream <path>` (or
  `--keep-own`) settles just those paths **in place** for the update in
  progress, so the lockfile hint below runs as printed. It takes `F` from the
  merge state, rewrites the named files in the workspace (content and mode, or
  removes them), drops their conflicts from the merge state, and leaves every
  other file, markers and the user's edits alike, alone. `--rev` must be left
  out or name that same `F`, else `MERGE_IN_PROGRESS`. Outcome `resolved`
  (exit 0) when no conflict is left, else `conflict` (exit 4). Without a named
  path, `update` is `MERGE_IN_PROGRESS` as ever; so is `--skip`.
- The `diff` hint on a conflict names the first conflicted path that isn't a
  lockfile.
- `--rev` resolves in the upstream project and must also lie on the upstream
  branch.
- `EMANCIPATED`'s hint names `clade rejoin` (spec 23, built) as a command
  hint (`argv`).

## Why

When a template gets a fix (a security patch, a dependency bump, a broken
build config), its forks should be able to take it in one command, keeping
their own edits. Because a fork shares history with its template, this is
an ordinary three-way merge. It must behave **exactly like `clade merge`**,
so there's no second conflict model to learn.

## Command

```text
clade update <project> [-b <branch>] [--rev <rev>] [--expected-head <sha>]
             [-m <message>] [--dry-run]
             [--take-upstream <path>]... [--keep-own <path>]...
clade update <project> [-b <branch>] [--rev <rev>] --skip -m <reason>
```

Merges the upstream's committed head (spec 20) into branch `-b` (default
`main`) of `<project>`.

- **Source.** Always the project's upstream: its parent project and branch.
  There is no `--from`: switching to a different template is out of scope
  (spec 50). A project without a parent is `NO_UPSTREAM`; an emancipated one
  is `EMANCIPATED`.
- `--rev` picks an older upstream commit than the head. It must be
  reachable from the upstream branch, else `REVISION_NOT_FOUND`.
- Updating a non-main branch uses `main`'s upstream. This is how a rollout
  puts a conflicting update on a branch (spec 22).

### Algorithm

This is `clade merge` (02) with `I` = the target branch head and `F` = the
upstream commit. Steps 2–4 of `merge` apply unchanged: project lock shared,
target branch lock exclusive, `--expected-head`, `MERGE_IN_PROGRESS`,
`DIRTY_WORKSPACE`, `IGNORED_FILES_IN_THE_WAY`. Then:

- `F` reachable from `I`: **already up to date**.
- Otherwise run `git merge-tree --write-tree -z --name-only --messages I F`.
  An update is never a fast-forward. (`I` contains the fork commit, which `F`
  never does.)
- **Owned paths** (spec 23): for every path matched by the target's
  `.clade-own` (read from `I`'s tree), the result takes `I`'s entry, or no
  entry if `I` has none. Conflicts on owned paths are dropped. They're
  reported as `kept (owned)`.
- `--keep-own <path>` and `--take-upstream <path>`: for this update only,
  the result takes `I`'s or `F`'s entry for that path (a file, or a folder
  prefix ending in `/`). They resolve conflicts on those paths without
  editing markers. A path given to both is `INVALID_ARGUMENT`. A path
  matching nothing is `PATH_NOT_FOUND`.
- **Clean:** update the workspace, write a commit with parents `[I, F]`,
  `Clade-Op: update` and `Clade-Updated-From: <project>@<branch>@<F>`, then
  compare-and-swap (CAS) the ref from `I` to the new commit. Default message:
  `Update from templates/react (e5f6a7b8c9d0)`.
- **Conflicts:** as `merge`. The merge state file (01 §6) gets
  `"op": "update"` and `"source": {"project", "branch"}`; the workspace
  gets markers labelled `<<<<<<< <branch>` and `>>>>>>> <upstream project>`.
  Exit code 4. The next `clade commit` on that branch finishes it with
  `Clade-Op: update` and `Clade-Updated-From`. `restore --rev HEAD --discard`
  aborts.
- `--dry-run` prints the result and changes nothing; a would-be conflict
  exits 4.

### What the agent sees on a conflict

An agent resolving an update needs to know **why** the template changed,
not only the two versions:

```text
CONFLICT updating apps/hr-portal from templates/react (1a2b3c4d..e5f6a7b8)
  content        vite.config.ts
  content        package-lock.json
kept (owned): src/theme.css
template changes (2):
  e5f6a7b8c9d0  Fix build output path for Vite 6
  c11d0a4e7f21  Bump vite to 6.0.3
workspace: /srv/clade/apps/hr-portal
hint: see what the template changed:  clade diff templates/react --from 1a2b3c4d --to e5f6a7b8 --path vite.config.ts --patch
hint: lockfile conflict: take one side, then regenerate it:  clade update apps/hr-portal --take-upstream package-lock.json
hint: resolve the markers, then:      clade commit apps/hr-portal -m 'Update from templates/react'
hint: to abort:                       clade restore apps/hr-portal --rev HEAD --discard
```

- `template changes` lists upstream commits in `merge-base(I, F)..F`, newest
  first, at most 10 (then `… and N more`).
- The lockfile hint appears when a conflicted path's base name is
  `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `bun.lockb`,
  `Cargo.lock`, `poetry.lock`, `uv.lock` or `go.sum`.
- `diff` on the template with `--from <merge-base>` is allowed: the merge
  base is reachable in the template.

### `--skip`: declining a change on the record

Some projects have diverged so far that a template change doesn't apply.
`--skip -m <reason>` records "we saw this and declined it":

- Writes a commit with **tree = `I`'s tree**, parents `[I, F]`,
  `Clade-Op: update-skip`, `Clade-Updated-From` and the reason as the message
  body (`-m` is required: `INVALID_ARGUMENT` without it). Like git's
  `merge -s ours`.
- Files don't change, so the workspace is untouched and may be dirty.
- After it, `F` counts as merged: `forks --behind` no longer counts those
  commits, the next update doesn't raise the same conflict, and
  `forks --missing` shows `skipped` with the reason.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `NO_UPSTREAM` | | The project isn't a fork | "`<project>` wasn't forked from anything, so it has nothing to update from. To merge a branch, use `clade merge`." |
| `EMANCIPATED` | | The project doesn't follow its parent (spec 23) | "`<project>` stopped following `<parent>` on `<date>`: \"<reason>\". To follow it again: `clade rejoin <project>`." |

`MERGE_IN_PROGRESS` gains detail: when the in-progress merge is an update,
the message says "an update from `<upstream>` is in progress since `<time>`,
started by `<actor>`".

## JSON

As `merge`, plus `source` `{project, branch, commit}`, `merge_base`,
`upstream_changes` (`[{sha, subject}]`, at most 10, then
`upstream_changes_omitted`), `kept_owned` (paths), `taken_upstream`,
`kept_own` (paths), and `outcome` gains `skipped`.

## Changes to existing specs

- 00: command table gains `update` (group "Branches", beside `merge`).
- 01 §5: trailer `Clade-Updated-From: <project>@<branch>@<sha>`; ops
  `update`, `update-skip`.
- 01 §6: merge state gains optional `op` and `source`.
- `status` shows `updating from <upstream>` instead of `merging <branch>`.
- `commit` finishing an update writes the update trailers.

## Tests

- Clean update keeps the app's own edits and applies the template's.
- Conflict leaves markers, `status` shows updating, `commit` finishes with
  `Clade-Op: update`; abort restores.
- Owned path changed upstream: kept, reported, no conflict.
- `--take-upstream` and `--keep-own` resolve conflicts on those paths and
  nowhere else.
- `--skip`: tree unchanged, the next update says already up to date,
  `forks --missing` says skipped.
- Second update after a first: only new template commits are merged
  (merge base moved).
- Update of a grandchild takes its own parent's head, not the top template's.
- `NO_UPSTREAM`, `EMANCIPATED`, `--rev` outside upstream.
- Running `update` twice after success: "already up to date", exit 0.

## Done when

One command brings a template fix into a project, keeps the project's own
edits, handles conflicts exactly like `merge`, and can decline a change with
a recorded reason.
