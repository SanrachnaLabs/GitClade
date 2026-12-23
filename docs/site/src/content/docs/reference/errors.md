---
title: Errors
description: Every clade error code with its exit code, whether it is retryable, when it happens and the typical hint.
---

Errors are written for agents. Every error says **what went wrong, whether retrying can help, and what to do next.**

## Format

Printed to stderr:

```text
error: <CODE>: <message>
  <detail line>              # optional, at most 50, then "  … and N more"
hint: <next step>            # one or more lines
```

A real one:

```text
error: HEAD_MOVED: project head moved for apps/sales-dash
  expected: 0000000000000000000000000000000000000000
  head: d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c
hint: clade diff apps/sales-dash --from 0000000000000000000000000000000000000000 --to d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c
hint: Retry with --expected-head d3eb0d5100a90e6fcaf4010f14e6da22e9c4205c.
```

- **Codes are stable** and part of the CLI contract. Scripts may match on them. The wording of messages and hints may change between versions.
- The message is one sentence naming the specific project, branch, path or revision.
- Hints are concrete commands wherever possible, with your own arguments filled in. With `--json`, each command hint also comes as an `argv` array. See [JSON output](/reference/json-output/).
- The exit code is **3** for retryable codes, **130** for `INTERRUPTED`, **2** for usage errors, and **1** for everything else. See [exit codes](/reference/exit-codes/).
- Raw git stderr is never printed, except under `GIT_FAILED` and the three remote codes of `clade push`, where it is shown as detail lines, cut to 2 KiB, with any token removed.
- **A merge or update that hits conflicts is not an error.** It exits 4 and prints the conflicts to stdout. With `--json`, stderr gets a `MERGE_CONFLICT` object.
- **If any write fails, every ref is unchanged**, and so are workspaces. An interrupt never leaves a write half done: it stops before anything changes, or the command finishes. If git or the disk fails in the middle of a workspace update, recover with `clade restore <project> -b <branch> --rev HEAD --discard`. If a ref update fails and clade can't read the refs back, it undoes nothing and says to run `clade verify`.

In the tables, **Retry** means exit code 3 (the same command may succeed later).

## Input

| Code | When | Typical hint |
|---|---|---|
| `INVALID_ARGUMENT` | A flag value fails validation, or a combination is not allowed. | "`-m` needs a non-empty subject line; use 1 to 16 KiB of UTF-8 with no NUL or `Clade-*` trailers." |
| `ACTOR_REQUIRED` | A write without `--actor` or `CLADE_ACTOR`. | "`export CLADE_ACTOR=agent:<your-id>`, or pass `--actor agent:<your-id>`." |
| `INVALID_PROJECT_ID` | The project path fails the grammar. | "Use 1 to 8 `/`-separated segments of lowercase letters, digits or hyphens, for example `apps/sales-dash`." |
| `INVALID_BRANCH_NAME` | The branch name fails the grammar. | "Use letters, digits, `.` `_` or `-`, with `/` to group." |
| `INVALID_PATH` | A path fails the rules, or a workspace file name contains a newline or tab. | "Use a relative path such as `src/app.tsx` with no `..` segments." |
| `INVALID_REVISION` | A revision does not match the grammar. | "Use `HEAD`, `HEAD~N`, `@<branch>`, or a SHA from `clade log <project>`." |
| `CONFIRMATION_REQUIRED` | `--confirm` missing or wrong. | "Add `--confirm apps/sales-dash` to delete it." |

## Project layout

