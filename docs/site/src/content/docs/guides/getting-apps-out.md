---
title: Getting apps out
description: Deploy from a store with clade export, read it with plain git through clade ref, copy an app to GitHub with clade push, and learn when main moves with clade changes.
---

Four ways to get an app out of the store, depending on what the other side needs.

| You want | Use |
|---|---|
| Just the files at one version, for a build or deploy | `clade export` |
| A stable address so CI can read the store with plain git | `clade ref` |
| The app as its own repo on GitHub, with history | `clade push` |
| To learn when an app's `main` moved | `clade changes` |

## Just the files: `export`

`clade export` writes exactly the files of one commit, so a build or deploy never sees uncommitted work, ignored files or clade's own folders.

```bash
clade export apps/sales-dash --to /deploy/sales-dash            # a folder (new or empty)
clade export apps/sales-dash --rev HEAD~2 --to /tmp/old-version
clade export apps/sales-dash --format tgz --to sales-dash.tgz   # an archive
clade export apps/sales-dash --format tar --to - | tar -x -C out
```

```text
exported apps/sales-dash@main (7fd51b73d17142f6124d2fc670bec2568025d0f8) to /deploy/sales-dash
128 files, 1.4 MiB
```

The summary names the commit in full, so a deploy can record it.

- **Destination checks.** Directory exports require a new or empty target. Archive exports require a new target. An incompatible target gives `EXPORT_TARGET_EXISTS`.
- **Outside the store root.** A path equal to the root or inside it is `INVALID_ARGUMENT`.
- **Atomic.** A folder export appears all at once: it is written next to the target and renamed into place. An archive is linked into place the same way; on a file system without hard links (exFAT, some network shares) it is copied into a newly created file instead, so there a reader can see it grow, and a killed export can leave it partial.
- **Leftovers.** A killed export can leave `<to>.clade-tmp-*` behind, next to the target. Clade never deletes it, and you can remove it yourself once no export to that path is running. A failed or cancelled export removes its own temporary.
- Needs **no lock and no actor**, so it is safe while agents commit.
- File modes are `0644` (`0755` when executable), folders `0755`, and every time is the commit's time, so the same commit gives the same bytes.
- `--to -` writes the archive to stdout and the summary to stderr. It can not be combined with `--json`.
- Git's `export-ignore` and `export-subst` are not applied, so the output always equals the commit.
- `-b <branch>` and `--rev <rev>` pick another version.

## An address for tools: `ref`

```bash
clade ref apps/sales-dash          # refs/heads/projects/apps/sales-dash/_b/main
clade ref --git-dir                # the store's bare repository
```

Plain git can then read the store:

```bash
git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out
git fetch "$(clade ref --git-dir)" "$(clade ref apps/sales-dash):refs/heads/main"
```

The ref layout is part of the CLI contract. If it ever changes, `clade ref` keeps printing a name that works. Reading with plain git is fine. **Writing** with plain git is not supported, because that skips every check. Note that `git archive` applies `.gitattributes` (`export-ignore`), while `clade export` does not.

## Move out with history: `push`

```bash
clade push apps/sales-dash --remote git@github.com:acme/sales-dash.git            # ssh: your ssh-agent
CLADE_REMOTE_TOKEN=$TOKEN clade push apps/sales-dash --remote https://github.com/acme/sales-dash.git
clade push apps/sales-dash -b release --as main --remote … --timeout 30s
```

```text
pushed apps/sales-dash@main (c4d1e2f3a4b5) to git@github.com:acme/sales-dash.git main
new on remote: 214 commits (first push)
actor: agent:builder-7
```

The new repo has the app's files at its root and **all of its history, including the template it was forked from**. It is a one-way copy.

- **Fast-forward only, never forced.** If the remote branch has commits the store does not (or the remote moves while pushing), you get `REMOTE_REJECTED` and nothing changes there. Push to a new branch with `--as <name>`.
- **Safe to repeat.** `already up to date` (exit 0), or only the newer commits (`new on remote: 3 commits (since 5d0e7b19c2aa)`).
- Uncommitted work, tags and other branches are not pushed. **The store is not changed** and no lock is taken.
- It needs an **actor**, because it writes to the outside world, and the output names it. The commits keep their `<id>@<kind>.clade.invalid` author emails, so GitHub shows them as unlinked authors.
- `--timeout` (default 2 minutes, for the whole push) kills git and fails with `REMOTE_UNREACHABLE`.

