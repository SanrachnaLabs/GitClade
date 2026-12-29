---
title: Roll out a template fix
description: Use clade update --all-forks-of to bring a template commit to every fork safely, with dry runs, conflict policies, skip reasons and reruns.
---

Continue in the demo store from [Update one app from its template](/guides/taking-updates/). The HR portal already has the date-format fix. Preview the rollout to see which apps still need it.

```bash
clade update --all-forks-of templates/dashboard --dry-run
```

Expect the HR portal to be up to date and the sales dashboard to be marked `would update`. Apply the rollout, then verify the sales dashboard’s setting.

```bash
clade update --all-forks-of templates/dashboard
cat "$CLADE_ROOT/apps/sales-dash/settings.conf"
```

The file should now contain `date_format=YYYY-MM-DD`. For each fork, the rollout reports whether it updated, was already up to date, had a conflict, or was skipped. Set an actor for both the preview and the real run.

## Always dry-run first

```text
dry run: rolling out templates/dashboard@main b87d66ae6e63 to 3 forks
up-to-date         apps/hr-portal
would update       apps/old-crm
would update       apps/sales-dash
3 forks: 2 would update, 1 up to date, 0 would conflict, 0 would skip
hint: run it again without --dry-run to apply it
```

A dry run classifies every project and changes nothing: no workspace, ref, branch, merge state or record.

## A real run

```text
rolling out templates/dashboard@main b87d66ae6e63 to 3 forks
up-to-date         apps/hr-portal
skipped            apps/old-crm     DIRTY_WORKSPACE (1 file)
updated            apps/sales-dash  new head ac66bd64d50f
3 forks: 1 updated, 1 up to date, 0 conflicts, 1 skipped
error: ROLLOUT_INCOMPLETE: 1 of 3 forks skipped (1 DIRTY_WORKSPACE)
  apps/old-crm: DIRTY_WORKSPACE
hint: Fix the skipped projects (listed above), then run the same command again; finished projects are left alone.
hint: see who still lacks it:  clade forks templates/dashboard --missing b87d66ae
```

How it behaves:

1. **The template commit is resolved once and printed first.** Every project gets exactly that commit, even if the template moves while the rollout runs. `--rev` picks another commit on the template branch (`-b`, default `main`).
2. **Which projects.** The direct children of the template (as `clade forks` lists them). `--recursive` adds forks of forks after their parent, updating from the parent's new head. `--only <pattern>` (repeatable, gitignore-style patterns on the project path) keeps matching projects. Emancipated and deleted forks are left out and counted.
3. **Parallelism.** `--jobs <n>` projects at once (default 4, at most 32). Each project takes only its own locks and releases them before the next, so rollouts of different templates run side by side.
4. **Safety first.** Conflicts are found by `merge-tree` **before anything is written**.

## Conflict policies

| Flag | A conflicting project |
|---|---|
| (default) | Left exactly as it was. Printed as `conflict  <project>  (2 files, left unchanged)`. |
| `--conflicts-to-branch <name>` | The update happens on a new branch `<name>` of that project, made from its `main`. Markers are in the branch's workspace and `main` is untouched. Printed as `conflict → branch  <project>  <name> (2 files)`. |
| `--leave-conflicts` | Markers are left in `main`, like a single `clade update`. |

The last two can not be combined. An agent resolves a conflict branch the normal way:

```bash
clade commit apps/hr-portal -b date-format-fix -m "Resolve template update"
clade merge apps/hr-portal date-format-fix
```

If the branch `<name>` exists already and holds this update, the result is `conflict → branch <name> (already)` and nothing changes. Any other branch of that name is `BRANCH_EXISTS`, and the project is skipped.

## Results per project

| Result | When | What changes |
|---|---|---|
| `updated` | Clean merge | `main` gets the update commit. Owned paths apply as in a single update. |
| `up-to-date` | The commit is already in `main` | Nothing. |
| `conflict` | Conflicts under the default policy | Nothing. |
| `conflict → branch <name>` | Conflicts with `--conflicts-to-branch` | The branch. |
| `conflict (markers left)` | Conflicts with `--leave-conflicts` | Markers in `main`. |
| `skipped` | The project could not be updated | Nothing. The reason is printed and recorded. |

A project is skipped with `DIRTY_WORKSPACE`, `MERGE_IN_PROGRESS`, `LOCKED` (after `--lock-timeout`), `WORKSPACE_MISSING`, `IGNORED_FILES_IN_THE_WAY`, `BRANCH_EXISTS` or `INVALID_OWN_FILE`, or, rarely, the code of another failure of that project. The others go on.

## Exit code

In this order:

| Exit | When |
|---|---|
| 1 | `ROLLOUT_INCOMPLETE`: some project was skipped for a reason other than `LOCKED` |
| 3 | `ROLLOUT_INCOMPLETE`, but every skip was `LOCKED`: retry later |
| 4 | Some project conflicted (and nothing was skipped) |
| 0 | Everything updated or up to date |

## Rerun to retry

Running the **same command again** is how to retry. Updated projects are now up to date, so only the conflicted and skipped ones are tried again. Nothing is rolled back, because each project's update is its own ref update.

## Who still lacks the fix?

```bash
clade forks templates/dashboard --missing e5f6a7b8
```

The answer explains each missing project from the **rollout record** that every real run writes to `.store/rollouts/<template>/<time>.json`. The record only explains. Nothing reads it to decide what to change. `clade maintain` removes records older than 90 days. See [templates and forks](/guides/forks/).

## Many lines

`--limit` (default 1000) bounds the printed lines. When more projects are planned, lines for conflicts and skips come first, and a note says how many were shown. The summary always counts every project.

## JSON

With `--json`, each project is one object, and the last line is a summary object. See [JSON output](/reference/json-output/).

## Who does what

A good division: an operator (or a `system:` actor) runs the dry run and the rollout. Agents resolve the conflict branches. A nightly job runs `clade forks --templates` and `clade forks <template> --behind` to alert on drift.