| Code | When | Typical hint |
|---|---|---|
| `PROJECT_PATH_NOT_ALLOWED` | The path is not eligible under `.cladeprojects`. | Names the deciding rule and line, or says none matched, then lists patterns that would match or says to edit `.cladeprojects`. |
| `PROJECT_NESTED` | The path is inside, or contains, an existing project. | "`<path>` is inside the project `<project>`. Choose a path outside it." |
| `OUTER_MARKER` | An ancestor folder contains a marker file. Marker patterns are not supported in this version, so this code does not occur yet. | |
| `INVALID_PATTERN_FILE` | `.cladeprojects` is unreadable or invalid. | "Fix line `<n>` of `<root>/.cladeprojects`." |
| `INVALID_CONFIG` | [`.store/config`](/reference/storage-layout/#settings) can't be read, has an unknown key or an invalid value. | "Fix or remove `.store/config` in the store. Its keys are `limits.maxFileSize` and `trash.keepDays`." |

## Not found and conflicts

| Code | Retry | When | Typical hint |
|---|---|---|---|
| `PROJECT_NOT_FOUND` | | No `main` ref for the path. Also what a [serve](/guides/serving/) token gets for a project it can not see. | "`clade list` shows existing projects." |
| `PROJECT_EXISTS` | | `create`, `fork` or `undelete` onto an existing path. | "Choose another path, or use the existing project: `clade info <project>`." |
| `BRANCH_NOT_FOUND` | | No such branch. | "`clade branch list <project>` shows its branches." |
| `BRANCH_EXISTS` | | `branch create` on an existing name, or on `main`. | "Choose another name, or use the existing branch." |
| `BRANCH_NAME_CONFLICT` | | `agent/x` while `agent` exists, or the reverse; `Fix` while `fix` exists; a command that writes to one of two such branches made with plain git. | "A name can not be both a branch and a group of branches.", or "Names must differ in more than capitals, …" |
| `CANNOT_DELETE_MAIN` | | `branch delete` on `main`. | "To delete the whole project: `clade delete <project> --confirm <project>`." |
| `DELETION_NOT_FOUND` | | `undelete` of a path with no project deletion, or none at `--at`. | "`clade deleted` lists the deleted projects." |
| `AMBIGUOUS_DELETION` | | `undelete` without `--at` of a path deleted more than once. | Lists each deletion with its exact `--at` value. |
| `EXPORT_TARGET_EXISTS` | | `export --to` exists and is not an empty directory, or exists at all for `tar` and `tgz`. | "Choose a new path, or remove `<to>` first." |
| `CURSOR_EXPIRED` | | `changes --since` names a snapshot that was removed (unused for more than 7 days), is damaged, or never existed. | "Start again with `clade changes`", then "Catch up once with `clade list`." |
| `WORKSPACE_EXISTS` | | The main workspace folder exists without a ref. | "To track it: `clade create <project> --adopt`. Otherwise remove the folder." |
| `WORKSPACE_MISSING` | | The ref exists but the workspace folder is gone. | "Recreate it: `clade restore <project> -b <branch> --rev HEAD --discard`." |
| `REVISION_NOT_FOUND` | | The revision does not resolve, or is not reachable from this project's branches. | "`clade log <project> -b <branch>` lists commits." |
| `AMBIGUOUS_REVISION` | | An abbreviated SHA matches more than one commit. | Lists the candidates: "Use more characters of the SHA." |
| `PATH_NOT_FOUND` | | The path is not in the given commit (or, for `update --take-upstream`, nowhere). | "`clade ls <project> --rev <rev>` lists its files." |
| `NOT_A_FILE` | | `cat` on a directory. | "`clade ls <project> <dir>` lists the directory." |
| `HEAD_MOVED` | **yes** | `--expected-head` does not match, or the ref changed under a compare-and-swap. | "Someone committed first. Review: `clade diff <project> --from <expected> --to <head>`, then retry with `--expected-head <head>`." |
| `DIRTY_WORKSPACE` | | `restore`, `merge` or `update` with uncommitted changes. | Lists the files, then "keep them: `clade commit …`", "drop them: `clade restore … --discard`". |

## Merging

| Code | When | Typical hint |
|---|---|---|
| `MERGE_CONFLICT` | `merge` or `update` stopped with conflicts. **Not a failure**: exit 4, nothing printed as `error:`. | "Resolve the markers, then `clade commit …`; to abort: `clade restore … --rev HEAD --discard`." |
| `MERGE_IN_PROGRESS` | `merge`, `update`, `emancipate` or `rejoin` on a branch with an unfinished merge or update. Also `commit`, if the merge was killed before its files were all in the workspace: abort it and merge again. | "Resolve the conflicts and `clade commit`, or abort." For an update: "an update from `<upstream>` is in progress since `<time>`, started by `<actor>`." |
| `UNRESOLVED_CONFLICTS` | `commit` while conflicted files still contain markers. | Lists the files: "Remove the `<<<<<<<`/`=======`/`>>>>>>>` markers, then commit again." |
| `IGNORED_FILES_IN_THE_WAY` | `merge`, `update` or `restore` would write a file over an ignored local file. | Lists up to 20 files: "These files are ignored, so clade never saves or replaces them. Move or delete them, then run the command again." |

## Families

| Code | Retry | When | Typical hint |
|---|---|---|---|
| `NO_UPSTREAM` | | `update`, `emancipate` or `rejoin` of a project that is not a fork. | "`<project>` wasn't forked from anything, so it has nothing to update from. To merge a branch, use `clade merge`." |
| `EMANCIPATED` | | `update` of a project that stopped following its parent. | "`<project>` stopped following `<parent>` on `<date>`: "`<reason>`". To follow it again: `clade rejoin <project>`." |
| `INVALID_OWN_FILE` | | `.clade-own` does not parse (found by `update`, a rollout, or a pushed merge). | "Fix line `<n>` of `<project>/.clade-own`, commit it, then run the update again." |
| `ROLLOUT_INCOMPLETE` | **yes**, if every skip was `LOCKED` (exit 3, else 1) | Some projects of an `update --all-forks-of` were skipped. | "Fix the skipped projects (listed above), then run the same command again; finished projects are left alone." and the `forks --missing` command. |

Problems with the template itself (`PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND`) and with flags (`INVALID_ARGUMENT`) stop a rollout before anything changes. Conflicts are exit 4, never `ROLLOUT_INCOMPLETE`. A skip's reason is the error code of that project.

## Workspace content

The detail lines list the offending paths.

| Code | When | Typical hint |
|---|---|---|
| `NESTED_REPOSITORY` | A folder in the workspace contains a `.git`. | "Delete `<path>/.git`. Projects can't contain git repositories." |
| `SYMLINK_NOT_ALLOWED` | A symlink in the workspace. | "Replace symlinks with regular files, or add them to `.gitignore`." |
| `FILE_TOO_LARGE` | A file over `limits.maxFileSize` (100 MiB unless [`.store/config`](/reference/storage-layout/#settings) says otherwise). | "Add large or generated files to `.gitignore`, or raise `limits.maxFileSize` in the store's `.store/config`." |

## Git-native view: `clade clone` and the `clade::` remote

`clone` uses `CLONE_TARGET_EXISTS` and `CLONE_TARGET_NOT_ALLOWED`, plus `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND` and `GIT_FAILED` (no `git-remote-clade`). A push through git reports each ref as `error <ref> <CODE>: <message>`, which git prints as `! [remote rejected] … (<CODE>: <message>)`. The full text, with detail lines and hints, is on the helper's stderr. Pushes also give `HEAD_MOVED`, `CANNOT_DELETE_MAIN`, `INVALID_BRANCH_NAME`, `DIRTY_WORKSPACE`, `MERGE_IN_PROGRESS`, `IGNORED_FILES_IN_THE_WAY`, `INVALID_ARGUMENT`, `INVALID_PATH`, `NESTED_REPOSITORY`, `SYMLINK_NOT_ALLOWED`, `FILE_TOO_LARGE`, `INVALID_OWN_FILE`, `ACTOR_REQUIRED` and `LOCKED` as above, and:

| Code | When | Typical hint |
|---|---|---|
| `CLONE_TARGET_EXISTS` | `<dir>` exists and is not an empty folder, or a name the clone needs was taken in it during the clone. | "Choose a new folder." |
| `CLONE_TARGET_NOT_ALLOWED` | `<dir>` is the store root or inside it. | "Clone outside `<root>`, for example `~/work/<name>`." |
| `NON_FAST_FORWARD` | The push is not a fast-forward, even with `+` or `--force`. | "Run `git pull --no-rebase`, then push again. clade never rewrites history." |
| `UPSTREAM_READ_ONLY` | Any push to `upstream`. | "`upstream` is the template and is read-only here. Change it in its own project." |
| `REF_NOT_ALLOWED` | A tag, note or any ref outside `refs/heads/`. | "Only branches can be pushed." |
| `CROSS_PROJECT_HISTORY` | A new commit is another project's, or a merge makes the upstream its base, or (through a server) a pack lacks objects it needs. | "This commit builds on history from another project. Recreate the change on top of `origin/<branch>`." |
| `INVALID_AUTHOR` | A new commit's author name is empty. | "`git config user.name '<your name>'`, then `git commit --amend --reset-author`." |
| `TRAILER_NOT_ALLOWED` | A `Clade-*` line in a pushed message. | "Remove the `Clade-…` lines from the commit message: `git commit --amend`." |
| `IGNORED_FILE_PUSHED` | A new commit adds or changes a file the store ignores. | Lists commits and paths, then the local fix commands. |
| `OWNED_PATH_CHANGED` | A pushed merge from the upstream changed owned paths. | "Keep your own version, then amend the merge: `git checkout HEAD^1 -- <paths> && git commit --amend --no-edit`." |

`HEAD_MOVED` of a push is retryable ("Run `git pull --no-rebase`, then push again"). A pushed branch delete is `HEAD_MOVED` too when the branch moved since git listed it, and nothing is deleted. There is one error per ref: the first rule that failed. See [working with plain git](/guides/plain-git/).

## Network: `clade serve` and `clade clone clade+https://…`

A server answers with the same error object as the CLI and an HTTP status. See [serving over the network](/guides/serving/).

| Code | Retry | When | Typical hint |
|---|---|---|---|
| `UNAUTHENTICATED` | | No token, or an unknown, malformed, expired or removed one (one answer for all). | "Set `CLADE_TOKEN` to a token issued by the operator (`clade serve token add`)." |
| `READ_ONLY_TOKEN` | | A push with a read-only token. | "Ask the operator for a token that can write." |
| `PAYLOAD_TOO_LARGE` | | A push body over `--max-body`. | "Push fewer commits at a time, or ask the operator to raise `--max-body`." |
| `PAYLOAD_TOO_LARGE` | | A server's list of branches or push results is over the 64 MiB clade accepts. A list of more than 200,000 branches still fits. A pack has no such limit. | "Delete branches that are no longer needed." For a push: "The push may have been applied: `git fetch` shows the result." |
| `SERVER_BUSY` | **yes** | More requests in flight than `--max-concurrent`. | "Try again in a moment." (the helper retries by itself, 4 times) |

A project the token can not see gets `PROJECT_NOT_FOUND` with the same text as one that does not exist. A fetch of a commit that is not this project's gets `INVALID_ARGUMENT` whether or not it exists.

## Remote: `clade push`

| Code | Retry | When | Typical hint |
|---|---|---|---|
| `REMOTE_REJECTED` | | The remote branch has commits not in this branch, or the remote moved during the push. | "The remote has commits the store doesn't. Push to a new branch with `--as <name>`, or bring those commits into the store first." |
| `REMOTE_AUTH_FAILED` | | Authentication failed or was requested. | "For SSH, load a key into ssh-agent. For HTTPS, set `CLADE_REMOTE_TOKEN`." |
| `REMOTE_UNREACHABLE` | **yes** | DNS, network, HTTP 5xx, or the `--timeout`. | "Check the URL and network, then retry." |

A URL, `--as` or token that is not allowed is `INVALID_ARGUMENT` or `INVALID_BRANCH_NAME`, before any process starts. Anything else the remote says (an HTTP 404, an unknown ssh host key) is `GIT_FAILED` with git's lines shown.

## Concurrency and interruption

| Code | Retry | When | Typical hint |
|---|---|---|---|
| `LOCKED` | **yes** | A lock was not acquired within `--lock-timeout`. | "Another clade command is running on `<project>@<branch>`. Retry in a few seconds." |
| `INTERRUPTED` | **yes** (exit 130) | Interrupted by `SIGINT` or `SIGTERM`, or a `clade serve` request that ran out of `--request-timeout`. | "Interrupted before completing. Nothing was committed." |

A `git push` to a server that you interrupt says what became of each branch. If the request was not fully sent, nothing changed. If it was, clade waits up to 10 seconds for the server's answer and prints which branches moved; this can appear after your prompt is back. With no answer, it says that the push may or may not have been applied: run `git fetch` to see.

## Store and environment

| Code | When |
|---|---|
| `STORE_NOT_FOUND` | The root is not a store (no `.store/clade.json`), or no root is set. |
| `STORE_EXISTS` | `init` on a non-empty directory. |
| `UNSUPPORTED_FORMAT` | `clade.json` has an unknown format version, or the store's git repository is not SHA-1. |
| `GIT_UNSUPPORTED` | git is missing or older than 2.45. |
| `GIT_FAILED` | git exited with an unexpected error. The detail lines show git's stderr. |
| `STORE_UNHEALTHY` | `verify` found at least one error-severity issue. The issues are on stdout. |
| `INTERNAL` | An invariant was broken. This is a bug and should be reported. |
