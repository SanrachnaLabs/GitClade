# 02 — Commands

GitClade is a single CLI binary, `clade`. This file specifies every command:
its arguments, its behaviour, and its output. Global flags, output rules,
error format and exit codes are in [05-cli.md](05-cli.md).

```text
clade [global flags] <command> [args] [flags]
```

## Conventions

- `<project>` is always the **project path**, for example `apps/sales-dash`.
- `-b, --branch <name>` is accepted by every version command and defaults to
  `main`.
- **Read commands** never modify anything visible. Read commands that look at
  a workspace (`status`, and `diff` with `--to WORKSPACE`) take the branch lock
  because they refresh the index cache.
- **Write commands** (`create`, `fork`, `delete`, `branch create`,
  `branch delete`, `merge`, `commit`, `restore`) require an actor
  (`--actor` or `CLADE_ACTOR`, see 05).
- **Safe to repeat.** Running a write again after it succeeded either changes
  nothing and says so ("nothing to commit", "already up to date"), or fails
  with an error that points at the existing result.
- **Bounded output.** Anything that can grow has a default limit. When output
  is cut, a `note:` line on stderr says so and gives the exact command that
  continues it.
- SHAs are printed as **12 hex characters** in lists and in full (40) in
  headers such as `head:`. Both forms are accepted as input.
- File changes are printed git-style, one per line:
  `  A path (+12 -0)`, `  M path (+30 -5)`, `  D path (+0 -2)`. Binary files
  show `(binary)`.
- Rename detection is **off** for `status`, `diff` and `commit`, so a rename
  shows up as `D` plus `A`. Merges use git's default `ort` strategy with rename
  detection **on**, because it produces better merges.

## Command list

| Group | Commands |
|---|---|
| Store | `init`, `stats`, `verify`, `maintain` |
| Projects | `create`, `fork`, `list`, `info`, `delete` |
| Branches | `branch create`, `branch list`, `branch delete`, `merge` |
| Versions | `status`, `commit`, `log`, `diff`, `cat`, `ls`, `restore` |
| Help | `help [command]` |

---

## Store commands

### `clade init`

```text
clade init [--pattern <line>]...
```

- Creates the layout in 01 §1 under the root (`--root` or `CLADE_ROOT`) and
  writes `clade.json`, `.cladeprojects`, `.store/ignore` and the repo settings.
- Each `--pattern` adds a line to `.cladeprojects`. With none, the default is
  `apps/*/`.
  Example: `clade init --pattern 'apps/*/' --pattern 'f1/**/index.json'`.
- The root must be absent or an empty directory. Otherwise it fails with
  `STORE_EXISTS`.
- Fails with `GIT_UNSUPPORTED` if git is older than 2.45.

Output:

```text
initialized store at /srv/clade
patterns: apps/*/
```

Every other command opens the store first, and fails with `STORE_NOT_FOUND`,
`UNSUPPORTED_FORMAT` or `GIT_UNSUPPORTED` if it can't.

### `clade stats`

```text
projects:           1243
branches:           2010
deleted branches:   88
merges in progress: 3
objects:            412093 (loose 1204)
packs:              6, 312.4 MiB
loose:              4.1 MiB
workspaces:         2.1 GiB (tracked files at heads)
```

### `clade verify [--full]`

`--full` also runs `git fsck --connectivity-only`, which is slow. Prints one
line per issue, then a summary:

```text
error    missing_workspace     apps/hr-portal@draft-3   .store/branches/apps/hr-portal/_b/draft-3
warning  orphan_project_dir    apps/new-thing           has .clade-pending file
warning  blocked_candidate     f1/a                     marker index.json, but contains project f1/a/b
info     untracked_candidate   apps/legacy-crm          eligible by folder (line 1 "apps/*/")
info     untracked_candidate   f1/x                     eligible by marker index.json (line 3 "f1/**/index.json")
info     marker_missing        f1/old-app               created by marker index.json, which is gone
info     inner_marker          f1/y                     f1/y/data/index.json is a plain file of f1/y
2 errors, 2 warnings, 4 info
```

