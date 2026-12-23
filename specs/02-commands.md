# 02 — Commands

GitClade is a single CLI binary, `clade`. This file specifies every command:
its arguments, its behaviour, and its output. Global flags, output rules,
error format and exit codes are in [05-cli.md](05-cli.md). The output shown
here is the default text; `--json` gives the same results as JSON lines
(05 §7).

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
- **Write commands** (`create`, `fork`, `delete`, `undelete`, `branch create`,
  `branch delete`, `merge`, `update`, `emancipate`, `rejoin`, `commit`,
  `restore`) require an actor
  (`--actor` or `CLADE_ACTOR`, see 05). So does `push`, which isn't a store
  write: it writes to the outside world. `clone` is not a write and needs no
  actor (it only uses one to fill `user.name`). A push made with plain git
  through the `clade::` remote is a write: its actor comes from `CLADE_ACTOR`,
  else the clone's `user.name`, never from a flag (see "The `clade::` remote"
  below).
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
| Store | `init`, `stats`, `verify`, `maintain`, `changes`, `serve`, `serve token add`, `serve token list`, `serve token remove` |
| Projects | `create`, `fork`, `list`, `info`, `delete`, `deleted`, `undelete`, `export`, `clone`, `ref`, `push`, `forks`, `emancipate`, `rejoin` |
| Branches | `branch create`, `branch list`, `branch delete`, `merge`, `update` |
| Versions | `status`, `commit`, `log`, `diff`, `cat`, `ls`, `restore` |
| Help | `help [command]`, `version` |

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
never saved by default: .env files, except .env.example (change in .store/ignore)
everything else: up to each project's .gitignore
```

`init` doesn't create `.store/config` (01 §1 "Settings"); its help shows one.

Every other command opens the store first, and fails with `STORE_NOT_FOUND`,
`UNSUPPORTED_FORMAT` or `GIT_UNSUPPORTED` if it can't.

### `clade stats`

```text
projects:           1243
branches:           2010
deleted projects:   12
deleted branches:   88
merges in progress: 3
objects:            412093 (loose 1204)
packs:              6, 312.4 MiB
loose:              4.1 MiB
workspaces:         2.1 GiB in 381204 files (tracked files at heads)
trash:              4 entries, 96.0 MiB
```

- Reads only and takes no lock. With writers running, the figures are a
  snapshot taken over a short time, not one instant.
- `deleted projects` counts project deletions (deleted refs of `main`);
  `deleted branches` counts every deleted ref.
- `merges in progress` counts merge state files.
- `objects`, `packs` and `loose` come from `git count-objects -v`; sizes are
  disk usage.
- `workspaces` sums the tracked files at every branch head (`ls-tree -r -l`,
  each distinct head once, at most 8 git processes at a time). It is what the
  workspaces hold without ignored files such as `.env`.
- `trash` is the entries in `.store/trash` and the bytes of their files.
- A `note:` suggests `clade maintain` above 6700 loose objects (the automatic
  maintenance threshold), and `clade maintain --full` above 50 packs (which
  also makes the automatic maintenance run, see "Applying a push").

### `clade verify [--full]`

`--full` also runs `git fsck --connectivity-only --no-dangling`, which reads
every object and is slow. Prints one line per issue (severity, kind, subject,
detail), sorted by severity, kind and subject, then a summary:

```text
error    missing_workspace     apps/hr-portal@old-idea     .store/branches/apps/hr-portal/_b/old-idea
warning  orphan_project_dir    apps/new-thing           has .clade-pending file
warning  blocked_candidate     f1/a                     marker index.json, but contains project f1/a/b
info     untracked_candidate   apps/legacy-crm          eligible by folder (line 1 "apps/*/")
info     untracked_candidate   f1/x                     eligible by marker index.json (line 3 "f1/**/index.json")
info     marker_missing        f1/old-app               created by marker index.json, which is gone
info     inner_marker          f1/y                     f1/y/data/index.json is a plain file of f1/y
2 errors, 2 warnings, 4 info
```

Exit code 1 if there is any `error`, otherwise 0: stdout has the issues and
the summary, and stderr has `error: STORE_UNHEALTHY: verify found <n>
errors`. Warnings and info never fail. `verify` only reports problems; it
never repairs them, and it takes no lock. A write running at the same time
can look like a problem for a moment (a workspace renamed just before its ref
transaction), so a finding about a ref, a workspace or a merge state is
checked a second time against freshly read refs before it is reported.

A file under `.store/merges/` or `.store/branch-created/` that isn't
`<project>/_b/<branch>@.json` is an `unknown_file` warning: clade doesn't read
it, and it may hold a merge or a branch record.

Every listing leaves out a ref under `refs/heads/projects/` or
`refs/clade/deleted/` whose name clade can't read (only plain git can make one),
so that one bad name breaks nothing else. Each is a `bad_ref` error, whose
detail gives the reason, the commit it points at and the `git update-ref`
commands that rename or remove it. Two branches of a project that differ only
in capitals are a `bad_ref` too.

This version supports folder patterns only (01 §2), so the marker kinds
(`blocked_candidate`, `marker_missing`, `inner_marker`, and candidates
"eligible by marker") can't occur yet; the table keeps them for when marker
patterns are built. Kinds past their listing limit are counted in the
summary and shown as one `… and <n> more not listed` line.

| Kind | Severity | Meaning |
|---|---|---|
| `missing_workspace` | error | A branch ref exists but its workspace directory doesn't (or its path goes through a symlink). The detail gives the `restore --rev HEAD --discard` that recreates it. |
| `orphan_workspace` | warning | A folder under `.store/branches/<project>/_b/` is neither a live branch's workspace nor a group of live branches. |
| `orphan_project_dir` | warning | A folder has a `.clade-pending` file, left by an interrupted `create` or `fork`. |
| `blocked_candidate` | warning | A folder is selected by a marker but contains an existing project, so it can't become one (the marker was added after the inner project was created). |
| `stale_merge_state` | warning | A merge state file exists for a branch that no longer exists, or whose head doesn't match it. |
| `corrupt_index` | warning | A live branch's index cache has a bad header, version or trailing checksum. It is rebuilt on next use. |
| `bad_snapshot` | warning | A file in `.store/changes/` doesn't parse as a change-feed snapshot: it isn't gzip, a line is malformed or out of order, its content doesn't hash to its name, or its name isn't a cursor. For a delta snapshot: its header is bad, the snapshot it is stored against is gone, or it doesn't rebuild to its name. A cursor that names it gets `CURSOR_EXPIRED`. |
| `stale_ref_lock` | error | A `*.lock` file in `repo.git/reftable/` is older than 10 minutes. |
| `nested_projects` | error | Two projects nest. This can only happen if refs were edited by hand. |
| `project_excluded` | info | An existing project is no longer eligible under `.cladeprojects` because the rules changed. |
| `marker_missing` | info | A project was created through a marker (per its `Clade-Eligible-By` trailer) and that marker file is gone. The project keeps working. |
| `untracked_candidate` | info | An eligible folder exists that isn't a project. Only the outermost candidates are listed (01 §2, Discovery), at most 100. The line says which rule makes it eligible. |
| `inner_marker` | info | A file inside an existing project matches a marker rule. It is a plain file of that project. At most 100 are listed. |
| `stale_lineage` | info | A project's lineage cache (`.store/lineage/<project>.json`) says something different from the project's history, or can't be read. The detail says what each says. A cache that is only behind `main`'s head but says the right thing, or is missing, isn't reported. `forks` and `maintain` rewrite it. |
| `invalid_pattern_file` | error | `.cladeprojects` can't be parsed. |
| `fsck` | error | `git fsck` reported a problem (`--full` only). |

### `clade maintain [--full]`

- Takes `_maintenance.lock`. If another run holds it, fails at once with
  `LOCKED`, without waiting.
- Default: `git repack -d --geometric=2 --write-midx`, then
  `git pack-refs --all` and `git prune --expire=2.weeks.ago`.
- `--full`: `git repack -a -d -f --window=250 --depth=50`, then prune the same
  way.
- Removes trash entries older than `trash.keepDays` days (01 §1 "Settings";
  default 7, and with 0 every entry) and `.store/tmp/` entries older than 24
  hours, judged by the newest time inside. A trash entry that a command is
  filling or emptying stays: a delete, an undelete, and a command that set a
  leftover folder aside each hold a lock on their entry until they end. With
  an `INVALID_CONFIG` file the run fails before it repacks or removes anything. An entry that fails to go
  for lack of permission (Go's module cache makes its folders read-only) gets
  owner read, write and search permission on its folders, and one more try.
  Links are never followed. If part of an entry can't be read, the same is
  done to look at it, but only when everything in sight is old. If it then
  turns out to hold something recent, the old permissions go back.
- What still can't be inspected or removed, among these and the snapshots and
  rollout records below, stays. A note names it and says why, the rest of the
  run carries on, and the exit code is 0. The counts cover only what was
  removed. The automatic run adds only the number of notes to its own note.
- Removes change-feed snapshots (`.store/changes/*.snap`, see `clade
  changes`) that were last written or used more than 7 days ago, then the
  least recently used ones until the folder is under 256 MiB. A snapshot that
  another one is stored against stays as long as that one does (01 §1), so a
  cursor never loses a link it needs while it is kept. A cursor whose snapshot
  is gone is `CURSOR_EXPIRED`. `--json` has `snapshot_bytes_removed`.
- Refreshes the lineage caches (`.store/lineage/`, see `clade forks`): it walks
  every project's history and rewrites each cache that is missing, unreadable,
  behind `main`'s head or different from what history says. Unlike the
  commands that read lineage, it never takes a cache's word for anything. The
  automatic run after a write (the threshold in `clade stats`) only repacks and leaves the caches alone.
- Removes rollout records (`.store/rollouts/`, see `clade update
  --all-forks-of`) older than 90 days, by the time in their name, and the
  template folders that end up empty.
- It is safe to run while other commands are running (see 04 §5).

Output: `stats`-style before and after figures, trash entries, temporary
entries, snapshots and rollout records removed, lineage caches written, and
the time taken. Notes follow as `note:` lines on stderr, and `--json` has them
in `notes`, left out when there are none:

```text
maintained store (default)
objects: 412 loose, 3 packs, 8.2 MiB -> 12 loose, 4 packs, 6.9 MiB
trash removed: 1
tmp removed: 0
snapshots removed: 14
rollouts removed: 2
lineage refreshed: 3
took: 1.2s
```

### `clade changes`

```text
clade changes [--since <cursor>] [--project <pattern>]... [--all-branches]
              [--limit <n>] [--wait <dur>]
```

Answers "what changed since I last asked?", so a deploy service can learn
when `main` moves without hooks and without diffing `clade list` by hand.

**How it works.** There is no event log to keep in sync. A **cursor** names a
saved snapshot of every branch head and every deletion tombstone (01 §3). The
command reads the refs now (`for-each-ref refs/heads/projects/
refs/clade/deleted/`, one git process), compares them with the snapshot, and
reads the reflog (`git log -g`, in chunks) of only the refs that differ. The
changes are always the ref differences, so a crash between a ref update and
anything else can't lose one; the reflog only says what happened and who did
it.

- **Without `--since`**: prints only a fresh cursor, the starting point.
- **With `--since <cursor>`**: one line per **changed branch**, oldest change
  first (equal times in project, then branch order), then the next cursor.
  Pass that cursor to the next call. The same cursor comes back when nothing
  changed.
- **Branches.** Only `main` by default; `--all-branches` includes every
  branch.
- **`--project <pattern>`**: keep changes of projects matching a
  gitignore-style pattern such as `apps/*` (repeatable; matching any one
  keeps it). Matching uses git's own matcher, as `.cladeprojects` does: a
  matched folder takes everything below it, a `!` pattern excludes. A
  pattern must be one non-empty line, not starting with `#`
  (`INVALID_ARGUMENT`). A change the filters hide still moves the cursor on.
- **`--limit <n>`** (default 1000, 1–10000): at most this many lines, the
  oldest. When changes are cut, the cursor does **not** cover the cut ones: it
  is a snapshot of the refs now, except that each omitted branch keeps its
  value from the `--since` snapshot (absent if it didn't exist then) and the
  new tombstones of an omitted deletion are left out. The next call continues
  with the omitted changes (a branch that changed again meanwhile shows once,
  with all its updates), so a poller that follows the cursor never misses a
  change and never sees a line twice. A `note:` on stderr says how many were
  left out, that the next call continues with them, and that `clade list`
  shows every current head; `--json` adds `omitted` to the last line.
- **`--wait <dur>`** (needs `--since`; at most 5 minutes, `INVALID_ARGUMENT`
  beyond that): if nothing that passes the filters has changed, re-read the
  refs every second until something does or the time is up. The time-out
  prints the cursor with no lines; call again to keep waiting. `SIGINT` and
  `SIGTERM` end the wait at once (`INTERRUPTED`, exit 130).
- Requires no actor. Reading refs and waiting for changes run without locks.
  A snapshot write takes the snapshot lock shared with `maintain`.

Output, one line per branch (columns padded):

```text
2026-12-11T09:14:52Z  apps/sales-dash  main  5d0e7b19c2aa..c4d1e2f3a4b5  commit   agent:builder-7 (+1 earlier)
2026-12-11T09:15:03Z  apps/hr-portal   main  a81c03f2e9d1..0c9d2e4f1a7b  merge    user:sahil
2026-12-11T09:20:41Z  apps/new-board   main  -..77ab01c3d9e0             fork     agent:builder-2
2026-12-11T09:31:00Z  apps/old-crm     main  3f90b2a11c0d..-             delete   user:sahil
cursor: 8f2c0d1e9a7b4c3d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5
```

- `old..new` are 12-character SHAs. `-` means the branch didn't exist at the
  cursor (created) or doesn't exist now (deleted).
- The time, op and actor are those of the branch's **latest** update. When
  several updates happened since the cursor, the text line shows the last one
  and `(+N earlier)`; `--json` lists all of them under `updates`.
- **Op** is the op in the reflog message (below): `create`, `fork`, `commit`,
  `merge`, `restore`, `branch-create`, `delete`, `undelete`, and `push` (a branch
  moved by a push through git, spec 30). The actor is `-` when there is none.
- **`external`**: the ref changed, and its reflog entry doesn't have clade's
  message (`clade <op> <kind>:<id>`), for example raw `git update-ref`. No
  actor. A ref removed by raw git (no tombstone) is also `external`; its time
  is when the call saw it.
- **`unknown`**: the ref changed, but the reflog has no entry for the change
  (expired, or written by a tool that skipped it). The line still shows
  `old..new`; the time is the previous entry's, or the call's.

**Where op and actor come from.** Every ref update clade makes passes
`-m "clade <op> <kind>:<id>"` (01 §3): `create`, `fork`, `commit`, `restore`,
`merge`, `branch-create`, `delete`, `undelete` and, for a push through git
(the `clade::` remote), `push`. An entry is clade's only
if the whole message has that shape; the time is the reflog's, with
one-second resolution. The updates of a branch are the reflog entries after
the one that produced the cursor's value (the latest entry whose new value is
the snapshot's), up to the one that produced the value now. Entries after
that belong to the next call, because a commit can land while the call runs.
If the cursor's value isn't in the reflog (the branch was deleted and made
again, which wipes its reflog, or old entries expired), every entry counts as
newer. Anything the entries don't add up to is closed by one `unknown`
update, so the change is never lost.

**Deletes and undeletes.** Under reftable, deleting a ref also deletes its
reflog, so a deleted branch leaves no log. `delete` (and `branch delete`)
instead creates a tombstone ref, in the same ref transaction, whose reflog
holds `clade delete <actor>`. A branch present at the cursor and gone now is
reported as `delete` with the actor of the newest **new** tombstone of that
branch (one that wasn't in the snapshot); with no such tombstone it is
`external`, and a tombstone whose log is gone is `unknown`. `undelete` creates
the branch ref again with `clade undelete <actor>`, so it shows as
`undelete` through the ordinary reflog path. Every branch of a deleted
project gets its own line; the default `main`-only view shows the project's
`main`.

**Limits of the state-based view.** The feed reports the difference between
two states, not every step: a branch created and deleted between two calls,
or deleted and undeleted back to the same commit, shows nothing, because
nothing differs. A branch that goes A→B→A→C between calls shows its updates
from the last A.

**Snapshots.** `.store/changes/<id>.snap` is the gzip of the sorted lines
`<ref> <sha>` of every watched ref, and `<id>`, the cursor, is the SHA-256 of
the uncompressed lines (64 lowercase hex). Identical states share one file, so a
call with no changes returns the same cursor without writing. A new file is
written to `.store/tmp`, `fsync`ed, renamed into place and the folder synced,
before its cursor is printed; readers need no lock. Size is about 90 bytes
per ref before gzip: 10,000 branches are about 860 KB, and about 280 KB
gzipped (the SHAs hardly compress). A state that differs little from the one the
poll started from is stored as a **delta** against it instead: the changed
refs only, a few hundred bytes. A full snapshot is written when the delta would
be large (over a quarter of the state), the state is small (under 4 KiB), or the
chain of deltas under it has reached 8; reading a cursor reads at most 9
files. The format is in 01 §1.
Using a cursor refreshes its modification time. `maintain` counts that use
for the cursor and every snapshot it depends on, removes snapshots unused for
7 days, and evicts the least recently used snapshots until they total at most
256 MiB. A poll that stores a full snapshot also checks the total size and may
evict older snapshots. If a snapshot or a link in its chain is absent or
damaged, polling returns `CURSOR_EXPIRED`. A cursor other than 64 lowercase
hex characters returns `INVALID_ARGUMENT`.

**Speed.** One `for-each-ref` and one `git log -g` per 200 changed refs, and
no work proportional to history. On the benchmark machine (roadmap spec 12),
a call on 10,000 branches takes about 24 ms with nothing changed and 41 ms
with one change. Polling one change at a time while advancing the cursor takes
about 52 ms per poll.

### `clade serve`

```text
clade serve --listen <addr:port> [--tls-cert <file> --tls-key <file>]
            [--max-body <size>] [--max-concurrent <n>]
            [--request-timeout <duration>]
clade serve token add <id> --actor <kind>:<id> --project <pattern>... [--read-only] [--expires <time>]
clade serve token list
clade serve token remove <id>
```

Serves the same push and fetch rules as "The `clade::` remote" over HTTP(S), for
agents on machines that can't read the store's disk. Unlike a local clone, it
**is** a security boundary: a token sees only the projects it was issued for,
and nothing it sends can reach the objects of another project. The client is the
same `git-remote-clade` helper, reached through `clade clone clade+https://…`
(below). Plain git without the `clade` binary is not supported.

**The process.** Runs in the foreground, takes no actor, and needs a store. The
server holds no state beyond open connections and a short cache of what a token
may see; every operation is the engine code of the CLI, under the same locks
(04 §2). `SIGTERM` (or Ctrl-C) stops accepting connections, lets running
requests and maintenance finish for at most 30 s, then closes and cancels what
is left and exits 0. A push that has already started to change a branch finishes
that branch first; one that is cut off earlier leaves only unreferenced objects
(04 §6).

- **TLS is required** unless `--listen` is a loopback address (`127.0.0.0/8`,
  `::1` or `localhost`; an empty host, `0.0.0.0` and `::` are not). Without it, serve
  refuses to start (`INVALID_ARGUMENT`, before it opens anything). Behind a TLS proxy, listen
  on loopback. `--tls-cert` and `--tls-key` go together. TLS 1.2 or newer.
- **Log.** One JSON line per request on stderr: `time`, `token` (the token's *id*), `actor`,
  `project`, `op` (`refs`, `fetch`, `push`), `method`, `status`, `code` (`ok` or the
  error code), `duration_ms` and `remote` (the peer's IP). The token itself and
  the `Authorization` header are never logged, nor are request bodies. The server also writes `{"event":"listening","addr":…}`
  once it accepts connections (so `--listen 127.0.0.1:0` can be used and the port
  read), `shutting_down`, `stopped` and, if the grace period ran out, `shutdown_forced`.
- **Limits.** `--max-body` (default 512 MiB; `KiB`, `MiB`, `GiB` or bytes) bounds a push body,
  counted while it is read, so a body that lies about its length is cut off at the
  limit. A fetch or a push may name any number of commits and refs: there is no count
  limit, only a size one (64 MiB for a fetch's lists and for a push's list of refs).
  `--max-concurrent` (default 32) bounds requests in flight; the one over the
  limit gets `SERVER_BUSY` (HTTP 503, `Retry-After`). `--request-timeout` (default
  1 h, a duration such as `90m`; zero or less is a usage error) bounds one request,
  its whole transfer included. A request that runs out of it is answered
  `INTERRUPTED` if nothing was sent yet, and otherwise cut off; either way its log
  line has a `cause` that names `--request-timeout`. A push can have moved some of
  its refs by then. If a ref has moved or was refused, the push is answered ref by
  ref instead: the refs that were decided keep their result, and the others are
  `INTERRUPTED` and unchanged. Automatic maintenance follows as after any push.
  Fetch and push of one project serialize only where the CLI does (branch locks);
  different projects run in parallel.

**Tokens** are in `.store/serve/tokens.json` (01 §1; directory mode 0700, file 0600):

```json
{ "tokens": [
  { "id": "builder-7", "actor": "agent:builder-7", "sha256": "<hex>",
    "projects": ["apps/sales-*", "apps/hr-portal"], "write": true,
    "expires": "2027-03-01T00:00:00Z" } ] }
```

- The client sends `Authorization: Bearer <token>`. A token is `clade_` and 43 characters
  of base64url (32 bytes from `crypto/rand`). Only its SHA-256 is stored. The server hashes
  what it is sent and compares with **every** token's hash in constant time, so that
  neither the answer nor its timing says which token exists. An unknown, expired or
  malformed token, and none, are the same `UNAUTHENTICATED` answer. A token file that
  can't be read or parsed serves nobody (`INTERNAL`): the server fails closed.
- The file is re-read when it changes (checked on every request by its size, mtime and
  inode; a file modified within the last 2 s is read on every request, so a rewrite
  within the clock's granularity is not missed). Removing a token takes effect on the next request; a request that has already
  passed authentication finishes.
- `clade serve` doesn't start with an `INVALID_CONFIG` file (01 §1
  "Settings"). An edit while it runs takes effect at the next push; one that
  breaks the file refuses pushes with `INVALID_CONFIG` (HTTP 500).
- **The actor comes from the token,** never from the client. The reflog (`clade push
  <actor>`) and `changes` record the token's actor as the pusher. The authors of pushed
  commits may be anyone (check `INVALID_AUTHOR` refuses only an empty name).
- `projects` are patterns of gitignore syntax (01 §2), evaluated like the pattern file,
  against the project's ID. **Scope is applied first, before anything of the store is
  read.** A project the token doesn't select doesn't exist for it: `PROJECT_NOT_FOUND`
  with the same message, status, headers and work as for a project that really doesn't
  exist (never "forbidden"). Upstream reads are allowed for the parent a fork follows
  (`?upstream=1` on the fork's own URL), whatever the patterns say.
- `write: false` tokens can clone and fetch only; a push is `READ_ONLY_TOKEN`.
- `clade serve token add <id>` prints the new token **alone on stdout** (and a `note:` on
  stderr that it can't be shown again; `--json` has it in `token`). `<id>` is 1–64 letters,
  digits, dots, underscores or hyphens and is unique (`INVALID_ARGUMENT` otherwise).
  `--actor` is required and must be a valid actor; `--project` is required and repeatable.
  `--expires` takes an RFC 3339 time, a date (`2027-03-01`, UTC midnight), or a span
  from now (`30d`, `12h`). `token list` shows id, actor, patterns, `read-write` or
  `read-only` and expiry, never a secret or hash; `token remove <id>` is `INVALID_ARGUMENT`
  for an unknown id. They take the token file's lock (`.store/locks/_serve-tokens.lock`) and
  write it atomically; they work whether or not a server is running.

**API** (versioned; used by the helper). Every error is the spec 05 §7 error object with
the HTTP status of its code (401 `UNAUTHENTICATED`, 403 `READ_ONLY_TOKEN`, 404 for a missing
project or branch, 409 `LOCKED` and `HEAD_MOVED`, 413 `PAYLOAD_TOO_LARGE`, 503 `SERVER_BUSY`,
500 for internal and git failures, 400 for everything else). The
request is checked in this order: token (401) → the concurrency limit (503) → the URL and
project ID (400) → method → scope (404) → write permission (403) → the operation.

| Request | Does |
|---|---|
| `GET /v1/projects/<project>/refs[?upstream=1]` | The branches the helper's `list` shows, the default branch, the token's actor and whether it may write. With `upstream=1`, the one branch the project follows. |
| `POST /v1/projects/<project>/fetch` | JSON `{wants, haves}`; the response is a pack (`git pack-objects --revs`) of what the wants need and the haves don't. |
| `POST /v1/projects/<project>/push` | The body is the length of a JSON header (4 bytes, big-endian), the header (`updates` of `{ref, old, new}` and `dry_run`), then the pack. The response lists one result per ref. |

**Fetch.** A want must be a commit **reachable from the project's refs or its
upstream branch**; anything else, whether it exists in the store or not, is the same
`INVALID_ARGUMENT` ("not part of this project"). The haves are only hints: those that
are not reachable from that same set are **dropped before `pack-objects` runs**, so the
pack can't be built against a foreign object, and its contents are exactly those of a
request without them. A remote clone has no alternates, so its first clone downloads the
project's full history (including the template's).

**Push.** The helper sends a **non-thin** pack (every object that isn't already in the
project's own refs or upstream, with no delta against anything it leaves out). The server:

1. Makes a **quarantine** folder under `.store/tmp/quarantine-*` and indexes the pack into it with
   `git index-pack --stdin --fsck-objects` (**not** `--strict`, whose link check would answer
   differently for an object the store has and one nobody has), **without `--fix-thin`**, so an object that is not in
   the pack can't complete a delta. The store's objects are only an *alternate* of the
   quarantine, so reading is possible but nothing is written into the store. A pack
   that needs a base it doesn't carry is `CROSS_PROJECT_HISTORY` (the same answer whether
   the base is in the store or nowhere); one that is corrupt or fails fsck is `INVALID_ARGUMENT`.
2. For each ref, lists `rev-list --objects --missing=print <new tip> --not <the project's refs> <the upstream head>`
   (bounded by the push limits). **Every object listed must be in the quarantine pack itself.** An
   object the pack doesn't carry, which the store has or nobody has, means the tree or a
   commit points at an object by name that the client didn't send, so the push is
   `CROSS_PROJECT_HISTORY`. **No oracle:** a push must not let a client find out whether
   an object it refers to exists in the store (another project's blob, a guessed secret's
   hash, a commit). An object another project has and one that doesn't exist therefore
   get the *identical* answer (same status, code, message and fields): the first such
   object in walk order is named, by the name the client itself wrote, with no path and
   no count, and nothing below it (a foreign tree's contents) is read or shown. A ref's
   tip or `old` that is not a full object name is `INVALID_ARGUMENT`.
   With several refs, one walk over all their tips answers for the refs that
   need nothing from outside the pack; a ref that does is found and refused on
   its own.
3. Only then runs every check of "Applying a push" above for that ref, unchanged
   (the same code, with the same errors in the same order), with the quarantine as
   an overlay on the store.
4. Applies the ref (the steps of "The branch is checked, then the objects are
   copied, then it is updated"), with the token's actor. The ref's objects reach
   the store in step 5, after its last check, with the same loose-or-pack rule
   (`transfer.unpackLimit`). So a refused ref has written nothing: of a push of
   several refs, only the accepted refs' objects reach the store.

The quarantine folder is removed in every case, even after a panic; a kill leaves a
folder in `.store/tmp` that `maintain` removes once it is a day old. A refused push
leaves **no** object in the store (a crash or an I/O error may). A body over `--max-body` is `PAYLOAD_TOO_LARGE`
(413), cut while reading. A malformed header, URL or JSON is `INVALID_ARGUMENT`;
ref names are validated exactly as for a local push (`REF_NOT_ALLOWED`,
`INVALID_BRANCH_NAME`). The project's pushes with `old` that no longer matches are
`HEAD_MOVED`, deletes included; a delete with no `old` for a branch that exists is
`HEAD_MOVED` too, since it means the client saw no such branch. `.store/serve/` and
the token file are not reachable through any
request: the only paths served are the three above, and a project ID that is not a valid
project path (01 §4) is `INVALID_ARGUMENT` before it touches the disk.

The result per ref is `{ref, ok, outcome, commits, error}` with outcome `updated`, `created`,
`deleted` or `up-to-date`, and the error object as above. After a push that moved a
ref the server runs the automatic maintenance of every write command, once the
push is answered and in the background: it holds no request slot and isn't held
to `--request-timeout`. A server runs one at a time; pushes that land during a
run lead to at most one more check after it. Its note, or its failure, is a
`maintenance` event in the log and never changes a push's result.

**The client.** `clade clone clade+https://host:port/<project> <dir> [-b <branch>]`
(`clade+http://` is accepted only for a loopback host). `clade::https://…` and
`clade::http://…`, which `git remote -v` shows in a clone, are the same address,
under the same rules. It needs no store, no `--root`
and no `--actor`. It asks the server for the refs, `git init`s `<dir>`, and sets:

```text
remote.origin.url      = clade::https://host:port/apps/sales-dash
remote.origin.fetch    = +refs/heads/*:refs/remotes/origin/*
remote.upstream.url    = clade::https://host:port/templates/react    # a fork that follows its parent
remote.upstream.fetch  = +refs/heads/main:refs/remotes/upstream/main
clade.project          = apps/sales-dash
user.name              = agent:builder-7        # --actor/CLADE_ACTOR, else the token's actor
user.email             = builder-7@agent.clade.invalid
```

(no `clade.root`, no alternates: the clone holds its own objects). Then it fetches, and checks
out `-b` as for a local clone. **The token is never written to the clone**: it comes
from `CLADE_TOKEN` in the environment of every git command (clone, fetch, push), and a
command without it is `UNAUTHENTICATED` with a hint naming `CLADE_TOKEN`. TLS
certificates are always verified, against the system's roots, or, with `CLADE_CA_FILE`
naming a PEM file, against **only** the authorities in that file (replacing the system
roots, so a private CA is exact). There is no option to skip verification. Redirects are not followed.
`clade+https` URLs have an `https` clone URL, and a plain `http` URL
to a non-loopback host is `INVALID_ARGUMENT` before a request is made. A
`SERVER_BUSY` answer is retried up to 4 times, with a growing pause.

The client reads at most 64 MiB of a JSON answer (a list or a push), so that no
server can fill its memory; a larger one is `PAYLOAD_TOO_LARGE`, with its size.
A list entry is under 300 bytes, so more than 200,000 branches fit; a push's
results can be larger when thousands of refs are refused with long details, and
the error then says that the push may have been applied. A pack is a stream and
has no such limit.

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
- After the ref update, writes the new project's lineage cache (01 §5, `clade
  forks`); `create` writes one too. A failed write is a `note:`: the fork has
  happened and the cache is rebuilt from history when needed.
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
clade info <project> [-b <branch>]
```

`workspace`, `head` and `updated` describe the branch selected with `-b`
(default `main`); a `branch:` line is added when it isn't `main`. The branch
table is the one `clade branch list` prints, indented.

Lineage lines (from `main`'s history, whatever `-b` says; see `clade forks`):

- `parent:` is `<project>@<branch>` it was forked from, and `upstream:` the
  same while the project follows it, or `upstream: none (emancipated <date> by
  <actor>: "<reason>")` after `clade emancipate`. A project that was not
  forked has neither line.
- `forks: <n>` is how many (non-deleted) projects have this one as their
  parent, shown only when `n > 0`: the project is a template.
- `forked from:` stays as before: the fork commit's parent, with its SHA.
- `owned (.clade-own):` and the file's patterns, one per line, as written and
  without comments, when the branch head (`-b`, default `main`) has a
  `.clade-own` with patterns. `.clade-own` itself is always owned and isn't
  listed. A file that doesn't parse shows `owned: invalid (.clade-own line <n>:
  <reason>)`. Only the committed file counts, never the workspace's. JSON has
  `owned` (always a list; empty when there is none) and `owned_error` when the
  file doesn't parse.

```text
project: apps/sales-dash
workspace: /srv/clade/apps/sales-dash
head: 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e
updated: 2026-12-11T09:14:52Z
forked from: templates/react@9c41e07ab2d3
parent: templates/react@main
upstream: templates/react@main
branches:
  BRANCH         HEAD          UPDATED               AHEAD  BEHIND  MERGING  CREATED_BY       WORKSPACE
  main           5d0e7b19c2aa  2026-12-11T09:14:52Z  -      -       -        -                /srv/clade/apps/sales-dash
  agent/run-12   12fe9a0b4c51  2026-12-11T09:01:27Z  1      0       -        agent:runner-3   /srv/clade/.store/branches/apps/sales-dash/_b/agent/run-12
  region-filter  77ab01c3d9e0  2026-12-11T08:50:10Z  3      1       -        agent:builder-7  /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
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
   `rename(2)`. Trash names longer than 255 bytes are shortened (01 §1).
5. In one ref transaction (`update-ref --stdin`): for each branch, create its
   deleted ref and delete its head ref, checked against the old head. If the
   transaction fails, rename the workspaces back and fail.
6. Move the merge state files and branch creation records into the trash
   container as `.merges/` and `.branch-created/` (branch names can't start
   with a dot, so these never clash with a workspace), and remove the index
   caches.
7. A folder still under `.store/branches/<project>/_b/` with files in it has no
   branch clade can read. It moves into the container as `.branches/`, and a
   note gives its path; `undelete` doesn't bring it back.

A branch ref whose name clade can't read is not deleted: it stays, and a note
names it (`verify` reports it). If two branches differ only in capitals, which
only plain git can do, `delete` fails with `BRANCH_NAME_CONFLICT` and changes
nothing.

Afterwards the path is free to reuse. `clade deleted` lists deleted projects
and `clade undelete` brings one back. `clade maintain` removes trash older
than `trash.keepDays` days (default 7); after that, undelete rebuilds
workspaces from the tombstones.

Output:

```text
deleted apps/sales-dash (3 branches)
refs: refs/clade/deleted/apps/sales-dash/_b/{main,region-filter,agent/run-12}/1765443292000000000
trash: /srv/clade/.store/trash/apps%2Fsales-dash-1765443292000000000
```

### `clade deleted`

```text
clade deleted [--prefix <path-prefix>] [--limit <n>] [--cursor <cursor>]
```

Lists project deletions, by project path and then oldest first. A deletion
is the set of deleted refs of one project that share one `<unixNano>` stamp
and include `main`; branches deleted on their own with `branch delete` are
not listed. `BY` is the author of main's tombstone, which is the deleting
actor. Reads refs only and takes no lock. `--limit` is 1–1000 (default 100);
paging works as in `list`.

```text
PROJECT                     DELETED AT            BY                BRANCHES
apps/sales-dash             2026-12-11T09:20:00Z  agent:builder-7   3
apps/sales-dash             2026-12-12T14:05:31Z  user:sahil        1
```

### `clade undelete`

```text
clade undelete <project> [--at <time>] [--as <project>]
```

Brings back one deletion of `<project>`, under its own ID or under `--as`.

1. Pick the deletion. With one deletion of the path, that one. With several,
   `--at` is required: a `DELETED AT` time from `clade deleted` (whole
   seconds match the second; a fractional time must match exactly) or the
   refs' `<unixNano>` stamp. No match gives `DELETION_NOT_FOUND`; several
   give `AMBIGUOUS_DELETION`, listing each with its exact `--at` value.
2. Take the creation lock, then the target's project lock and every branch
   lock in sorted order, as `delete` does. The creation lock also keeps a
   concurrent `delete` or `undelete` from changing the deleted refs.
3. Check the target like `fork` does: eligible under `.cladeprojects`, not
   nested, not an existing project (`PROJECT_EXISTS`), and no folder at the
   main workspace path (`WORKSPACE_EXISTS`). The hint suggests `--as`. A
   branch ref left under the target (only plain git can leave one) that
   clashes with a branch to restore is `BRANCH_NAME_CONFLICT` (01 §4).
4. For each branch: the head is the tombstone's parent, and the tombstone's
   tree is the workspace at the time of the delete. If
   `.store/trash/<project>-<stamp>/<branch>` exists, it is the workspace
   (ignored files included). If not (removed by `maintain`, or the workspace
   was already missing at delete time), the tombstone's tree is checked out
   into `tmp/` with a fresh index.
5. Move each workspace into place, and move its kept merge state and branch
   creation record back. A leftover folder where a branch workspace goes is
   moved to trash and noted, as in `branch create`. Leftover index caches are
   dropped, so staging rebuilds them.
6. In one ref transaction: for each branch, create its head at the old head
   and delete its deleted ref, checked against the tombstone. If the
   transaction fails, every move is undone and the deleted refs are
   unchanged.

No commit is written; the reflog records `clade undelete <actor>`.
Uncommitted work from before the delete is back as uncommitted work, so
`status` shows it, and a merge that was in progress is still in progress.

Output:

```text
undeleted apps/sales-dash as apps/sales-dash-restored (2 branches)
deleted: 2026-12-11T09:20:00Z by agent:builder-7
head: 7fd51b73d17142f6124d2fc670bec2568025d0f8
workspace: /srv/clade/apps/sales-dash-restored
branches:
  BRANCH         HEAD          WORKSPACE
  main           7fd51b73d171  /srv/clade/apps/sales-dash-restored
  region-filter  7fd51b73d171  /srv/clade/.store/branches/apps/sales-dash-restored/_b/region-filter
note: uncommitted changes from before the delete are back in the workspace of main; review them: clade status apps/sales-dash-restored
```

A `note:` also names any workspace rebuilt from its tombstone, whose ignored
files are gone.

### `clade export`

```text
clade export <project> [-b <branch>] [--rev <rev>] --to <path>
             [--format dir|tar|tgz]
```

Writes **exactly the tracked files** of one commit, so a build or deploy gets
a project at a known version. Ignored files, the workspace and clade
internals are never included, and uncommitted changes are never exported.

- `--rev` defaults to `HEAD` of `-b` (default `main`). The revision grammar
  and the reachability rule (01 §4) apply: a commit that isn't reachable
  from this project's live branches is `REVISION_NOT_FOUND`.
- `--to` is required. Except for `-` (stdout), it must be **outside the
  store root**. A path equal to the root or inside it (a project's own
  workspace, or `.store`) is `INVALID_ARGUMENT`, because the files would be
  versioned by the next `commit`, or would land in clade's own folder. Real
  paths are compared, so a symlinked parent can't get around it. This is
  checked before anything is created or removed.
- `--format dir` (default): `--to` must not exist, or be an empty directory;
  anything else is `EXPORT_TARGET_EXISTS`. Missing parent folders are
  created. Files are written to a sibling temporary folder
  (`<to>.clade-tmp-<random>`) and renamed into place, so a reader never sees
  half an export. On failure the temporary folder is removed. A killed
  export can leave `<to>.clade-tmp-*` behind (it is outside the store, so
  `maintain` can't see it). Clade never deletes it, and you can remove it
  yourself: a name alone can't tell a leftover from your own file.
- `--format tar` / `tgz`: `--to <file>` must not exist
  (`EXPORT_TARGET_EXISTS`); the file is written to a sibling temporary file
  (`<to>.clade-tmp-<random>`) and linked into place, so an existing file is
  never overwritten. Where the file system can't link it (exFAT, some network
  shares), `<file>` is created only if it doesn't exist and the archive is
  copied into it. Only then can a reader see a file that is still growing, and
  a killed export leave a partial `<file>`. A failed or cancelled export
  removes what it created; a killed one can leave the temporary file behind, as
  above. `--to -` writes the archive to stdout, and
  then the archive is the only thing on stdout and the summary goes to
  stderr. `--json` with `--to -` is `INVALID_ARGUMENT`, as is `--format dir`
  with `--to -`.
- Content is read with `ls-tree -r -z` and one `cat-file --batch` process,
  and the archive is written by clade itself (Go `archive/tar`). `git
  archive` is **not** used, because it applies in-tree `.gitattributes`
  (`export-ignore`, `export-subst`), which would make the export differ from
  the commit.
- **Modes and times.** Regular files are `0644`, executables `0755`,
  directories `0755`. Every time is the commit's committer time. The `tgz`
  stream carries the same time, so the same commit gives the same bytes.
- **Symlinks** are written as symlinks and never followed.
- **Nested repositories.** A gitlink in the commit can't be exported and
  fails with `NESTED_REPOSITORY`.
- Read-only. Takes **no lock**, so it runs while agents commit. Not a write
  command: no actor is required.

Output:

```text
exported apps/sales-dash@main (7fd51b73d17142f6124d2fc670bec2568025d0f8) to /deploy/sales-dash
128 files, 1.4 MiB
```

The summary names the exported commit in full (40 hex), so a deploy can
record it. With `--to -` it goes to stderr and ends `to stdout`. The counts
cover files and symlinks.

### `clade clone`

```text
clade clone <project> <dir> [-b <branch>]
clade clone clade+https://host:port/<project> <dir> [-b <branch>]    # a clade serve, no store needed
```

Makes `<dir>` an ordinary git repository of one project, for an agent that
works with plain git (`git status`, `diff`, `log`, `commit`, `checkout -b`,
`pull`, `push`). This is a convenience and a guardrail, not a security
boundary: anyone with file access to the store can read all of it.

- `<dir>` must not exist, or be an empty directory (`CLONE_TARGET_EXISTS`),
  and must not be the store root or inside it (`CLONE_TARGET_NOT_ALLOWED`; a
  clone inside a project folder would be versioned as a nested repository).
  Real paths are compared, as for `export`, and this is checked before
  anything is created.
- **A clone never deletes or overwrites a file it didn't make.** It is built in
  a private folder, `<dir>/.clade-tmp-<random>`, and then moved up into
  `<dir>`, `.git` first, replacing nothing. If a name is taken by then (another
  clone finished first, or someone put a file there), the clone takes back what
  it moved and fails with `CLONE_TARGET_EXISTS`, so of two clones into one
  `<dir>` at most one succeeds. A file with any other name put there meanwhile
  stays beside the clone, untracked. A failed or cancelled clone removes its
  private folder, and `<dir>` itself if it made it and it is empty; everything
  else stays. A killed clone can leave `.clade-tmp-*` in `<dir>` (and, if it
  was killed while moving, part of the clone). A new clone there is
  `CLONE_TARGET_EXISTS` until you delete what was left.
- `git init`, then `<dir>/.git/objects/info/alternates` is written with
  `<root>/.store/repo.git/objects`. **No objects are copied**: the clone reads
  the store's objects directly, so it is instant for any size and holds no
  second copy.
- The clone's config is exactly:

  ```text
  remote.origin.url      = clade::apps/sales-dash
  remote.origin.fetch    = +refs/heads/*:refs/remotes/origin/*
  remote.upstream.url    = clade::templates/react                  # a fork that still follows its parent only
  remote.upstream.fetch  = +refs/heads/main:refs/remotes/upstream/main
  clade.root             = /srv/clade
  clade.project          = apps/sales-dash
  user.name              = agent:builder-7          # only with an actor
  user.email             = builder-7@agent.clade.invalid
  ```

  `upstream` is the parent branch the project was forked from (02, `fork`),
  read-only. It is absent for a project that is not a fork, one that is
  emancipated, and one whose parent branch no longer exists (a `note:` says so).
  `user.name`/`user.email` come from `--actor`/`CLADE_ACTOR` so the agent's own
  commits carry it as their author; with no actor they are left unset, and a
  note says that a push will need `CLADE_ACTOR`.
- Then `git fetch origin` (and `upstream`) runs through the helper, and
  `-b` (default `main`) is checked out with tracking set to `origin/<branch>`.
  A missing branch is `BRANCH_NOT_FOUND`, a missing project `PROJECT_NOT_FOUND`.
- git must find `git-remote-clade`: next to the running `clade` (also when
  `clade` is reached through a link), else on `PATH`. If it is in neither,
  clone fails with `GIT_FAILED` and the hint to reinstall.
- Reads refs and objects only. Takes **no lock** and needs no actor. Not a
  write command.
- With a `clade+https://` (or loopback `clade+http://`) address instead of a
  project, the clone is made through a server (`clade serve`) and has no
  store: see "The client" under `clade serve`. Everything above about
  `<dir>` and `-b` holds, including what a failed clone removes; there are no
  alternates and no `clade.root`, and `PROJECT_NOT_FOUND` is also what a project the token can't
  see gets. `clade::https://…` is the same address.
- A bare `https://` or `http://` URL is `INVALID_ARGUMENT`, before any store is
  looked for: a hint has the `clade clone clade+https://…` command to run
  (`clade+http://` only for a loopback host), and another says that a plain git
  repository is cloned with `git clone`. A user name, password or query of the
  URL is not shown; where it isn't clear which part is secret, or the URL names
  no project, the hint has `<host>:<port>/<project>` instead.

Output:

```text
cloned apps/sales-dash@main into /home/agent/work/sales-dash
origin clade::apps/sales-dash
upstream clade::templates/react
```

### The `clade::` remote (`git-remote-clade`)

git runs `git-remote-clade <remote> <url>` for any `clade::` URL. It is the
`clade` binary itself: when `filepath.Base(os.Args[0])` is `git-remote-clade`,
`main` speaks git's remote-helper protocol instead of the CLI. `install.sh`
links it next to `clade`, and each release archive carries it as a second file.
It uses the hardened executor of 01 §9 for every git call and never runs
`git receive-pack` or a hook of the store. A push is applied by clade's own
code under clade's own locks, like any other write.

The store root comes from `clade.root` in the clone's config (git sets
`GIT_DIR`, the helper asks that repository), else `CLADE_ROOT`. A URL naming a
project other than the clone's `clade.project` is **read-only**; in a clone the
only other project that can be named is the upstream it follows, listed as that
one branch (anything else is `PROJECT_NOT_FOUND`, so a clone can't browse other
projects). Outside a clone (`git ls-remote clade::apps/x` with `CLADE_ROOT`),
any project is read-only.

The protocol: capabilities `fetch`, `push` and `option`, with `list` and
`list for-push` always available.

- **`list`** prints the project's live branches as `<sha> refs/heads/<branch>`
  and `@refs/heads/main HEAD`. For the upstream URL, only the parent branch.
- **`fetch`** copies nothing: the objects are shared through alternates, so
  each wanted commit is only checked to exist and to be reachable from a listed
  ref (the reachability rule of 01 §4), then git is answered.
- **`option`** accepts `verbosity`, `progress` and `dry-run`, and answers
  `unsupported` to everything else.
- **`push`** applies each `push [+]<src>:<dst>` line on its own (there is no
  `--atomic`) and answers `ok <dst>` or `error <dst> <CODE>: <message>`. git
  prints that as `! [remote rejected] … (<CODE>: <message>)`. The full error
  (the commits and paths, and the hints) is written to the helper's stderr,
  which git shows as it is.

**Through a server.** A URL `clade::https://host:port/<project>` (or `clade::http://`
for loopback) makes the helper a client of `clade serve` instead of a reader of the
store: `list` is `GET refs` (the upstream remote asks with `?upstream=1`, through
the clone's own project), `fetch` is `POST fetch` with the commits the clone already
has as haves, and its pack is completed and kept in the clone (`index-pack
--fix-thin`), and `push` sends a non-thin pack and the ref updates. The haves are
the heads of the clone's branches and remote-tracking branches, at most 10,000
(the server reads no more): first what the wanted branches were at this remote's
last fetch, then its other tracking branches, then the rest, each newest first.
Against 10,000 branches that many add under half a second to a fetch; 100,000
would add six. The checks and
errors are those of the server (`clade serve`, "Push"), shown as for a local clone.
`UPSTREAM_READ_ONLY` and `READ_ONLY_TOKEN` are also refused by the helper before
anything is sent. The token comes from `CLADE_TOKEN`, the actor of a push from the token.
Ctrl-C during a push is 04 §6: before the request is sent nothing changes; after
that the helper waits up to 10 s for the answer to say which refs moved.

The actor of a push is `CLADE_ACTOR`, else the clone's `user.name` if it is a
valid actor; with neither, a push fails with `ACTOR_REQUIRED` (reading never
needs one). Through a server the actor is the token's, and `CLADE_ACTOR`
is not sent. The session comes from `CLADE_SESSION` and the lock wait from
`CLADE_LOCK_TIMEOUT`. In the code this side is called "receive", so it is not
mistaken for `clade push` (spec 11), which sends a project the other way.

#### Applying a push

**Ref rules.** The destination decides:

| Push | Meaning | Rule |
|---|---|---|
| `X:refs/heads/main` | Update main | Fast-forward only |
| `X:refs/heads/<b>`, `<b>` exists | Update that branch | Fast-forward only |
| `X:refs/heads/<b>`, new name | Same as `branch create` at `X` | Branch name rules of 01 §4 (`INVALID_BRANCH_NAME`) |
| `:refs/heads/<b>` | Same as `branch delete` (soft, with tombstone) | Not `main` (`CANNOT_DELETE_MAIN`) |
| anything to a URL that is not the clone's project | | `UPSTREAM_READ_ONLY` |
| tags, notes, any ref outside `refs/heads/` | | `REF_NOT_ALLOWED` |

- **No forced pushes.** A `+` refspec or `--force` that isn't a fast-forward
  is `NON_FAST_FORWARD` (hint: `git pull --no-rebase`, then push). History is
  never rewritten. A push whose commit is already the branch head says nothing
  and changes nothing.
- **Expected old value.** It is the head `list` showed this helper process. If
  the branch moved since, the push fails with `HEAD_MOVED` (retryable; hint:
  `git pull --no-rebase`, then push again), the same guarantee as
  `--expected-head`. A branch that appeared since the listing is `HEAD_MOVED`
  too. Normally git itself refuses a push over a newer head first (the new head
  is in the clone's objects, so it is not a descendant), so `HEAD_MOVED` is
  what a race inside one push looks like.
- **Deletes name it too.** A delete (also with `--force`, and in a dry run) is
  `HEAD_MOVED` unless the branch is still at the head `list` showed; this is
  checked under the branch lock, and nothing changes. git lists again on every
  push, so the next delete sees the new head. A delete with no old value means
  the client saw no such branch, so a branch that exists is `HEAD_MOVED`,
  through a server and from a local clone alike. A local helper asked to push
  before `list` takes its listing first.

**New commits are checked, all of them.** "New commits" are those in
`rev-list X --not <the heads of all this project's branches> <the upstream
branch's head, if the project follows one>`. The checks run in the clone, before
any object is copied into the store (the store still sees nothing of a refused
push), in this order, and the first rule that fails is the error:

| Check | Error |
|---|---|
| A new commit that the store already has under another project's refs (or tombstones) is not allowed: nothing may build on another project's history. A new commit that is orphaned in the store (left by an earlier failed push of this project) is fine. | `CROSS_PROJECT_HISTORY` |
| Author name is not empty. Any name is accepted (01 §5) | `INVALID_AUTHOR` |
| No line of the message looks like a `Clade-*` trailer (01 §5): only clade writes those | `TRAILER_NOT_ALLOWED` |
| Message rules of 01 §4 (non-empty subject, size, no NUL, UTF-8) | `INVALID_ARGUMENT` |
| Every path **added or changed** by the commit (against its first parent; for a merge, against each parent) passes the path rules of 01 §4 (`INVALID_PATH`); isn't matched by the store's ignore rules (01 §8, `.store/ignore` and `info/exclude`; the project's own `.gitignore` is not consulted) (`IGNORED_FILE_PUSHED`); isn't a symlink (`SYMLINK_NOT_ALLOWED`) or gitlink (`NESTED_REPOSITORY`); is at most `limits.maxFileSize` (`FILE_TOO_LARGE`) | as listed |
| A merge may not have the upstream as its base: following first parents from the merge through the commits of this push, the first commit the store already has must not be in the upstream's history unless it is also in this project's own history. `git checkout -b x upstream/main && git merge main` is refused; `git merge upstream/main` on the project's own branch is the right direction. A plain commit or branch on top of an upstream commit is not a merge and is allowed. | `CROSS_PROJECT_HISTORY` ("merges the project into … of the upstream") |
| A merge with a later parent in the upstream's history (the project follows it) leaves every owned path (`.clade-own`, spec 23) as in its first parent | `OWNED_PATH_CHANGED` (`INVALID_OWN_FILE` when the file in the first parent doesn't parse) |

Every commit is checked, not only the last one: a secret committed and then
deleted would otherwise stay in history. The error lists up to 50 lines of
`<sha12>  <path>` and gives the git commands that fix the history **locally**
before pushing, for example `git rm --cached .env && git commit --amend --no-edit`,
or `git reset --soft origin/<branch> && git rm --cached --ignore-unmatch -- <paths>
&& git commit`, or an interactive rebase. For `OWNED_PATH_CHANGED` it is
`git checkout HEAD^1 -- <paths> && git commit --amend --no-edit`. Rewriting
unpushed local history is the agent's business; the store only receives clean
commits. There is no limit on the number of new commits or files.

**A push of several refs.** Each ref is applied on its own, in order, with its
own answer. What the refs have in common is read once: the new commits of all of
them, the checks of each commit and, through a server, the walk that finds an
object the pack lacks. So one more ref costs the same few git processes however
many refs the push has. What was read once serves only the checks before a
ref's locks. Under them the project's branches are listed again, names and
heads, and that decides whether the branch exists, whether its name clashes and
where it starts. A commit that an earlier ref of the push brought in is not new
for a later one. When another command deletes or rewinds a branch while the
push runs, and its history is no longer reachable from the others, the next
ref reads and checks its commits again.

**The branch is checked, then the objects are copied, then it is updated.**

1. Project lock shared and branch lock exclusive (04 §2); for a new branch,
   the locks of `branch create`. They are held to the end.
2. The expected old value is checked again (`HEAD_MOVED`); for a new branch,
   that the name is still free (`HEAD_MOVED` when the branch now exists,
   `BRANCH_NAME_CONFLICT`).
3. The branch workspace must be there (`WORKSPACE_MISSING`) and clean against
   the old head (`DIRTY_WORKSPACE`) with no merge in progress
   (`MERGE_IN_PROGRESS`): someone's unsaved work in the clade CLI always wins,
   and is never touched.
4. `IGNORED_FILES_IN_THE_WAY` against the new tree (01 §8), read through the
   clone or the quarantine: the store doesn't have it yet.
5. In the clone `git pack-objects --revs --stdout --thin` with `X` and `^<each
   parent of a new commit that is not new itself>`, which gives the same commits
   as excluding every head. The pack's header says how many objects it has,
   and that decides, as in git's own `receive-pack` (`transfer.unpackLimit`, 100):
   **fewer than 100 objects** are written as loose objects by `git unpack-objects
   --strict` in the store, so many small pushes add no packs; **100 or more** are
   piped into `git index-pack --stdin --fix-thin --strict` and kept as one new
   pack. Both complete a thin pack from the store's own objects. Then a check
   that `X` is complete in the store. Every check that can refuse the push is
   before this, so **a refused push leaves no object in the store**. A crash or
   an I/O error after this step may leave unreferenced objects, which are
   protected for 2 weeks (04 §5).
6. The workspace goes from old to new tree (`read-tree -m -u`), then the ref
   is compare-and-swapped, with reflog message `clade push <actor>`. If the swap
   fails the workspace is put back. A new branch is created exactly as `branch
   create` would, with creation record `from: "push"`; a deleted one exactly
   as `branch delete`.

This is the order of a fast-forward `merge` (04 §6), with the same recovery
(`restore --rev HEAD --discard`). A kill between step 5 and the workspace
update leaves unreferenced objects only; a retry is an ordinary push.

**Automatic maintenance.** When the helper has finished its session, and a push
moved at least one ref (a dry run or an up-to-date push doesn't count), it runs
the same automatic maintenance as every `clade` write command, after all its
locks are released and the answers git waits for are written. It runs when the
store has about 6700 loose objects, **or more than 50 packs** (git's
`gc.autoPackLimit`), so a store that large pushes fill with packs is repacked
(geometrically, like `clade maintain`). `CLADE_AUTO_MAINTAIN=0` turns it off. It
never changes the push's result: a note (`note: automatic maintenance ran …`, or
`… failed: …`) goes to stderr, never to stdout, which carries only the protocol.

**Seen by the rest of clade.** Pushed commits have no `Clade-*` trailers. `log`
shows them with op `commit` and their author name as written, and appends
`(pushed by <actor>)` when the branch's reflog says someone else pushed them
(`--full` adds `pushed by:`); JSON has `pushed: true` and, in that case,
`pushed_by`. Lineage and `forks --behind` / `--missing` use ancestry, so a
pushed `git merge upstream/main` counts as an update. `changes` shows the move
with op `push`.

### `clade ref`

```text
clade ref <project> [-b <branch>]
clade ref --git-dir
```

Prints the stable ref name of a branch, or the path of the store's bare
repository, so CI can use plain git:

```bash
git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out
git fetch "$(clade ref --git-dir)" "$(clade ref apps/sales-dash):refs/heads/main"
```

```text
refs/heads/projects/apps/sales-dash/_b/main
```

- The branch must exist (`PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`).
- `--git-dir` takes no project and no branch.
- Read-only, no lock, no actor.
- **Stability promise:** the ref layout in 01 §3 is part of the CLI
  contract. If it ever changes, `clade ref` keeps printing a name that
  works, and the change is called out in the release notes.
- Plain git reading the store is fine (01 FAQ). Writing to it with plain git
  is not supported: that skips every check.

### `clade forks`

```text
clade forks <project> [-b <branch>] [--recursive] [--behind] [--include-emancipated]
            [--include-deleted] [--limit <n>] [--cursor <c>]
clade forks <project> --missing <rev> [-b <branch>] [--recursive] [--all]
            [--limit <n>] [--cursor <c>]
clade forks --templates [--limit <n>] [--cursor <c>]
```

Answers "which apps came from this one, who is out of date, and who still
lacks this fix?". Read-only: takes **no lock** and needs **no actor**. It
never changes a project; at most it rewrites a lineage cache that had fallen
behind (below).

**Terms.** The **parent** of a project is the project and branch it was
forked from, as its fork commit records (`Clade-Forked-From`); a fork has
exactly one, forever. The **upstream** is the parent while the project
follows it: an emancipated project (roadmap 23) has a parent and no upstream.
A **template** is any project with at least one fork. A fork is **behind** by
the commits its upstream branch has that its own `main` lacks:
`rev-list --count <child-main>..<upstream-head>`, shown up to 1000 (`1000+`).

**Lineage is read from history.** A project's lineage comes from its own
`main`, walked first-parent from the head (newest first):

1. The first `Clade-Op: emancipate` or `rejoin` found decides whether the
   project follows its parent: `emancipate` means it doesn't. Older ones don't
   matter.
2. The first `Clade-Op: fork` found names the parent
   (`Clade-Forked-From: <project>@<branch>@<sha>`) and ends the walk.
3. A root commit reached first means the project was not forked: no parent.

Every merge and update keeps the target as first parent, so the walk only
meets the project's own commits until its fork commit. A merged branch, an
`update` or `update-skip` merge (whose second parent is the template's
history), and the template's own fork commit further back are never read.
Pushed commits (roadmap 30) carry no `Clade-*` trailers, so they can't fake a
fork, emancipate or rejoin. A single-project walk starts with chunks of 100
commits and doubles the chunk size as needed. Fleet walks stream one commit
at a time.

**Lineage cache.** `.store/lineage/<project>.json` saves that walk:

```json
{"fork_commit":"<sha>","parent":{"project":"templates/react","branch":"main","commit":"<sha>"},
 "emancipated":null,"checked_head":"<sha>"}
```

`emancipated` is `{commit, at, actor, reason}` or `null`; `reason` is the
emancipate commit's message body. A project that was not forked has
`"parent":null,"fork_commit":""`. The cache is **valid** while
`checked_head` is still on the first-parent chain of `main`'s head and none of
the commits since has the op `fork`, `emancipate` or `rejoin`. Checking this
takes a bounded walk of the new commits and skips history reads when `main`
is unchanged. (Plain "is an ancestor" would not do: a fast-forward of a branch that
had merged `main` in leaves the old head only as a second parent, so a cache
naming an emancipate commit there would outlive it.) `create`, `fork` write the
cache after their ref update (temp file, `fsync`, rename; a failure is only a
`note:`), and so do `emancipate` and `rejoin`. A fleet-wide read that rebuilds
many caches at once (`forks`, `info`, `maintain`) skips the `fsync`. A missing,
stale, unreadable or malformed cache is rebuilt by walking, and is brought up to date when
`forks` or `info` had to check it; it is never trusted over history.
`verify` reports a cache that disagrees with history (`stale_lineage`, info),
and `maintain` rewrites it (a full walk).

#### The list

Lists the children of `<project>` whose parent branch is `-b` (default
`main`), sorted by project path:

```text
PROJECT           FORKED AT     BEHIND  STATE        UPDATED
apps/churn-board  d216f15aa7b5  0       follows      2026-12-10T10:00:00Z
apps/hr-portal    1a2b3c4d5e6f  7       follows      2026-12-02T16:02:11Z
apps/sales-dash   9c41e07ab2d3  3       follows      2026-12-11T09:14:52Z
3 forks: 1 up to date, 2 behind
```

- `FORKED AT`: the parent commit the fork started from.
- `BEHIND`: as above; `-` when it doesn't apply (emancipated, deleted, or a
  fork whose parent branch was deleted since).
- `STATE`: `follows`; `updating` (an update from the parent is in progress on
  `main`); `emancipated` (only with `--include-emancipated`); `deleted` (only
  with `--include-deleted`). `updating` is an unfinished `clade update` on
  `main` (an update of another branch is not shown).
- `UPDATED`: the time of the fork's `main` head (for a deleted one, of its
  deletion).
- `--behind`: only forks with `BEHIND > 0`. Emancipated forks are never behind.
- `--recursive`: also forks of forks, and deeper, listed right after their
  parent with a `DEPTH` column (children `1`, grandchildren `2`). Deeper
  generations are forks of their parent on any branch. A grandchild is behind
  **its own** upstream, not the top template: a fix reaches it in two hops. An
  emancipated child's own forks are still listed.
- `--include-deleted`: also soft-deleted forks (state `deleted`, found from
  the tombstone of their `main`, whose history is walked: there is no cache for
  a deleted project, because its path may be in use again). `deleted` rows
  are leaves; they have no `BEHIND`.
- The last line counts every matching fork, not only the page:
  `<n> forks: <a> up to date, <b> behind`, plus `, <c> emancipated` and
  `, <d> deleted` when those are shown. When emancipated forks are left out,
  `note: <n> emancipated fork(s) not shown; add --include-emancipated`.
- `--limit` (default 200, 1–1000) and `--cursor` page like `list`; the next
  page is a `note:` with the exact command.
- Needs `<project>` and the branch to exist (`PROJECT_NOT_FOUND`,
  `BRANCH_NOT_FOUND`).

#### `--missing <rev>`: who still lacks this fix

`<rev>` must resolve in `<project>` (the reachability rule, 01 §4; `HEAD` is
the head of `-b`). Every child (and with `--recursive` deeper ones) is in one
state, the first that applies:

| State | Meaning |
|---|---|
| `has it` | `<rev>` is in the child's `main` history, brought in by an update, a pushed merge or by the fork itself. Not listed unless `--all`. |
| `skipped` | The first commit on the child's own history that brought `<rev>` in is an `update-skip` (written by `clade update --skip`): it names its date, actor and reason (the commit's message body). A skip of a commit the child already had, or one before the child's fork commit, doesn't count. |
| `updating` | An update merge with `<rev>` in its source is in progress on `main` (`clade update`). |
| `on branch <b>` | A branch of the child has the update, in progress or finished but not merged (left by a rollout's `--conflicts-to-branch`). |
| `emancipated` | The child doesn't follow its parent: its date and reason. |
| `not updated` | None of the above; with the reason the latest rollout covering `<rev>` recorded for the child, for example `DIRTY_WORKSPACE` (or `conflict`). The record is only advice and nothing is decided from it. |

```text
PROJECT          STATE
apps/hr-portal   updating (conflict, 2 files) since 2026-12-12 by agent:fixer-3
apps/old-crm     not updated (DIRTY_WORKSPACE in rollout 2026-12-12T10:00Z)
apps/legacy-ui   skipped 2026-12-12 by user:sahil: "uses webpack, not Vite"
apps/tiny-tool   emancipated 2026-11-30: "full redesign"
4 of 82 forks don't have e5f6a7b8c9d0
```

That list is a sign-off: every child appears until it has the commit or has
declined it on the record. `skipped` counts as missing. `--behind`, `--include-emancipated` and `--include-deleted` don't
apply to `--missing` (usage error); `--limit` and `--cursor` do. Reasons in
the table are cut to 100 characters and put on one line; `--json` has them
whole.

#### `--templates`: the whole fleet

```text
TEMPLATE         FORKS  UP TO DATE  BEHIND  UPDATING  EMANCIPATED
apps/sales-dash  1      0           1       0         0
templates/react  5      3           1       0         1
```

Every project with at least one non-deleted child, by direct children
(whatever the parent branch), sorted by path. `FORKS` is every such child;
`UP TO DATE` and `BEHIND` split those still following the template; `UPDATING`
are those with an update in progress (also counted in `BEHIND`, as they are
behind); `EMANCIPATED` are those that no longer follow it. So
`FORKS = UP TO DATE + BEHIND + EMANCIPATED`, except for a fork whose parent
branch was deleted, which is counted only in `FORKS`. It takes only `--limit`
and `--cursor`.

**Speed.** One ref listing, one small file read per project, and `BEHIND`
counts grouped by parent branch (`for-each-ref` with `%(ahead-behind:<head>)`,
up to 400 child refs per call). A project whose
cache is missing or whose `main` moved since it was written is read through a
few shared `git cat-file --batch` processes (at most eight, however many
projects), one commit at a time. `--missing` adds `for-each-ref --contains` for the children,
and one `git log` for each child that has the commit (to look for an
`update-skip`). In-process on an Apple M1, `forks` on a template with 100
children takes 52.6 ms with current caches and 92 ms with none.
`forks --templates` on 1,000 projects takes 121 ms and 280 ms respectively.
Before batching, the medians were 49.5 ms warm and 698 ms cold for 100
children, and 130 ms warm and 7.53 s cold for 1,000 projects. The cold runs
overlapped the test suite. `--missing` on 100 children takes about 0.45 s.
### `clade push`

```text
clade push <project> --remote <url> [-b <branch>] [--as <remote-branch>]
           [--timeout <dur>]
```

Copies the **committed head** of `-b` (default `main`) to
`refs/heads/<remote-branch>` of an ordinary git repository, so an app can
move out to GitHub or another host with its history. It is a one-way copy:
the project stays in the store.

- The remote gets the project's files at its root and the **full history,
  including the template history** the project was forked from. That is the
  fork's real ancestry; nothing is trimmed.
- `--as` defaults to the branch name. It names the branch on the outside
  remote, so it follows git's ref-name rules rather than clade's branch
  grammar: `release/v1.2`, `Main` and `user@topic` are fine. Refused with
  `INVALID_BRANCH_NAME`: what `git check-ref-format` refuses for `refs/heads/<name>`
  (spaces, `~ ^ : ? * [ \`, control characters, `..`, `@{`, a part that starts
  with `.` or ends with `.lock`, an empty part, a trailing `/` or `.`), a leading
  `-`, `HEAD`, `@`, and a full refname such as `refs/heads/main`. The push
  always goes to `refs/heads/<as>`.
- **Fast-forward only, never forced.** If the remote branch has commits that
  aren't in this branch, the push fails with `REMOTE_REJECTED`. History is
  never rewritten, here or there.
- **Safe to repeat.** A remote branch already at the head prints
  `already up to date` and exits 0. A later run sends only newer commits.
- Uncommitted changes, tags, notes and other branches are never pushed.
- An actor is required (`ACTOR_REQUIRED`) and appears in the output. **Nothing
  in the store changes** (no ref, no reflog entry, no change-feed entry), and
  it takes **no lock**: it reads committed objects only, so it runs while
  agents commit.
- `--timeout` (default `2m`, must be positive) bounds the whole push, the
  `ls-remote` and the `push` together. When it runs out the git process group
  is killed and the error is `REMOTE_UNREACHABLE`. An interrupt is
  `INTERRUPTED` (exit 130), as everywhere.

**Allowed remotes.** `https://host/path`, `ssh://[user@]host[:port]/path` and
scp-style `user@host:path`. Everything else is `INVALID_ARGUMENT`:
`file://`, local paths, `http://`, `git://`, transport helpers (`ext::`,
`fd::`, anything `<name>::`), a URL starting with `-`, and any space, control
character or backslash. The URL is checked **before any process starts**, and
the error never repeats the value, which may carry a secret.

**Credentials** are never taken from the URL: a user or password in it is
dropped before git runs (a note says so) and is not shown. The output shows
`https://host/path` with no userinfo, `ssh://user@host/path` with no password,
and scp-style `git@host:path` as given.

- **HTTPS:** set `CLADE_REMOTE_TOKEN`. It is sent as
  `Authorization: Basic base64("x-access-token:" + token)` through
  `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n`, so it is never on
  a command line, and it is removed from everything shown. It is not sent on
  ssh remotes. A token containing a line break or NUL is `INVALID_ARGUMENT`.
- **SSH:** the caller's `SSH_AUTH_SOCK` and `GIT_SSH_COMMAND` are passed
  through (without `GIT_SSH_COMMAND`, `ssh -o BatchMode=yes` is used, so ssh
  never asks anything). The remote's host key must already be known to ssh.
- **Proxy and certificates:** the caller's `HTTP_PROXY`, `HTTPS_PROXY`,
  `NO_PROXY` (and lowercase forms), `GIT_SSL_CAINFO`, `GIT_SSL_CAPATH`,
  `SSL_CERT_FILE` and `SSL_CERT_DIR` are passed through, so a push works behind
  a proxy or with a private certificate authority. A proxy's password is removed
  from everything shown. `GIT_SSL_NO_VERIFY` is never passed: certificates are
  always checked. `CLADE_CA_FILE` is not used; it is for `clade serve`.
- No credential helpers, no `~/.gitconfig`, no terminal prompts and no
  redirects. See 01 §9 for the exact environment.

**How it runs.**

1. Resolve the branch head `H` (`PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`).
2. `git ls-remote <url> refs/heads/<as>` gives the remote head `R`, or none.
3. `R == H`: `already up to date`. `R` exists but isn't an ancestor of `H`, or
   isn't in the store at all: `REMOTE_REJECTED`, without pushing. "Seen" means
   reachable from a live branch head of this project (01 §4), not merely
   present in the shared object store: a commit that only another project (or
   a deleted one) holds counts as never seen, so the error can't reveal it.
   When the project has never seen `R`, the hint says the remote has work the
   project has never seen, and the JSON error has `known_in_project: false`.
4. `git push --no-verify --force-with-lease=refs/heads/<as>:<R> -- <url>
   <H>:refs/heads/<as>`. On a first push the lease is the "must not exist"
   form (`refs/heads/<as>:`). The lease only makes the push fail if the
   remote moved after step 2 (`REMOTE_REJECTED`, remote unchanged); it never
   forces past `R`.

**Errors from the other end.** git's stderr is read to tell them apart, and is
shown as detail lines (redacted, cut to 2 KiB):

- `REMOTE_AUTH_FAILED`: `Authentication failed`, `could not read Username` or
  `Password`, `Permission denied (…)`, `terminal prompts disabled`, HTTP 401
  or 403.
- `REMOTE_REJECTED`: `non-fast-forward`, `fetch first`, `stale info`,
  `[remote rejected]` or any other `rejected`.
- `REMOTE_UNREACHABLE` (retryable, exit 3): `Could not resolve host`,
  `Connection refused`, `timed out`, HTTP 408, 429 or 5xx, and `unable to
  access` with no other cause shown.
- Anything else, including HTTP 404 and an unknown ssh host key, is
  `GIT_FAILED`, with git's lines shown.

Output:

```text
pushed apps/sales-dash@main (c4d1e2f3a4b5) to git@github.com:acme/sales-dash.git main
new on remote: 214 commits (first push)
actor: agent:builder-7
```

A later push says `new on remote: 3 commits (since 5d0e7b19c2aa)`. The commit
count is computed from the store's own history (`rev-list --count H ^R`, or
every commit on a first push). When nothing is sent:

```text
already up to date: apps/sales-dash@main (c4d1e2f3a4b5) is at git@github.com:acme/sales-dash.git main
actor: agent:builder-7
```

Author emails are `<id>@<kind>.clade.invalid` (01 §5), so GitHub shows the
commits as unlinked authors; the `Clade-*` trailers stay in the messages.

### `clade emancipate`

Takes the project lock shared and `main`'s branch lock exclusive (04 §2).

```text
clade emancipate <project> -m <reason> [--expected-head <sha>]
```

Makes a project stop following the project it was forked from, on the record.
Use it when the project has changed so much that template updates only get in
the way. Only the project's `main` is concerned: a project has one lineage.

1. Validate the project and `-m`. **`-m` is required** (`INVALID_ARGUMENT`,
   with a hint that shows an example); it is the reason, and follows the
   commit message rules (01 §4: Clade-* lines are rejected).
2. Take the locks, read `main`'s head and its lineage. A project that wasn't
   forked is `NO_UPSTREAM`.
3. **Already emancipated:** print `already emancipated since <date> by
   <actor>: "<reason>"` (the original's), write nothing, exit 0. This check
   comes before `--expected-head`, so a retry after success is a no-op.
4. `--expected-head` that isn't the head is `HEAD_MOVED`. A merge or update in
   progress on `main` is `MERGE_IN_PROGRESS`: finish or abort it first.
5. Write a commit with **the head's own tree**, one parent (the head),
   `Clade-Op: emancipate`, `Clade-Emancipated-From: <parent project>@<parent
   branch>`, the subject `Emancipate from <parent>` (the parent's project,
   with `@<branch>` unless `main`) and the reason as the body. Then
   `update-ref` `main` with compare-and-swap; the reflog says `clade
   emancipate <actor>`.
6. Refresh the lineage cache (01, 02 `forks`) after the ref update. A failure to
   write it is only a `note:`.

Files don't change, so **the workspace is not touched and may be dirty**; other
branches are not touched either. History is never rewritten: the fork commit
and the template's history stay in the project, and `log` still shows them.

```text
emancipated apps/tiny-tool from templates/react: new head 3b1c9d7e5f2a4c6e8d0b1a3c5e7f9d2b4a6c8e0f
reason: full redesign
```

and on stderr `hint: to follow it again: clade rejoin apps/tiny-tool`.

Effects while emancipated:

| Where | Effect |
|---|---|
| `forks` | State `emancipated`; hidden unless `--include-emancipated`; counted in `--templates`. Never behind. |
| `forks --missing` | `emancipated <date>: "<reason>"`. |
| `update` | `EMANCIPATED`, with `clade rejoin` as a command hint (also for `-b <branch>`). |
| `info` | `upstream: none (emancipated <date> by <actor>: "<reason>")`. |
| Forks of this project | Unaffected: it is still their parent, they still update from it (and receive the emancipation commit like any other commit). |
| Rollouts (roadmap 22), git-native clone (roadmap 30) | Leave it out; no `upstream` remote. |

JSON: `project`, `outcome` (`emancipated` or `already`), `head`, `parent`
`{project, branch}`, `reason`, `since` (UTC time), `actor`, `notes`. For
`already` they are the original emancipation's.

Errors: `NO_UPSTREAM`, `INVALID_ARGUMENT`, `MERGE_IN_PROGRESS`, `HEAD_MOVED`,
`PROJECT_NOT_FOUND`, `ACTOR_REQUIRED`, `LOCKED`.

### `clade rejoin`

Same locks as `emancipate`.

```text
clade rejoin <project> [-m <message>] [--expected-head <sha>]
```

Makes an emancipated project follow its **original** parent again; there is no
rejoining a different one (roadmap 50). The steps are those of `emancipate`:

- A project that isn't emancipated prints `already follows <parent>`, writes
  nothing and exits 0 (checked before `--expected-head`). A project that
  wasn't forked is `NO_UPSTREAM`; a merge or update in progress on `main` is
  `MERGE_IN_PROGRESS`.
- The commit has the head's own tree, one parent, `Clade-Op: rejoin`, the
  subject `Rejoin <parent>` and `-m`, when given, as its body. The workspace is
  not touched. The lineage cache is refreshed.
- Afterwards `forks` shows the project behind straight away. Catching up is a
  normal `clade update`.

```text
rejoined apps/tiny-tool to templates/react: new head 8e2f4a6c0b1d3f5a7c9e1b3d5f7a9c2e4b6d8f0a
behind: 2 commits
```

with `hint: catch up: clade update apps/tiny-tool` on stderr when behind. JSON:
`project`, `outcome` (`rejoined` or `already`), `head`, `parent`, `behind`
(commits of the parent the project lacks, counted as `forks` does and capped
at 1000 with `behind_capped: true`; left out when the parent's branch is
gone), `notes`.

---

## Branch commands

### `clade branch create`

```text
clade branch create <project> <branch> [--from <rev>] [--meta <key=value>]...
```

1. Validate the name (01 §4). `main` gives `BRANCH_EXISTS`.
2. Take the project lock in shared mode, the name lock of the name's first
   part (in lower case) in exclusive mode, then the new branch's lock in
   exclusive mode. The name lock serializes creating and deleting `agent` and
   `agent/x`, or `fix` and `Fix`, the only names whose refs and folders can
   clash; other names run in parallel.
3. Resolve `--from` (default `@main`) to a committed rev. `WORKSPACE` is not
   allowed.
4. If the branch ref exists, fail with `BRANCH_EXISTS`. If an existing branch
   is a group containing this name, or this name is a group containing it, or
   the two differ only in capitals where they differ first, fail with
   `BRANCH_NAME_CONFLICT` (01 §4). The same checks apply to a branch made by a
   push, a rollout or `undelete`.
5. Build the workspace in `.store/tmp/`, then rename it to
   `.store/branches/<project>/_b/<branch>`. A leftover folder at the target
   with no ref may hold someone's only copy of a file, so it is not deleted:
   it moves to a new folder `.store/trash/leftover@<n>/`, where `maintain`
   keeps it `trash.keepDays` days, and a note gives its path. An empty one is just removed. If
   the command then fails, the folder goes back. `.store/branches/` is fully
   owned by GitClade.
6. `create` the branch ref (fails if it exists). main is not checked: the
   shared project lock already keeps the project from being deleted, and
   commits to main may go on meanwhile.

No commit is written. The branch head equals `--from`. Who created it (actor,
session), when, from which revision, and any `--meta` notes on why are kept in
the branch creation record (01 §6), written before step 6 and shown by `branch
list`. `--meta` follows the commit metadata rules (01 §4). There is no limit
on the number of branches: each one costs a workspace folder on disk and a
line in `branch list`, and stale ones are found by their `UPDATED` time and
deleted.

Output:

```text
created branch region-filter of apps/sales-dash at 5d0e7b19c2aa
head: 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e
workspace: /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
```

A push through git that creates a branch shows the note on stderr; a push to a
server does not show it.

### `clade branch list <project>`

```text
clade branch list <project> [--full]
```

Takes no lock. `main` comes first, then the other branches sorted by name.
Ahead and behind counts are measured against `main` and capped at 1000
(printed as `1000+`). `MERGING` names the branch being merged in while a
merge is in progress. `CREATED_BY` is the actor from the branch creation
record. `WORKSPACE` is the folder to edit; it is the last column because the
store root may contain spaces. Every other cell has no spaces, and `-` marks
an empty one.

```text
BRANCH         HEAD          UPDATED               AHEAD  BEHIND  MERGING       CREATED_BY       WORKSPACE
main           5d0e7b19c2aa  2026-12-11T09:14:52Z  -      -       agent/run-12  -                /srv/clade/apps/sales-dash
agent/run-12   12fe9a0b4c51  2026-12-11T09:01:27Z  1      0       -             agent:runner-3   /srv/clade/.store/branches/apps/sales-dash/_b/agent/run-12
region-filter  77ab01c3d9e0  2026-12-11T08:50:10Z  3      1       -             agent:builder-7  /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
```

`--full` prints a block per branch, separated by blank lines, adding the
creation time, session, starting revision and `--meta` notes:

```text
branch: region-filter
head: 77ab01c3d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4
workspace: /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
updated: 2026-12-11T08:50:10Z
ahead: 3   behind: 1
created: 2026-12-11T08:12:03Z by agent:builder-7   session: sess_123
from: @main (5d0e7b19c2aa)
meta: ticket=WB-12
meta: reason=region filter for sales
```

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
  merge state file and index cache are removed. It goes to
  `.store/trash/<project>@<branch>-<unixNano>/<branch>` (`/` written as `%2F`
  in both names): the outer folder is made at the delete, so `clade maintain`
  keeps the files, ignored ones included, for `trash.keepDays` days from then,
  however old they are. A missing workspace makes no trash entry.

Output:

```text
deleted branch region-filter of apps/sales-dash (merged into main)
ref: refs/clade/deleted/apps/sales-dash/_b/region-filter/1765443292000000000
trash: /srv/clade/.store/trash/apps%2Fsales-dash@region-filter-1765443292000000000/region-filter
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
   Merges never mix with uncommitted work. Before the workspace is updated
   (in every outcome below, dry run included), an ignored file in the way of
   the result fails with `IGNORED_FILES_IN_THE_WAY` (01 §8).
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
     - git labels the conflict markers with its arguments, which are full
       SHAs. After writing the workspace, the marker lines `<<<<<<< <I>` and
       `>>>>>>> <F>` (whole lines only) are relabelled `<<<<<<< <into>` and
       `>>>>>>> <from>`, and the SHAs in git's messages are replaced with the
       branch names too. This is cosmetic and never fails the merge.
6. With `--dry-run`, compute and print the result, changing nothing. A dry run
   that would conflict also exits with code 4, so a script can tell.

Output, one of:

```text
already up to date: region-filter (77ab01c3d9e0) is in main
```

```text
fast-forward main 5d0e7b19c2aa..77ab01c3d9e0 (merged region-filter)
2 files changed (+42 -5)
  M src/App.tsx (+30 -5)
  A src/chart.tsx (+12 -0)
```

```text
merged region-filter (77ab01c3d9e0) into main: new head c4d1e2f3a4b5
1 file changed (+30 -5)
  M src/App.tsx (+30 -5)
```

```text
CONFLICT merging region-filter (77ab01c3d9e0) into main
  content        src/App.tsx
  modify_delete  src/legacy.ts   CONFLICT (modify/delete): src/legacy.ts deleted in main and modified in region-filter.  Version region-filter of src/legacy.ts left in tree.
workspace: /srv/clade/apps/sales-dash
```

stderr (no `error:` line, because a conflict is not a failure):

```text
hint: edit the files above to resolve the <<<<<<< ||||||| ======= >>>>>>> markers, then run:
hint:   clade commit apps/sales-dash -m 'Merge region-filter into main'
hint: to abort: clade restore apps/sales-dash --rev HEAD --discard
```

A dry run prints `dry run: would fast-forward …`, `dry run: would merge …
cleanly`, or `dry run: CONFLICT merging …` with the conflict list, and
changes nothing.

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
  any conflicted file still has a line starting with `<<<<<<< `, `||||||| `
  or `>>>>>>> `, unless `--allow-conflict-markers` is given. A bare `=======`
  line alone doesn't count: it is common content (a Markdown heading
  underline), and a real conflict block always has the other markers too.

**Aborting:** `clade restore <project> -b <into> --rev HEAD --discard` deletes
the merge state file and resets the workspace, like `git merge --abort`.

**Updating a branch from main** is the same command in the other
direction: `clade merge apps/sales-dash main --into region-filter`. Bringing a
fork's *template* in is `clade update` (below).

### `clade update`

```text
clade update <project> [-b <branch>] [--rev <rev>] [--expected-head <sha>]
             [-m <message>] [--dry-run]
             [--take-upstream <path>]... [--keep-own <path>]...
clade update <project> [-b <branch>] [--rev <rev>] --skip -m <reason>
clade update --all-forks-of <template> [-b <template-branch>] [--rev <rev>]
             [--recursive] [--only <pattern>]... [--jobs <n>] [--dry-run]
             [--conflicts-to-branch <name> | --leave-conflicts]
             [-m <message>] [--limit <n>]
```

The first two forms update one project; `--all-forks-of` rolls a template
commit out to every fork (last section below). Merges the upstream's committed head into branch `-b` (default `main`) of
`<project>`. It is `clade merge` with `I` = the branch head and `F` = the
upstream commit, and shares its code: one conflict model.

- **Source.** Always the project's upstream: the parent project and branch of
  its lineage (see `clade forks`), read from `main`'s history, also when a
  branch other than `main` is updated. There is no `--from`. A project that
  wasn't forked is `NO_UPSTREAM`; one that stopped following its parent is
  `EMANCIPATED`. If the upstream project or branch was deleted since, the
  error is `PROJECT_NOT_FOUND` or `BRANCH_NOT_FOUND`, naming it.
- `--rev` takes an older upstream commit (`HEAD`, `HEAD~N`, a SHA, resolved in
  the upstream project). It must be on the upstream branch, else
  `REVISION_NOT_FOUND`: a commit of another branch or project is refused, so an
  update never brings in work the upstream branch doesn't hold.

The steps are those of `merge`: the project lock in shared mode and the
branch lock exclusive; `--expected-head` (`HEAD_MOVED`); `MERGE_IN_PROGRESS`;
the workspace must be clean (`DIRTY_WORKSPACE`) and an ignored file in the way
of the result fails with `IGNORED_FILES_IN_THE_WAY`. Then:

1. `F` reachable from `I`: **already up to date**, exit 0, nothing changes.
2. Otherwise `git merge-tree --write-tree` of `I` and `F`. An update is never a
   fast-forward: `I` holds the fork commit, which `F` never does.
3. **Owned paths.** The project's `.clade-own` is read from `I`'s tree, never
   from the workspace or the template (syntax: roadmap 23; the parser is in
   `internal/ownfile`). For every path it matches, the result takes `I`'s
   entry, or no entry when `I` has none. Conflicts on owned paths are dropped
   and reported as `kept (owned)`. `.clade-own` itself is always owned, so a
   template's `.clade-own` never reaches a fork. A `.clade-own` that doesn't
   parse is `INVALID_OWN_FILE`, naming the line.
4. `--keep-own <path>` and `--take-upstream <path>`, for this update only: every
   file at that path (a file, or a folder when it ends in `/`) takes `I`'s or
   `F`'s entry, or no entry when that side has none. They resolve conflicts
   there without editing markers, and they also discard the other side's
   change on a path that didn't conflict. When several names match a file, the
   longest wins, and a named path wins over `.clade-own`. A path given to both
   flags is `INVALID_ARGUMENT`; one that is in none of `I`, `F` and the merge
   result is `PATH_NOT_FOUND` (a folder needs its trailing `/`).
5. **Clean:** update the workspace, write a commit with parents `[I, F]`,
   `Clade-Op: update` and `Clade-Updated-From: <project>@<branch>@<F>`, then
   compare-and-swap the ref from `I`. The default message is `Update from
   templates/react (e5f6a7b8c9d0)`; `-m` replaces it.
6. **Conflicts:** as `merge`. The merge state file (01 §6) gets `"op":
   "update"` and `"source": {"project", "branch"}`; the workspace gets markers
   labelled `<<<<<<< <branch>` and `>>>>>>> <upstream project>`; exit code 4.
   `clade status` shows `updating from <upstream> (<sha>)`, and `clade forks`
   shows the project as `updating`. `clade commit` on that branch finishes it
   with `Clade-Op: update` and `Clade-Updated-From`. `restore --rev HEAD
   --discard` aborts it (`merge aborted: update from <upstream>`).
7. `--dry-run` prints the result and changes nothing; a would-be conflict
   exits 4.

`MERGE_IN_PROGRESS` while an update is in progress says "an update from
`<upstream>` is in progress since `<time>`, started by `<actor>`", and its
hints say that `clade update <project> --take-upstream <path>` or `--keep-own
<path>` settles a file during the update. An update never starts over a merge in
progress.

**Settling files during an update.** While an update is in progress on the
branch, `clade update <project> [-b <branch>] --take-upstream <path>...
--keep-own <path>...` resolves just those paths, in place, for that update. The
source is the upstream commit `F` recorded in the merge state, `I` is the branch
head, and the locks are those of `update`. For every file matched by a named
path (the matching rules of step 4: a file, or a folder ending in `/`, longest
name wins, both flags on a path is `INVALID_ARGUMENT`, a path in none of `I`,
`F` and the workspace is `PATH_NOT_FOUND`), the workspace gets `F`'s version
(`--take-upstream`) or `I`'s (`--keep-own`), content and mode, or the file is
removed when that side has none. A conflict on a named path leaves the merge
state, so `status` stops listing it as unresolved. Every other file, with the
user's own edits and the markers still in it, is left alone, and the finishing
`commit` is as before (`Clade-Op: update`, `Clade-Updated-From`).
`--rev` must be omitted or name `F` (else `MERGE_IN_PROGRESS`, so two updates
are never mixed); `--skip`, a mismatched `--expected-head`, and an in-progress
merge that is not an update keep their errors; without `--take-upstream` or
`--keep-own` the command is `MERGE_IN_PROGRESS` as before. `--dry-run` reports
what would be taken and changes nothing. The output names the files taken or
kept, then the conflicts still unresolved (exit 4, with the `diff`, commit and
abort hints), or `all conflicts resolved` and the commit hint (exit 0). With
`--json` it is the `update` object with `outcome` `conflict` (conflicts left)
or `resolved`, and `taken_upstream` and `kept_own` list the files settled now.

**`--skip`: declining a change on the record.** `--skip -m <reason>` writes a
commit with **`I`'s tree**, parents `[I, F]`, `Clade-Op: update-skip`,
`Clade-Updated-From`, a generated subject and the reason as the message body
(`-m` is required, `INVALID_ARGUMENT` without it; `--skip` can't be combined
with `--take-upstream` or `--keep-own`). Like `git merge -s ours`. No file
changes, so the workspace is untouched and may be dirty. It still refuses
while a merge is in progress. After it `F` counts as merged: `forks --behind`
stops counting those commits, the next update doesn't raise the same conflict,
and `forks --missing` shows `skipped` with the reason.

Output, one of (`<up>` is the upstream project, `@<branch>` added unless main):

```text
already up to date: templates/react (e5f6a7b8c9d0) is in apps/hr-portal
```

```text
updated apps/hr-portal from templates/react (e5f6a7b8c9d0): new head c4d1e2f3a4b5…
kept (owned): src/theme.css
template changes (2):
  e5f6a7b8c9d0  Fix build output path for Vite 6
  c11d0a4e7f21  Bump vite to 6.0.3
1 file changed (+30 -5)
  M vite.config.ts (+30 -5)
```

```text
skipped the update of apps/hr-portal from templates/react (e5f6a7b8c9d0): new head c4d1e2f3a4b5…
reason: uses webpack, not Vite
```

and on a conflict, so an agent learns **why** the template changed, not only
the two versions:

```text
CONFLICT updating apps/hr-portal from templates/react (1a2b3c4d..e5f6a7b8)
  content  package-lock.json
  content  vite.config.ts
kept (owned): src/theme.css
template changes (2):
  e5f6a7b8c9d0  Fix build output path for Vite 6
  c11d0a4e7f21  Bump vite to 6.0.3
workspace: /srv/clade/apps/hr-portal
```

stderr (no `error:` line):

```text
hint: see what the template changed:  clade diff templates/react --from 1a2b3c4d --to e5f6a7b8 --path vite.config.ts --patch
hint: lockfile conflict: take one side, then regenerate it:  clade update apps/hr-portal --take-upstream package-lock.json
hint: resolve the markers, then:      clade commit apps/hr-portal -m 'Update from templates/react'
hint: to abort:                       clade restore apps/hr-portal --rev HEAD --discard
```

- `template changes` lists the upstream commits `F` has and `I` lacks, newest
  first, at most 10, then `… and N more`. The header range is the merge base
  to `F`; `diff` on the template from the merge base is allowed because the
  base is reachable there. The `diff` hint names the first conflicted path that isn't a lockfile
  (the first path when all are).
- The lockfile hint appears when a conflicted path's base name is
  `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `bun.lockb`,
  `Cargo.lock`, `poetry.lock`, `uv.lock` or `go.sum`; it repeats `-b` and `--rev` when given.
- `taken (upstream): …` and `kept (own): …` list the files `--take-upstream`
  and `--keep-own` set differently from the merge, as `kept (owned)` does for
  owned paths. Conflicts are sorted by path, as in `merge`.
- A dry run prints `dry run: CONFLICT updating …` and `N conflicted files;
  nothing was changed`; its hints are the `diff` and lockfile hints and one
  saying to run it without `--dry-run`.

Errors: `NO_UPSTREAM` ("`<project>` wasn't forked from anything, so it has
nothing to update from. To merge a branch, use `clade merge`."), `EMANCIPATED`
("`<project>` stopped following `<parent>` on `<date>`: "<reason>". To follow
it again: `clade rejoin <project>`.", date and reason from the emancipation
commit; the command is a structured hint: `argv` `["clade","rejoin","<project>"]`
in JSON), `INVALID_OWN_FILE`, and those of `merge`.

#### `--all-forks-of`: roll a template commit out to every fork

After a template fix, one command brings it to every fork, with a report per
project. Each project is an ordinary `clade update <project>` (above), so one
project's conflict, dirty workspace or lock never stops the others.

1. **`F` is resolved once**: `--rev` on the template branch (`-b`, default
   `main`; `REVISION_NOT_FOUND` when it isn't on that branch), else the
   branch's head. It is printed first, and every project of the run is updated
   to that same `F`, even if the template moves during the run.
2. **Projects** are the children of `<template>@<branch>` (as `clade forks`),
   with `--recursive` also deeper generations, filtered by `--only`
   (gitignore-style patterns on the project path, as `changes --project`;
   repeatable). Emancipated children are left out and counted; so are deleted
   ones. A fork of a fork is processed **after** its parent and updates from
   its own parent's new head, not from `F`; only direct children are pinned
   to `F`.
3. **Parallelism.** At most `--jobs` projects at once (default 4, at most 32;
   `INVALID_ARGUMENT` outside it). A project takes only its own locks (the
   project lock shared, the branch lock exclusive, for the update) and
   releases them before the next; no lock is held across projects, so two
   rollouts of different templates run side by side, and two of the same
   template serialize per project (the second finds projects up to date).
   `--lock-timeout` is each project's wait.
4. **Conflicts are found before anything is touched.** The merge is computed
   with `merge-tree` first; with the default policy a conflicting project is
   left exactly as it was. `--conflicts-to-branch <name>` makes the update
   happen on a new branch `<name>` created from the project's `main` (markers
   in the branch's workspace, `main` untouched; the branch records `--meta
   rollout=<template>@<branch>@<F>`). If `<name>` exists already and holds
   this update (an update from a source containing `F` in progress there, or
   `F` in its head), the result is `conflict → branch <name> (already)` and
   nothing changes; any other branch of that name is `BRANCH_EXISTS` and the
   project is skipped. From making the branch to updating it an interrupt
   doesn't stop the project (04 §6). A branch that was made but not updated (a
   killed run, a failed update) is updated by the next run of the same rollout:
   one with the same `rollout` value, at `main`'s head, with no merge state.
   `--leave-conflicts` leaves the markers in `main` like a
   single update. The two flags together are a usage error. An agent resolves
   a conflict branch the normal way: fix the markers, `clade commit -b
   <name>`, review, `clade merge <project> <name>`.
5. **Per-project results:**

| Result | When | What changes |
|---|---|---|
| `updated` | Clean merge | `main` gets the update commit (`Clade-Op: update`; `-m` is its message, `Clade-*` lines refused as always). Owned paths and `.clade-own` apply exactly as in a single update. |
| `up-to-date` | `F` is already in `main` | Nothing. |
| `conflict` | Conflicts, default policy | Nothing. |
| `conflict → branch <name>` | Conflicts with `--conflicts-to-branch` | The branch, as above. |
| `conflict (markers left)` | Conflicts with `--leave-conflicts` | Markers in `main`, a merge state, like `update`. |
| `skipped` | `DIRTY_WORKSPACE`, `MERGE_IN_PROGRESS`, `LOCKED`, `WORKSPACE_MISSING`, `IGNORED_FILES_IN_THE_WAY`, `BRANCH_EXISTS`, `INVALID_OWN_FILE` (or, rarely, the code of another failure of that project) | Nothing. The reason is printed and recorded. |

Output: the header (with `dry run: ` in front for a dry run), one line per
project as it finishes, the summary, then the hint:

```text
rolling out templates/react@main e5f6a7b8c9d0 to 82 forks (1 emancipated, left out)
updated            apps/sales-dash   new head c4d1e2f3a4b5
up-to-date         apps/churn-board
conflict → branch  apps/hr-portal    react-fix (2 files)
skipped            apps/old-crm      DIRTY_WORKSPACE (3 files)
82 forks: 74 updated, 1 up to date, 5 conflicts, 2 skipped
hint: see who still lacks it:  clade forks templates/react --missing e5f6a7b8
```

A default-policy conflict reads `conflict  <project>  (2 files, left
unchanged)` and a `--leave-conflicts` one `markers left (2 files)`. Lines come
in the order projects finish. `--limit` (default 1000, at most 10000) bounds
the lines: when more projects are planned than `--limit`, nothing is printed
until the end, then the lines of conflicts and skips come first, in the order
they finished, then the rest, and a `note:` says how many lines were shown; the
summary still counts every project. The header, summary and hint are always
printed.

Exit codes, in this order: `ROLLOUT_INCOMPLETE` with exit **1** when any
project was skipped for a reason other than `LOCKED`; the same with exit **3**
(retryable) when every skip was `LOCKED`; **4** when any project conflicted
(the hints say how to resolve and how to see who still lacks `F`); else **0**.
Running the same command again is how to retry: updated projects are now up
to date, so only the conflicted and skipped ones are tried again.

**`--dry-run`** classifies every project without changing anything (no
workspace, ref, branch or merge state, and no record): `would update`,
`up-to-date`, `would conflict (N files)`, `would skip (<reason>)`, with the same
summary (`would update`, `would conflict`, `would skip`) and exit codes. With
`--recursive` a project that follows a parent in the same run is not compared
with the parent's head as it is now (the real run moves it first): when the
parent would update the project is `would update  (after <parent>; not checked
for conflicts)` and counts as would update; when the parent would conflict,
would be skipped or would itself wait, the project is `would wait  (<parent>
would conflict)`, counted in its own `would wait` (appended to the summary only
when not zero) and not changing the exit status beyond what the parent causes.
A project whose parent is up to date is checked as before.

**Rollout record.** Each real run writes
`.store/rollouts/<template>/<unixNano>.json` (the template's folders nest, as
the project path does; the name is validated as a project ID):

```json
{ "template": "templates/react", "branch": "main", "commit": "<F>",
  "startedAt": "2026-12-12T10:00:00Z", "finishedAt": "2026-12-12T10:01:30Z",
  "actor": "user:sahil", "session": "…", "policy": "conflicts-to-branch", "branchName": "react-fix",
  "results": [ {"project": "apps/old-crm", "result": "skipped", "code": "DIRTY_WORKSPACE"} ] }
```

`policy` is `default`, `conflicts-to-branch` or `leave-conflicts`. It is
written at the start with no results and rewritten after each project (temp
file, `fsync`, rename), so a killed run still has a record, with `finishedAt`
null; a kill leaves every finished project updated and every other one
untouched, each being its own ref update. The record is advisory: `forks
--missing` uses the newest record covering the revision (its `F` contains it,
on the same template branch, listing the project) to say why a child is `not
updated`, and nothing reads it to decide what to change. `maintain` deletes
records older than 90 days. If it can't be rewritten after the start the
rollout goes on and a `note:` says so.

**`--json`** prints one object per project: `project`, `depth`, `result`
(`updated`, `up_to_date`, `conflict`, `skipped`; dry run: `would_update`,
`would_conflict`, `would_skip`, `would_wait`), `head` (updated), `previous`,
`conflicts` (`[{path, kind}]`), `branch`, `already`, `code` and `message`
(skips; for `would_wait`, why), `after` (dry run: the parent of a
`would_update` or `would_wait` that depends on it). The last line is
`{"schema":1,"summary":{"total","updated","up_to_date","conflicts",
"skipped","emancipated","deleted"},"commit":"<F>","record":"<path>"}`; every
count key is always there, zero or not. A dry run has `would_update`,
`up_to_date`, `would_conflict`, `would_skip` and `would_wait` in place of
`updated`, `conflicts` and `skipped`, and no `record`; `lines_omitted` is added
when `--limit` cut lines. On exit 1, 3 or 4 stderr then has the `ROLLOUT_INCOMPLETE` or
`MERGE_CONFLICT` error object.

Usage errors: `--all-forks-of` takes no project and can't be combined with
`--skip`, `--take-upstream`, `--keep-own` or `--expected-head`; `--recursive`,
`--only`, `--jobs`, `--conflicts-to-branch`, `--leave-conflicts` and `--limit`
need `--all-forks-of`. An actor is required, also for `--dry-run`. Errors of the
template itself (`PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND`)
stop the run before anything changes.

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
merging: agent/run-12 (12fe9a0b4c51)
unresolved:
  src/App.tsx
```

and on stderr:

```text
hint: resolve the markers, then: clade commit apps/sales-dash -m 'Merge agent/run-12 into main'
hint: to abort: clade restore apps/sales-dash --rev HEAD --discard
```

Once no conflicted file has a marker line left, the `unresolved:` list is
omitted and the first hint reads `all conflicts resolved; finish with: …`.

A `.clade-own` that doesn't parse (roadmap 23) is a warning, never an error:
`note: .clade-own in the head doesn't parse: line 3: <reason> (<text>); clade
update fails until it is fixed and committed`, with `in the workspace` (and
`fix it before committing`) for the workspace's file, or `in the head and the
workspace` when both are the same bad file. JSON has them as `notes`. A plain
commit of the bad file is allowed (it's content); only `update` fails, with
`INVALID_OWN_FILE`.

During an update (`clade update`), the `merging:` line is replaced by
`updating from <upstream> (<short>)` and the hints suggest the message `Update
from <upstream>`. JSON `merging` then also has `op: "update"` and `source:
{project, branch}`.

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
   If the merge in progress is an update, the commit has `Clade-Op: update` and
   `Clade-Updated-From: <project>@<branch>@<fromCommit>` instead of
   `Clade-Op: merge` and `Clade-Merged-From`, and the output says `updated from:
   <upstream> (<short>)` (JSON `updated: {project, branch, commit}` in place of
   `merged`).
5. Otherwise, if `W == tree(P)` and `--allow-empty` isn't set, print
   `nothing to commit` and **exit 0**. Retrying a commit is always safe.
6. Otherwise write a commit with tree `W`, parent `P`, `Clade-Op: commit`,
   then `update-ref <ref> <new> <P>`.

A commit always captures the **whole workspace**. There is no partial staging.

Output (at most 1000 files listed). The target is `<project>` for `main` and
`<project>@<branch>` otherwise. A commit that finishes a merge adds
`merged: <from> (<short>)` after `previous:`.

```text
committed c4d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9 on apps/sales-dash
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
- The ops `update`, `update-skip`, `emancipate` and `rejoin` (01 §5) show in
  the op column; `--full` adds `updated from: <project>@<short sha>` for the
  first two and `emancipated from: <project>@<branch>` for `emancipate`.
- A commit that came through git (the `clade::` remote) has no `Clade-Op`: it
  shows with op `commit`, and its actor is its author name, any name at all
  (01 §5: escaped in text where it could drive a terminal). When the branch's
  reflog says someone other than the author pushed it, the line ends
  `(pushed by <actor>)` and `--full` adds `pushed by: <actor>`. JSON gets
  `pushed: true` (and `pushed_by`) for these commits.
  The reflog doesn't say which commits were new in the push that made a branch,
  so that push records it: the branch's creation record holds the commits the
  new ones build on (01 §6), and `log` names the pusher for exactly the commits
  the push brought, never one the store already had. This holds after later
  pushes, after other branches move or go, and after `undelete`. A push that
  builds on more than 100 commits records nothing, and nothing is claimed.
- `--path` keeps only commits that touch that path or prefix.
- The default limit is 20, with a maximum of 200. Takes no lock.

Control characters in a commit message are escaped in text output (`\x1b`), as in
an author's name, since anyone who can push may write one; JSON has the message as
it is.

The default is one line per commit: SHA, date, actor, op, subject. A subject
longer than 100 characters is cut to 99 followed by `…`; `--full` prints the
whole message.

```text
c4d1e2f3a4b5  2026-12-11T09:14:52Z  agent:builder-7  merge    Merge region-filter into main
5d0e7b19c2aa  2026-12-11T08:02:40Z  agent:builder-7  commit   Add revenue chart
9c41e07ab2d3  2026-12-10T10:00:00Z  user:sahil       fork     Fork from templates/react@main@1a2b3c4d5e6f
```

`--full` prints a block per commit:

```text
commit c4d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9
parents: 5d0e7b19c2aa 77ab01c3d9e0
op: merge   branch: main   merged from: region-filter@77ab01c3d9e0
actor: agent:builder-7   session: sess_123
date: 2026-12-11T09:14:52Z
meta: ticket=WB-12

    Merge region-filter into main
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
- Comparing branches is plain rev syntax: `clade diff p -b region-filter --from @main --to HEAD`.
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
  UTF-8 text is cut back to the last complete character. A page always holds at
  least one whole character, so it can be up to 3 bytes over `--max-bytes`: an
  empty page would repeat its offset for ever. An offset inside a character is
  `INVALID_ARGUMENT`. A byte that isn't valid UTF-8 counts on its own.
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
   written, and ignored files are untouched. If a file `T` adds would land on
   an ignored file, fail with `IGNORED_FILES_IN_THE_WAY` before step 4
   (01 §8).
7. If `tree(T) != tree(P)`, write a commit with tree `tree(T)`, parent `P`,
   `Clade-Op: restore` and `Clade-Restored-From: <T>`, then CAS the ref.
   Otherwise no commit is made. This is the "discard changes" and
   "abort merge" case.

Output:

```text
restored apps/sales-dash@main to 9c41e07ab2d3: new head e1f2a3b4c5d6
discarded uncommitted changes: tree 4b5c6d7e8f90
  recover within 2 weeks: git --git-dir=/srv/clade/.store/repo.git archive 4b5c6d7e8f90 | tar -x -C <dir>
merge aborted: agent/run-12
  M src/App.tsx (+2 -30)
  D src/chart.tsx (+0 -12)
```

The `discarded` and `merge aborted` lines appear only when they apply. A
discard to `HEAD` prints `workspace reset to HEAD (no new commit)`.

If step 6 fails partway (disk full, process killed), the workspace may be
mixed but the ref is unchanged. The next `status` shows the difference, and
running `restore --rev HEAD --discard` is the documented recovery. A missing
workspace (`WORKSPACE_MISSING`) is recreated the same way.
