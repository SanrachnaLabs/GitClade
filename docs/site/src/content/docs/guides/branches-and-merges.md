---
title: Create and merge a branch
description: Work on a branch with its own folder, review it, merge it into main, resolve conflicts, and bring a branch up to date.
---

Continue from [Make your first commit](/start/quick-start/). You’ll add a file on a branch, review it, then merge it into `main`. Keep using the same terminal and store.

## The cycle

Create a branch and note the `workspace:` path in the output. Edit the branch's folder to keep the changes separate from the main project folder.

```bash
clade branch create apps/sales-dash region-filter
branch_workspace="$CLADE_ROOT/.store/branches/apps/sales-dash/_b/region-filter"
printf 'region=west\n' > "$branch_workspace/filters.conf"
clade status apps/sales-dash -b region-filter
clade commit apps/sales-dash -b region-filter -m "Add region filter"
```

Review the committed change against `main`, merge it, and confirm the result.

```bash
clade diff apps/sales-dash -b region-filter --from @main --to HEAD --patch
clade merge apps/sales-dash region-filter
clade log apps/sales-dash
cat "$CLADE_ROOT/apps/sales-dash/filters.conf"
```

The log includes `Add region filter`, and the file in the main workspace contains `region=west`. For a shared project, use the [merge options](#merge) to require the head you reviewed. See [Delete a branch](#delete-a-branch) when you’re done with its workspace.

- **Name branches however you like.** Only `main` is reserved. A name may use letters, digits, `.`, `_` and `-`, with `/` to group, up to 200 bytes, for example `region-filter`, `agent/run-12` or `release/v1.2`. A name can not be both a branch and a group (`agent` and `agent/x`), and names can not differ only in capitals (`fix` and `Fix`): both are `BRANCH_NAME_CONFLICT`. The [full rules](/reference/names-and-revisions/) are in the reference.
- **Every version command takes `-b <branch>`:** `status`, `commit`, `diff`, `log`, `cat`, `ls`, `restore`, `info`. The default is `main`.
- **`@<branch>` names another branch's head** in any revision, for example `--from @main`, or `@main~2` for two commits back.
- **No commit is written** when a branch is created. Its head equals `--from` (default `@main`).

## Say why a branch exists

```bash
clade branch create apps/sales-dash agent/run-12 --meta ticket=WB-12 --meta reason='region filter for sales'
clade branch list apps/sales-dash --full
```

```text
branch: agent/run-12
head: 77ab01c3d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4
workspace: /srv/clade/.store/branches/apps/sales-dash/_b/agent/run-12
updated: 2026-12-11T08:50:10Z
ahead: 3   behind: 1
created: 2026-12-11T08:12:03Z by agent:builder-7   session: sess_123
from: @main (5d0e7b19c2aa)
meta: ticket=WB-12
meta: reason=region filter for sales
```

`clade branch list apps/sales-dash` (without `--full`) is a table with each branch's head, last update, commits ahead of and behind `main`, which branch is being merged in, who created it, and its workspace folder (the last column, because the path may contain spaces).

```text
BRANCH         HEAD          UPDATED               AHEAD  BEHIND  MERGING  CREATED_BY       WORKSPACE
main           ae64559d3646  2026-12-19T11:02:28Z  -      -       -        -                /srv/clade/apps/sales-dash
region-filter  ae64559d3646  2026-12-19T11:02:28Z  0      0       -        agent:builder-7  /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
```

## Review before merging

Read the cheap summary first, then ask for patches of the files you care about:

```bash
clade diff apps/sales-dash -b region-filter --from @main --to HEAD
clade diff apps/sales-dash -b region-filter --from @main --to HEAD --patch --path filters.conf
```

`diff` compares `HEAD` with the live `WORKSPACE` by default. `--to` is the only place `WORKSPACE` is accepted. Patches are cut at file boundaries at `--max-bytes` (default 64 KiB), and a note lists the files left out.

## Merge

```bash
clade merge apps/sales-dash region-filter
```

`merge` merges the **committed** head of the source into `--into` (default `main`). Uncommitted changes of the source are not merged, and the target workspace must be clean (`DIRTY_WORKSPACE`). The result is one of:

```text
already up to date: region-filter (77ab01c3d9e0) is in main
```

```text
fast-forward main d9b2a676f116..ae64559d3646 (merged region-filter)
1 file changed (+1 -0)
  A regions.ts (+1 -0)
```

```text
merged region-filter (77ab01c3d9e0) into main: new head c4d1e2f3a4b5
1 file changed (+30 -5)
  M filters.conf (+30 -5)
```

- `--no-ff` always writes a merge commit, even when a fast-forward is possible.
- `--dry-run` reports the outcome and changes nothing. A dry run that would conflict also exits 4.
- `--expected-head <sha>` is the **target's** head you reviewed. If it moved, you get `HEAD_MOVED` (exit 3).
- `-m` sets the merge commit message (default `Merge <from> into <into>`).

## Conflicts

Conflicts are **not errors**. `merge` exits with code **4** and leaves git's diff3-style markers in the target folder, labelled with branch names:

```text
CONFLICT merging b (b00dc5ed7087) into main
  content  regions.ts
workspace: /srv/clade/apps/sales-dash
hint: edit the files above to resolve the <<<<<<< ||||||| ======= >>>>>>> markers, then run:
hint:   clade commit apps/sales-dash -m 'Merge b into main'
hint: to abort: clade restore apps/sales-dash --rev HEAD --discard
```

Conflict kinds are `content`, `add_add`, `modify_delete`, `file_directory`, `binary` and `other`.

While the merge is open, `clade status` shows `merging` and lists the files that still contain marker lines:

```text
merging: b (b00dc5ed7087)
unresolved:
  regions.ts
```

1. Edit each file to the result you want. For `modify_delete`, keep the file or delete it.
2. `clade commit <project> -m '<message>'` finishes the merge with a merge commit, even if nothing else changed.
3. Or abort with `clade restore <project> --rev HEAD --discard`, like `git merge --abort`.

`commit` refuses with `UNRESOLVED_CONFLICTS` while any conflicted file still has a line starting with `<<<<<<< `, `||||||| ` or `>>>>>>> ` (override with `--allow-conflict-markers`). A bare `=======` line does not count, since it is common content such as a Markdown heading underline.

A merge in progress blocks other merges and updates on that branch (`MERGE_IN_PROGRESS`).

## Bring a branch up to date

Merge the other way:

```bash
clade merge apps/sales-dash main --into region-filter
```

Pulling a **template's** changes into a fork is `clade update`, not `merge`. See [taking template updates](/guides/taking-updates/).

## Delete a branch

```bash
clade branch delete apps/sales-dash region-filter --confirm region-filter
```

The delete is soft. If the workspace has uncommitted changes or a merge in progress, a tombstone commit captures them first. The first line of the output says `(merged into main)` or `(NOT merged into main)`. `main` can not be deleted (`CANNOT_DELETE_MAIN`); delete the whole project with `clade delete` instead.

## Undo a mistake

```bash
clade log apps/sales-dash
clade restore apps/sales-dash --rev HEAD~1 --dry-run   # preview the files that would change
clade restore apps/sales-dash --rev HEAD~1             # as a new commit
```

`restore --rev HEAD --discard` drops uncommitted changes without a commit (and aborts a merge in progress). The dropped files stay recoverable for two weeks, and the output prints the command that gets them back.
