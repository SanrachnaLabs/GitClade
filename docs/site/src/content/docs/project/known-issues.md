---
title: Known issues
description: Open issues affecting export, trash retention, Git clones and pushes, and UTF-8 file pagination.
---

The repository review at `61bc234` identified these open issues. Detailed findings and source references are recorded in `reports/code-review.md` in the repository.

## Export, trash, and clones

| Issue | What to do |
| --- | --- |
| Export cleanup can remove an unrelated sibling that resembles a stale temporary export. | Export into a dedicated output directory. Keep unrelated files and folders elsewhere. |
| Maintenance can remove a newly deleted branch workspace if its files and directory were already old. Ignored files in that workspace are outside Git history. | Copy any ignored files you need before deleting a branch. |
| Two clones targeting the same directory can interfere with each other's cleanup. | Give every clone operation its own destination, including parallel jobs. |

## Pushes

- A remote branch deletion can act on a branch that moved since it was listed. Coordinate branch deletion with anyone writing to that branch.
- Interrupted pushes can leave workspace contents ahead of their ref. Inspect `clade status` and `clade log` before retrying, and preserve any local edits before restoring a workspace.
- A push refused after object transfer can leave unreferenced objects in the store. See [maintenance](/guides/maintenance/) for object retention and pruning.

## UTF-8 pagination

A `clade cat` request whose byte limit cannot fit the next UTF-8 character can return a truncated result with the same continuation offset. Use a byte limit of at least four and stop retrying a continuation offset that does not advance.
