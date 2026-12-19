---
title: Exit codes
description: What each clade exit code means and what a script or agent should do about it.
---

| Code | Meaning | What to do |
|---|---|---|
| 0 | Success, including `nothing to commit` and `already up to date`. | Carry on. |
| 1 | Failed with an error code. See [errors](/reference/errors/). | Read the `error:` and `hint:` lines. Do not retry unchanged. |
| 2 | Wrong usage: unknown command or flag, missing argument. The usage is printed to stderr. | Fix the command line. |
| 3 | Failed with a **retryable** error: `LOCKED`, `HEAD_MOVED`, `REMOTE_UNREACHABLE`, `SERVER_BUSY`, or `ROLLOUT_INCOMPLETE` when every skipped project was `LOCKED`. | The same command may succeed later. For `HEAD_MOVED`, look at what changed first. |
| 4 | Action needed: `merge` or `update` stopped with **conflicts** (also `--dry-run`, when it would), or an `update --all-forks-of` had conflicting projects and no skips. | Resolve the marked files and `clade commit`, or abort with `clade restore <project> --rev HEAD --discard`. |
| 130 | Interrupted by `SIGINT` or `SIGTERM` (`INTERRUPTED`). Retryable. | Nothing was committed. Run it again. |

## Details

- **Conflicts are not failures.** On exit 4 the result is on stdout and stderr has hints. With `--json`, stderr also gets a `MERGE_CONFLICT` error object whose hints say how to resolve or abort.
- **`verify`** exits 1 (`STORE_UNHEALTHY`) when it finds an error-severity issue, after printing its result. Warnings and info exit 0.
- **A rollout** (`update --all-forks-of`) uses, in this order: 1 (`ROLLOUT_INCOMPLETE`, a skip that is not `LOCKED`), 3 (`ROLLOUT_INCOMPLETE`, every skip was `LOCKED`), 4 (a project conflicted), 0.
- **`--dry-run`** of `merge` and `update` returns the same code the real command would, so a script can tell.

## A script's decision table

```bash
clade merge apps/sales-dash region-filter
case $? in
  0) echo "merged or up to date" ;;
  3) echo "retry later (locked or head moved)" ;;
  4) echo "conflicts: resolve, then clade commit" ;;
  *) echo "failed: read stderr" ;;
esac
```

In JSON mode the error object has `retryable` and `exit_code` fields, so a program need not map codes itself.
