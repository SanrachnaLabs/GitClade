---
title: Known issues
description: Open issues affecting Git pushes.
---

The repository review at `61bc234` identified these open issues. Detailed findings and source references are recorded in `reports/code-review.md` in the repository.

## Pushes

- A push that is killed (not just interrupted with Ctrl-C) can leave workspace contents ahead of their ref. Inspect `clade status` and `clade log` before retrying, and preserve any local edits before restoring a workspace.
- One push that creates thousands of branches takes minutes. On a Mac, 1,101 new branches through `clade serve` took 75 seconds when they had no new commits, and 4 minutes with one new commit each. A very large push can still pass the default `--request-timeout` of one hour; push in smaller batches, or raise the limit.