Exit code 1 if there is any `error`, otherwise 0. `verify` only reports
problems; it never repairs them.

| Kind | Severity | Meaning |
|---|---|---|
| `missing_workspace` | error | A branch ref exists but its workspace directory doesn't. |
| `orphan_workspace` | warning | A branch workspace exists under `.store/branches/` with no ref. |
| `orphan_project_dir` | warning | A folder has a `.clade-pending` file, left by an interrupted `create` or `fork`. |
| `blocked_candidate` | warning | A folder is selected by a marker but contains an existing project, so it can't become one (the marker was added after the inner project was created). |
| `stale_merge_state` | warning | A merge state file exists for a branch that no longer exists, or whose head doesn't match it. |
| `corrupt_index` | warning | An index cache can't be read. It is rebuilt on next use. |
| `stale_ref_lock` | error | A reftable lock file is older than 10 minutes. |
| `nested_projects` | error | Two projects nest. This can only happen if refs were edited by hand. |
| `project_excluded` | info | An existing project is no longer eligible under `.cladeprojects` because the rules changed. |
| `marker_missing` | info | A project was created through a marker (per its `Clade-Eligible-By` trailer) and that marker file is gone. The project keeps working. |
| `untracked_candidate` | info | An eligible folder exists that isn't a project. Only the outermost candidates are listed (01 §2, Discovery), at most 100. The line says which rule makes it eligible. |
| `inner_marker` | info | A file inside an existing project matches a marker rule. It is a plain file of that project. At most 100 are listed. |
| `invalid_pattern_file` | error | `.cladeprojects` can't be parsed. |
| `fsck` | error | `git fsck` reported a problem (`--full` only). |

### `clade maintain [--full]`

- Takes `_maintenance.lock`. If another run holds it, fails at once with
  `LOCKED`, without waiting.
- Default: `git repack -d --geometric=2 --write-midx`, then
  `git pack-refs --all` and `git prune --expire=2.weeks.ago`.
- `--full`: `git repack -a -d -f --window=250 --depth=50`, then prune the same
  way.
- Removes trash entries older than 7 days and `.store/tmp/` entries older
  than 24 hours.
- It is safe to run while other commands are running (see 04 §5).

Output: `stats`-style before and after figures, trash entries removed, and
the time taken.

---

## Project commands

### `clade create`

```text
clade create <project> [-m <message>] [--adopt]
```

Creates an empty project with a `main` branch, or adopts an existing folder.
The default message is "Create project".

A folder selected **by marker** (01 §2) already exists, because it contains
the marker file, so it is always created with `--adopt`. `clade` never writes
marker files itself: it doesn't know what belongs in them.

1. Validate the path grammar (`INVALID_PROJECT_ID`).
2. Take the creation lock, then the project lock in exclusive mode (04 §2).
3. Check eligibility against `.cladeprojects` (01 §2), against the folder as
   it is on disk now:
   - Not selected, or below an excluded folder: `PROJECT_PATH_NOT_ALLOWED`.
     The error names the rule and line that decided it, or says none matched.
     If a marker rule would match a file name in this folder, the hint says
     so: "add `<folder>/index.json`, then run `clade create <project> --adopt`".
   - An existing project is an ancestor or a descendant of this path:
     `PROJECT_NESTED`.
   - An ancestor folder contains a marker (outermost wins): `OUTER_MARKER`,
     naming that folder and its marker file.
4. If the main ref exists, fail with `PROJECT_EXISTS`.
5. If the folder `<root>/<project>` exists:
   - without `--adopt`, fail with `WORKSPACE_EXISTS`.
   - with `--adopt`, use it as is.
   Otherwise create it, with parent folders, and write a `.clade-pending`
   file. It is ignored by staging and removed in step 7.
6. Stage it (01 §7), then write a root commit with no parent,
   `Clade-Op: create` and `Clade-Eligible-By`, naming the deciding rule and,
   for a marker, the marker file. An empty tree is allowed.
7. `update-ref <main> <new> 0000…`, then remove `.clade-pending`.

Output:

