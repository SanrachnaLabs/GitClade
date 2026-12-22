---
title: Known issues
description: Open issues affecting Git pushes, and UTF-8 file pagination.
---

The repository review at `61bc234` identified these open issues. Detailed findings and source references are recorded in `reports/code-review.md` in the repository.

## Pushes

- From a local clone, `git push origin :refs/heads/<branch>` can delete a branch that someone created after git listed the branches. It can be recovered: the commits stay in history and the workspace stays in trash for 7 days. Pushes through `clade serve` refuse this.
- A push that is killed (not just interrupted with Ctrl-C) can leave workspace contents ahead of their ref. Inspect `clade status` and `clade log` before retrying, and preserve any local edits before restoring a workspace.
- One push to `clade serve` that creates thousands of branches is slow: about 5,000 took over an hour, which is more than the default `--request-timeout`. Push them in smaller batches, or raise the limit.

## UTF-8 pagination

A `clade cat` request whose byte limit cannot fit the next UTF-8 character can return a truncated result with the same continuation offset. Use a byte limit of at least four and stop retrying a continuation offset that does not advance.
