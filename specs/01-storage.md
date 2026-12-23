# 01 — Storage

## 1. On-disk layout

Example store with the pattern file `apps/*/`, `teams/*/apps/*/` and
`f1/**/index.json`:

```text
<root>/
├── .cladeprojects                      # project pattern file (§2)
├── .store/
│   ├── clade.json                      # store format version, created by `clade init`, never rewritten
│   ├── repo.git/                       # bare repository (reftable ref format)
│   ├── ignore                          # store-wide file ignore rules (core.excludesFile, §8)
│   ├── config                          # two optional settings (§1 "Settings"); not created by `clade init`
│   ├── branches/<project>/_b/<branch>/ # workspaces of non-main branches
│   ├── indexes/<project>/_b/<branch>@.index  # per-branch git index (a cache, §7)
│   ├── merges/<project>/_b/<branch>@.json    # merge-in-progress state (02, `clade merge`)
│   ├── branch-created/<project>/_b/<branch>@.json  # who created a branch and why (§6)
│   ├── changes/<id>.snap               # change-feed snapshots; <id> is the cursor (02, `clade changes`); created on first use. Full (gzip) or a delta against another snapshot (§1 "Change-feed snapshots"); capped at 256 MiB by `maintain`
│   ├── lineage/<project>.json          # lineage cache: a project's parent and whether it follows it (§5, 02 `clade forks`); a cache of history, rebuilt when missing
│   ├── rollouts/<template>/<unixNano>.json   # one record per `update --all-forks-of` run (02 `clade update`); advisory, pruned by `maintain` after 90 days
│   ├── locks/_create.lock              # project creation/deletion lock
│   ├── locks/_maintenance.lock
│   ├── locks/_snapshots.lock           # held during snapshot writes and eviction
│   ├── locks/_serve-tokens.lock        # held while `serve token add|remove` rewrites the token file
│   ├── serve/tokens.json               # tokens of `clade serve` (02): SHA-256 of each secret, actor, project patterns; mode 0600 in a 0700 folder; created by `serve token add`; never served by any API
│   ├── locks/<project>/_p.lock         # project lock
│   ├── locks/<project>/_b/<branch>.lock      # branch lock
│   ├── locks/<project>/_n/<first-part>.lock      # branch name lock (create/delete), in lower case
│   ├── tmp/                            # scratch space for in-flight operations (`quarantine-*`: a push through `clade serve` in flight, removed when it ends; 02)
│   └── trash/                          # soft-deleted workspaces, merge states and branch records
├── apps/
│   ├── sales-dash/                     # project "apps/sales-dash", main workspace
│   └── hr-portal/
├── teams/finance/apps/budget/          # project "teams/finance/apps/budget"
└── f1/
    ├── unique1/index.json              # marker → project "f1/unique1"
    └── f2/unique1/index.json           # marker → project "f1/f2/unique1"
```

- The **main workspace** of project `<p>` is always `<root>/<p>`.
- The workspace of any other branch `<b>` is
  `<root>/.store/branches/<p>/_b/<b>`. It lives outside the project area, so a
  branch folder can never match a pattern and look like a new project.
- Everything internal sits under `.store/` with keys of the form
  `<project>/_b/<branch>`. The `_b` segment can never appear in a project path
  (§4), so these keys are unambiguous.
- Clade's own files for a branch put an `@` before the suffix
  (`<branch>@.index`, `<branch>@.json`). No branch name has an `@`, so the file
  of branch `a` is never where the folder of a branch `a.index/b` goes. Lock
  files are `<branch>.lock`: git refuses a part ending in `.lock`.
- A file name in `.store/trash` is the project, `<project>@<branch>` or the
  branch with every `/` written as `%2F`. One that would pass 255 bytes is cut
  and ends in `~` and a hash of the whole name.

`clade.json`:

```json
{ "format": 1, "createdAt": "2026-12-10T09:00:00Z" }
```

Every command MUST refuse a store whose `format` is unknown (`UNSUPPORTED_FORMAT`).

**There is no project registry file.** The set of projects and branches is
exactly the set of refs under `refs/heads/projects/` (§3). Workspace paths are
always derived from IDs.

### Settings

`.store/config` is a file in git's config format that a store need not have:

```ini
[limits]
	maxFileSize = 100m
[trash]
	keepDays = 7
```

| Key | Meaning | Default |
|---|---|---|
| `limits.maxFileSize` | The largest file clade stores, in bytes; `k`, `m` and `g` multiply by 1024. Above 0. | 100 MiB |
| `trash.keepDays` | Days `maintain` leaves trash. `0`: the next run removes it. | 7 |

- Git parses it (`git config --file`, no includes), at most once in a command
  and only in a command that needs it: one that stages a workspace, checks a
  push, runs maintenance or starts a server. Without the file no git process
  runs.
