# 23 — Emancipation: owned paths, leaving and rejoining

Status: **done** · Size: **M** · Depends on: 20, 21 · Milestone 2 (genes)

**What is built.** Everything below except one item for spec 30. The merged
text of this spec is in `02-commands.md` (`emancipate`, `rejoin`, and the notes
under `info` and `status`) and `01-storage.md` §5. Decisions where the first
plan was silent:

- Level 1 (owned paths) was built with spec 21. This spec added the owned
  patterns in `info` (`owned` in JSON, from the committed `.clade-own` of the
  branch selected with `-b`, default `main`; `owned_error` when it doesn't
  parse) and `status`'s warning: a `note:` (JSON `notes`) per bad file, for the
  head, the workspace (read from the staged tree, so only regular files), or
  both when it is the same file. A bad file is never an error outside `update`.
- **`OWNED_PATH_CHANGED` is not built.** It belongs to the git-native push
  (spec 30); the code does not exist yet, and nothing in `03-errors.md` lists
  it as usable. Spec 30 adds it with its check ("a pushed merge whose second
  parent comes from the upstream must leave owned paths as in its first
  parent") and the hint above.
- `emancipate` and `rejoin` share one path in `internal/engine/emancipate.go`.
  Order of checks, after the locks: project exists, `NO_UPSTREAM`, **already
  done (exit 0, before `--expected-head` and before the merge-in-progress
  check, so retrying after success always works)**, `HEAD_MOVED`,
  `MERGE_IN_PROGRESS` (a merge or an update on `main`).
- `-m` is checked in the engine (`INVALID_ARGUMENT`, exit 1, with an example
  hint), not as a required flag (which would be a usage error, exit 2). The
  reason follows the commit message rules, so `Clade-*` lines are rejected.
  `rejoin -m` is optional and becomes the commit's **body**; the subject is
  always `Rejoin <parent>` (the parent's project, `@<branch>` unless `main`).
- The lineage cache is written straight from the new state after the ref
  update (no walk); a failure is a `note:`.
- `rejoin`'s `behind` counts as `forks` does (capped at 1000 in JSON, with
  `behind_capped`), and is left out when the parent's branch is gone. For
  `already` outcomes it is reported too.
- The `EMANCIPATED` error's hint is now a command hint (`argv`
  `["clade","rejoin","<project>"]`).
- Existing tests that make emancipation commits by hand were kept: they test
  the reading side independently of the commands.

## Why

Some projects change so much that family updates get in the way: every
rollout conflicts on the same files, and the fleet report stays noisy. A
project needs two ways to step back:

- **Owned paths** ("some things are mine now"): keep taking updates, except
  for files the project owns.
- **Emancipation** ("no more updates"): stop following the parent entirely,
  on the record, reversibly.

**The one rule: a project can't change who its parents were.** History is
never rewritten. The fork commit and the template's history stay in the
project forever. Emancipation changes only what happens from now on.

## Level 1: owned paths

A project may contain a versioned file **`.clade-own`** at its root. It
lists paths, using gitignore syntax, that updates never change.

```gitignore
# our own look and settings
src/theme.css
src/config/
public/logo.svg
!src/config/shared.json      # still take the template's version of this one
```

- **`.clade-own` is always owned**, whether or not it lists itself. A
  template's own `.clade-own` never reaches its children through updates.
  A new fork **does** start with its parent's `.clade-own` (a fork copies
  the whole tree), and may edit it.
- The project's own commits may change owned files freely. Owned only means
  that *updates* don't.
- `update` and rollouts (specs 21, 22) take the project's version of every
  owned path: content, deletion and mode. Conflicts on owned paths can't
  happen. They're reported as `kept (owned)`.
- The file is read from the target commit `I`, never from the workspace or
  the template.
- Git-native pushes (spec 30): a pushed merge whose second parent comes from
  the upstream must leave owned paths as in its first parent. Otherwise the
  push fails with `OWNED_PATH_CHANGED`, listing the paths, with the hint
  `git checkout HEAD^1 -- <paths> && git commit --amend --no-edit`.
