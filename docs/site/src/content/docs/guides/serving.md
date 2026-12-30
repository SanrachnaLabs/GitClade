---
title: Serve projects over HTTPS
description: Run clade serve so agents on other machines can clone and push with plain git. Tokens, scope, TLS, limits and what the server enforces.
---

A store lives on one machine's disk. An agent in a container or a remote sandbox can not read it. `clade serve` lets that agent clone and push through plain git, and see **only the apps its token allows**. The agent does not need the store, only the `clade` binary, which `clone` also uses as git's remote helper.

:::note
`clade serve` is built (roadmap spec 31) and documented here from its spec. Plain `git clone https://…` without the `clade` binary is **not** supported, and the `clade` CLI itself does not talk to a server: `forks`, `update`, `stats` and the like run where the store is.
:::

See the [known push issues](/project/known-issues/#pushes) before enabling writes.

## On the machine with the store

Issue a token. It is printed once, alone on stdout. Only its hash is stored, in `.store/serve/tokens.json`.

```bash
clade --root /srv/clade serve token add builder-7 --actor agent:builder-7 \
      --project 'apps/sales-*' --project apps/hr-portal --expires 90d
```

Start the server (it runs in the foreground):

```bash
clade --root /srv/clade serve --listen 0.0.0.0:8417 --tls-cert cert.pem --tls-key key.pem
```

## On the agent's machine

```bash
export CLADE_TOKEN=clade_…            # the token; never written to the clone
clade clone clade+https://clade.internal:8417/apps/sales-dash ~/work/sales-dash
cd ~/work/sales-dash && git checkout -b fix && …edit… && git commit -am "Fix chart" && git push -u origin fix
```

The clone needs no store, no `--root` and no `--actor`. It holds its own objects, so the first clone downloads the app's whole history, including its template's.

The clone's config has `origin` as `clade::https://host:port/<project>`, `upstream` for a fork that follows its parent, `clade.project`, and `user.name` (from `--actor`, `CLADE_ACTOR`, else the token's actor). **The token is never written to the clone.** It comes from `CLADE_TOKEN` in the environment of every git command, and without it a command fails with `UNAUTHENTICATED` and a hint naming `CLADE_TOKEN`.

## Tokens

`.store/serve/tokens.json` is edited by the operator (directory mode 0700, file 0600):

```json
{ "tokens": [
  { "id": "builder-7", "actor": "agent:builder-7", "sha256": "<hex>",
    "projects": ["apps/sales-*", "apps/hr-portal"], "write": true,
    "expires": "2027-03-01T00:00:00Z" } ] }
```

Manage it with:

| Command | What it does |
|---|---|
| `clade serve token add <id> --actor <kind>:<id> --project <pattern>... [--read-only] [--expires <time>]` | Print a new token once. `--project` is required and repeatable. `--expires` takes an RFC 3339 time, a date (`2027-03-01`, UTC midnight) or a span from now (`30d`, `12h`). |
| `clade serve token list` | Show id, actor, patterns, `read-write` or `read-only`, and expiry. Never a secret or hash. |
| `clade serve token remove <id>` | Remove a token. An unknown id is `INVALID_ARGUMENT`. |

- A token is `clade_` plus 43 characters of base64url (32 random bytes). Only its SHA-256 is stored.
- The server re-reads the file when it changes. **Removing a token takes effect on the next request.** A request that has already passed authentication finishes.
- The token commands work whether or not a server is running. There is no rotation command: add a new token, then remove the old one.
- A token file that can not be read or parsed serves nobody (the server fails closed).

## What the token sees: scope

- `--project` patterns use gitignore syntax and are matched against the project ID.
- **Scope is applied first, before anything of the store is read.** A project the token does not select does not exist for it. The answer is `PROJECT_NOT_FOUND`, identical to the answer for an app that was never created, never "forbidden".
- A fork's template is readable together with the fork (the `upstream` remote), whatever the patterns say.
- `--read-only` tokens can clone and fetch. A push is `READ_ONLY_TOKEN`.