- It is read again at each use, so an edit needs no restart of `clade serve`.
- A file that can't be read, an unknown key or an invalid value is
  `INVALID_CONFIG`; the message names the file and the key, and the hint the
  valid keys. A mistyped key is an error so that it can't silently do nothing.
  `maintain` then removes and repacks nothing.

### Change-feed snapshots

`.store/changes/<id>.snap` holds one state of the change feed: every ref under
`refs/heads/projects/` and `refs/clade/deleted/` with its value. `<id>` is the
SHA-256 of the state written as sorted `<ref> <sha>` lines (the cursor), so the
file name says exactly what state it must rebuild to. A file is one of two
kinds:

- **Full:** `gzip("<ref> <sha>\n"…)`. The only kind before delta snapshots.
- **Delta:** a plain text line `#clade-delta <base-id>`, a newline, then
  `gzip(ops)`, where `ops` are sorted lines `+<ref> <sha>` (new or moved ref)
  and `-<ref>` (gone). Applied to the state `<base-id>` it gives this state.
  Ref names start with `refs/`, so the `#` line can't be mistaken for a full
  snapshot. Maintenance can read the base from the first line without
  decompressing the snapshot.

A state is stored as a delta against the snapshot its poll started from (the
`--since` cursor) when the state has at least 4 KiB of lines, the delta's lines
take at most a quarter of that, and the chain under it (deltas down to a full
snapshot) would be at most 8 deltas long. Otherwise it is stored in full.
New snapshots with no `--since` are full.
Reading a cursor follows the base links to the full snapshot, then applies the
deltas and checks each resulting state against its file name. A missing,
damaged, swapped or looping link produces `CURSOR_EXPIRED`. Polling refreshes
the cursor's modification time. Maintenance counts that time for every
snapshot it depends on, and removes dependents before their bases.

`maintain` evicts the least recently used snapshots until the files total at
most 256 MiB. A poll that writes a full snapshot also checks the cap and can
evict older states while keeping the new one. Snapshot writes and evictions
share `_snapshots.lock` so the dependency graph stays consistent.

## 2. Project pattern file: `.cladeprojects`

A plain-text file at the store root, using **gitignore syntax**. It answers
one question: *which folders may be projects?* There are two kinds of
pattern, told apart the same way gitignore does, by a trailing `/`:

| Kind | Looks like | Meaning |
|---|---|---|
| **Folder pattern** | ends with `/`: `apps/*/` | A matching folder may be a project. |
| **File (marker) pattern** | no trailing `/`: `f1/**/index.json` | A folder that **directly contains** a matching file may be a project. That file is the folder's *marker*. |

```gitignore
# Which folders may be projects. gitignore syntax:
#   one pattern per line, last match wins, `!` excludes,
#   `*` = one level, `**` = any depth, leading `/` anchors to the root.
#   Trailing `/`  → folder pattern: the folder itself may be a project.
#   No trailing / → marker pattern: the folder containing the file may be a project.
apps/*/
teams/*/apps/*/
f1/**/index.json
!f1/shared/
!**/_archive/
```

The marker file can have any name the user chooses. A name that means only
"this is a project", such as `clade-app.json`, avoids accidental matches, but
nothing requires it.

### Syntax

The syntax is exactly gitignore's:

- Blank lines and `#` comments are skipped. `\#` and `\!` escape.
- A leading `!` negates the pattern.
- A pattern containing `/` (other than at the end) is anchored to the root.
  A pattern without one matches a name at any depth.
- `*`, `?` and `[...]` don't match `/`. `**/`, `/**` and `/**/` behave as in
  gitignore.

The one deliberate difference is that in gitignore a pattern without a
trailing `/` matches folders as well as files. Here it **only** matches
files, so that each line is unambiguously one kind.

### Evaluation

The file is split by kind, **keeping line order**:

- the **folder rules**: every line ending in `/`, including `!` lines.
- the **marker rules**: every other line, including `!` lines.

Each candidate is evaluated against its own kind's rules, and the **last
matching rule wins**. It ends up in one of three states: `include`, `exclude`
or `none` (no rule matched).

Folder `P` is **eligible** to be a project if and only if:

1. **It is selected**, either:
   - **by folder:** `P/` has state `include` under the folder rules, or
   - **by marker:** `P` directly contains a file `P/<name>` whose state is
     `include` under the marker rules. That file is `P`'s marker.
2. **No ancestor of `P` is excluded.** No ancestor `A` of `P` (`P` itself
   included) has state `exclude` under the folder rules. This is gitignore's
   rule that a child can't be re-included once its parent folder is excluded,
   and it applies to both kinds. For example, `!f1/shared/` rules out
   everything below `f1/shared`, including markers.
