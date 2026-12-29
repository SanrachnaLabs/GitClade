---
title: Known issues
description: Open issues in GitClade, and what to do about them.
---

The current list is on [GitHub issues](https://github.com/SanrachnaLabs/GitClade/issues).

## Pushes

- A push that fails partway can leave files missing from the app’s folder ([issue 8](https://github.com/SanrachnaLabs/GitClade/issues/8)). The commits are safe. Check `clade status`. If the missing files are the only change, `clade restore <project> --rev HEAD --discard` brings them back. It also drops any uncommitted edits in that folder.
- A push that is killed (not just interrupted with Ctrl-C) can leave workspace contents ahead of their ref. Inspect `clade status` and `clade log` before retrying, and preserve any local edits before restoring a workspace.
- One push that creates thousands of branches takes minutes. On a Mac, 1,101 new branches through `clade serve` took 75 seconds when they had no new commits, and 4 minutes with one new commit each. A very large push can still pass the default `--request-timeout` of one hour; push in smaller batches, or raise the limit.

## Output

- File names are printed as they are, so a name with hidden control characters can change how your terminal shows the output ([issue 9](https://github.com/SanrachnaLabs/GitClade/issues/9)). Take care with `clade status` and `clade ls` on files from people you don’t trust.