```text
created apps/sales-dash
head: 3f2a9c1e5b7d0a4c8e6f1b2d9a7c3e5f0b4d8a6c
workspace: /srv/clade/apps/sales-dash
eligible by: folder rule, line 1 "apps/*/"
```

### `clade fork`

```text
clade fork <source> <project> [--branch <source-branch>] [--rev <rev>] [-m <message>]
```

Creates a new project from any commit of any branch of an existing project.
History is shared with the source, not copied. This is how templates work:
**a template is just a project**, for example `templates/react`.

- `--branch` defaults to `main`, and `--rev` defaults to that branch's `HEAD`.
  Only committed revs are allowed.
- The default message is "Fork from `<source>`@`<branch>`@`<short>`".
- The destination goes through the same checks as `create` steps 1–5:
  creation lock, eligibility, no nesting, outermost marker,
  `PROJECT_EXISTS` and `WORKSPACE_EXISTS`. `--adopt` is not supported.
- For marker rules, eligibility looks at the files the fork **will** create.
  If the source rev has `index.json` at its root and `f1/**/index.json` is a
  rule, then `fork templates/react f1/new-app` is eligible even though
  `f1/new-app` doesn't exist yet.
- The fork commit also gets a `Clade-Eligible-By` trailer.
- The source is only read through committed objects, so it needs no lock.
- Write a commit on the new `main`: the tree is the source rev's tree, the
  parent is the source rev, with `Clade-Op: fork` and `Clade-Forked-From`.
- Fill the workspace: build it in `.store/tmp/<random>/` with a fresh index
  and `read-tree -u`, put a `.clade-pending` file in it, `rename(2)` it to
  `<root>/<project>`, create the ref with expected-old zero, then remove
  `.clade-pending`.
- Only `main` is created. The source's other branches are not copied.
- Uncommitted changes in the source workspace are **not** included. The output
  says exactly what was forked.

Output:

```text
forked templates/react@main (9c41e07ab2d3) to apps/sales-dash
head: 5d0e…(40 hex)
workspace: /srv/clade/apps/sales-dash
```

### `clade list`

```text
clade list [--prefix <path-prefix>] [--limit <n>] [--cursor <c>]
```

The default limit is 100, with a maximum of 1000. Projects are sorted by path:

```text
PROJECT                     HEAD          BRANCHES  UPDATED
apps/hr-portal              a81c03f2e9d1  1         2026-12-10T16:02:11Z
apps/sales-dash             5d0e7b19c2aa  3         2026-12-11T09:14:52Z
teams/finance/apps/budget   0c9d2e4f1a7b  1         2026-12-09T11:40:03Z
```

If there are more, stderr gets
`note: more projects; next page: clade list --cursor <c>`.

### `clade info <project>`

Takes no lock.

```text
project: apps/sales-dash
workspace: /srv/clade/apps/sales-dash
forked from: templates/react@main@9c41e07ab2d3
updated: 2026-12-11T09:14:52Z
branches:
  main      5d0e7b19c2aa  2026-12-11T09:14:52Z
  draft-42  77ab01c3d9e0  2026-12-11T08:50:10Z  ahead 3, behind 1
  draft-43  12fe9a0b4c51  2026-12-11T09:01:27Z  ahead 1, behind 0, merging
```

### `clade delete`

```text
clade delete <project> --confirm <project> [-m <message>]
```

Soft-deletes a project and **all** its branches. The data stays recoverable
until an operator removes it. The default message is "Delete project".

1. If `--confirm` doesn't equal `<project>`, fail with
   `CONFIRMATION_REQUIRED`.
2. Take the creation lock, the project lock in exclusive mode (this blocks all
   branch commands on the project), then every branch lock in sorted order.
3. For each branch: stage the workspace, then write a tombstone commit
   (tree = workspace tree, parent = head, `Clade-Op: delete`). Uncommitted
   work and merges in progress are captured, so nothing is lost.
4. Move every workspace into
   `.store/trash/<project-with-slashes-as-%2F>-<unixNano>/<branch>` with
   `rename(2)`.
