# 03 — Errors

Errors are written for agents. Every error tells the caller **what went
wrong, whether retrying can help, and what to do next.**

## Format

Printed to stderr (05 §2):

```text
error: <CODE>: <message>
  <detail line>              # optional, at most 50, then "  … and N more"
hint: <next step>            # one or more lines
```

- `CODE` values are stable and part of the CLI contract. Scripts may match on
  them. The wording of messages and hints may change between versions.
- The message is one sentence naming the specific project, branch, path or
  rev involved.
- Hints are concrete commands wherever possible, with the caller's own
  arguments filled in. With `--json`, the error is one JSON object and each
  command hint also comes as an argument list (`argv`) that a program can run
  without shell quoting (05 §7).
- The exit code is **3** for retryable codes (marked below) and **1** for all
  others (05 §3).
- Raw git stderr is never printed, except for `GIT_FAILED` and the three
  remote codes below (`clade push`), where it is shown as detail lines, cut to
  2 KiB, with any token removed.
- A merge or update that hits conflicts is **not** an error. It exits with
  code 4 and prints the conflicts to stdout (02, `clade merge`, `clade
  update`). With `--json`, stderr
  still gets a `MERGE_CONFLICT` object, whose hints say how to resolve or
  abort.

## Codes

### Input

| Code | When | Hint (example) |
|---|---|---|
| `INVALID_ARGUMENT` | A flag value fails validation | "`-m` needs a non-empty subject line; use 1–16 KiB of UTF-8 with no NUL or `Clade-*` trailers." |
| `ACTOR_REQUIRED` | A write without `--actor` or `CLADE_ACTOR` | "`export CLADE_ACTOR=agent:<your-id>`, or pass `--actor agent:<your-id>`." |
| `INVALID_PROJECT_ID` | Project path fails the grammar (01 §4) | "Use 1–8 `/`-separated segments of lowercase letters, digits or hyphens, for example `apps/sales-dash`." |
| `INVALID_BRANCH_NAME` | Branch fails the grammar (01 §4) | "Use letters, digits, . _ or -, with / to group, for example `release/v1.2`, `Feature_x` or `agent/run-12`." |
| `INVALID_PATH` | Path fails the rules, or a workspace file name contains a newline or tab | "Use a relative path such as `src/app.tsx` with no `..` segments." |
| `INVALID_REVISION` | Rev doesn't match the grammar | "Use `HEAD`, `HEAD~N`, `@<branch>`, or a SHA from `clade log <project>`." |
| `CONFIRMATION_REQUIRED` | `--confirm` missing or wrong | "Add `--confirm apps/sales-dash` to delete it." |

### Project layout

| Code | When | Hint |
|---|---|---|
| `PROJECT_PATH_NOT_ALLOWED` | Path isn't eligible under `.cladeprojects` | Names the deciding rule and line, or says none matched, then: "Use a path matching one of: `apps/*/`, `teams/*/apps/*/`, or edit `.cladeprojects`." If a marker rule could select this folder: "Add the marker file (for example `<path>/index.json`), then run `clade create <path> --adopt`." |
| `PROJECT_NESTED` | Path is inside, or contains, an existing project | "`<path>` is inside the project `<project>`. Choose a path outside it." |
| `OUTER_MARKER` | An ancestor folder contains a marker, so the outermost marker wins | "`<ancestor>` contains the marker `<file>`, so `<ancestor>` is the project here. Create that instead: `clade create <ancestor> --adopt`, or remove `<ancestor>/<file>`." |
| `INVALID_PATTERN_FILE` | `.cladeprojects` is unreadable or invalid | "Fix line `<n>` of `<root>/.cladeprojects`." |
| `INVALID_CONFIG` | `.store/config` can't be read, has an unknown key or an invalid value | "Fix or remove `.store/config` in the store. Its keys are `limits.maxFileSize` and `trash.keepDays`." |

### Not found and conflicts

