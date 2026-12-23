---
title: Names and revisions
description: The grammar for project IDs, branch names, file paths, revisions and commit messages, and the errors each rule gives.
---

Inputs follow small, strict grammars. A bad input is rejected before anything is changed, and nothing is silently cleaned up.

## Project IDs

A project's ID is its path relative to the store root.

- 1 to 8 segments joined by `/`, at most 255 bytes in total.
- Each segment matches `^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`: lowercase letters, digits and hyphens, 1 to 63 characters, not starting or ending with a hyphen.
- That rules out dot folders (`.store`, `.git`), `_`-prefixed names (`_b`), `node_modules`, uppercase letters (which could collide on case-insensitive filesystems) and anything unsafe in a ref or file name.

Error: `INVALID_PROJECT_ID`. Examples that fail: `../x`, `A`, `-x`, `a//b`, `a/_b/c`, `.store/x`, `node_modules/x`, a 64-character segment, nine segments.

The path must also be allowed by `.cladeprojects` (`PROJECT_PATH_NOT_ALLOWED`), and not nest with another project (`PROJECT_NESTED`).

## Branch names

- ASCII letters, digits, `.`, `_` and `-`, in any number of `/`-separated parts, at most 200 bytes. For example `release/v1.2`, `Feature_x`, `agent/run-12`.
- Git's rules apply: no empty part, no part starting with `.` or ending in `.lock` (in any capitals), no `..`, no trailing `.`.
- The name can not start with `-`, and can not be `HEAD` or start with `HEAD/` (in any capitals).
- `/` groups branches. A name can not be both a branch and a group (`agent` and `agent/x`): `BRANCH_NAME_CONFLICT`.
- Names must differ in more than capitals, in every part they share: `Fix` next to `fix`, or `Agent/x` next to `agent/y`, is `BRANCH_NAME_CONFLICT`, because macOS would put them in one folder. This holds on every system. Deleted branches don't count.
- Plain git can still make such a pair. Then clade refuses every command that would write to either branch or its workspace, or take a snapshot of it: `status`, `diff` of the workspace, `commit`, `restore`, `merge` into it, `update`, `branch delete`, a push to it and the like. Reading commits still works. [`clade verify`](/guides/maintenance/) says how to rename one.
- Selecting a branch is exact: if only `fix` exists, `Fix` is `BRANCH_NOT_FOUND`.
- `main` is the only reserved name. It always exists and can not be created or deleted with `branch` commands.

Error: `INVALID_BRANCH_NAME`. Examples that fail: `-x`, `HEAD`, `a..b`, `a@b`, `a b`, `é`.

A ref made with plain git whose name breaks these rules is left out of every listing. [`verify`](/reference/commands/store/) reports it.

## Paths inside a project

- Relative POSIX paths with `/` separators. No leading `/` or `./`, no trailing `/` (except where a folder is named, for example `--take-upstream src/`).
- No `.` or `..` segments, no empty segments, no NUL, no backslashes.
- No segment equal to `.git`, compared case-insensitively.
- At most 4096 bytes in total and 255 per segment.
- At commit time, a workspace file name containing a newline or tab is rejected.

Error: `INVALID_PATH`. A path is never cleaned silently.

## Revisions

A **revision** names one commit of one project. The grammar is deliberately small.

| Form | Meaning |
|---|---|
| `HEAD` | Head of the branch given with `-b` (default `main`). |
| `HEAD~N` | `N` first-parent steps back, 1 to 10000. |
| `@<branch>` | Head of another branch of the same project, for example `@main`. |
| `@<branch>~N` | `N` first-parent steps back from that branch's head. |
| 7 to 64 lowercase hex characters | A commit, possibly abbreviated. It must be unambiguous (`AMBIGUOUS_REVISION` lists the candidates). |
| `WORKSPACE` | The current contents of a branch's workspace. Only allowed by `diff --to`. |

Errors: `INVALID_REVISION` when the form is wrong (`--output=/tmp/x`, `HEAD^{tree}`, `@{-1}` and a bare `main` all fail), `REVISION_NOT_FOUND` when it does not resolve.

**Reachability rule.** A resolved commit must be reachable from at least one live branch head of the **same project**. Otherwise the result is `REVISION_NOT_FOUND`, even if the object exists in the shared store. This stops one project from reading another's content by SHA. A fork can read its inherited history, because it is reachable from its own branches.

## Commit messages and metadata

- A message is 1 to 16 KiB of UTF-8 with no NUL. The first line is the subject and must be non-empty. There is no subject length limit, because generated subjects embed branch and project names. `clade log` cuts a subject longer than 100 characters, ending in `…`. Trailing whitespace is trimmed.
- A `Clade-*` trailer line in your message is rejected with `INVALID_ARGUMENT`.
- `--meta` keys match `^[A-Za-z][A-Za-z0-9-]{0,63}$`. Values are single-line UTF-8 of at most 1 KiB. At most 32 entries.

## Limits

| Limit | Value | Error |
|---|---|---|
| File size | 100 MiB; [`limits.maxFileSize`](/reference/storage-layout/#settings) changes it | `FILE_TOO_LARGE` |
| Files per project, new commits per push | no limit | |
| Symlinks, nested git repositories | not allowed | `SYMLINK_NOT_ALLOWED`, `NESTED_REPOSITORY` |
| Locks wait | `--lock-timeout`, default 30 s | `LOCKED` |