3. **`P` satisfies the project ID grammar** (§4).
4. **No nesting.** `P` is not inside an existing project, and doesn't contain
   one.
5. **Outermost marker wins.** No proper ancestor of `P` contains a marker,
   that is, no ancestor is itself selected by marker. If markers exist at
   several levels, only the topmost folder is eligible, and deeper markers are
   ordinary files of that project.

Rules 4 and 5 are checked at creation (02, `clade create`). Rule 5 only looks
at markers. Folder patterns such as `f1/**/` may still make both `f1/a` and
`f1/a/b` eligible, and then rule 4 decides whichever is created first.

### Markers matter only at creation

Eligibility is checked only when a project is **created** (`create`, `fork`)
and when `verify` reports on the layout. After that, a project exists because
its ref exists (§3), so:

- Removing, moving or re-adding a marker changes nothing about an existing
  project. `verify` reports a removed marker as `marker_missing`, for
  information only.
- A marker inside an existing project is a plain file. It doesn't make that
  inner folder a project, even if the outer project's marker is removed later,
  because the no-nesting rule applies to existing projects.
- To turn an inner folder into its own project, delete the outer project
  first (soft delete). The inner folder then shows up as a candidate in
  `verify`, and `create --adopt` tracks it.
- `clade` never creates, splits or removes a project on its own.

Every `create` and `fork` commit records the rule that made the folder
eligible, in a `Clade-Eligible-By` trailer (§5). `verify` uses it to tell a
removed marker apart from a pattern change.

### Discovery (`verify`)

`verify` walks the root top-down to list candidates:

- It never descends into `.store/`, into existing project workspaces, or into
  any folder whose name fails the project ID segment grammar. This rules out
  `node_modules`, dot-folders and `_`-folders, and keeps the walk cheap.
- It stops descending at the first eligible folder on each path, so only the
  **outermost** candidates are listed.
- Markers inside existing projects are found from the committed trees
  (`ls-tree`) of their `main` heads, not by walking the workspaces.

### Implementation

Matching MUST behave exactly like git's. The reference implementation writes
the folder rules and the marker rules to two temporary excludes files. It
then runs `git check-ignore --no-index --non-matching --verbose --stdin`
against each: folder candidates are passed with a trailing `/`, and marker
candidates (the files directly inside a folder) without one. Rules 2, 4 and 5
are applied in Go. A Go matcher MAY replace this if it passes the same
conformance tests (06 §3).

### Lifecycle

- `clade init` writes this default:

  ```gitignore
  # Which folders may be projects (gitignore syntax; `!` excludes).
  # Trailing `/` = folder pattern; no trailing `/` = marker file pattern.
  apps/*/
  ```

- The file is read by every command that checks eligibility (`create`,
  `fork`, `verify`), so edits take effect immediately.
- **Changing the file never affects existing projects.** A project that a new
  rule excludes keeps working, and `verify` reports it as `project_excluded`.
  Only creating new projects is gated.
- An unreadable or syntactically invalid file fails eligibility checks with
  `INVALID_PATTERN_FILE`, giving the line number. Other commands keep working.

## 3. Refs

| Ref | Purpose |
|---|---|
| `refs/heads/projects/<project>/_b/<branch>` | A branch head. |
| `refs/clade/deleted/<project>/_b/<branch>/<unixNano>` | A soft-deleted branch's tombstone commit. A project deletion is every such ref of one project with one `<unixNano>`, `main` included; `undelete` removes them. |

- **A project exists exactly when `.../<project>/_b/main` exists.**
- **Stability promise.** The ref layout above is part of the CLI contract,
  because CI reads the store with plain git. If it ever changes, `clade ref`
  keeps printing a name that works, and the change is called out in the
  release notes. Reading the store with plain git is fine; writing to it
  with plain git is not supported, because that skips every check.
- Projects and branches are listed by enumerating `refs/heads/projects/` and
  splitting each name at the `/_b/` segment.
- The repository's own `HEAD` points at `refs/heads/clade-unused`, which never
  exists and is never read.
- Every ref update passes `-m "clade <op> <kind>:<id>"` and the
  repo sets `core.logAllRefUpdates=always`. Ref-only operations, such as
  creating a branch or a fast-forward merge, are therefore audited in the
  reflog. The ops are `create`, `fork`, `commit`, `restore`, `merge`,
  `branch-create`, `delete` and `undelete`, and the id is the actor
  (`agent:builder-7`). `clade changes` reads these messages.
- Under reftable, **deleting a ref also drops its reflog**. A deleted
  branch therefore leaves no log of its own; its record is the tombstone
  ref created in the same transaction, whose reflog holds
  `clade delete <actor>`. `undelete` creates the branch ref again, with a
  new reflog starting at `clade undelete <actor>`.

