---
title: Store commands
description: "Reference for init, stats, verify, maintain, changes and serve: creating a store, looking after it, polling it and serving it."
---

Commands that work on the store as a whole. Global flags (`--root`, `--actor`, `--json` and the rest) are in [global flags](/reference/global-flags/).

## `clade init`

Create a new store: the shared bare repository, `.cladeprojects` and the store's ignore rules. The root must be absent or an empty directory. `init` never opens or repairs an existing store. It needs no actor.

```text
clade init [--pattern <line>]...
```

| Flag | Meaning |
|---|---|
| `--pattern <line>` | Folder pattern ending in /; repeatable (default: `apps/*/` when none given). |

Examples:

```bash
clade --root /srv/clade init
clade --root /srv/clade init --pattern 'apps/*/' --pattern 'teams/*/apps/*/'
```

```text
initialized store at /srv/clade
patterns: apps/*/ templates/*/
never saved by default: .env files, except .env.example (change in .store/ignore)
everything else: up to each project's .gitignore
```

`.store/ignore` starts with `.env`, `.env.*` and `!.env.example`. What else to leave out, such as `node_modules/` or `dist/`, goes in each project's `.gitignore`. See [what gets versioned](/concepts/store-and-projects/#what-gets-versioned).

Patterns use gitignore folder syntax and **must end in `/`**, including exclusions such as `!apps/archive/`. Marker-file patterns are not supported in this version. With no `--pattern`, the default is `apps/*/`.

`init` doesn't create `.store/config`. Add it to change the largest file the store accepts or how long trash is kept ([settings](/reference/storage-layout/#settings)):

```text
[limits]
	maxFileSize = 100m
[trash]
	keepDays = 7
```

Errors: `STORE_EXISTS` (the root is not empty), `INVALID_PATTERN_FILE` (a pattern that does not end in `/`, such as a marker-file pattern), `GIT_UNSUPPORTED` (Git older than 2.45). Every other command fails with `STORE_NOT_FOUND`, `UNSUPPORTED_FORMAT` or `GIT_UNSUPPORTED` if it can not open the store.


## `clade stats`

Show the store's size and shape: counts of projects and branches, object and pack sizes, the tracked files at every branch head, and what trash holds. Reads only, takes no lock, needs no actor.

```text
clade stats
```

Examples:

```bash
clade stats
```

```text
projects:           2
branches:           2
deleted projects:   0
deleted branches:   1
merges in progress: 0
objects:            10 (loose 10)
packs:              0, 0 B
loose:              40.0 KiB
workspaces:         189 B in 5 files (tracked files at heads)
trash:              1 entry, 112 B
```

`deleted projects` counts project deletions, `deleted branches` every deleted ref. `workspaces` counts tracked files at each distinct head, without ignored files. A `note:` suggests `clade maintain` above 6700 loose objects and `clade maintain --full` above 50 packs. With writers running, figures are a snapshot over a short time.


## `clade verify`

Check refs, workspaces, merge states, index caches, ref locks and the project layout. Prints one line per issue (severity, kind, subject, detail), then a summary. Takes no lock and **never repairs** anything.

```text
clade verify [--full]
```

| Flag | Meaning |
|---|---|
| `--full` | Also run git fsck --connectivity-only (slow on large stores). |

Examples:

```bash
clade verify
clade verify --full
```

```text
error    missing_workspace     apps/hr-portal@old-idea     .store/branches/apps/hr-portal/_b/old-idea
warning  orphan_project_dir    apps/new-thing           has .clade-pending file
info     untracked_candidate   apps/legacy-crm          eligible by folder (line 1 "apps/*/")
1 errors, 1 warnings, 1 info
```

A healthy store prints `0 errors, 0 warnings, 0 info`.

Exit code **1** (`STORE_UNHEALTHY`, with the issues on stdout) if any issue is an error, otherwise 0. Warnings and info never fail.

| Severity | Kinds |
|---|---|
| error | `missing_workspace`, `nested_projects`, `stale_ref_lock`, `invalid_pattern_file`, `fsck`, `bad_ref` |
| warning | `orphan_workspace`, `orphan_project_dir`, `stale_merge_state`, `corrupt_index`, `bad_snapshot`, `unknown_file` |
| info | `project_excluded`, `untracked_candidate` (at most 100 listed), `stale_lineage` |