| Code | Retry | When | Hint |
|---|---|---|---|
| `PROJECT_NOT_FOUND` | | No main ref for the path | "`clade list` shows existing projects." |
| `PROJECT_EXISTS` | | `create`, `fork` or `undelete` onto an existing path | "Choose another path, or use the existing project: `clade info <project>`." |
| `BRANCH_NOT_FOUND` | | No such branch | "`clade branch list <project>` shows its branches." |
| `BRANCH_EXISTS` | | `branch create` on an existing name, or on `main` | "Choose another name, or use the existing branch." |
| `BRANCH_NAME_CONFLICT` | | `branch create` of `agent/x` while `agent` exists, or the reverse; of `Fix` while `fix` exists; `delete` of a project where plain git made two such branches, and any command that writes to or snapshots one of the two (01 §4) | "A name can't be both a branch and a group of branches (like `agent` and `agent/x`). Choose another name.", or "Names must differ in more than capitals, …" |
| `CANNOT_DELETE_MAIN` | | `branch delete` on `main` | "To delete the whole project: `clade delete <project> --confirm <project>`." |
| `DELETION_NOT_FOUND` | | `undelete` of a path with no project deletion, or none at `--at` | "`clade deleted` lists the deleted projects." |
| `AMBIGUOUS_DELETION` | | `undelete` without `--at` of a path deleted more than once | Lists each deletion with its exact `--at` value, then: "Pick one with --at." |
| `EXPORT_TARGET_EXISTS` | | `export --to` exists and isn't an empty directory (`--format dir`), or exists at all (`tar`, `tgz`) | "Choose a new path, or remove `<to>` first." |
| `CURSOR_EXPIRED` | | `changes --since` names a snapshot that was deleted (unused for more than 7 days), is damaged, or never existed | "Start again; this prints a new cursor: `clade changes`", then "Catch up once with: `clade list`". |
| `WORKSPACE_EXISTS` | | The main workspace folder exists without a ref | "To track it: `clade create <project> --adopt`. Otherwise remove the folder." |
| `WORKSPACE_MISSING` | | Ref exists but the workspace folder is gone | "Recreate it: `clade restore <project> -b <branch> --rev HEAD --discard`." |
| `REVISION_NOT_FOUND` | | Rev doesn't resolve, or isn't reachable from this project's branches | "`clade log <project> -b <branch>` lists commits." |
| `AMBIGUOUS_REVISION` | | An abbreviated SHA matches more than one commit | Lists the candidates, then: "Use more characters of the SHA." |
| `PATH_NOT_FOUND` | | Path not in the given commit | "`clade ls <project> --rev <rev>` lists its files." |
| `NOT_A_FILE` | | `cat` on a directory | "`clade ls <project> <dir>` lists the directory." |
| `HEAD_MOVED` | **yes** | `--expected-head` doesn't match the current head | "Someone committed first. Review: `clade diff <project> --from <expected> --to <head>`, then retry with `--expected-head <head>`." |
| `DIRTY_WORKSPACE` | | `restore`, `merge` or `update` with uncommitted changes (`restore` also: a merge in progress) | Lists the files, then: "Keep them: `clade commit …`. Drop them: `clade restore … --discard`." |

### Merging

| Code | When | Hint |
|---|---|---|
| `MERGE_IN_PROGRESS` | `merge`, `update`, `emancipate` or `rejoin` of a branch with an unfinished merge or update; `commit` of one that was killed before its files were in the workspace (01 §6), where the only way on is to abort | "Resolve the conflicts and `clade commit`, or abort: `clade restore <project> -b <into> --rev HEAD --discard`." |
| `UNRESOLVED_CONFLICTS` | `commit` while conflicted files still contain markers | Lists the files, then: "Remove the `<<<<<<<`/`=======`/`>>>>>>>` markers, then commit again." |
| `IGNORED_FILES_IN_THE_WAY` | `merge`, `update` or `restore` would write a file over an ignored local file | Lists up to 20 files, then: "These files are ignored, so clade never saves or replaces them. Move or delete them, then run the command again." |

### Families (`clade update`)