## 4. Identifier and input validation

### ProjectID (= project path)

- 1 to 8 segments joined by `/`, at most 255 bytes in total.
- Each segment matches `^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`: lowercase
  letters, digits and hyphens, 1–63 characters, not starting or ending with a
  hyphen.
- This rules out dot-folders (`.store`, `.git`), `_`-prefixed names (`_b`),
  `node_modules`, uppercase letters (which could collide on case-insensitive
  macOS filesystems) and anything unsafe in a ref or file name.
- Invalid input returns `INVALID_PROJECT_ID`.

### BranchName

- Branch names are chosen freely by whoever creates the branch. GitClade
  imposes no prefix and no naming convention. The only limits are what is
  safe for git refs, folders and clones:
  - ASCII letters, digits, `.`, `_`, `-`, and any number of `/`-separated
    parts, at most 200 bytes in total. No `@` (it separates project and branch
    in clade's records), no spaces and no other characters.
  - Git's rules: no empty part, no part starting with `.` or ending in
    `.lock` (in any capitals: macOS takes `a.LOCK` for `a.lock`), no `..`, no
    trailing `.`.
  - The name doesn't start with `-`, which a command would read as an option.
    A later part may, since it is never an argument of its own.
  - The name isn't `HEAD` and doesn't start with `HEAD/`, in any capitals: a
    clone keeps `origin/HEAD` there.
- `/` groups branches, for example `agent/run-12` or `release/v1.2`. A
  name can't be both a branch and a group: `agent` and `agent/x` can't both
  exist (`BRANCH_NAME_CONFLICT`), because git refs and folders can't hold
  both.
- Names must differ in more than capitals, in every part they share: `Fix`
  next to `fix`, `Agent` next to `agent/x` and `Agent/x` next to `agent/y` are
  all `BRANCH_NAME_CONFLICT`, since macOS would put them in one folder. The
  rule is the same everywhere, so a store can move between systems. Deleted
  branches don't count.
- Plain git can still make such a pair. Then every command that writes to
  one of the two branches or its workspace, or takes a snapshot of the
  workspace (`status`, `diff` of the workspace, `commit`, `restore`, `merge`
  into it, `update`, `emancipate`, `rejoin`, `branch delete`, a push to it),
  fails with `BRANCH_NAME_CONFLICT` and changes nothing: the command would
  read or change the other branch's files. Commands that only read commits
  keep working. `clade verify` says how to rename one.
- Selecting a branch is exact: if only `fix` exists, `Fix` is
  `BRANCH_NOT_FOUND`.
- A name that goes on from a deleted branch's record (`a/<unixNano>` after
  branch `a` was deleted at that stamp) is `BRANCH_NAME_CONFLICT`: it could
  never be deleted (§3).
- `main` is the only reserved name. It always exists, and it can't be created
  or deleted with `clade branch` commands.
- Invalid input returns `INVALID_BRANCH_NAME`.

### Paths (inside a workspace)

- Relative POSIX paths with `/` separators. No leading `/` or `./`, and no
  trailing `/`, except that the empty string means "workspace root" where a
  path prefix is allowed.
- No `.` or `..` segments, no empty segments, no NUL bytes, no backslashes.
- No segment may equal `.git`, compared case-insensitively.
- At most 4096 bytes in total and 255 bytes per segment.
- Invalid input returns `INVALID_PATH`. A path is never "cleaned" silently.

### Revisions

The grammar is deliberately small. A rev is never passed to git unvalidated.

| Form | Meaning |
|---|---|
| `HEAD` | Head of the branch given with `-b` (default `main`). |
| `HEAD~N` | N first-parent steps back from that head, 1 ≤ N ≤ 10000. |
| `@<branch>` | Head of another branch of the same project, for example `@main`. |
| `@<branch>~N` | N first-parent steps back from that branch's head. |
| 7–40 lowercase hex characters | A commit, possibly abbreviated. It must be unambiguous. |
| `WORKSPACE` | The current contents of that branch's workspace. Only allowed where the spec says so (`diff --to`). |

**Reachability rule:** a resolved commit MUST be reachable from at least one
live branch head of the **same project**. Otherwise the result is
`REVISION_NOT_FOUND`, even if the object exists in the shared store. This
stops one project from reading another project's content by SHA. A fork can
read its inherited history, which is reachable by construction.

### Commit messages and metadata

- `message`: 1 to 16 KiB of UTF-8, no NUL. The first line is the subject,
  which must be non-empty. Like git and GitHub, there is no subject length
  limit: generated subjects embed branch and project names and must always
  be accepted. Output stays bounded where subjects are shown instead: the
  one-line `clade log` cuts them at 100 characters ending in `…`. Trailing
  whitespace is trimmed.