See [maintenance](/guides/maintenance/) for what each kind means and the fix.


## `clade maintain`

Repack the shared object store, compact refs and prune unreachable objects older than two weeks. Also removes expired trash (older than [`trash.keepDays`](/reference/storage-layout/#settings), 7 days by default), temporary entries, change-feed snapshots and rollout records, and refreshes lineage caches. Needs no actor and runs alongside readers and writers.

```text
clade maintain [--full]
```

| Flag | Meaning |
|---|---|
| `--full` | Recompress all objects; preserve unreachable objects younger than two weeks. |

Examples:

```bash
clade maintain
clade maintain --full
```

```text
maintained store (default)
objects: 49 loose, 0 packs, 0.2 MiB -> 0 loose, 1 pack, 0.0 MiB
trash removed: 0
tmp removed: 0
snapshots removed: 0
rollouts removed: 0
lineage refreshed: 1
took: 200ms
```

Expired trash and temporary entries are removed even when they hold read-only folders. What can't be removed stays, with a `note:` that says why; the rest of the run carries on and the exit code is 0.

The default is an incremental geometric repack. `--full` recompresses all objects with a 250-object window and depth 50. Recent discarded workspace trees stay recoverable, and deleted project history stays reachable.

It takes only the maintenance lock and fails **at once** with `LOCKED` (exit 3) if another run holds it. Successful `create`, `fork`, `commit`, `restore` and `delete` run the default maintenance automatically above about 6700 loose objects, after releasing their locks. A busy maintenance lock skips that run. Set `CLADE_AUTO_MAINTAIN=0` to disable it.

See [maintenance](/guides/maintenance/).


## `clade changes`

Answer "what changed since I last asked?" so a deploy service can learn when `main` moves, without hooks. With no `--since`, it prints only a fresh cursor. With `--since <cursor>`, it prints one line per changed branch, oldest first, then the next cursor. Takes no lock and needs no actor.

```text
clade changes [--since <cursor>] [--project <pattern>]... [--all-branches]
              [--limit <n>] [--wait <dur>]
```

| Flag | Meaning |
|---|---|
| `--all-branches` | List every branch, not only main. |
| `--limit <n>` | Maximum changes to list; 1–10000. The next call continues with the rest. (default 1000) |
| `--project <pattern>` | Keep projects matching this gitignore-style pattern, such as `apps/*`; repeatable. |
| `--since <cursor>` | Cursor from an earlier call; without it only a fresh cursor is printed. |
| `--wait <dur>` | With --since: wait up to this long, at most 5m, for a change. (default 0s) |

Examples:

```bash
clade changes
clade changes --since 8f2c0d1e9a7b4c3d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5
clade changes --since $CURSOR --project 'apps/*' --wait 30s
clade changes --since $CURSOR --all-branches --limit 100 --json
```

```text
2026-12-11T09:14:52Z  apps/sales-dash  main  5d0e7b19c2aa..c4d1e2f3a4b5  commit   agent:builder-7 (+1 earlier)
2026-12-11T09:15:03Z  apps/hr-portal   main  a81c03f2e9d1..0c9d2e4f1a7b  merge    user:sahil
2026-12-11T09:20:41Z  apps/new-board   main  -..77ab01c3d9e0             fork     agent:builder-2
2026-12-11T09:31:00Z  apps/old-crm     main  3f90b2a11c0d..-             delete   user:sahil
cursor: 8f2c0d1e9a7b4c3d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5
```

Columns: time, project, branch, `old..new` (12-character SHAs, `-` for a branch that did not exist or no longer exists), op, actor. When several updates happened since the cursor, the line shows the last one and `(+N earlier)`. `--json` lists them all under `updates`.

- **Ops:** `create`, `fork`, `commit`, `merge`, `restore`, `branch-create`, `delete`, `undelete`, `push`. `external` means something other than clade moved the ref (for example `git update-ref`), with no actor. `unknown` means the reflog entry is missing. The change itself is never lost, because it is read from the refs.
- A **cursor** names a snapshot of every branch head under `.store/changes/`. A snapshot unused for 7 days is removed by `maintain`. A cursor whose snapshot is gone is `CURSOR_EXPIRED`. A malformed one is `INVALID_ARGUMENT`.
- A branch created and deleted between two calls, or deleted and undeleted back to the same commit, shows nothing, because nothing differs.
- `--limit` cuts the list. The next cursor leaves the omitted changes pending, so a poller loses nothing. `--wait` needs `--since`.

Guide: [getting apps out](/guides/getting-apps-out/).


## `clade serve`

Serve the same push and fetch rules as the [`clade::` remote](/guides/plain-git/) over HTTP(S), for agents on machines that can not read the store's disk. Unlike a local clone, it **is** a security boundary: a token sees only the projects it was issued for, and nothing it sends can reach the objects of another project. Runs in the foreground, takes no actor, and needs a store.

:::note
`clade serve` (roadmap spec 31) is documented here from its spec and README. Confirm the exact flags with `clade help serve` on your build.
:::

```text
clade serve --listen <addr:port> [--tls-cert <file> --tls-key <file>]
            [--max-body <size>] [--max-concurrent <n>]
            [--request-timeout <duration>]
clade serve token add <id> --actor <kind>:<id> --project <pattern>... [--read-only] [--expires <time>]
clade serve token list
clade serve token remove <id>
```

| Flag | Meaning |
|---|---|
| `--listen <addr:port>` | Address to listen on. TLS is required unless it is a loopback address (`127.0.0.0/8`, `::1`, `localhost`). `--listen 127.0.0.1:0` picks a free port, reported in the `listening` log event. |
| `--tls-cert <file>`, `--tls-key <file>` | PEM certificate and key. They go together. TLS 1.2 or newer. |
| `--max-body <size>` | Largest push body (`KiB`, `MiB`, `GiB` or bytes). Default 512 MiB. |
| `--max-concurrent <n>` | Requests in flight. Default 32. The next one gets `SERVER_BUSY`. |
| `--request-timeout <duration>` | Longest one request may take, the whole transfer included, such as `90m` or `2h`. Default 1 hour. A request that runs out of it is cut off, and its log line says so. |

A push is answered before the automatic maintenance it may call for, which the server runs in the background, one at a time. `SIGTERM` lets running requests and maintenance finish for up to 30 seconds.

A clone or push may name any number of branches. Only size is limited: `--max-body` for a push, and 64 MiB for a request's lists of commits and refs.

Token commands:

| Command | Meaning |
|---|---|
| `serve token add <id>` | Print a new token once, alone on stdout (and a `note:` that it can not be shown again). `--actor` is required and must be a valid actor. `--project` is required and repeatable (gitignore-style patterns). `--read-only` makes a token that can clone and fetch only. `--expires` takes an RFC 3339 time, a date, or a span such as `30d` or `12h`. `<id>` is 1 to 64 letters, digits, dots, underscores or hyphens and is unique. |
| `serve token list` | Show id, actor, patterns, `read-write` or `read-only`, and expiry. Never a secret or hash. |
| `serve token remove <id>` | Remove a token. An unknown id is `INVALID_ARGUMENT`. |

```bash
clade --root /srv/clade serve token add builder-7 --actor agent:builder-7 \
      --project 'apps/sales-*' --project apps/hr-portal --expires 90d
clade --root /srv/clade serve --listen 0.0.0.0:8417 --tls-cert cert.pem --tls-key key.pem
```

The API has three endpoints, used by the helper and versioned (`/v1/projects/<project>/refs`, `.../fetch`, `.../push`). Every error is the [JSON error object](/reference/json-output/) with the HTTP status of its code (401 `UNAUTHENTICATED`, 403 `READ_ONLY_TOKEN`, 404 for a missing or hidden project, 409 `LOCKED` and `HEAD_MOVED`, 413 `PAYLOAD_TOO_LARGE`, 503 `SERVER_BUSY`). The server logs one JSON line per request on stderr, never the token. With `--json`, stderr events are always JSON lines.

The client side is `clade clone clade+https://host:port/<project> <dir>` with `CLADE_TOKEN` (and `CLADE_CA_FILE` for a private CA) in the environment.

Guide: [serving over the network](/guides/serving/).