| Code | Retry | When | Hint |
|---|---|---|---|
| `NO_UPSTREAM` | | `update` of a project that isn't a fork | "`<project>` wasn't forked from anything, so it has nothing to update from. To merge a branch, use `clade merge`." (`emancipate` and `rejoin` of such a project: "`<project>` wasn't forked from anything, so it has no parent to leave or rejoin.") |
| `EMANCIPATED` | | `update` of a project that stopped following its parent | "`<project>` stopped following `<parent>` on `<date>`: "<reason>". To follow it again: `clade rejoin <project>`." (date and reason from the emancipation commit; the command is a structured hint) |
| `INVALID_OWN_FILE` | | `.clade-own` doesn't parse, found by `update` | "Fix line `<n>` of `<project>/.clade-own`, commit it, then run the update again." |

### Rollouts (`clade update --all-forks-of`)

| Code | Retry | When | Hint |
|---|---|---|---|
| `ROLLOUT_INCOMPLETE` | **yes**, if every skip was `LOCKED` (exit 3; otherwise 1) | Some projects of a rollout were skipped (`DIRTY_WORKSPACE`, `MERGE_IN_PROGRESS`, `LOCKED`, `WORKSPACE_MISSING`, `IGNORED_FILES_IN_THE_WAY`, `BRANCH_EXISTS`, `INVALID_OWN_FILE`, or the code of another failure of that project). The report lists them on stdout; the error's detail lines name each project and code. | "Fix the skipped projects (listed above), then run the same command again; finished projects are left alone." and the `forks --missing` command that shows who still lacks the commit. |

The rest of a rollout's failures belong to one project and become its skip
reason. Problems with the template itself (`PROJECT_NOT_FOUND`,
`BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND`) and with the flags (`INVALID_ARGUMENT`)
stop the run before anything changes. Conflicts are exit 4 (`MERGE_CONFLICT`),
never `ROLLOUT_INCOMPLETE`; skips come first when both happen.

`emancipate` also uses `INVALID_ARGUMENT` (no `-m`, or a message with a
`Clade-*` line), `HEAD_MOVED` (`--expected-head`) and `MERGE_IN_PROGRESS`;
`rejoin` the last two and `INVALID_ARGUMENT` for a bad `-m`.
`OWNED_PATH_CHANGED` (a pushed upstream merge that changed owned paths) is a
push error: see "Push through git" below.

`update` also uses `INVALID_ARGUMENT` (`--skip` without `-m`, or a path given
to both `--take-upstream` and `--keep-own`), `PATH_NOT_FOUND` (a named path is
nowhere), `REVISION_NOT_FOUND` (`--rev` isn't on the upstream branch) and the
errors of `merge`. `MERGE_IN_PROGRESS` says "an update from `<upstream>` is in
progress since `<time>`, started by `<actor>`" when the merge is an update; it
is also what `update --rev` gives when `--rev` names another commit than the
one the update in progress brings.

### Workspace content

| Code | When | Hint |
|---|---|---|
| `NESTED_REPOSITORY` | A folder in the workspace contains a `.git` | "Delete `<path>/.git`. Projects can't contain git repositories." |
| `SYMLINK_NOT_ALLOWED` | A symlink in the workspace | "Replace symlinks with regular files, or add them to `.gitignore`." |
| `FILE_TOO_LARGE` | A file over `limits.maxFileSize` (default 100 MiB); the message states the limit | "Add large or generated files to `.gitignore`, or raise `limits.maxFileSize` in the store's `.store/config`." |

For content errors, the detail lines list the offending paths.

### Git-native view (`clade clone` and the `clade::` remote)

`clone` uses `CLONE_TARGET_EXISTS` and `CLONE_TARGET_NOT_ALLOWED`, plus
`PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND` and `GIT_FAILED` (no
`git-remote-clade`). A push through git (02, "The `clade::` remote") reports
each ref as `error <ref> <CODE>: <message>`, which git prints as
`! [remote rejected] … (<CODE>: <message>)`; the full text, with detail lines and
hints, is on the helper's stderr. Besides the codes above (`HEAD_MOVED`,
`CANNOT_DELETE_MAIN`, `INVALID_BRANCH_NAME`, `DIRTY_WORKSPACE`,
`MERGE_IN_PROGRESS`, `IGNORED_FILES_IN_THE_WAY`, `INVALID_ARGUMENT`,
`INVALID_PATH`, `NESTED_REPOSITORY`, `SYMLINK_NOT_ALLOWED`, `FILE_TOO_LARGE`,
`INVALID_OWN_FILE`, `ACTOR_REQUIRED`, `LOCKED`):