- `metadata` keys match `^[A-Za-z][A-Za-z0-9-]{0,63}$`. Values are single-line
  UTF-8, at most 1 KiB each. There are at most 32 entries.

## 5. How commits are encoded

| Git field | Value |
|---|---|
| author name | `<kind>:<id>`, for example `agent:builder-7` |
| author email | `<id>@<kind>.clade.invalid` |
| committer | `clade <clade@system.clade.invalid>` |
| dates | Wall-clock UTC at commit time |
| message | The `-m` message, a blank line, then the trailers |

The author above is what clade writes itself. A commit that came through git
(02, "The `clade::` remote") keeps its author as written: **any non-empty
name**, and any email. It has no `Clade-Actor`, so its author is not an actor:
who pushed it is an actor, and the push's reflog entry records it. Text output
shows control characters, characters that reorder a line and bytes that aren't
UTF-8 in such a name escaped (`\x1b`, `\u202e`); JSON has the name as it is.

Trailers, in this order:

```text
Clade-Actor: agent:builder-7
Clade-Session: sess_123                   # if --session or CLADE_SESSION is set
Clade-Op: commit                          # create | fork | commit | restore | merge | delete
                                          # | update | update-skip | emancipate | rejoin
Clade-Branch: region-filter                    # branch the commit was made on
Clade-Restored-From: <sha>                # restore only
Clade-Forked-From: <project>@<branch>@<sha>   # fork only
Clade-Eligible-By: line 3 "f1/**/index.json" marker index.json   # create and fork only
Clade-Merged-From: <branch>@<sha>         # merge only
Clade-Updated-From: <project>@<branch>@<sha>  # update and update-skip only
Clade-Emancipated-From: <project>@<branch>    # emancipate only
Clade-Meta-<key>: <value>                 # one per metadata entry, keys sorted
```

`clade log` parses these trailers back into readable fields. A trailer named
`Clade-*` in the caller's own message is rejected with `INVALID_ARGUMENT`, so
callers can't spoof audit fields.

**Lineage is read from these trailers.** A project's parent is the
`Clade-Forked-From` of its fork commit, found by walking `main` first-parent
from its head: the first `emancipate` or `rejoin` found says whether it follows
that parent, and the first `fork` ends the walk (02, `clade forks`). `update`,
`update-skip`, `emancipate` and `rejoin` are written by `update` and
`update --skip` (02) and by `emancipate`/`rejoin` (02). An `emancipate` or
`rejoin` commit has exactly one parent (the head it was written on) and the
head's own tree, so it changes no file. `emancipate` carries
`Clade-Emancipated-From: <project>@<branch>` (the parent it stopped following)
and the reason as its message body, between the subject and the trailers;
`rejoin` has no extra trailer, and its message body, if any, is the optional
`-m` note. The cache in `.store/lineage/` only
saves the walk and is never trusted over it.

**Rollout records** (`.store/rollouts/<template>/<unixNano>.json`, 02 `clade
update --all-forks-of`) are written temp file, `fsync`, rename at the start of
a rollout and after each project. They say what a rollout did and never decide
anything: `forks --missing` reads the newest covering one to explain a
`not updated` row, and `maintain` removes those older than 90 days. The
folder under `rollouts/` is the template's project ID, nested as a project is.

## 6. Merge state file and branch creation record

`.store/merges/<project>/_b/<branch>@.json` exists only while a merge is in
progress on that branch:

```json
{
  "from": "region-filter",
  "fromCommit": "<sha>",
  "base": "<sha of the target branch head when the merge started>",
  "conflicts": [ { "path": "src/App.tsx", "kind": "content" } ],
  "incoming": ["src/filters.ts"],
  "startedAt": "2026-12-10T09:00:00Z",
  "actor": { "kind": "agent", "id": "builder-7" }
}
```

An update (`clade update`) is a merge that also has `"op": "update"` and
`"source": {"project": "templates/react", "branch": "main"}`; its `from` is the
upstream project (with `@<branch>` unless main). Both fields are absent for a
merge of a branch.

`incoming` lists the files the merge brings into the workspace that `base`
does not have, so staging (§7) keeps tracking them. It is left out when there
are none. Settling a path of an update (`--take-upstream`, `--keep-own`)
rewrites it.

`"filesPending": true` is written before the workspace is updated and removed
once all files are there. If a later command finds it, the merge was killed or
failed in between: the workspace may lack what the merge brings, with no
conflict markers to show it. So `commit` and settling a path then fail with
`MERGE_IN_PROGRESS`, `status` says so, and a rollout doesn't count the branch
as holding the update. Abort it and merge again.