- Invalid syntax in `.clade-own` fails updates with `INVALID_OWN_FILE`
  (naming the line). A plain commit of a bad file is allowed (it's content),
  and `status` warns about it.

No new command: owning a path is editing a file and committing it. `info`
shows the owned patterns.

## Level 2: emancipate and rejoin

```text
clade emancipate <project> -m <reason> [--expected-head <sha>]
clade rejoin <project> [-m <message>] [--expected-head <sha>]
```

### `emancipate`

- The project must have a parent (`NO_UPSTREAM`). `-m` is required: the
  reason is the point.
- Writes a commit on `main` with **tree = head's tree**, parent = head,
  `Clade-Op: emancipate`, `Clade-Emancipated-From: <parent project>@<branch>`,
  subject `Emancipate from templates/react` and the reason as the body.
- Files don't change, so the workspace is untouched and may be dirty. Takes
  the project lock shared and `main`'s branch lock (the ref must not move
  underneath).
- Refreshes the lineage cache (spec 20) after the ref update.
- **Safe to repeat:** already emancipated → prints
  `already emancipated since <date> by <actor>: "<reason>"`, exit 0,
  writes nothing.
- An update in progress on `main` is `MERGE_IN_PROGRESS`: finish or abort it
  first.

Effects while emancipated:

| Where | Effect |
|---|---|
| `forks` | State `emancipated`; hidden unless `--include-emancipated`; counted in `--templates`. Not "behind". |
| `forks --missing` | Listed as `emancipated` with date and reason. |
| `update` | Refused with `EMANCIPATED`. |
| Rollouts | Left out and counted; not an error. |
| `info` | `upstream: none (emancipated <date> by <actor>: "<reason>")`. |
| Git-native clone (spec 30) | No `upstream` remote. A push may not bring in upstream history it doesn't already have (`CROSS_PROJECT_HISTORY`). |
| Forks of this project | Unaffected. It is still their parent and can still be their template. |

### `rejoin`

- Must be emancipated; otherwise prints `already follows <parent>`, exit 0.
- Writes an empty-change commit with `Clade-Op: rejoin`. The project follows
  its **original** parent again, and `forks` immediately shows how far
  behind it is. Catching up is a normal `clade update`.
- There is no rejoining a *different* parent (spec 50, out of scope).

## Level 3: new parents (not planned)

Switching a project to another template is out of scope (spec 50). Start a
fresh fork of the new template and move the work over, or merge by hand.

## Level 4: moving out

Copy the project out with its history (`clade push`, spec 11), then
`clade delete` it if it really leaves. Deletes are soft, so it can come
back with `undelete`.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `INVALID_OWN_FILE` | | `.clade-own` doesn't parse | "Fix line `<n>` of `<project>/.clade-own`, commit it, then run the update again." |
| `OWNED_PATH_CHANGED` | | A pushed upstream merge changed owned paths (spec 30) | See above. |

`NO_UPSTREAM` and `EMANCIPATED` are defined in spec 21.

## JSON

- `emancipate`: `project`, `outcome` (`emancipated`, `already`), `head`,
  `parent` `{project, branch}`, `reason`, `since`, `actor`.
- `rejoin`: `project`, `outcome` (`rejoined`, `already`), `head`, `parent`,
  `behind`.
- `info` adds `owned` (patterns) and `emancipated`.

## Changes to existing specs

- 00: command table gains `emancipate` and `rejoin` (group "Projects").
- 01 §5: ops `emancipate`, `rejoin`; trailer
  `Clade-Emancipated-From: <project>@<branch>`.
- `.clade-own` is added to the list of names clade gives meaning to,
  alongside `.clade-pending`.

## Tests

- Owned file changed upstream and locally: update keeps the local version,
  no conflict, reported.
- Template's `.clade-own` change doesn't reach children via update.
- `!` re-include in `.clade-own` makes that path update normally.
- Emancipate twice: second is a no-op. Rejoin twice: same.
- Emancipated project: hidden from `forks`, skipped by rollout, update
  refused, still a valid parent for its own forks.
- Rejoin, then update: catches up on everything missed.
- History after emancipate still contains the fork commit and template
  history (`log` shows it).

## Done when

A project can own some files, stop following its parent with a recorded
reason, and rejoin later, without ever losing or rewriting history.
