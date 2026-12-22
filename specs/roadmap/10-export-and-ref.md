# 10 — Export and `clade ref`

Status: **done** · Size: **S** · Depends on: nothing · Milestone 1

## Why

Nothing can deploy an app today. A build service needs one project's files
at one version, and CI wants to read a project with plain git without
learning the store's internal layout. Both are read-only and simple, and
they unblock a real pilot.

## Commands

### `clade export`

```text
clade export <project> [-b <branch>] [--rev <rev>] --to <path>
             [--format dir|tar|tgz]
```

Writes **exactly the tracked files** of one commit. Ignored files, the
workspace and clade internals are never included.

- `--rev` defaults to `HEAD` of `-b` (default `main`). The revision grammar
  and the reachability rule (01 §4) apply: a commit that isn't reachable
  from this project's live branches is `REVISION_NOT_FOUND`.
- **Uncommitted changes are never exported.** The output says which commit
  was exported, so a deploy can record it.
- `--to` (except `-`) must be **outside the store root**. A path equal to
  the root or inside it is `INVALID_ARGUMENT` ("`--to <path>` is inside the
  store `<root>`"), because the files would land in a project workspace
  and be versioned by the next `commit`, or in `.store`. Real paths are
  compared (symlinks resolved), and the check runs before anything is
  created.
- `--format dir` (default): `--to` must not exist, or be an empty directory.
  Anything else is `EXPORT_TARGET_EXISTS`. Files are written to a sibling
  temporary directory (`<to>.clade-tmp-<random>`) and renamed into place, so
  a reader never sees half an export. On failure the temporary directory is
  removed. Export removes only the temporary it created itself, never another
  sibling of `--to`, even one with a similar name.
- `--format tar` / `tgz`: `--to <file>` must not exist (`EXPORT_TARGET_EXISTS`),
  or is `-` for stdout. With `-`, the archive is the only thing on stdout and
  the result summary goes to stderr; `--json` with `--to -` is
  `INVALID_ARGUMENT`, because stdout is taken. The archive is written to a
  sibling temporary file and hard-linked to `<file>`, which never replaces a
  file. Where links don't work, `<file>` is created exclusively and filled
  from the temporary, so only there can a reader see it grow, and a kill leave
  it partial.
- Content is read with `ls-tree -r -z` and `cat-file --batch`, and the
  archive is written by clade itself (Go `archive/tar`). `git archive` is
  **not** used, because it applies in-tree `.gitattributes` (`export-ignore`,
  `export-subst`), which would make the export differ from the commit.
- File modes: regular files `0644`, executables `0755`, directories `0755`.
  Times are the commit's committer time. Symlinks (after spec 41) are written
  as symlinks, never followed.
- Read-only. Takes **no lock**, so it runs while agents commit.
- Not a write command: no actor required.

Output:

```text
exported apps/sales-dash@main (7fd51b73d17142f6124d2fc670bec2568025d0f8) to /deploy/sales-dash
128 files, 1.4 MiB
```

### `clade ref`

```text
clade ref <project> [-b <branch>]
clade ref --git-dir
```

Prints the stable ref name of a branch, or the path of the store's bare
repository, so CI can use plain git:

```bash
git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out
git fetch "$(clade ref --git-dir)" "$(clade ref apps/sales-dash):refs/heads/main"
```

```text
refs/heads/projects/apps/sales-dash/_b/main
```

- The branch must exist (`PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`).
- **Stability promise:** from this release, the ref layout in 01 §3 is part
  of the CLI contract. If it ever changes, `clade ref` keeps printing a name
  that works, and the change is called out in release notes.
- Plain git reading the store is fine (01 FAQ). Writing to it with plain git
  is still unsupported: that skips every check.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `EXPORT_TARGET_EXISTS` | | `--to` exists and isn't an empty directory (dir), or exists at all (archives) | "Choose a new path, or remove `<to>` first." |

## JSON

| Command | Fields |
|---|---|
| `export` | `project`, `branch`, `commit` (full SHA), `format`, `to`, `files`, `bytes`. |
| `ref` | `project`, `branch`, `ref`, `head`; with `--git-dir`: `git_dir`. |

## Changes to existing specs

- 00: command table gains `export` and `ref` (group "Projects").
- 01 §3: add the stability promise above.
- README: a "Getting apps out" section.

## Tests

- Export of a commit with executables, nested folders, an empty file and a
  file named like an attribute target (`.gitattributes` with
  `export-ignore`): the export still contains every tracked file.
- Export while the workspace is dirty: output equals the commit, not the
  workspace.
- `--rev` of another project's commit: `REVISION_NOT_FOUND`.
- Target exists and isn't empty: `EXPORT_TARGET_EXISTS`, and nothing is written.
- Kill during a dir export: no `--to` directory appears. The temporary
  `<to>.clade-tmp-*` folder is left beside it (it's outside the store, so
  `maintain` can't see it). Clade never deletes it; the user removes it.
- Old and new siblings of `--to` named like temporaries, folders and files,
  survive a directory export and an archive export.
- Without hard links: an archive export writes the same file, leaves a target
  created meanwhile unchanged, and leaves none when the copy fails or is
  cancelled.
- `tar` to stdout round-trips byte for byte against `git ls-tree` content.
- `ref` output works with `git archive` and `git fetch` from a scratch repo.

## Done when

A build service gets any project at any version with one command, and CI
can read the store with plain git using names from `clade ref`.