This file is GitClade's equivalent of git's `MERGE_HEAD`. It is written with
write-to-temp, `fsync`, then `rename`. It is only read or written while
holding the branch lock.

**Branch creation record.** `.store/branch-created/<project>/_b/<branch>@.json`
says who created a branch and why, so the name doesn't have to:

```json
{
  "createdAt": "2026-12-11T08:50:10Z",
  "actor": "agent:builder-7",
  "session": "sess_123",
  "from": "@main",
  "fromCommit": "5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e",
  "meta": [{ "key": "ticket", "value": "WB-12" }]
}
```

A branch made by a push through git has `"from": "push"` and, when that push
brought commits the store didn't have, `"push": {"builtOn": ["<sha>", …]}`: the
commits of the push are those reachable from `fromCommit` and from none of
`builtOn`. `log` reads it to name their pusher (02 `clade log`). A push that
builds on more than 100 commits writes no `push`, as do older records.
`branch list` doesn't show the field.

`branch create` writes it (temp, `fsync`, rename) before creating the ref,
and removes it if the create fails. `branch delete` and `delete` remove it
after the ref transaction (`delete` keeps them in trash for `undelete`). A record left without a ref (a crash in between)
is replaced by the next create of that name. `main` has none: the project's
first commit records its creation. It is not in git, because no commit is
written when a branch is created, and git's reflog expires. `branch list`
reads it without a lock; a missing or unreadable record only blanks the
creator.

## 7. Per-branch index

Each branch has a permanent index at
`.store/indexes/<project>/_b/<branch>@.index`. It is **purely a cache**. It
lets git skip re-hashing files whose size and modification time haven't
changed. It never decides what is in a snapshot: git treats every path in its
index as tracked, so ignore rules no longer apply to it. Every snapshot
therefore starts from the branch head, or from the merge in progress, never
from what an earlier command saw.

A snapshot depends only on the branch head, the files on disk, the ignore
rules (§8) and the merge in progress, if there is one. A file the head tracks
stays tracked even if a `.gitignore` matches it, and so does a file the merge
brings in. Any other file is included only if no ignore rule matches it now.

- It is never exposed as a staging area. A commit is always a snapshot of the
  whole workspace.
- If it is missing or corrupt, rebuild it with `read-tree <head>`. That is
  slower once, but loses no data. Before the first commit there is no head, and
  staging starts from an empty index.
- It is only read or written while holding the branch lock.

### Staging algorithm, shared by `status`, `commit`, `diff --to WORKSPACE`, `restore`, `merge` and the delete commands