5. In one ref transaction (`update-ref --stdin`): for each branch, create its
   deleted ref and delete its head ref, checked against the old head. If the
   transaction fails, rename the workspaces back and fail.
6. Remove the index caches and merge state files.

Afterwards the path is free to reuse. Phase 1 has no undelete command;
recovery is manual from the deleted refs.

Output:

```text
deleted apps/sales-dash (3 branches)
refs: refs/clade/deleted/apps/sales-dash/_b/{main,draft-42,draft-43}/1765443292000000000
trash: /srv/clade/.store/trash/apps%2Fsales-dash-1765443292000000000
```

---

## Branch commands

### `clade branch create`

```text
clade branch create <project> <branch> [--from <rev>]
```

1. Validate the name. `main` gives `BRANCH_EXISTS`.
2. Take the project lock in shared mode and the new branch's lock in exclusive
   mode.
3. Resolve `--from` (default `@main`) to a committed rev. `WORKSPACE` is not
   allowed.
4. If the branch ref exists, fail with `BRANCH_EXISTS`.
5. Build the workspace in `.store/tmp/`, then rename it to
   `.store/branches/<project>/_b/<branch>`. A leftover directory at the target
   with no ref is replaced, since `.store/branches/` is fully owned by
   GitClade.
6. In one ref transaction: `verify` main's head (so the project wasn't deleted
   meanwhile), then `create` the branch ref.

No commit is written. The branch head equals `--from`, and creation is
recorded in the reflog. A project has at most 100 branches
(`TOO_MANY_BRANCHES`).

Output:

```text
created branch draft-42 of apps/sales-dash at 5d0e7b19c2aa
workspace: /srv/clade/.store/branches/apps/sales-dash/_b/draft-42
```

### `clade branch list <project>`

Takes no lock. Output uses the same branch table as `clade info`, with `main`
first and then sorted by name. Ahead and behind counts are measured against
`main` and capped at 1000.

### `clade branch delete`

```text
clade branch delete <project> <branch> --confirm <branch>
```

Soft-deletes one branch other than `main`.

- `main` fails with `CANNOT_DELETE_MAIN` (use `clade delete`).
- If `--confirm` doesn't equal the branch name, fail with
  `CONFIRMATION_REQUIRED`.
- Takes the project lock in shared mode and the branch lock in exclusive mode.
- If the workspace is clean and no merge is in progress, the deleted ref points
  at the head. Otherwise a tombstone commit captures the workspace first, as
  in `clade delete`.
- The workspace goes to trash, and the ref is moved in one transaction. The
  merge state file and index cache are removed.

Output:

```text
deleted branch draft-42 of apps/sales-dash (merged into main)
ref: refs/clade/deleted/apps/sales-dash/_b/draft-42/1765443292000000000
trash: /srv/clade/.store/trash/apps%2Fsales-dash@draft-42-1765443292000000000
```

If the branch wasn't merged, the first line ends `(NOT merged into main)`
instead. If a tombstone was written, a `tombstone: <sha>` line is added.

### `clade merge`

```text
clade merge <project> <from> [--into <branch>] [-m <message>]
            [--expected-head <sha>] [--no-ff] [--dry-run]
```

Merges the committed head of branch `<from>` into `--into` (default `main`),
using git's own merge (`git merge-tree --write-tree`). **Conflicts are not an
error:** the target workspace receives git's conflict markers, and the next
`clade commit` on the target completes the merge. The default message is
"Merge `<from>` into `<into>`".

1. `<from>` equal to `<into>` gives `INVALID_ARGUMENT`. Both branches must
   exist (`BRANCH_NOT_FOUND`).
2. Take the project lock in shared mode and the **`<into>`** branch lock in
   exclusive mode. The source is read through its committed head only; its
   uncommitted changes are **not** merged.
3. Check `--expected-head` (`HEAD_MOVED`). If a merge is already in progress on
   `<into>`, fail with `MERGE_IN_PROGRESS`.
4. Stage `<into>`'s workspace. If it is dirty, fail with `DIRTY_WORKSPACE`.
   Merges never mix with uncommitted work.