**Allowed URLs:** `https://host/path`, `ssh://user@host/path` and `user@host:path`. Anything else (a local path, `file://`, `http://`, `git://`, `ext::…`, a leading `-`) is `INVALID_ARGUMENT` before git starts.

**Credentials.** Never from the URL. A user or password in it is dropped.

- **HTTPS:** set `CLADE_REMOTE_TOKEN`. It is sent as a header that never appears on a command line and is removed from git's messages.
- **SSH:** load a key into ssh-agent. `SSH_AUTH_SOCK` and `GIT_SSH_COMMAND` are passed through. The remote's host key must already be known to ssh.
- git runs with no credential helpers, no `~/.gitconfig` and no prompts.

**Proxies and private certificates.** git gets your `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` (in either case), and `GIT_SSL_CAINFO`, `GIT_SSL_CAPATH`, `SSL_CERT_FILE` and `SSL_CERT_DIR`. A proxy password is removed from git's messages. Certificates are always checked: `GIT_SSL_NO_VERIFY` is not passed on. Nothing else of your environment reaches git.

Failure modes:

| Code | Meaning |
|---|---|
| `REMOTE_REJECTED` | The remote branch has commits the store does not. Use `--as <name>`. |
| `REMOTE_AUTH_FAILED` | Wrong or missing credentials. |
| `REMOTE_UNREACHABLE` | Network failure or timeout. Retryable (exit 3). |

**Moving out for good:** `clade push` with history, then `clade delete` the original. The delete is soft.

## Know when something changed: `changes`

A deploy service needs to know when an app's `main` moves. `clade changes` answers "what changed since I last asked?" without hooks:

```bash
CURSOR=$(clade changes | sed 's/^cursor: //')          # the starting point
clade changes --since "$CURSOR" --project 'apps/*' --wait 30s
```

```text
2026-12-11T09:14:52Z  apps/sales-dash  main  5d0e7b19c2aa..c4d1e2f3a4b5  commit  agent:builder-7
2026-12-11T09:15:03Z  apps/hr-portal   main  a81c03f2e9d1..0c9d2e4f1a7b  merge   user:sahil
cursor: 8f2c0d1e9a7b4c3d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5
```

- **Without `--since`**, only a fresh cursor is printed: the starting point.
- **With `--since`**, one line per changed branch, oldest first, then the next cursor. A poll with nothing new returns the same cursor without creating another snapshot.
- Only `main` branches unless you add `--all-branches`. `--project <pattern>` (repeatable) filters by gitignore-style pattern.
- `-` in `old..new` means the branch did not exist (created) or no longer exists (deleted).
- The **op** is what clade recorded (`create`, `fork`, `commit`, `merge`, `restore`, `branch-create`, `delete`, `undelete`, `push`). `external` means something other than clade moved the branch. `unknown` means its log entry is missing. The change itself is never lost.
- `--wait <dur>` (at most 5 minutes) holds the call open, re-checking every second, until something changes. A service can long-poll.
- `--limit` (default 1000) cuts a long list. The cursor then stops **before** the cut changes, so the next call continues with them and none is skipped. A poller can follow the cursor through any backlog.
- Maintenance removes snapshots unused for 7 days and evicts the least recently used snapshots when their total exceeds 256 MiB. If you get `CURSOR_EXPIRED`, start again with `clade changes` and use `clade list` once to catch up.
- No actor is required. Ref reads and waiting run without locks. Snapshot writes share a lock with maintenance eviction.

### A deploy loop

```bash
CURSOR=$(clade changes | sed 's/^cursor: //')
while true; do
  OUT=$(clade changes --since "$CURSOR" --project 'apps/*' --wait 30s --json)
  # for each result line with .new != null: clade export <project> --rev <new> --to <fresh dir>
  # then save the last {"cursor": …} line and use it next time
done
```

Each `--json` line has `project`, `branch`, `old`, `new` (full SHAs) and every update in between. The last line is `{"schema":1,"cursor":"…"}`. Keep the last cursor you handled.
