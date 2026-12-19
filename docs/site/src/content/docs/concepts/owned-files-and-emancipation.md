---
title: Owned files and emancipation
description: Two ways for a fork to step back from its template without rewriting history, and how they differ from export.
---

Some apps change so much that template updates only get in the way. Every update brings conflicts because the app rewrote the same files. There are two ways to step back, and neither rewrites history.

## Level 1: own some files

List paths in a file called `.clade-own` at the project's root, in gitignore syntax, and commit it. `update` then keeps the project's version of those paths (content, deletion and mode) and never conflicts on them.

```text
# our own theme and settings; templates must not touch them
src/theme.css
config/
!config/shared.json
```

- The last matching line wins, and a line that matches a folder matches what is inside it. `!path` takes a path back.
- `.clade-own` is **versioned**, so the owner's rules travel with the project. It is itself always owned, so a template's `.clade-own` never reaches its forks.
- `update` and `info` show the owned paths. `status` warns when the file does not parse (`note: .clade-own in the head doesn't parse: …`). A file that does not parse never blocks a commit, only `update` (`INVALID_OWN_FILE`).
- For one update only, you can also settle single files with `--take-upstream <path>` or `--keep-own <path>`.
- A pushed merge from the upstream that changes an owned path is refused (`OWNED_PATH_CHANGED`).

## Level 2: stop following the parent

```bash
clade emancipate apps/tiny-tool -m "full redesign, the template no longer fits"
clade update apps/tiny-tool      # EMANCIPATED, with the command to undo it
clade rejoin apps/tiny-tool      # follow the original parent again
```

`emancipate` writes **one commit** on `main`. It has the head's own tree (no file changes) and records who decided it and why. The reason is required.

While emancipated:

| Where | Effect |
|---|---|
| `forks` | The project is hidden unless you add `--include-emancipated`. It is never behind. |
| `forks --missing` | Shown as `emancipated <date>: "<reason>"`. |
| `update` | Refused with `EMANCIPATED`, with `clade rejoin` as the command hint. |
| `info` | `upstream: none (emancipated <date> by <actor>: "<reason>")`. |
| Rollouts | Left out and counted. |
| `clade clone` | No `upstream` remote. |
| The project's own forks | Unaffected. It is still their parent. |

`rejoin` writes another commit with the head's own tree and says how many parent commits the project lacks. Catching up is an ordinary `clade update`.

There is no switching to a different parent. Start a fresh fork of the new template and move the work over.

## What stays the same

After emancipation the project is in the same store, still shares storage, keeps all of its history (including the template commits it was born with), and works with branches, commits and merges as before.

## Emancipation is not export

| | Emancipation | Export |
|---|---|---|
| The app | Stays in GitClade | A **copy** leaves |
| Effect | Stops getting family updates | The original stays in the family |
| After | Shown in `forks` as emancipated | GitClade does not watch the copy |
| Undo | `clade rejoin` | Not applicable: it is a one-way copy |

Moving out for good: [`clade push`](/guides/getting-apps-out/) with history, then `clade delete` the original. Deletes are soft.

Guide: [leaving and rejoining](/guides/leaving-and-rejoining/).