| Code | Retry | When | Hint |
|---|---|---|---|
| `CLONE_TARGET_EXISTS` | | `<dir>` exists and isn't an empty folder, or a name the clone needs was taken in it during the clone | "Choose a new folder." |
| `CLONE_TARGET_NOT_ALLOWED` | | `<dir>` is the store root or inside it (real paths) | "Clone outside `<root>`, for example `~/work/<name>`." |
| `NON_FAST_FORWARD` | | The push isn't a fast-forward, even with `+` or `--force` | "Run `git pull --no-rebase`, then push again. clade never rewrites history." |
| `UPSTREAM_READ_ONLY` | | Any push to `upstream` (a URL that isn't the clone's project) | "`upstream` is the template and is read-only here. Change it in its own project." |
| `REF_NOT_ALLOWED` | | A tag, note or any ref outside `refs/heads/` | "Only branches can be pushed." |
| `CROSS_PROJECT_HISTORY` | | A new commit is another project's | "This commit builds on history from another project. Recreate the change on top of `origin/<branch>`." |
| `INVALID_AUTHOR` | | A new commit's author name is empty | "`git config user.name '<your name>'`, then `git commit --amend --reset-author`." |
| `TRAILER_NOT_ALLOWED` | | A `Clade-*` line in a pushed message | "Remove the `Clade-…` lines from the commit message: `git commit --amend`." |
| `IGNORED_FILE_PUSHED` | | A new commit adds or changes a file the store ignores (01 §8) | Lists commits and paths, then the local fix commands (`git rm --cached … && git commit --amend --no-edit`, or `git reset --soft origin/<branch>` and one clean commit). |
| `OWNED_PATH_CHANGED` | | A pushed merge from the upstream changed owned paths (spec 23) | "Keep your own version, then amend the merge: `git checkout HEAD^1 -- <paths> && git commit --amend --no-edit`." |

`HEAD_MOVED` of a push is retryable and says "Run `git pull --no-rebase`, then
push again." Content errors of a push (`INVALID_PATH`, `NESTED_REPOSITORY`,
`SYMLINK_NOT_ALLOWED`, `FILE_TOO_LARGE`) list the commits
(and, where it helps, the paths) and give the local fix commands; at most 50 detail
lines are listed. There is one error per ref, the first rule that failed.

### Network (`clade serve` and `clade clone clade+https://…`, roadmap 31)

A server answers with the same error object as the CLI (05 §7) and an HTTP status
(02, `clade serve`); the helper and `clade clone` print it like a local error. A
push through the server reports each ref as for a local clone
(`! [remote rejected] … (<CODE>: <message>)`), with the same codes for the same
reasons, plus `CROSS_PROJECT_HISTORY` for the object rule below. A project the token
can't see is `PROJECT_NOT_FOUND` with the same text as one that doesn't exist, and a
fetch of a commit that isn't this project's is `INVALID_ARGUMENT` whether or not it exists.

| Code | Retry | When | Hint |
|---|---|---|---|
| `UNAUTHENTICATED` | | No token, or an unknown, malformed, expired or removed one: one answer for all of them | "Set `CLADE_TOKEN` to a token issued by the operator (`clade serve token add`)." |
| `READ_ONLY_TOKEN` | | A push with a `write: false` token | "Ask the operator for a token that can write." |
| `PAYLOAD_TOO_LARGE` | | A push body over `--max-body` | "Push fewer commits at a time, or ask the operator to raise `--max-body`." |
| `PAYLOAD_TOO_LARGE` | | A list or push answer over the 64 MiB the client accepts; the message has the size | For a list: delete branches that are no longer needed. For a push: it may have been applied, `git fetch` shows the result. |
| `SERVER_BUSY` | **yes** | More requests in flight than `--max-concurrent` | "Try again in a moment." (the helper retries by itself, 4 times) |

