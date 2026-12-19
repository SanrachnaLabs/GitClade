# 41 — Symlinks inside a project

Status: **not planned** (dropped 2026-12-19) · Size: **S** · Depends on: nothing · Milestone 5

## Why

Real templates contain symlinks (a shared `config` folder linked into a few
places, a `README` linking to docs). Today any symlink stops a commit
(`SYMLINK_NOT_ALLOWED`), so those templates can't be imported without
hand-editing.

## Rule

A symlink is **allowed when its target stays inside the project**, and is
stored as a git symlink (mode `120000`). Checked **lexically**, never by
following links on disk:

1. The target is relative. Absolute targets are refused.
2. Join the link's directory (inside the project) with the target, then
   clean `.` and `..` segments. The result must stay inside the project
   root, may be the root itself, and must not have a `.git` segment
   (compared case-insensitively).
3. The target needn't exist. Dangling links are allowed: a link to a build
   output is normal.
4. Target bytes: at most 4096, no NUL, valid as an 01 §4 path after cleaning.

Because every link is checked this way, a chain of links can't leave the
project either.

Everything else is still `SYMLINK_NOT_ALLOWED`. The error now lists **every**
offending link with its target, not just the first, so a template can be
fixed in one pass:

```text
error: SYMLINK_NOT_ALLOWED: 2 symlinks in apps/docs point outside the project
  shared -> ../../shared         (leaves the project)
  cert.pem -> /etc/ssl/cert.pem  (absolute)
hint: replace them with regular files or links inside the project, or add them to .gitignore
```

## Where it applies

- Staging (`commit`, `status`, `create --adopt`, and the staging shared by
  `restore` and `merge`): `git add` records links as links; clade checks
  each staged `120000` entry against the rule.
- Pushes (spec 30) and server pushes (spec 31): each new commit's links.
- Export (spec 10): written as symlinks, never followed.
- Writing workspaces (`fork`, `restore`, `merge`, `update`): git creates the
  links (`core.symlinks=true`, the default on Linux and macOS). git already
  refuses to write through a symlinked leading directory.
- clade never follows a symlink when it reads a workspace itself (stats,
  verify, ignored-file checks use `lstat`).

## Store setting

`.store/clade.json` gains an optional `"symlinks": "inside" | "none"`. New
stores get `inside`. Existing stores without the key behave as `inside` too:
this only allows what used to fail. `none` keeps today's behaviour for
operators who want it.

## Tests

- Links to a file and to a folder inside the project; a dangling link;
  `a -> b -> c` chain inside: allowed.
- `../x` escaping by one level from the root, absolute, `.git/config`,
  `sub/../../x`: refused, all listed in one error.
- Fork and restore recreate links; export writes links; a push with an
  escaping link is refused.
- `"symlinks": "none"`: every link refused, as today.
