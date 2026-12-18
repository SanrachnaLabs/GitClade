# 11 — Push a project to an outside repo

Status: **planned** · Size: **M** · Depends on: nothing · Milestone 1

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
  appears in the output. Nothing in the store changes.
- Takes no store lock: it reads committed objects only.

### Allowed remotes and credentials

The store's hardened git environment (01 §9) normally blocks credentials and
prompts. `push` relaxes only what a push needs:

- URL forms: `https://…`, `ssh://…`, and scp-style `user@host:path`.
  Anything else (`file://`, local paths, `ext::`, `fd::`, other helpers) is
  `INVALID_ARGUMENT`. git is run with `protocol.allow=never`,
  `protocol.https.allow=always`, `protocol.ssh.allow=always`. A URL starting
  with `-` is rejected.
- **SSH:** the caller's `SSH_AUTH_SOCK` and `GIT_SSH_COMMAND` are passed
  through. Nothing else from the caller's environment is.
- **HTTPS:** a token in `CLADE_REMOTE_TOKEN` is sent as an
  `http.extraHeader` (`Authorization: Basic base64("x-access-token:" + token)`),
  set through `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n` so it
  never shows on a command line. It is never printed or logged.
- No credential helpers, no `~/.gitconfig`, no terminal prompts
  (`GIT_TERMINAL_PROMPT=0`). A remote that asks for credentials fails with
  `REMOTE_AUTH_FAILED`.
- `--timeout` (default 2 min) kills the git process group when it expires
  (`REMOTE_UNREACHABLE`).

### How it runs

1. Resolve the branch head `H`.
2. `git ls-remote <url> refs/heads/<as>` → remote head `R` (or none).
3. `R == H`: already up to date. `R` exists and isn't an ancestor of `H`:
   `REMOTE_REJECTED` (it may be unknown locally: then the remote has work the
   store has never seen, and the hint says so).
4. `git push <url> <H>:refs/heads/<as>` with `--no-verify`, and
   `--force-with-lease=refs/heads/<as>:<R>` only to make the push fail if the
   remote moved between steps 2 and 4 (it never forces past `R`).

Output:

```text
pushed apps/sales-dash@main (c4d1e2f3a4b5) to git@github.com:acme/sales-dash.git main
new on remote: 214 commits (first push)
```

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `REMOTE_REJECTED` | | The remote branch has commits not in this branch | "The remote has commits the store doesn't. Push to a new branch with `--as <name>`, or bring those commits into the store first." |
| `REMOTE_AUTH_FAILED` | | Authentication failed or was requested | "For SSH, load a key into ssh-agent. For HTTPS, set `CLADE_REMOTE_TOKEN`." |
| `REMOTE_UNREACHABLE` | **yes** | DNS, network or timeout | "Check the URL and network, then retry." |

git's stderr is shown as detail lines for these three, cut to 2 KiB, with any
token redacted.

## JSON

`project`, `branch`, `remote` (URL with any userinfo removed), `as`,
`outcome` (`up_to_date`, `pushed`), `head`, `previous_remote_head`,
`commits_sent` (may be left out when the remote can't say).

## Notes

- Author emails are `<id>@<kind>.clade.invalid` (01 §5), so GitHub shows
  commits as unlinked authors. That's expected; mapping actors to real
  accounts is out of scope.
- The `Clade-*` trailers stay in commit messages. They're plain text and do
  no harm.
- Tags, notes and other branches are never pushed.

## Tests

- First push to an empty bare repo (served over `file://` in tests only,
  behind a test-only flag) contains the template history and the fork commit.
- Second push sends nothing and prints `already up to date`.
- Remote with an extra commit: `REMOTE_REJECTED`, remote unchanged.
- `ext::sh -c …` and `file:///` URLs: `INVALID_ARGUMENT`; no process started.
- Token never appears in output, `ps`, error details or JSON.

## Done when

An app can be handed to a normal git repo with its full history in one
command, safely repeatable, with no way to overwrite remote work.
