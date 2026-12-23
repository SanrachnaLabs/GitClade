# 31 — `clade serve`: the git-native view over the network

Status: **done** · Size: **L** · Depends on: 30 · Milestone 4

**What is built.** Everything below, except the two open questions, which stay
open. The merged text is in `02-commands.md` (`clade serve`, with the client in
`clade clone` and "The `clade::` remote"), with `00`, `01` §1, `03` ("Network"),
`04` §1 and §6, `05` (§1 variables, §7 rows), `06` §7 and the README ("Serving over
the network"). The code is `internal/serve` (tokens, HTTP server),
`internal/serveproto` (the wire types and URLs), `internal/engine/serve.go`
(`ServeRefs`, `ServeFetch`, `ServePush`, the quarantine rule), `internal/git/serve.go`
(quarantine, unreachable-have filter, pack building), `internal/remotehelper`
(`client.go`, `remote.go`, `clone.go`) and `cmd/clade/serve.go`.

- **URL form.** `clade clone clade+https://host:port/<project> <dir>` writes
  `clade::https://host:port/<project>` into the clone, so git runs the existing
  `git-remote-clade`; `clade clone` takes that `clade::` form too, and answers a
  bare `https://` URL with the command to type. The token comes from `CLADE_TOKEN`, a private CA from
  `CLADE_CA_FILE` (it replaces the system roots, so a self-signed server in a
  test, or a private CA, is exact). There is no skip-verify option. `clade+http://`
  is for loopback only.
- **Isolation, as enforced.** The server is the boundary: scope is checked before
  the store is read (`PROJECT_NOT_FOUND` is identical for hidden and missing);
  a fetch's wants must be reachable from the project's refs or its upstream, and
  haves outside that set are dropped before `pack-objects`; a push is a non-thin
  pack indexed with `index-pack --fsck-objects` (no `--strict`, no `--fix-thin`) into a
  per-request quarantine whose alternate is the store, then `rev-list --objects
  --missing=print <tips> --not <project refs> <upstream head>` must list only objects
  the quarantine pack itself holds, else `CROSS_PROJECT_HISTORY`; only then do the
  spec 30 checks run and the accepted refs' objects move into the store.
- **No oracle.** A push must not reveal whether an object it refers to exists
  anywhere in the store. `--strict` would (its link check fails for a name nobody
  has, passes for another project's), so the pack is indexed without it, and a
  thin pack fails `index-pack` the same way for a foreign base and a missing one.
  The walk lists a missing object (`?name`) instead of failing, and only the
  first object the pack didn't carry is reported (`git.FirstStrayObject`): by the
  name the client wrote, with no path, count or contents, so a foreign object,
  a foreign tree below it and an object nobody has all give a byte-identical
  answer. Tests build each case twice (tree entry, commit parent, delta base, the
  tip) and compare the bodies; fetch (want, have) and refs (hidden, missing
  project) are compared the same way.
- **Where the spec was silent.** Tokens are `clade_` plus 43 base64url characters.
  The upstream is read with `?upstream=1` on the clone's own project URL. The push
  body is a 4-byte length, a JSON header and the pack. A broken token file serves
  nobody. In a push of several refs, only the accepted refs' objects reach the
  store. `user.name` of a remote clone defaults to the token's actor. The helper
  retries `SERVER_BUSY` 4 times. Unknown endpoints are `INVALID_ARGUMENT`.
- **Not built.** Both open questions below; `sha256` object-format stores (the
  remote clone is created with sha1); no per-token rate limit; no token
  rotation command (add a new one, remove the old).

## Why

A store must live on one machine's local disk (00, Out of scope). Agents in
remote sandboxes, or in containers that can't mount the store, need to
clone and push over the network. And unlike a local clone (spec 30), a
server can **really** keep one agent from reading another project's code.

## Shape

The server speaks the same push and fetch rules as spec 30, over HTTPS.
The client is the same `git-remote-clade` helper, using a
`clade+https://` URL:

```bash
export CLADE_TOKEN=…            # issued by the store operator
clade clone clade+https://clade.internal:8417/apps/sales-dash ~/work/sales-dash
cd ~/work/sales-dash && git push        # goes through the server's checks
```

The client needs the `clade` binary installed (one static file). Plain git
without clade, talking git's own smart-HTTP protocol, is **not** supported in
this version (see Open questions).

## `clade serve`

```text
clade serve --listen <addr:port> [--tls-cert <file> --tls-key <file>]
            [--max-body <size>] [--max-concurrent <n>]
            [--request-timeout <duration>]
```

- **TLS is required** unless `--listen` is a loopback address. Behind a TLS
  proxy, listen on loopback.
- Runs in the foreground. Logs one JSON line per request to stderr: time,
  token ID, actor, project, operation, result code, duration. Tokens are
  never logged.
- Every operation runs the same engine code as the CLI, with the same locks.
  The server holds no state of its own beyond open connections.
- `SIGTERM`: stop accepting connections, let running requests and
  maintenance finish (at most 30 s), exit.
- Automatic maintenance after a push runs in the background, one at a time,
  so the push is answered at once.

## Authentication and scope

Tokens are listed in `.store/serve/tokens.json`, which only the operator
edits:

```json
{ "tokens": [
  { "id": "builder-7", "actor": "agent:builder-7", "sha256": "<hex>",
    "projects": ["apps/sales-*", "apps/hr-portal"], "write": true,
    "expires": "2027-03-01T00:00:00Z" } ] }
```

- The client sends `Authorization: Bearer <token>`. The server compares
  SHA-256 hashes in constant time.
- **The actor comes from the token,** never from the client. Pushed
  commits may have any author name (spec 30); the reflog and `changes` record
  the token's actor as the pusher.
- `projects` uses gitignore syntax. A project the token can't see doesn't
  exist for it (`PROJECT_NOT_FOUND`, never "forbidden"). Upstream reads are
  allowed for the parent of an allowed project.
- `write: false` tokens can clone and fetch only.
- `clade serve token add <id> --actor … --project … [--read-only] [--expires …]`
  prints a new token once and stores only its hash. `token list` and
  `token remove <id>` manage the file.
- The file is re-read when it changes; removing a token takes effect on the
  next request.

## API (used by the helper; versioned)

| Request | Does |
|---|---|
| `GET /v1/projects/<project>/refs` | Branch list, as the helper's `list`. Upstream: `?upstream=1`. |
| `POST /v1/projects/<project>/fetch` | Body: wants and haves. Response: a pack from `pack-objects --revs`, containing **only** objects reachable from the wants. Every want must be reachable from this project's refs or its upstream branch: this is where isolation is enforced. |
| `POST /v1/projects/<project>/push` | Body: ref updates (old, new, name) plus a pack. The server indexes the pack into a **quarantine** directory, runs every spec 30 check, and only then, under each ref's locks and after its last check, moves the objects into the store and applies the ref update. A refused push leaves no objects behind; a crash or an I/O error may. |

Fetching pays for objects once: a remote clone has no alternates, so its
first clone downloads the project's full history (including the template's).

## Limits

- `--max-body` (default 512 MiB) per push; `--max-concurrent` (default 32)
  requests; `--request-timeout` (default 1 h) per request, the whole transfer
  included.
- No limit on how many commits a fetch names or refs a push updates. Their
  lists are bounded by size: 64 MiB for a fetch body and for a push's header.
- Fetch and push of one project serialize only where the CLI would (branch
  locks); different projects run in parallel.

## Errors (new)

| Code | Retry | When |
|---|---|---|
| `UNAUTHENTICATED` | | Missing, unknown or expired token |
| `READ_ONLY_TOKEN` | | Push with a `write: false` token |
| `PAYLOAD_TOO_LARGE` | | Push over `--max-body` |
| `SERVER_BUSY` | **yes** | Over `--max-concurrent` |

Errors travel as the spec 05 §7 JSON error object; the helper prints them
like local errors.

## Open questions

- **Plain git clients.** Supporting `git clone https://…` without the
  `clade` binary would need git's smart-HTTP protocol v2 with renamed refs.
  It's possible (serve `ls-refs` with mapped names, run `upload-pack`
  against a per-request view), but larger. Decide after the helper-based
  version has users.
- Should the CLI itself be able to talk to a server (`CLADE_URL`), so that
  `clade forks`, `update` and so on work remotely? Probably yes, later.

## Tests

- Token scoped to `apps/sales-*` can't list, fetch or push `apps/hr-*`,
  and gets `PROJECT_NOT_FOUND`.
- Fetch with a want from another project: refused.
- Refused push leaves no new objects in the store (quarantine works).
- Push via server and push via local clone hit the same checks with the
  same codes.
- Non-loopback `--listen` without TLS: refuses to start.
- Token removed while a client is cloning: the next request fails.

## Done when

An agent in a remote sandbox can clone, commit and push a project with
plain git commands, sees only the projects its token allows, and every push
passes the same checks as a local one.