5. Let `I` be `<into>`'s head and `F` be `<from>`'s head.
   - `F` is reachable from `I`: **already up to date**, and nothing changes.
   - `I` is an ancestor of `F`, and `--no-ff` is not set: **fast-forward**.
     Update the workspace to `tree(F)` (`read-tree --reset -u`) and CAS the
     ref from `I` to `F`.
   - Otherwise run `git merge-tree --write-tree -z --name-only --messages I F`.
     - **Exit 0 (clean):** tree `T`. Update the workspace to `T`, write a
       commit with tree `T`, parents `[I, F]` and `Clade-Op: merge`, then CAS
       the ref. Result: **merged**.
     - **Exit 1 (conflicts):** git returns tree `T` whose conflicted files
       contain conflict markers (`diff3` style), plus a list of conflicts.
       Write the merge state file (01 §6), then update the workspace to `T`.
       The ref is **unchanged**. Result: **conflict**, exit code 4.
6. With `--dry-run`, compute and print the result, changing nothing.

Output, one of:

```text
already up to date: draft-42 (77ab01c3d9e0) is in main
```

```text
fast-forward main 5d0e7b19c2aa..77ab01c3d9e0 (merged draft-42)
  M src/App.tsx (+30 -5)
  A src/chart.tsx (+12 -0)
```

```text
merged draft-42 (77ab01c3d9e0) into main: new head c4d1e2f3a4b5
  M src/App.tsx (+30 -5)
```

```text
CONFLICT merging draft-42 (77ab01c3d9e0) into main
  content        src/App.tsx
  modify_delete  src/legacy.ts   deleted in main, modified in draft-42
workspace: /srv/clade/apps/sales-dash
hint: edit the files above to resolve the <<<<<<< ||||||| ======= >>>>>>> markers, then run:
hint:   clade commit apps/sales-dash -m "Merge draft-42 into main"
hint: to abort: clade restore apps/sales-dash --rev HEAD --discard
```

Conflict kinds are `content`, `add_add`, `modify_delete`, `file_directory`,
`binary` and `other`. Each line also includes git's own one-line message when
it adds information.

**Finishing a conflicted merge:**

- `clade status` on `<into>` shows `merging` with the list of unresolved files.
- The agent edits the files to resolve the markers. For `modify_delete`, it
  keeps the file or deletes it.
- `clade commit` on `<into>` finishes the merge. It writes a commit with
  parents `[base, fromCommit]`, `Clade-Op: merge` and `Clade-Merged-From`, then
  deletes the merge state file. It refuses with `UNRESOLVED_CONFLICTS` while
  any conflicted file still has a line starting with `<<<<<<< `, `||||||| `,
  `=======` or `>>>>>>> `, unless `--allow-conflict-markers` is given.

**Aborting:** `clade restore <project> -b <into> --rev HEAD --discard` deletes
the merge state file and resets the workspace, like `git merge --abort`.

**Updating a draft branch from main** is the same command in the other
direction: `clade merge apps/sales-dash main --into draft-42`.

---

## Version commands

All of these take `-b, --branch` (default `main`). `HEAD` in a rev means that
branch's head.

### `clade status`

```text
clade status <project> [-b <branch>] [--limit <n>]
```

Runs the staging algorithm (01 §7) and compares the head's tree with the
workspace tree. When a merge is in progress, it also scans the conflicted
files for markers. Staging failures (`NESTED_REPOSITORY` etc.) are reported as
errors, so an agent learns about a commit-blocking problem early. At most
`--limit` files are listed (default 1000).

```text
project: apps/sales-dash
branch: main
head: 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e
state: dirty, 3 files changed (+42 -7)
  M src/App.tsx (+30 -5)
  A src/chart.tsx (+12 -0)
  D src/old.ts (+0 -2)
```

On a clean workspace, the `state` line reads `state: clean`. During a merge,
these lines are added:

```text
merging: draft-43 (12fe9a0b4c51)
unresolved:
  src/App.tsx
hint: resolve the markers, then: clade commit apps/sales-dash -m "Merge draft-43 into main"
```

### `clade commit`

