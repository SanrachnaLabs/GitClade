---
title: Update one app from its template
description: Bring a template's new commits into a fork with clade update. Conflicts, lockfiles, take-upstream and keep-own, declining a change with skip.
---

Use the demo store from [Fork two apps from a template](/guides/forks/). Change the template’s date format, commit it, and apply it to the HR portal. The sales dashboard will receive the same change in the rollout guide.

```bash
printf 'date_format=YYYY-MM-DD\n' > "$CLADE_ROOT/templates/dashboard/settings.conf"
clade commit templates/dashboard -m "Use ISO date format"

clade update apps/hr-portal --dry-run
clade update apps/hr-portal
cat "$CLADE_ROOT/apps/hr-portal/settings.conf"
```

The dry run reports what would happen. After the real update, the HR portal’s file should contain `date_format=YYYY-MM-DD`. The sales dashboard still uses the old format until you [roll out the fix](/guides/rollouts/).

`update` is `merge` with the template's head as the source, so it has the same safety rules and the same conflict handling:

- The workspace must be clean (`DIRTY_WORKSPACE`).
- A lock is taken on the target branch only.
- `--expected-head <sha>` guards against a head that moved (`HEAD_MOVED`).
- An update is never a fast-forward. It is a merge commit with `Clade-Op: update` and `Clade-Updated-From`, and the default message `Update from templates/dashboard (e5f6a7b8c9d0)`. `-m` replaces it.
- If the fork already has the commit: `already up to date: templates/dashboard (…) is in apps/hr-portal`, exit 0.

There is no `--from`: the source is always the fork's **upstream**. A project made with `create` has no upstream (`NO_UPSTREAM`). An emancipated one is refused with `EMANCIPATED`, and the hint is `clade rejoin`.

## Options

| Flag | Effect |
|---|---|
| `-b <branch>` | Update this branch (default `main`). A non-main branch updates from the upstream of `main`. |
| `--rev <rev>` | Bring in an older upstream commit instead of its head. It must be on the upstream branch (`REVISION_NOT_FOUND`). |
| `--dry-run` | Report the outcome and change nothing. A would-be conflict exits 4. |
| `--take-upstream <path>` | Take the template's version of this file (or folder if the path ends in `/`) for this update only. Repeatable. |
| `--keep-own <path>` | Keep the project's version of this file or folder for this update only. Repeatable. |
| `--skip -m <reason>` | Decline the change on the record. |

## Conflicts

Conflicts work as in `merge`: markers go into the workspace, the exit code is **4**, and `status` shows `updating from <upstream>`. The output also lists what the template changed, so you learn **why** it changed:

```text
CONFLICT updating apps/shop from templates/dashboard (b87d66ae..1aa7b96a)
  content  vite.config.ts
template changes (1):
  1aa7b96a15a2  Add plugins array
workspace: /srv/clade/apps/shop
hint: see what the template changed:  clade diff templates/dashboard --from b87d66ae --to 1aa7b96a --path vite.config.ts --patch
hint: resolve the markers, then:      clade commit apps/shop -m 'Update from templates/dashboard'
hint: to abort:                       clade restore apps/shop --rev HEAD --discard
```

- `template changes` lists the template commits the fork lacks, newest first, at most 10, then `… and N more`.
- Resolve the markers, then `clade commit` finishes the update (`Clade-Op: update`).
- Abort with `clade restore <project> --rev HEAD --discard`.

### Lockfiles: take one side

When a conflicted path is a lockfile (`package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `bun.lockb`, `Cargo.lock`, `poetry.lock`, `uv.lock` or `go.sum`), the hint suggests taking one side and regenerating it:

```bash
clade update apps/shop --take-upstream package-lock.json
```

The same flag also **settles files in place while an update is in progress**. The other files, markers and your own edits stay as they are:

```bash
clade update apps/shop --take-upstream vite.config.ts
```

```text
settled paths of the update of apps/shop from templates/dashboard (1aa7b96a)
taken (upstream): vite.config.ts
all conflicts resolved
hint: finish with: clade commit apps/shop -m 'Update from templates/dashboard'
```

It exits 4 while conflicts remain and 0 once none do. Then run `commit`. While settling, `--rev` must be left out or name the update's own upstream commit.

`--take-upstream` and `--keep-own` take the named side for every file at that path, also where nothing conflicted. The longest matching path wins, and a named path wins over `.clade-own`. A path given to both flags is `INVALID_ARGUMENT`. A path that exists nowhere is `PATH_NOT_FOUND` (a folder needs its trailing `/`).

## Keep files forever: `.clade-own`

Paths listed in a project's `.clade-own` file keep the project's version through every update and never conflict. They are reported as `kept (owned)`:

```text
kept (owned): src/theme.css
```

See [owned files and emancipation](/concepts/owned-files-and-emancipation/).

## Decline a change: `--skip`

```bash
clade update apps/hr-portal --skip -m "uses webpack, not Vite"
```

```text
skipped the update of apps/hr-portal from templates/dashboard (e5f6a7b8c9d0): new head c4d1e2f3a4b5…
reason: uses webpack, not Vite
```

`--skip` writes a commit with the project's own tree and the template commit as second parent (`Clade-Op: update-skip`), like `git merge -s ours`. No files change, so the workspace is not touched and may be dirty. After it:

- the change counts as merged, so `forks --behind` stops counting it,
- the next update does not raise the same conflict,
- `forks --missing` shows the fork as `skipped`, with the reason.

`-m` is required with `--skip`, and it can not be combined with `--take-upstream` or `--keep-own`. It still refuses while a merge is in progress. If the fork already has the commit, it is `already up to date` and nothing is written.

## Errors you may meet

| Code | Meaning |
|---|---|
| `NO_UPSTREAM` | The project was not forked from anything. To merge a branch, use `clade merge`. |
| `EMANCIPATED` | It stopped following its parent. Run `clade rejoin <project>`. |
| `INVALID_OWN_FILE` | `.clade-own` does not parse. Fix the named line, commit, run the update again. |
| `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND` | The upstream was deleted since. |
| `MERGE_IN_PROGRESS` | An update (or merge) is already open on the branch. |
| `DIRTY_WORKSPACE`, `HEAD_MOVED`, `IGNORED_FILES_IN_THE_WAY` | As for `merge`. |

See [errors](/reference/errors/).
