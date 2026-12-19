---
title: Leaving and rejoining
description: Stop a project following its template with clade emancipate, follow it again with clade rejoin, and keep single files with .clade-own.
---

Two tools, from lightest to heaviest. Neither rewrites history.

## Own a few files: `.clade-own`

Create `.clade-own` at the project's root, in gitignore syntax, and commit it:

```text
src/theme.css
config/
!config/shared.json
```

From then on `clade update` keeps the project's version of these paths and never conflicts on them. See what is owned:

```bash
clade info apps/shop        # shows "owned (.clade-own):" with the patterns
```

`!path` takes a path back. The last matching line wins. The file is always owned itself.

## Stop following the parent: `emancipate`

```bash
clade emancipate apps/tiny-tool -m "full redesign, the template no longer fits"
```

```text
emancipated apps/old-crm from templates/react: new head d540f39dd5d1d1c215497c1b8eb04e62743f4289
reason: full redesign
hint: to follow it again: clade rejoin apps/old-crm
```

- `-m` is **required**. The reason is the point: it is what `info`, `forks --include-emancipated` and `forks --missing` show later.
- It adds **one commit** on `main` with the head's own tree. No files change, so the workspace is untouched and may be dirty.
- It needs an actor. `--expected-head <sha>` guards against a moved head.
- Running it again prints `already emancipated since <date> by <actor>: "<reason>"`, writes nothing and exits 0. That check comes before `--expected-head`, so a retry after success always works.
- A project that was not forked is `NO_UPSTREAM`. A merge or update in progress on `main` is `MERGE_IN_PROGRESS`: finish or abort it first.

What changes while emancipated:

```bash
clade update apps/tiny-tool                       # EMANCIPATED, with "clade rejoin" as the next step
clade forks templates/react                       # hidden
clade forks templates/react --include-emancipated # shown, state emancipated, BEHIND -
```

```text
PROJECT          FORKED AT     BEHIND  STATE         UPDATED
apps/hr-portal   5c4a1d830037  0       follows       2026-12-19T11:02:38Z
apps/old-crm     5c4a1d830037  -       emancipated   2026-12-19T11:02:39Z
apps/sales-dash  5c4a1d830037  0       follows       2026-12-19T11:02:39Z
3 forks: 2 up to date, 0 behind, 1 emancipated
```

The fork commit and the template's history stay in the project, and `clade log` still shows them. Projects forked **from** the emancipated project are unaffected: it is still their parent.

## Follow again: `rejoin`

```bash
clade rejoin apps/old-crm
clade update apps/old-crm        # catch up on everything missed
```

```text
rejoined apps/old-crm to templates/react: new head e365611de839aa69bdb8069192203eb5dbc32a51
behind: 1 commit
hint: catch up: clade update apps/old-crm
```

- It writes one more commit with the head's own tree. `-m` is an optional note (the commit body). The subject is `Rejoin <parent>`.
- A project that is not emancipated prints `already follows <parent>` and writes nothing (exit 0).
- A project can only rejoin its **original** parent. There is no switching to a different template: fork the new template and move the work over.

## Which one should I use?

| Situation | Use |
|---|---|
| The project rewrote a few files, takes everything else | `.clade-own` |
| One template change is wrong for this project, once | `update --skip -m <reason>` |
| Update conflicts every time, the template no longer fits | `emancipate` |
| The project is moving to its own repository | [`push`](/guides/getting-apps-out/), then delete the original |

## Emancipation is not export

An emancipated project stays in the store and stops listening. An exported project is a copy that leaves. See [owned files and emancipation](/concepts/owned-files-and-emancipation/).
