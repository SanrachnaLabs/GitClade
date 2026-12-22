---
title: Known issues
description: Open issues affecting Git clones and pushes, and UTF-8 file pagination.
---

The repository review at `61bc234` identified these open issues. Detailed findings and source references are recorded in `reports/code-review.md` in the repository.

## Clones

| Issue | What to do |
| --- | --- |
| Two clones targeting the same directory can interfere with each other's cleanup. | Give every clone operation its own destination, including parallel jobs. |

## Pushes

- From a local clone, `git push origin :refs/heads/<branch>` can delete a branch that someone created after git listed the branches. It can be recovered: the commits stay in history and the workspace stays in trash for 7 days. Pushes through `clade serve` refuse this.
- Interrupted pushes can leave workspace contents ahead of their ref. Inspect `clade status` and `clade log` before retrying, and preserve any local edits before restoring a workspace.
- A push refused after object transfer can leave unreferenced objects in the store. See [maintenance](/guides/maintenance/) for object retention and pruning.

## UTF-8 pagination

A `clade cat` request whose byte limit cannot fit the next UTF-8 character can return a truncated result with the same continuation offset. Use a byte limit of at least four and stop retrying a continuation offset that does not advance.
