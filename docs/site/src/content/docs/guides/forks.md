---
title: Fork two apps from a template
description: Fork a project from a template, see which apps came from it, who is behind, and who still lacks a fix.
---

A **template** is an ordinary project that other projects are forked from. There is nothing to mark: a project is a template as soon as it has a fork.

## Fork a project

You’ll create a dashboard template and two apps that remember it as their upstream. Use a fresh demo store so you can reuse the project names from the quick start. Run these commands in a new terminal, then keep it open for the update and rollout guides.

```bash
template_demo="$(mktemp -d)"
export CLADE_ROOT="$template_demo/store"
export CLADE_ACTOR=user:demo
clade init --pattern 'apps/*/' --pattern 'templates/*/'
clade create templates/dashboard
printf 'date_format=MM/DD/YYYY\n' > "$CLADE_ROOT/templates/dashboard/settings.conf"
clade commit templates/dashboard -m "Add default date format"

clade fork templates/dashboard apps/sales-dash
clade fork templates/dashboard apps/hr-portal
clade forks templates/dashboard
cat "$CLADE_ROOT/apps/sales-dash/settings.conf"
```

Both apps should appear in `clade forks`, and the sales dashboard should contain the template’s date setting. Each app has its own folder and can now have its own commits. A later template commit reaches the apps when you run an update.

Continue to [Update one app from its template](/guides/taking-updates/).

## Who came from whom

`clade info` shows the lineage of one project:

```text
project: apps/sales-dash
workspace: /srv/clade/apps/sales-dash
head: ae64559d3646b53f85428ce0876e97e23e07a151
updated: 2026-12-19T11:02:28Z
forked from: templates/dashboard@5c4a1d830037
parent: templates/dashboard@main
upstream: templates/dashboard@main
branches:
  …
```

On a template it shows `forks: <n>`. `clade forks` lists them:

```bash
clade forks templates/dashboard
```

```text
PROJECT          FORKED AT     BEHIND  STATE         UPDATED
apps/hr-portal   5c4a1d830037  1       follows       2026-12-19T11:02:37Z
apps/old-crm     5c4a1d830037  1       follows       2026-12-19T11:02:37Z
apps/sales-dash  5c4a1d830037  1       follows       2026-12-19T11:02:36Z
3 forks: 0 up to date, 3 behind
```

| Column | Meaning |
|---|---|
| `FORKED AT` | The parent commit the fork started from. |
| `BEHIND` | Commits the parent branch has that the fork's `main` lacks (`1000+` past a thousand). `-` when it does not apply. |
| `STATE` | `follows`, `updating` (an update from the parent is in progress), `emancipated` or `deleted`. |
| `UPDATED` | When the fork's `main` last changed. |

Useful variants:

```bash
clade forks templates/dashboard --behind           # only forks that are behind
clade forks templates/dashboard --recursive        # forks of forks too, with a DEPTH column
clade forks templates/dashboard --include-emancipated --include-deleted
clade forks templates/dashboard -b next            # forks whose parent branch is next
clade forks --templates                        # every template, with counts
```

A grandchild is behind **its own** upstream, not the top template: a fix reaches it in two hops.

### The whole fleet

```bash
clade forks --templates
```

```text
TEMPLATE         FORKS  UP TO DATE  BEHIND  UPDATING  EMANCIPATED
templates/dashboard  3      0           3       0         0
```

## Who still lacks a fix?

```bash
clade forks templates/dashboard --missing e5f6a7b8c9d0
```

```text
PROJECT          STATE
apps/hr-portal   updating (conflict, 2 files) since 2026-12-12 by agent:fixer-3
apps/old-crm     not updated (DIRTY_WORKSPACE in rollout 2026-12-12T10:00Z)
apps/legacy-ui   skipped 2026-12-12 by user:sahil: "uses webpack, not Vite"
apps/tiny-tool   emancipated 2026-11-30: "full redesign"
4 of 82 forks don't have e5f6a7b8c9d0
```

This is a **sign-off list**: every fork shows until it has the commit or has declined it on the record. Each fork is in the first of these states that applies:

| State | Meaning |
|---|---|
| `has it` | The commit is in the fork's `main` history. Listed only with `--all`. |
| `skipped` | An `update --skip` declined it. Shows when, who and why. Counts as missing. |
| `updating` | An update that brings it is in progress on `main`. |
| `on branch <b>` | A branch of the fork has the update but it is not merged yet (left by a rollout with `--conflicts-to-branch`). |
| `emancipated` | The fork does not follow its parent. |
| `not updated` | None of the above, with the reason the latest rollout recorded, for example `DIRTY_WORKSPACE`. |

`--behind`, `--include-emancipated` and `--include-deleted` do not apply with `--missing`.

`<rev>` is any commit of the template that is reachable from it (`HEAD` is the head of `-b`).

## Paging

`forks` lists 200 rows by default (`--limit` 1 to 1000). When more remain, a `note:` on stderr gives the exact command with `--cursor`. The last line of the table always counts every matching fork, not just the page.

## It is always read from history

Everything `forks` shows is read from the projects' own commits, so it can not drift from what happened. The small cache under `.store/lineage/` only saves time, and is rebuilt when it is missing or wrong. See [templates and forks (concepts)](/concepts/templates-and-forks/).

## Next

- [Take a template's changes](/guides/taking-updates/) into one fork.
- [Roll a fix out](/guides/rollouts/) to all of them.
