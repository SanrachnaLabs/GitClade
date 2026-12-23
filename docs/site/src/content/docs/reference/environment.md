---
title: Environment variables
description: Every environment variable clade reads, which command uses it, and how it relates to the matching flag.
---

A flag always takes precedence over its environment variable.

## Used by every command

| Variable | Flag | Meaning |
|---|---|---|
| `CLADE_ROOT` | `--root <dir>` | The store root. |
| `CLADE_ACTOR` | `--actor <kind>:<id>` | Who is writing (`user:sahil`, `agent:builder-7`, `system:nightly`). Required by write commands and `push`. Also supplies `user.name` for `clade clone`, and is the pusher of a push made with git through the `clade::` remote (else the clone's `user.name`). |
| `CLADE_SESSION` | `--session <id>` | Optional session ID recorded in commits and used by pushes through git. |
| `CLADE_LOCK_TIMEOUT` | `--lock-timeout <dur>` | How long to wait for a lock before `LOCKED`. Default `30s`. Also applies to pushes through the `clade::` remote and to each project of a rollout. |
| `CLADE_AUTO_MAINTAIN` | none | Set to `0` to disable the automatic repack after successful writes (default: on, above about 6700 estimated loose objects, or more than 50 packs after a push). |

## `clade push` (to an outside repository)

| Variable | Meaning |
|---|---|
| `CLADE_REMOTE_TOKEN` | Token for `https://` remotes. Sent as an `Authorization: Basic` header (`x-access-token:<token>`) through git's config environment, so it never appears on a command line, and it is removed from everything shown. A token with a line break or NUL is `INVALID_ARGUMENT`. Not sent to ssh remotes. |
| `SSH_AUTH_SOCK` | Passed through to ssh, so ssh-agent keys work. |
| `GIT_SSH_COMMAND` | Passed through. Without it, `ssh -o BatchMode=yes` is used, so ssh never asks anything. |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` | The proxy to use, also in lowercase. A password in a proxy URL is removed from everything shown. |
| `GIT_SSL_CAINFO`, `GIT_SSL_CAPATH`, `SSL_CERT_FILE`, `SSL_CERT_DIR` | Certificate authorities for `https://` remotes, such as a private one. Which of them git reads depends on how your git was built; `GIT_SSL_CAINFO` is git's own. |

No other part of your environment reaches git in a push: no other `GIT_*` and no credential helpers. `GIT_SSL_NO_VERIFY` is never passed on, so certificates are always checked. `CLADE_CA_FILE` is not used here; it is for `clade serve`.

## Clients of `clade serve`

| Variable | Meaning |
|---|---|
| `CLADE_TOKEN` | The bearer token for `clade clone clade+https://…` and for every `git fetch` or `git push` in such a clone. Never written to the clone, never printed, never logged. Without it a command is `UNAUTHENTICATED`. |
| `CLADE_CA_FILE` | A PEM file of the **only** certificate authorities to trust. It replaces the system roots, so a private CA is exact. There is no option to skip verification. |

git passes both on to the helper. They have no flags.

## `install.sh`

| Variable | Meaning |
|---|---|
| `CLADE_VERSION` | Release tag to install (default: latest). |
| `CLADE_INSTALL_DIR` | Install folder (default: `/usr/local/bin` if writable, else `~/.local/bin`). |

## What clade sets for git

For every git command it runs, clade replaces the environment so your personal config can not change behaviour:

```text
GIT_DIR=<root>/.store/repo.git
GIT_CONFIG_NOSYSTEM=1
GIT_CONFIG_GLOBAL=/dev/null
GIT_ATTR_NOSYSTEM=1
GIT_TERMINAL_PROMPT=0
LC_ALL=C
HOME=<root>/.store/tmp
```

See [history and safety](/concepts/history-and-safety/). The test suite also reads a few variables of its own (for example for golden files and lock helpers). They are not part of the interface.