`CROSS_PROJECT_HISTORY` has a second reason through a server: a pushed pack that doesn't
carry every object the new commits need that the project doesn't already have (a
delta against, or a tree pointing at, an object only in the store). The error names one
such object, as the client wrote it, and the push leaves nothing in the store (no refused
push does, 02 "Applying a push"; only a crash or an I/O error may leave objects). An object
that another project has and one that nobody has give the identical error: the answer
never says which. The fix is a
pack that stands alone, which the helper always sends. A remote that can't be reached is
`REMOTE_UNREACHABLE` (retryable); an `http` URL to a non-loopback host, or a malformed server
URL, is `INVALID_ARGUMENT`. A push that is interrupted reports each ref as
`INTERRUPTED`, saying whether it was not changed or, when the server had the request and
did not answer in 10 s, may or may not have been pushed (04 §6).

### Remote (`clade push`)

| Code | Retry | When | Hint |
|---|---|---|---|
| `REMOTE_REJECTED` | | The remote branch has commits not in this branch, or the remote moved during the push | "The remote has commits the store doesn't. Push to a new branch with `--as <name>`, or bring those commits into the store first." When the project has never seen the remote's head (it is not reachable from any of the project's live branches, even if another project holds it): "The remote has work the project has never seen (its `<as>` is at `<sha>`). …", plus the `clade push … --as <name>` command. |
| `REMOTE_AUTH_FAILED` | | Authentication failed or was requested | "For SSH, load a key into ssh-agent. For HTTPS, set `CLADE_REMOTE_TOKEN`." |
| `REMOTE_UNREACHABLE` | **yes** | DNS, network, HTTP 5xx or the `--timeout` | "Check the URL and network, then retry." |

An invalid URL or token is `INVALID_ARGUMENT`. An invalid `-b` or `--as`
name is `INVALID_BRANCH_NAME`. Both checks happen before any process starts.

### Concurrency

| Code | Retry | When | Hint |
|---|---|---|---|
| `LOCKED` | **yes** | A lock wasn't acquired within `--lock-timeout` | "Another clade command is running on `<project>@<branch>`. Retry in a few seconds." |
| `INTERRUPTED` | **yes** (exit 130) | Interrupted by `SIGINT` or `SIGTERM` before the point of no return (04 §6; a later interrupt lets the write finish), or a `clade serve` request that ran out of `--request-timeout` | "Interrupted before completing. Nothing was committed." |

### Store and environment

| Code | When |
|---|---|
| `STORE_NOT_FOUND` | The root isn't a store (no `.store/clade.json`), or no root is set |
| `STORE_EXISTS` | `init` on a non-empty directory |
| `UNSUPPORTED_FORMAT` | `clade.json` has an unknown format version, or the store's git repository is not SHA-1 |
| `GIT_UNSUPPORTED` | git is missing or older than 2.45 |
| `GIT_FAILED` | git exited with an unexpected error. The detail lines show git's stderr. |
| `STORE_UNHEALTHY` | `verify` found at least one error-severity issue. The issues are on stdout. |
| `INTERNAL` | An invariant was broken. This is a bug and should be reported. |

## Atomicity guarantee for errors

If any write command fails, **every ref is unchanged**, and so are workspaces.
An interrupt never leaves a write half done (04 §6). Callers never have to
check whether a failed commit "half happened". Two failures are different, and
their error says so:

- git or the disk fails in the middle of a workspace update (`restore`,
  `merge`, `update`, a push). The recovery is `restore --rev HEAD --discard`.
- A ref update fails and the refs can't be read back, so it may or may not
  have happened. Nothing is undone or deleted; run `clade verify`.
