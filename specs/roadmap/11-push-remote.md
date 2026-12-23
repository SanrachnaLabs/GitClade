# 11 — Push a project to an outside repo

Status: **done** · Size: **M** · Depends on: nothing · Milestone 1

## Why

Sometimes an app "moves out": a team takes it over and wants it in its own
GitHub repo, with its history. This is a one-way copy. The original stays in
the store unless someone deletes it.

## Command

```text
clade push <project> --remote <url> [-b <branch>] [--as <remote-branch>]
           [--timeout <dur>]
```

- Pushes the committed head of `-b` (default `main`) to `refs/heads/<as>` on
  the remote. `--as` defaults to the branch name.
- The remote gets a normal repo with the project's files at the root and its
  **full history, including the template history it was forked from**. That
  is the fork's real ancestry; it is not trimmed.
- **Fast-forward only, never forced.** If the remote branch has commits that
  aren't in this branch, the push fails with `REMOTE_REJECTED`. History is
  never rewritten, here or there.
- **Safe to repeat.** If the remote branch is already at the head, it prints
  `already up to date` and exits 0. A later run sends only newer commits.
- Uncommitted changes are never pushed.
- It's a write to the outside world, so an actor is required, and the actor
  appears in the output (a last `actor:` line, and `actor` in JSON; the first
  draft's output example left it out). Nothing in the store changes: no ref,
  reflog entry or change-feed entry.
- Takes no store lock: it reads committed objects only.
- `--as` is the branch name **on the outside remote**, so it follows git's own
  ref-name rules, not clade's lowercase branch grammar: `release/v1.2`, `Main`
  and `feature/x-y_z` are fine. It must be what `git check-ref-format` accepts
  for `refs/heads/<name>` (no space, `~ ^ : ? * [ \`, control characters, `..`,
  `@{`, a leading `.` or `.lock` ending on any part, no empty part, no trailing
  `/` or `.`), and also never a leading `-` (it would be read as an option),
  `HEAD`, `@`, or a full refname (`refs/…`). Anything else is
  `INVALID_BRANCH_NAME` with a hint, before any process starts. The destination is
  always `refs/heads/<as>`. (The first draft reused clade's own grammar, which
  refused ordinary outside names such as `v1.2` or `Main`; the check is now
  `validate.RemoteBranchName`.)

### Allowed remotes and credentials

The store's hardened git environment (01 §9) normally blocks credentials and
prompts. `push` relaxes only what a push needs:

- URL forms: `https://…`, `ssh://…`, and scp-style `user@host:path`.
  Anything else (`file://`, local paths, `http://`, `git://`, `ext::`, `fd::`,
  other helpers) is `INVALID_ARGUMENT`, as is a URL starting with `-` or with
  a space, control character or backslash, before any process starts. git is
  run with `protocol.allow=never`, `protocol.https.allow=always`,
  `protocol.ssh.allow=always`. A user or password in the URL is dropped before
  git runs, with a note: the token below is the only way to give credentials.
  The URL shown is `https://host/path` for https, and for ssh the user without
  any password (`git@` stays for scp-style).
- **SSH:** the caller's `SSH_AUTH_SOCK` and `GIT_SSH_COMMAND` are passed
  through. When
  `GIT_SSH_COMMAND` is unset, `ssh -o BatchMode=yes` is used so ssh can't
  stop to ask. (The first draft didn't say; without it a host-key question
  would wait for a terminal.)
- **Proxy and certificates:** the proxy variables that `clade clone` passes on,
  and `GIT_SSL_CAINFO`, `GIT_SSL_CAPATH`, `SSL_CERT_FILE` and `SSL_CERT_DIR`,
  are passed through; a proxy's password is redacted like the token.
  `GIT_SSL_NO_VERIFY` and everything else of the caller's environment are not.
  `CLADE_CA_FILE` is for `clade serve`: as git's `CAINFO` it would replace the
  system's authorities, and break a push to a public host for someone who set
  it for their own server. (The first version passed no proxy or certificate
  settings, so a push could not work behind a proxy.)
- **HTTPS:** a token in `CLADE_REMOTE_TOKEN` is sent as an
  `http.extraHeader` (`Authorization: Basic base64("x-access-token:" + token)`),
  set through `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n` so it
  never shows on a command line. It is never printed or logged: git's stderr
  has the token and its base64 form removed, **before** it is cut to 2 KiB
  (cutting first could leave half a token). The header is sent on https
  remotes only. `http.followRedirects=false` is set so a redirect can't carry
  it to another host (the first draft didn't say).
- No credential helpers, no `~/.gitconfig`, no terminal prompts
  (`GIT_TERMINAL_PROMPT=0`). A remote that asks for credentials fails with
  `REMOTE_AUTH_FAILED`.
- `--timeout` (default 2 min, positive) bounds the whole push, `ls-remote` and
  `push` together, and kills the git process group when it expires
  (`REMOTE_UNREACHABLE`).
- The exact environment and config of the runner are in 01 §9. It's a second
  runner beside the hardened executor, which stays as it was.

### How it runs

1. Resolve the branch head `H`.
2. `git ls-remote <url> refs/heads/<as>` → remote head `R` (or none).
3. `R == H`: already up to date. `R` exists and isn't an ancestor of `H`:
   `REMOTE_REJECTED`, found locally, **without running `git push`** (it may be
   unknown to the project, meaning not reachable from its live branch heads even
   if another project in the store holds it, so nothing of another project is
   revealed: then the remote has work the project has never seen, and the hint
   says so).
4. `git push <url> <H>:refs/heads/<as>` with `--no-verify`, and
   `--force-with-lease=refs/heads/<as>:<R>` only to make the push fail if the
   remote moved between steps 2 and 4 (it never forces past `R`). On a first
   push the lease is `refs/heads/<as>:`, "must not exist".

Output:

```text
pushed apps/sales-dash@main (c4d1e2f3a4b5) to git@github.com:acme/sales-dash.git main
new on remote: 214 commits (first push)
actor: agent:builder-7
```

A later push says `new on remote: 3 commits (since 5d0e7b19c2aa)`; an
up-to-date one prints `already up to date: <project>@<branch> (<sha>) is at
<url> <as>` and the actor.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `REMOTE_REJECTED` | | The remote branch has commits not in this branch | "The remote has commits the store doesn't. Push to a new branch with `--as <name>`, or bring those commits into the store first." |
| `REMOTE_AUTH_FAILED` | | Authentication failed or was requested | "For SSH, load a key into ssh-agent. For HTTPS, set `CLADE_REMOTE_TOKEN`." |
| `REMOTE_UNREACHABLE` | **yes** | DNS, network or timeout | "Check the URL and network, then retry." |

git's stderr is shown as detail lines for these three, cut to 2 KiB, with any
token redacted. It is read to pick the code:

- auth: `Authentication failed`, `could not read Username`/`Password`,
  `Permission denied (…)`, `terminal prompts disabled`, HTTP 401 or 403.
- rejected: `non-fast-forward`, `stale info`, `fetch first`, any `rejected`
  (including `[remote rejected]`).
- unreachable: `Could not resolve host`, `Connection refused`, `timed out`,
  HTTP 408, 429 and 5xx, and `unable to access` when nothing else is shown.
  An HTTP 404 or other 4xx is **not** unreachable (retrying won't fix a wrong
  URL); it stays `GIT_FAILED`, as does anything else git says.

Checked in that order, since a refused login also says `unable to access`.

When `R` is not reachable from the project's live branches, `REMOTE_REJECTED`
says "the remote has work the project has never seen" and names `R`, and its
JSON error has `remote_head`, `head` and `known_in_project` (false then, true
for an unmerged branch of the same project). Both rejected hints also carry the
`clade push … --as <name>` command to run.

## JSON

`project`, `branch`, `remote` (URL with any userinfo removed), `as`,
`outcome` (`up_to_date`, `pushed`), `head`, `previous_remote_head` (`null` on
a first push), `commits_sent`, `actor`. `commits_sent` is always present: it is
computed from the store's own history (`rev-list --count H ^R`, every commit
on a first push, 0 when up to date), so it never depends on what the remote
says. (The first draft allowed leaving it out; `actor` is new.)

## Notes

- Author emails are `<id>@<kind>.clade.invalid` (01 §5), so GitHub shows
  commits as unlinked authors. That's expected; mapping actors to real
  accounts is out of scope.
- The `Clade-*` trailers stay in commit messages. They're plain text and do
  no harm.
- Tags, notes and other branches are never pushed.

## Tests

- First push to an empty bare repo (served over `file://` in tests only)
  contains the template history and the fork commit. The `file://` path is not
  a flag or a variable: it is a hook (`engine.Options.RemoteTest`) that only
  Go test code can set, so the released binary can't reach it, and a test
  builds the binary to check that. (The first draft said "a test-only flag".)
- Second push sends nothing and prints `already up to date`.
- Remote with an extra commit: `REMOTE_REJECTED`, remote unchanged; also when
  the remote moves between `ls-remote` and `push`.
- `ext::sh -c …`, `file:///`, local paths and `-oProxyCommand…`:
  `INVALID_ARGUMENT`; no process started (counted).
- Token never appears in output, argv, error details or JSON (asserted on the
  built `exec.Cmd`, since `ps` can't be run in a test).

## Done when

An app can be handed to a normal git repo with its full history in one
command, safely repeatable, with no way to overwrite remote work.