0. Reset the index to the head with `git read-tree -m -i <head>`. Entries that
   match the head keep their stat data, so unchanged files are not hashed
   again (changed ones are, by every command until they are committed). `-i`
   because the workspace may have changed since the index was written. While a
   merge is in progress (the state file's `base` is the head), then add the
   files in `incoming` (§6) that are on disk, with `update-index --add
   --replace`. A state file for another head, or one that can't be parsed,
   counts as no merge.
1. `git add -A -- .` with the branch's `GIT_WORK_TREE` and `GIT_INDEX_FILE`.
   New objects go to a folder of the command's own in `.store/tmp/`
   (`GIT_OBJECT_DIRECTORY`, with the store's objects as an alternate), and
   are moved into the store before step 5. So a snapshot that is refused
   leaves nothing in the store.
   On macOS it runs with `core.fsyncMethod=batch`: one disk flush for all the
   new objects instead of one each, so the first commit of a large project
   takes seconds, not minutes. git documents it as just as safe there.
2. Reject any gitlink entries in the index (mode `160000`). These mean a nested
   repository, for example an agent ran `git init` in a subfolder. Error:
   `NESTED_REPOSITORY`, listing the paths.
3. Reject symlinks (mode `120000`) with `SYMLINK_NOT_ALLOWED`, listing the
   paths.
   Reject any path containing a newline or a tab with `INVALID_PATH`, so that
   line-based CLI output stays unambiguous (05 §2).
4. Check the size limit against the staged blobs and fail before writing a
   tree: `FILE_TOO_LARGE` for any blob larger than `limits.maxFileSize`
   (§1 "Settings"), default 100 MiB. Content that the head, or the other side of
   a merge in progress, already has is accepted at any size, so lowering the
   limit never blocks a project. There is no limit on the number of files.
5. `git write-tree` produces the workspace tree `W`.
6. Compare `W` with the head's tree `H`. `W == H` means clean.

Blobs written by staging but never committed are garbage, cleaned up by
maintenance after the prune grace period.

The no-nesting rule (§2) guarantees that a project workspace never contains
another project, so staging never sweeps up a neighbour's files.

## 8. File ignore rules

These decide **which files inside a workspace** are versioned. They are a
separate mechanism from the project pattern file.

**The store's rules win.** A file is ignored if the store's rules (2 and 3
below) ignore it, **or** if git's normal evaluation, `.gitignore` files
included, ignores it. So an app's `.gitignore` can add ignores but can never
re-include what the store ignores: a `!.env` line has no effect. This
matters because `.gitignore` files are versioned content. They arrive through
merges, forks and later pulls, and must not be able to expose a local
secret. Ignore policy for the store belongs to whoever runs it: to version a
file the store ignores, edit `.store/ignore`.

The store's own defaults cover only `.env` files, because history is never
rewritten and a committed secret can't be taken back. Which other files
belong in a project (dependencies, build output, logs) is the project's
choice, made in its `.gitignore`.

git itself gives `.gitignore` precedence over `core.excludesFile`, so
staging adds a step: after `git add -A`, `git ls-files --cached --ignored
--exclude-from=<rules 2 and 3>` lists what the store's rules alone match
(no `.gitignore` is read), and those paths are removed from the index. If
`git add` fails (for example an unborn nested repository inside a folder
the store ignores but a `.gitignore` re-includes), it is retried with every
path the store ignores excluded (`:(exclude,literal)`).

The sources:

1. The project's own `.gitignore` files in its workspace. These are versioned
   with the project, and can only add ignores on top of 2 and 3.
2. The store-wide `.store/ignore`, set as `core.excludesFile`. `clade init` writes
   these defaults:

   ```gitignore
   .env
   .env.*
   !.env.example
   ```

   It writes the file once. clade never changes it afterwards.

3. `repo.git/info/exclude`, which is internal and fixed. It contains only
   `.clade-pending`, the file left by an interrupted create or fork
   (02, `clade create`). Because store rules win, no `.gitignore` can
   re-include it.

Nothing else applies. System and global git config are disabled (§9).

Ignored files stay in the workspace untouched by every operation, including
`restore` and `merge`. git's `read-tree --reset -u` would silently overwrite
an ignored file when the target tree tracks the same path (for example a
branch that deletes an app's own `local.json` ignore rule and commits the
file, or an old commit made before a store rule was added). So before
`restore` or `merge`
updates a workspace, every path the target adds is checked on disk. If an
ignored file is in the way (a file at that path, an untracked file inside a
folder at that path, or an untracked file where the target needs a folder),
the command fails with `IGNORED_FILES_IN_THE_WAY`, listing them, and
changes nothing. A dry run reports the same error.

A file the store ignores that a commit still tracks is dropped from the next
snapshot: `status` shows it as deleted, and the file stays on disk, ignored.
This happens when a rule is added to `.store/ignore` after the file was
committed, and when a project comes from a store whose rules differ (a pull
or a fork of a project that versioned `.env.test`). This is intended: the local
store's ignore policy applies to every snapshot it makes, whatever earlier
commits tracked. Until the deletion is committed the workspace counts as
dirty, so `merge` into that branch fails with `DIRTY_WORKSPACE`; `restore
--discard` does not clear it, because the next staging drops the file again.
Commit the deletion, or edit `.store/ignore` to keep versioning the file.

### Names clade gives meaning to

Besides `.store/` (internal), `.cladeprojects` (at the root) and the ignore
files above, two file names inside a project have a meaning for clade:

| Name | Meaning |
|---|---|
| `.clade-pending` | Left by an interrupted `create` or `fork`; internal, never versioned (store exclude rule). |
| `.clade-own` | **Versioned**, at the project's root. The paths, in gitignore syntax, that `update` never changes (02, `clade update`). It is ordinary content for every other command: a commit of a file that doesn't parse is allowed, `status` warns about it, and only `update` fails (`INVALID_OWN_FILE`). `.clade-own` is itself always owned. |

## 9. Invoking git

All git access goes through one internal executor (`internal/git`). Rules:

- **Arguments are an array, never a shell string.** User-derived values are
  only ever passed after `--` or as validated revs and refs.
- **Use machine-readable output**: `-z`, `--porcelain`, and `--format=` with
  explicit fields.
- **Hardened environment** for every invocation:

  ```text
  GIT_DIR=<root>/.store/repo.git
  GIT_WORK_TREE=<branch workspace>            # only for workspace operations
  GIT_INDEX_FILE=<root>/.store/indexes/<project>/_b/<branch>@.index
  GIT_CONFIG_NOSYSTEM=1
  GIT_CONFIG_GLOBAL=/dev/null
  GIT_ATTR_NOSYSTEM=1
  GIT_TERMINAL_PROMPT=0
  GIT_OPTIONAL_LOCKS=0                        # read-only operations
  LC_ALL=C
  HOME=<root>/.store/tmp
  ```

- **Always-on config flags** (`-c`):

  ```text
  core.hooksPath=/dev/null
  core.fsmonitor=false
  core.autocrlf=false
  core.safecrlf=false
  core.quotePath=false
  core.excludesFile=<root>/.store/ignore
  gc.auto=0
  maintenance.auto=false
  advice.detachedHead=false
  pack.windowMemory=100m
  ```

  `pack.windowMemory` bounds the memory git takes to pack large files. It
  still compares each file with the one before, so large files that are alike
  are still stored as deltas, and packs of small files don't change. It is a
  `-c` flag because a push packs in the user's clone.

- **One exception: remote operations.** `clade push` (02) is the only command
  that talks to the network, and it uses a second runner, `git.Remote`, that
  starts from everything above and relaxes only what a push needs. The
  executor used by every other command is unchanged and still can't reach a
  network:

  ```text
  # added -c flags
  protocol.allow=never                  # then only these two are opened:
  protocol.https.allow=always
  protocol.ssh.allow=always
  credential.helper=                    # no credential helpers
  http.followRedirects=false            # a redirect would carry the token elsewhere

  # added environment
  GIT_ASKPASS=   SSH_ASKPASS=   SSH_ASKPASS_REQUIRE=never    # no prompts
  SSH_AUTH_SOCK=<the caller's>          # only if set
  GIT_SSH_COMMAND=<the caller's>        # default: ssh -o BatchMode=yes
  GIT_CONFIG_COUNT=1                    # only with CLADE_REMOTE_TOKEN, https only
  GIT_CONFIG_KEY_0=http.extraHeader
  GIT_CONFIG_VALUE_0=Authorization: Basic <base64("x-access-token:" + token)>
  HTTP_PROXY= HTTPS_PROXY= NO_PROXY=    # the caller's, if set; lowercase too
  GIT_SSL_CAINFO= GIT_SSL_CAPATH=       # the caller's, if set
  SSL_CERT_FILE= SSL_CERT_DIR=          # the caller's, if set
  ```

  `GIT_TERMINAL_PROMPT=0`, `GIT_CONFIG_NOSYSTEM=1` and `GIT_CONFIG_GLOBAL=/dev/null`
  stay, so there is no `~/.gitconfig` and no terminal prompt. Nothing else of
  the caller's environment is passed (no other `GIT_*`, and never
  `GIT_SSL_NO_VERIFY`). The token is never put in argv and never printed; git's
  stderr is redacted (the token, its base64 form, a proxy's password and any
  `Authorization:` value) **before** it is cut to 2 KiB. The process runs in its own process group (`Setpgid`), and on
  `--timeout` or an interrupt the whole group is killed. The `file://`
  transport exists only behind a hook that Go tests set; no flag or variable
  reaches it, and the released binary refuses `file://` and local paths
  before it starts git.
- **The `clade::` remote helper** (`git-remote-clade`, 02) uses this same executor
  and environment for every git call it makes, both against the store and against
  the clone a push comes from (then with `GIT_DIR=<clone>/.git` and no work tree;
  the clone's own hooks and `core.hooksPath` are overridden like any other).
  Its only extra process pair is `pack-objects` in the clone piped to
  `unpack-objects --strict` (fewer than 100 objects) or
  `index-pack --stdin --fix-thin --strict` (100 or more) in the store. It needs no network and
  runs no hook, `receive-pack` or `upload-pack`.
- Filter, diff and merge drivers are configured nowhere. A `.gitattributes`
  file in a workspace that names a driver has no effect and can't run code.
- On `SIGINT` or `SIGTERM`, `clade` kills its running git process group,
  releases its locks and exits with `INTERRUPTED`. A write that has begun to
  change files others can see is finished instead, and reports its result
  (04 §6). So an interrupted write either happened or changed no ref and no
  file. A second signal ends `clade` at once.

## 10. Repository settings written by `clade init`

```text
git init --bare --object-format=sha1 --ref-format=reftable --initial-branch=clade-unused <root>/.store/repo.git
gc.pruneExpire=2.weeks.ago
core.logAllRefUpdates=always
core.fsync=committed
core.fsyncMethod=fsync
pack.window=250
pack.depth=50
repack.writeBitmaps=false
merge.conflictStyle=diff3
```

- A store is a SHA-1 repository, and object names are 40 hex characters.
  clade does not support SHA-256 repositories: `init` names the format, so
  that no environment variable, config or newer git default can change it, and
  opening a store whose config says another format fails with
  `UNSUPPORTED_FORMAT`.
- `pack.window=250` deliberately trades repack CPU for better compression
  between similar files in different projects.
- `merge.conflictStyle=diff3` adds the common ancestor's text to each
  conflict, which helps agents resolve it correctly.
