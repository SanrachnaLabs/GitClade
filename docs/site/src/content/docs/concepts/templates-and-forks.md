---
title: Templates and forks
description: How a fork remembers its parent, what upstream, behind and template mean, and how lineage is read from history so it never goes out of date.
---

## Genes

Forking is the main reason to use GitClade. A fork does not just copy files. It remembers where it came from, and that link lets fixes flow down. We call everything a project inherits from its parents its **genes**: history, fixes and upgrades.

## Terms

| Term | Meaning |
|---|---|
| **Fork** | A project made with `clade fork <source> <project>`. History and objects are shared with the source, not copied. |
| **Parent** | The project and branch a fork was forked from, as its fork commit records. A fork has exactly one parent, forever. |
| **Upstream** | The parent, **while the project follows it**. An [emancipated](/concepts/owned-files-and-emancipation/) project has a parent but no upstream. |
| **Template** | Any project that has at least one fork. Templates are ordinary projects, not marked specially. |
| **Child** | A project whose parent is a given project. |
| **Behind** | The number of commits the upstream branch has that the fork's `main` lacks. Shown up to `1000+`. |

## How a fork is made

`clade fork templates/react apps/sales-dash` writes a first commit on the new project's `main` whose tree is the template commit's tree and whose **parent is the template commit**. Lineage is therefore ordinary git history. That is why `clade log apps/sales-dash` continues into the template's history, and why Git stores the shared files once.

The fork commit carries trailers (`Clade-Op: fork` and `Clade-Forked-From: <project>@<branch>@<sha>`). Only `main` is created in the new project. The source's other branches are not copied, and uncommitted changes in the source workspace are not included.

## Lineage is read from history

A project's lineage comes from its own `main`, walked first-parent from the head, newest first:

1. The first `emancipate` or `rejoin` commit found says whether the project follows its parent.
2. The first `fork` commit found names the parent and ends the walk.
3. A root commit reached first means the project was not forked.

Pushed commits (from plain git) carry no `Clade-*` trailers, so they can not fake a fork, emancipate or rejoin.

A small cache under `.store/lineage/` only saves time. It is never trusted over history, and it is rebuilt when missing or wrong. `clade verify` reports a cache that disagrees with history (`stale_lineage`, info) and `clade maintain` rewrites it.

## The questions lineage answers

```bash
clade info apps/sales-dash            # parent, upstream, forks: N
clade forks templates/react           # who came from this, and how far behind is each?
clade forks templates/react --behind  # only the ones that are behind
clade forks --templates               # every template, with counts
clade forks templates/react --missing <commit>   # who still lacks this fix?
```

See [templates and forks](/guides/forks/) for a worked example.

## How a fix reaches a fork

1. Land the fix in the template (a normal `commit`).
2. `clade forks templates/react` shows each fork's `BEHIND` count.
3. A fork takes it with [`clade update`](/guides/taking-updates/): a merge whose source is always the fork's upstream.
4. Or take it everywhere at once with [`clade update --all-forks-of`](/guides/rollouts/).

An update is a merge, so it has the same safety rules as `merge`: the workspace must be clean, `--expected-head` is honoured, and conflicts are left as markers. A fork can decline a change on the record with `--skip`, and keep files forever with [`.clade-own`](/concepts/owned-files-and-emancipation/).

## Fixes can not flow up yet

Today a fix found in a fork has to be copied into the template by hand. A `clade propose` command is an idea, not a plan. See the [roadmap](/project/roadmap/).