```text
clade commit <project> [-b <branch>] -m <message> [--meta key=value]...
             [--expected-head <sha>] [--allow-empty] [--allow-conflict-markers]
```

1. Take the project lock in shared mode and the branch lock in exclusive mode.
   Resolve head `P`.
2. If `--expected-head` is given and differs from `P`, fail with `HEAD_MOVED`.
3. Stage the workspace to get tree `W`.
4. **If a merge is in progress:**
   - check for conflict markers (`UNRESOLVED_CONFLICTS`).
   - `P` must equal the state's `base`. A state file left by a crash after a
     completed merge is cleaned up before this step (04 §6).
   - write the merge commit with parents `[P, fromCommit]`. It is written even
     if `W == tree(P)`, because recording the merge matters.
   - CAS the ref and delete the state file.
5. Otherwise, if `W == tree(P)` and `--allow-empty` isn't set, print
   `nothing to commit` and **exit 0**. Retrying a commit is always safe.
6. Otherwise write a commit with tree `W`, parent `P`, `Clade-Op: commit`,
   then `update-ref <ref> <new> <P>`.

A commit always captures the **whole workspace**. There is no partial staging.

Output (at most 1000 files listed):

```text
committed c4d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9 on apps/sales-dash@main
previous: 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e
3 files changed (+42 -7)
  M src/App.tsx (+30 -5)
  A src/chart.tsx (+12 -0)
  D src/old.ts (+0 -2)
```

### `clade log`

```text
clade log <project> [-b <branch>] [--rev <rev>] [--path <path>]
          [--limit <n>] [--cursor <c>] [--full] [--stat]
```

- Walks **first parents only**, starting from `--rev` (default `HEAD`). On
  `main`, that gives one entry per merge. To see a branch's own commits, run
  `log` on that branch.
- For a fork, the walk continues into the source's history past the fork
  commit.
- `--path` keeps only commits that touch that path or prefix.
- The default limit is 20, with a maximum of 200. Takes no lock.

The default is one line per commit: SHA, date, actor, op, subject.

```text
c4d1e2f3a4b5  2026-12-11T09:14:52Z  agent:builder-7  merge    Merge draft-42 into main
5d0e7b19c2aa  2026-12-11T08:02:40Z  agent:builder-7  commit   Add revenue chart
9c41e07ab2d3  2026-12-10T10:00:00Z  user:sahil       fork     Fork from templates/react@main@1a2b3c4d5e6f
```

`--full` prints a block per commit:

```text
commit c4d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9
parents: 5d0e7b19c2aa 77ab01c3d9e0
op: merge   branch: main   merged from: draft-42@77ab01c3d9e0
actor: agent:builder-7   session: sess_123
date: 2026-12-11T09:14:52Z
meta: ticket=WB-12

    Merge draft-42 into main
```

`--stat` adds the change list (against the first parent) under each commit.
If there are more commits, stderr gets
`note: more commits; next page: clade log apps/sales-dash --cursor <c>`.

### `clade diff`

```text
clade diff <project> [-b <branch>] [--from <rev>] [--to <rev>] [--path <path>]...
           [--patch] [--context <n>] [--max-bytes <n>]
```

- `--from` defaults to `HEAD` and `--to` to `WORKSPACE`. Only `--to` may be
  `WORKSPACE`, and in that case the command locks and stages the branch's
  workspace.
- Comparing branches is plain rev syntax: `clade diff p -b draft-42 --from @main --to HEAD`.
- By default only the summary is printed: the file change list and a total
  line. This is cheap, and agents SHOULD run it first, then ask for `--patch`
  with `--path` narrowed down.
- `--patch` appends git's unified diff (`--context`: default 3, max 20).
  Binary files get no patch text.
- The patch budget is `--max-bytes`, default 64 KiB and max 1 MiB.
  Truncation happens **at file boundaries**: a file's patch is either complete
  or left out. The left-out files are listed on stderr:
  `note: patch truncated; omitted: src/a.ts src/b.ts; rerun with --path to see them`.