## Who pushed

The **actor comes from the token**, never from the client. The reflog, `clade log` and `clade changes` name it as the pusher. Commit authors may have any name (only an empty one is `INVALID_AUTHOR`) and need not be the token's.

## What is enforced

**Every push passes the same checks as a local one** (author name, trailers, ignored files, symlinks, owned paths, no forced pushes), with the same codes. See [working with plain git](/guides/plain-git/). On top of that, a push can only carry its **own app's** objects:

1. The server unpacks the push into a private **quarantine** folder, with the store's objects only as a read-only alternate. Nothing is written to the store yet.
2. Every object the new commits need that the project does not already have must be **in the pack itself**. If a tree or a commit points at an object by name that the client did not send, the push is `CROSS_PROJECT_HISTORY`.
3. **No oracle.** An object that another app has and one that exists nowhere get the byte-identical answer, so a push can not be used to probe the store for another app's content.
4. The server runs the content checks, then checks the destination branch and workspace again under the branch locks. Only then does it copy objects into the store and move the branch. A refused push leaves no objects behind.

**Fetches** are scoped to the project and its upstream: a requested commit must be reachable from the project's refs or its upstream, and anything else gets the same `INVALID_ARGUMENT` whether or not it exists.

## Transport and TLS

- **TLS is required** unless `--listen` is a loopback address (`127.0.0.0/8`, `::1` or `localhost`; an empty host, `0.0.0.0` and `::` are not). Without it, `serve` refuses to start (`INVALID_ARGUMENT`). Behind a TLS proxy, listen on loopback. `--tls-cert` and `--tls-key` go together. TLS 1.2 or newer.
- **Certificates are always verified**, against the system's roots, or, if `CLADE_CA_FILE` names a PEM file, against **only** the authorities in that file (a private CA). There is no option to skip verification. Redirects are not followed.
- `clade+http://` is accepted only for a loopback host. A plain `http` URL to any other host is `INVALID_ARGUMENT`.

## Limits and logs

| Setting | Default | Effect |
|---|---|---|
| `--max-body <size>` | 512 MiB | Largest push body (`KiB`, `MiB`, `GiB` or bytes). Over it: `PAYLOAD_TOO_LARGE`. |
| `--max-concurrent <n>` | 32 | Requests in flight. The next gets `SERVER_BUSY` (HTTP 503, retryable). The helper retries it 4 times itself. |
| `--request-timeout <duration>` | 1 hour | The whole request, its transfer included. A clone or push that takes longer is cut off, and its log line says so. |

There is no limit on the number of branches in a clone or a push. A push is answered first; any automatic maintenance it calls for then runs in the background.

Fetch and push of one project serialize only where the CLI does (branch locks). Different projects run in parallel.

- **Logs:** one JSON line per request on stderr: `time`, `token` (its id), `actor`, `project`, `op` (`refs`, `fetch`, `push`), `method`, `status`, `code`, `duration_ms`, `remote`. The token and the `Authorization` header are never logged, nor are request bodies. Event lines (`listening`, `shutting_down`, `stopped`) go there too, so `--listen 127.0.0.1:0` works and the port can be read.
- **Shutdown:** `SIGTERM` (or Ctrl-C) stops accepting connections, lets running requests and maintenance finish for at most 30 s, then exits 0.

## Errors

| Code | Retry | When |
|---|---|---|
| `UNAUTHENTICATED` | | No token, or an unknown, malformed, expired or removed one (one answer for all) |
| `READ_ONLY_TOKEN` | | A push with a read-only token |
| `PAYLOAD_TOO_LARGE` | | A push over `--max-body` |
| `SERVER_BUSY` | yes | More requests than `--max-concurrent` |

A network failure is `REMOTE_UNREACHABLE` (retryable). See [errors](/reference/errors/).