```text
from: 5d0e7b19c2aa
to: WORKSPACE
3 files changed (+42 -7)
  M src/App.tsx (+30 -5)
  A src/chart.tsx (+12 -0)
  D src/old.ts (+0 -2)
```

### `clade cat`

```text
clade cat <project> <path> [-b <branch>] [--rev <rev>] [--offset <n>] [--max-bytes <n>] [--binary]
```

Prints a file **from a commit** to stdout as raw bytes. To read a live
workspace, agents use normal file tools on the workspace path.

- `--rev` defaults to `HEAD`. `WORKSPACE` is not allowed.
- `--max-bytes` defaults to 256 KiB, with a maximum of 10 MiB. If the file is
  longer, stderr gets
  `note: truncated at 262144 of 1048576 bytes; continue with --offset 262144`.
  UTF-8 text is cut back to the last complete character.
- A binary file (NUL bytes or invalid UTF-8 in the first 8 KiB) isn't printed
  unless `--binary` is given. Instead stdout gets
  `binary file, 48213 bytes; use --binary to print it`.
- A directory fails with `NOT_A_FILE`, and a missing path with `PATH_NOT_FOUND`.

### `clade ls`

```text
clade ls <project> [<dir>] [-b <branch>] [--rev <rev>] [-r] [-l] [--limit <n>] [--cursor <c>]
```

- Lists one entry per line, sorted. Directories end with `/`.
- `-r` lists files recursively, with no directory entries.
- `-l` adds size and the executable flag: `   1832  -  src/App.tsx`.
- `--rev` defaults to `HEAD`. The default limit is 1000, with a maximum of
  10000. Further pages get a `note:` line with the `--cursor` command.

### `clade restore`

```text
clade restore <project> --rev <rev> [-b <branch>] [-m <message>]
              [--expected-head <sha>] [--discard] [--dry-run]
```

Makes a branch's workspace match an earlier commit, and records that as a
**new** commit. History is never rewritten. Restoring `HEAD` discards
uncommitted changes, and aborts a merge in progress. `--rev` may be any
committed rev, including another branch (`@main`). The default message is
"Restore to `<short>`".

1. Take the project lock in shared mode and the branch lock in exclusive mode.
   Resolve head `P` and target `T`, and check `--expected-head`
   (`HEAD_MOVED`).
2. Stage the workspace to get tree `W`.
3. If `W != tree(P)`, or a merge is in progress:
   - without `--discard`, fail with `DIRTY_WORKSPACE`, listing the changed
     files.
   - with `--discard`, remember `W` as the discarded tree. Its objects are
     already stored, so it can be recovered until it is pruned (≥ 2 weeks).
4. With `--dry-run`, print the files that would change between `W` and
   `tree(T)`, and modify nothing.
5. Delete the merge state file if there is one.
6. Update the workspace with `read-tree --reset -u tree(T)` on the branch
   index. Files tracked in `W` but not in `T` are removed, files in `T` are
   written, and ignored files are untouched.
7. If `tree(T) != tree(P)`, write a commit with tree `tree(T)`, parent `P`,
   `Clade-Op: restore` and `Clade-Restored-From: <T>`, then CAS the ref.
   Otherwise no commit is made. This is the "discard changes" and
   "abort merge" case.

Output:

```text
restored apps/sales-dash@main to 9c41e07ab2d3: new head e1f2a3b4c5d6
discarded uncommitted changes: tree 4b5c6d7e8f90
  recover within 2 weeks: git --git-dir=/srv/clade/.store/repo.git archive 4b5c6d7e8f90 | tar -x -C <dir>
merge aborted: draft-43
  M src/App.tsx (+2 -30)
  D src/chart.tsx (+0 -12)
```

The `discarded` and `merge aborted` lines appear only when they apply. A
discard to `HEAD` prints `workspace reset to HEAD (no new commit)`.

If step 6 fails partway (disk full, process killed), the workspace may be
mixed but the ref is unchanged. The next `status` shows the difference, and
running `restore --rev HEAD --discard` is the documented recovery. A missing
workspace (`WORKSPACE_MISSING`) is recreated the same way.
