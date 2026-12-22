# GitClade

**One repository. Independent histories. Shared storage.**

GitClade is a command-line tool, `clade`, for versioning many small, similar
apps inside a **single Git repository**. Each app keeps its own history and
its own folder, and all apps share one storage.

It's built for app workbenches where people and AI agents create lots of
small apps (internal tools, dashboards, prototypes, generated mini-apps),
either from scratch or by forking a template.

> **Status: early version.** The commands below work and are tested against
> real Git. Expect changes before 1.0.

## Why

If you have hundreds of small apps, the usual options both hurt:

- **One repo per app:** the same boilerplate and config files are stored
  hundreds of times, there are hundreds of repos to back up and manage, and
  nothing ties an app back to the app it was copied from.
- **One shared repo with one branch:** every save goes through the same
  branch and working tree, so commits to different apps queue up behind each
  other, and every app's history is mixed into one log.

GitClade keeps one repo but gives every app its own branch:

- **Parallel commits.** Apps never share a branch, a working folder or a
  staging area, so saving one app never waits for another.
- **Shared storage.** Git stores identical files once and compresses similar
  files against each other. In our tests, 100 apps forked from 16 Vite
  templates took 5.7 MB as files and 0.26 MB in the store (see
  [Measured results](#measured-results)).
- **Separate histories.** `clade log` on an app shows that app's commits, plus
  the template history it was forked from, and never another app's work.
- **Plain folders.** Every app is an ordinary folder. Editors, build tools, dev
  servers and agents work on it directly, and `clade` records versions when
  asked.

## How it works

```text
/srv/clade/
├── .cladeprojects          ← which folders count as apps
├── apps/sales-dash/        ← an app: plain files, no .git folder
├── apps/hr-portal/         ← another app
├── templates/react/        ← optional: a template is just an app you can fork from
└── .store/
    └── repo.git            ← one bare git repo holding every app's history
                               refs/heads/projects/apps/sales-dash/...  A1─A2─A3
                               refs/heads/projects/apps/hr-portal/...   B1─B2
                               one shared object store (deduplicated, compressed)
```

- **Each app has its own branch** inside one bare git repo. That branch
  contains only that app's files.
- **Each app has its own folder and its own git index**, so git never has to
  switch branches or check anything out. `clade` points git at the right
  folder for each command.
- **A commit snapshots the whole folder.** Each app's `.gitignore` decides
  what to leave out, such as `node_modules/` or `dist/`. The store itself
  leaves out only `.env` and `.env.*` files (not `.env.example`), in
  `.store/ignore`: history is never rewritten, so a committed secret can't be
  taken back. An app's `.gitignore` **can't bring back** what the store
  ignores: `.gitignore` files travel with merges and forks, so a `!.env` line
  arriving from someone else's branch must not expose your local secrets.
  To version something the store ignores, edit `.store/ignore`.
- **Updates can't overwrite each other.** Every branch update is checked
  against the value it is replacing, so two writers can never silently
  overwrite each other's work.
- **Storage stays compact by itself.** Once enough new objects pile up, a
  write command repacks the store after it finishes (`clade maintain` does the
  same on demand).
- **It's ordinary git underneath.** No custom format. If `clade` disappeared,
  the repo would still be a normal git repository.

## Install

On Linux or macOS (amd64 or arm64):

```bash
curl -fsSL https://github.com/SanrachnaLabs/GitClade/releases/latest/download/install.sh | sh
```

The script downloads the right build from the
[latest release](https://github.com/SanrachnaLabs/GitClade/releases/latest),
checks its SHA-256 checksum, and installs `clade` into `/usr/local/bin` if
that's writable, otherwise `~/.local/bin`, with a `git-remote-clade` link next
to it (git uses it for `clade clone`, below). If you copy `clade` by hand, link
it as well: `ln -s clade git-remote-clade`. It never runs `sudo` itself. Set
`CLADE_VERSION=v0.1.0` to pin a version, or `CLADE_INSTALL_DIR=<dir>` to pick
the folder:

```bash
curl -fsSL https://github.com/SanrachnaLabs/GitClade/releases/latest/download/install.sh | CLADE_VERSION=v0.1.0 CLADE_INSTALL_DIR="$HOME/bin" sh
```

Or download an archive from the releases page yourself, or use Go:

```bash
go install github.com/SanrachnaLabs/GitClade/cmd/clade@latest
```

Or build from source (Go 1.21+):

```bash
git clone https://github.com/SanrachnaLabs/GitClade
cd GitClade
go build -o clade ./cmd/clade
```

`clade` needs Git 2.45+ at run time and nothing else. Check what you have with
`clade version`. On Windows, use WSL2.

Each release has signed build provenance. To check a download came from this
repository's release workflow:

```bash
gh attestation verify clade_linux_amd64.tar.gz --repo SanrachnaLabs/GitClade
```

## Example

```bash
export CLADE_ROOT=/srv/clade CLADE_ACTOR=agent:builder-7

clade init --pattern 'apps/*/' --pattern 'templates/*/'   # create a store
clade create apps/sales-dash                   # new, empty app
#   or: clade fork templates/react apps/sales-dash   (start from a template)
# ... edit files in apps/sales-dash with any tool ...
clade status apps/sales-dash                   # what changed?
clade diff apps/sales-dash --patch             # review it
clade commit apps/sales-dash -m "Add revenue chart"
clade log apps/sales-dash                      # history of this app
clade restore apps/sales-dash --rev HEAD~1     # undo, as a new commit
```

Sample output:

```text
$ clade status apps/sales-dash
project: apps/sales-dash
branch: main
head: 8b84790bf4b6a4af664b8bed7f1c189bbd2b431a
state: dirty, 3 files changed (+5 -3)
  M src/App.tsx (+2 -1)
  A src/chart.tsx (+3 -0)
  D src/old.ts (+0 -2)

$ clade commit apps/sales-dash -m "Add revenue chart"
committed 9b386d0bf38be467962a990f1ee1b499ed659d95 on apps/sales-dash
previous: 8b84790bf4b6a4af664b8bed7f1c189bbd2b431a
3 files changed (+5 -3)
  M src/App.tsx (+2 -1)
  A src/chart.tsx (+3 -0)
  D src/old.ts (+0 -2)

$ clade log apps/sales-dash
9b386d0bf38b  2026-12-11T18:21:29Z  agent:builder-7  commit  Add revenue chart
8b84790bf4b6  2026-12-11T18:21:29Z  agent:builder-7  fork    Fork from templates/react@d216f15aa7b5
d216f15aa7b5  2026-12-11T18:21:28Z  agent:builder-7  commit  Add starter app
fd0861550781  2026-12-11T18:21:28Z  agent:builder-7  create  Create React template
```

## Branches: work, review, publish

`main` is what you deploy. To keep work in progress off it, create a branch.
Each branch has its own folder, so an agent can edit it while `main` stays
untouched:

```bash
clade branch create apps/sales-dash region-filter
#   workspace: /srv/clade/.store/branches/apps/sales-dash/_b/region-filter
# ... edit files in that workspace ...
clade commit apps/sales-dash -b region-filter -m "Add region filter"
clade diff apps/sales-dash -b region-filter --from @main --to HEAD --patch   # review
clade merge apps/sales-dash region-filter --expected-head <main head you reviewed>
clade branch delete apps/sales-dash region-filter --confirm region-filter
```

- **Name branches however you like.** Only `main` is reserved. Names use
  lowercase letters, digits and hyphens, and `/` to group them
  (`agent/run-12`, `sahil/new-chart`).
- **Every version command takes `-b <branch>`**: `status`, `commit`, `diff`,
  `log`, `cat`, `ls`, `restore`, `info`. `@<branch>` names another branch's
  head in any revision, for example `--from @main`.
- **Conflicts are not errors.** `merge` exits with code 4 and leaves git's
  conflict markers in the target folder, labelled with branch names.
  `status` lists the files that still have markers. Fix them and `commit`
  to finish, or `restore --rev HEAD --discard` to abort.
- **Bring a branch up to date** by merging the other way:
  `clade merge apps/sales-dash main --into region-filter`.
- `clade branch list apps/sales-dash` shows every branch with how far it is
  ahead of and behind `main`, which one is in the middle of a merge, who
  created it, and its workspace folder. Say why a branch exists with
  `branch create … --meta ticket=WB-12`; `branch list --full` shows it.

## Commands

| Command | What it does |
|---|---|
| `clade init` | Create a new store. `--pattern` sets which folders are apps (default `apps/*/`). |
| `clade create <app>` | Start a new, empty app, or start tracking an existing folder with `--adopt`. |
| `clade fork <source> <app>` | Start an app from a template or any other app. History is shared, not copied. |
| `clade list` / `clade info <app>` | List apps / show one app and its branches (and its parent and forks). |
| `clade forks <app>` | List the apps forked from this one and how far behind each is (`--behind`, `--recursive`, `--include-emancipated`, `--include-deleted`). `--missing <commit>` says who still lacks a fix; `--templates` lists every template with counts. |
| `clade status <app>` | Show uncommitted changes. |
| `clade diff <app>` | Show changes between commits, or against the working folder. |
| `clade commit <app> -m "…"` | Snapshot the app's folder. |
| `clade log <app>` | Show the app's history. |
| `clade cat <app> <file>` / `clade ls <app>` | Read a file or list files at any commit. |
| `clade export <app> --to <path>` | Write the tracked files of one commit to a folder, or to a `tar`/`tgz` archive (`--format`, `--to -` for stdout). |
| `clade clone <app> <dir>` | Make an ordinary git clone of one app, to work in with plain git (`-b`). With a `clade+https://…` address it clones from a `clade serve` instead. See "Working with plain git". |
| `clade serve --listen <addr>` | Serve the store over HTTPS to agents on other machines, with tokens that each see only some apps (`--tls-cert`, `--tls-key`, `--max-body`, `--max-concurrent`). See "Serving over the network". |
| `clade serve token add\|list\|remove` | Issue, list and remove the tokens of `clade serve`. |
| `clade ref <app>` / `clade ref --git-dir` | Print the git ref of a branch, or the store's git directory, for plain git. |
| `clade push <app> --remote <url>` | Copy an app's history to an outside git repository, fast-forward only (`-b`, `--as`, `--timeout`). Needs an actor. |
| `clade restore <app> --rev <commit>` | Go back to an earlier version, recorded as a new commit. |
| `clade delete <app> --confirm <app>` | Delete an app and all its branches. This is a soft delete, so the history is kept. |
| `clade deleted` | List deleted apps: when, by whom, and how many branches. |
| `clade undelete <app>` | Bring a deleted app back with all its branches and uncommitted work (`--at <time>` picks one deletion, `--as <app>` restores under a new name). |
| `clade branch create <app> <name>` | Start a branch with its own folder (`--from <rev>`, default `@main`; `--meta key=value` notes). |
| `clade branch list <app>` | List branches: ahead/behind `main`, creator, workspace folder (`--full` for creation details). |
| `clade branch delete <app> <name> --confirm <name>` | Soft-delete a branch; uncommitted work is kept in a tombstone commit. |
| `clade merge <app> <branch>` | Merge a branch into `main` (or `--into <branch>`): fast-forward, merge commit, or conflicts to resolve. |
| `clade update <app>` | Bring the app's upstream (template) changes into `main` or `-b <branch>`, keeping its own edits: a merge that behaves like `merge`, with `--dry-run`, `--rev`, `--take-upstream`/`--keep-own <path>`, and `--skip -m <reason>` to decline a change on the record. Paths listed in the app's `.clade-own` are never changed. `clade update --all-forks-of <template>` rolls a template commit out to every fork (see below). |
| `clade emancipate <app> -m "<reason>"` | Make the app stop following its parent, on the record: one commit, no file changes, nothing rewritten. `update` then refuses it, and `forks` hides it. Safe to repeat (`--expected-head`). Needs an actor. |
| `clade rejoin <app>` | Follow the original parent again after `emancipate`; says how many commits it is behind. Then `clade update` catches up. |
| `clade maintain` | Repack and compress the store now (`--full` for maximum compression). Also runs automatically. |
| `clade stats` | Show the store's size: apps, branches, objects, packs, workspaces and trash. Suggests when to run `maintain`. |
| `clade verify` | Check the store for problems (missing or orphan workspaces, stale merge states or locks, broken index caches, folders that look like apps). Exits 1 on any error, so a nightly job can alert on it; `--full` also runs `git fsck`. |
| `clade changes` | Print which apps changed since a cursor, so a service can poll for new work (`--since`, `--project`, `--all-branches`, `--limit`, `--wait`). |
| `clade version` | Show the installed version (also `clade --version`). |

`clade help <command>` (or `--help`) shows every flag with examples. Add
`--json` to any command for machine-readable output.

## Getting apps out

`clade export` writes exactly the files of one commit, so a build or deploy
never sees uncommitted work, ignored files or clade's own folders:

```bash
clade export apps/sales-dash --to /deploy/sales-dash            # a folder (new or empty)
clade export apps/sales-dash --rev HEAD~2 --to /tmp/old-version
clade export apps/sales-dash --format tgz --to sales-dash.tgz   # an archive
clade export apps/sales-dash --format tar --to - | tar -x -C out
```

It prints which commit it exported, so a deploy can record it, and it never
overwrites an existing path (`EXPORT_TARGET_EXISTS`). Export outside the
store root: a path inside it is refused. A folder export appears
all at once, never half-written. A killed export can leave `<to>.clade-tmp-*`
behind; clade never deletes it, and you can remove it yourself. It takes no
lock, so it is safe while agents commit.

For plain git, `clade ref` prints the stable ref of a branch and
`clade ref --git-dir` the path of the store's repository. Reading with plain
git is fine; writing to the store with plain git is not supported.

```bash
git --git-dir="$(clade ref --git-dir)" archive "$(clade ref apps/sales-dash)" | tar -x -C out
git fetch "$(clade ref --git-dir)" "$(clade ref apps/sales-dash):refs/heads/main"
```

Note that `git archive` applies `.gitattributes` (`export-ignore`); `clade export`
does not, so its output always equals the commit.

## Moving an app out

When a team takes an app over, `clade push` copies it, with its full history,
to an ordinary git repository:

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

The new repo has the app's files at its root and all of its history,
including the template it was forked from. It is a one-way copy, and it is
never forced: if the remote branch has commits the store doesn't (or the
remote moves while pushing), you get `REMOTE_REJECTED` and nothing changes
there; push to a new branch with `--as`, which takes any ordinary git
branch name such as `release/v1.2` or `Main`. Running it again is safe: `already up
to date`, or only the newer commits. Uncommitted work, tags and other branches
are not pushed, the store is not changed, and no lock is taken. Because it
writes to the outside world, it needs an actor, and the output names it.

Only `https://`, `ssh://` and `user@host:path` URLs are accepted; anything
else (a local path, `file://`, `ext::…`) is refused before git starts. git
runs with no credential helpers, no `~/.gitconfig`, no prompts and none of
your environment except `SSH_AUTH_SOCK` and `GIT_SSH_COMMAND` (SSH) or
`CLADE_REMOTE_TOKEN` (HTTPS, sent as a header that never shows on a command
line and is removed from git's messages). A remote that wants other
credentials fails with `REMOTE_AUTH_FAILED`; a network failure or `--timeout`
(default 2 minutes) with `REMOTE_UNREACHABLE`, which exits 3 so it can be
retried. The commits keep their `<id>@<kind>.clade.invalid` author emails, so
GitHub shows them as unlinked authors.

## Working with plain git

Agents know git well. `clade clone` gives one app to plain git:

```bash
clade clone apps/sales-dash ~/work/sales-dash
cd ~/work/sales-dash
git branch -a        # main, remotes/origin/*, and remotes/upstream/main for a fork
git checkout -b fix && …edit… && git commit -am "Fix chart" && git push -u origin fix
git fetch upstream && git merge upstream/main && git push      # take the template's fixes
```

The clone copies no objects: it reads the store's directly (git alternates), so
it is instant and takes no space. `origin` is the app, with its plain branch
names; no other app is visible. `upstream` is the branch the app was forked
from, read-only; it is missing for an app that isn't a fork or has
emancipated. `clade clone` sets `user.name` to your actor (`--actor` or
`CLADE_ACTOR`), so commits made there already have a valid author; with no
actor, run `git config user.name agent:<your-id>` yourself.

A `git push` is applied by clade, with every rule of `clade commit`:

- Branches only: `git push origin <branch>` updates or creates one,
  `git push origin :<branch>` deletes it (a soft delete, like `branch delete`),
  and `main` can't be deleted. Tags and other refs are refused.
- No forced pushes. A push that isn't a fast-forward is refused; run
  `git pull --no-rebase`, then push again.
- **Every new commit is checked**, not just the last: its author must be an
  actor (`agent:builder-7`), its message can't hold `Clade-…` lines, it can't
  add files the store ignores (`.env` by default), symlinks, nested
  repositories or files over 10 MiB, and it can't build on another app's
  history. A merge of the upstream that changes a path the app owns
  (`.clade-own`) is refused. A secret that was committed and deleted again is
  still in history, so it is refused too; the error lists the commits and
  paths, and the commands that fix them locally, such as
  `git rm --cached .env && git commit --amend`.
- It never overwrites work: if someone has
  uncommitted changes in that branch's folder, the push fails with
  `DIRTY_WORKSPACE` and touches nothing; if the branch moved, it fails with
  `HEAD_MOVED`, and `git pull --no-rebase` then push works.
- Who pushed comes from `CLADE_ACTOR`, else `user.name`. `clade log` shows
  pushed commits with op `commit` and their author, and `(pushed by …)` when
  someone else pushed them; `clade changes` shows the move as op `push`.

This is a convenience and a guardrail, not a security boundary: anyone who can
read the store's files can read every app in it. Real isolation between agents
needs a server: see "Serving over the network". `git gc` in a clone and
`clade maintain` in the store are both safe.

## Serving over the network

An agent in a container or on another machine can't read the store's disk.
`clade serve` lets it clone and push through plain git, and sees only the apps
its token allows. It does not need the store, only the `clade` binary, which
`clone` also uses as git's remote helper.

On the machine with the store:

```bash
clade --root /srv/clade serve token add builder-7 --actor agent:builder-7 \
      --project 'apps/sales-*' --project apps/hr-portal --expires 90d
# prints the token once: only its hash is stored, in .store/serve/tokens.json
clade --root /srv/clade serve --listen 0.0.0.0:8417 --tls-cert cert.pem --tls-key key.pem
```

On the agent's machine:

```bash
export CLADE_TOKEN=clade_…            # the token; it is never written to the clone
clade clone clade+https://clade.internal:8417/apps/sales-dash ~/work/sales-dash
cd ~/work/sales-dash && git checkout -b fix && …edit… && git commit -am "Fix chart" && git push -u origin fix
```

- **What the token sees.** `--project` patterns use `.gitignore` syntax. An app
  the token doesn't select doesn't exist for it: the answer is `PROJECT_NOT_FOUND`,
  the same as for an app that was never created. A fork's template is readable
  with the fork. `--read-only` tokens can clone and fetch, not push. Removing a
  token (`serve token remove`) works on the next request.
- **Who pushed.** The actor comes from the token, never from the client: the
  reflog, `clade log` and `clade changes` name it as the pusher. Commit authors
  must still be valid actors, as for a local clone.
- **Every push passes the same checks as a local one** (author, trailers, ignored
  files, symlinks, owned paths, no forced pushes), with the same codes. On top, a
  push can only carry its own app's objects: the server unpacks it into a private
  folder, refuses it (`CROSS_PROJECT_HISTORY`) if it points at an object of
  another app that it doesn't carry itself (with the same answer for an object
  that exists nowhere, so a push can't be used to probe the store), and only then moves the objects into
  the store. A refused push leaves nothing behind. Fetches can't be made to
  read another app's objects either.
- **Transport.** TLS is required unless `--listen` is a loopback address
  (`127.0.0.1`, `::1`, `localhost`); behind a TLS proxy, listen on loopback.
  Certificates are always checked: against the system's, or, for a private CA,
  against the PEM file named by `CLADE_CA_FILE`. There is no way to skip the check.
  `clade+http://` works only for a loopback server.
- **Limits.** Any number of branches in one clone or push. Pushes up to
  `--max-body` (512 MiB), 32 requests at a time (`--max-concurrent`; the next gets
  the retryable `SERVER_BUSY`, which the helper retries itself), 1 hour a request,
  the whole transfer included (`--request-timeout`). `SIGTERM` lets running
  requests finish (up to 30 s) and exits. Automatic maintenance runs after a push
  is answered, in the background.
- **Logs.** One JSON line per request on stderr (time, token id, actor, app,
  operation, status, duration). Tokens are never logged.

A clone made this way holds its own objects, so the first clone downloads the app's
whole history, including its template's. Plain `git clone https://…` without the
`clade` binary is not supported yet, and the `clade` CLI itself doesn't talk to a
server: `forks`, `update` and the like run where the store is.

## Knowing when something changed

A deploy service needs to know when an app's `main` moves. `clade changes`
answers "what changed since I last asked?" without hooks:

```bash
CURSOR=$(clade changes | sed 's/^cursor: //')          # the starting point
clade changes --since "$CURSOR" --project 'apps/*' --wait 30s
```

```text
2026-12-11T09:14:52Z  apps/sales-dash  main  5d0e7b19c2aa..c4d1e2f3a4b5  commit  agent:builder-7
2026-12-11T09:15:03Z  apps/hr-portal   main  a81c03f2e9d1..0c9d2e4f1a7b  merge   user:sahil
cursor: 8f2c0d1e9a7b4c3d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5
```

It prints one line per changed `main` (add `--all-branches` for the rest),
oldest first, who did it and what the operation was, then the cursor to use
next time. `--wait` holds the call open (up to 5 minutes) until something
changes, so a service can long-poll. Every change is read from the store's
refs, so none can be missed, even if a command was killed halfway. A poll with
nothing new returns the same cursor and writes nothing, and is fast even with
10,000 branches. Each `--json` line has the old and new commit, and every
update in between. `--limit` (default 1000) cuts a long list; the cursor then
stops before the cut changes, so the next call continues with them and none is
skipped. A poller can follow the cursor through any backlog.

For a deploy service: poll, and for each line `clade export` the new commit
(its `new` value) to a fresh folder. Keep the last cursor you handled.
`CURSOR_EXPIRED` means the cursor's snapshot is unavailable. Maintenance
removes snapshots unused for 7 days and evicts the least recently used
snapshots when they exceed 256 MiB. Start again with `clade changes` and
use `clade list` once to catch up. A line with op
`external` means something other than `clade` moved the branch.

## Families of apps

A fork remembers where it came from. `clade info apps/sales-dash` shows its
`parent:` and `upstream:`, and on the template it shows `forks: 5`.
`clade forks` answers the questions that follow:

```bash
clade forks templates/react                 # who was forked from this, and how far behind each is
clade forks templates/react --behind        # only the ones that are behind
clade forks templates/react --missing e5f6a7b8c9d0   # who still lacks this fix?
clade forks --templates                     # every template, with counts
```

```text
PROJECT           FORKED AT     BEHIND  STATE         UPDATED
apps/churn-board  40048017df57  0       follows       2026-12-10T16:02:11Z
apps/old-crm      ae850d2742c2  2       follows       2026-12-10T16:02:11Z
2 forks: 1 up to date, 1 behind
```

`--missing` is a sign-off list: each fork is `has it`, or `not updated`, or
has declined it on the record (`skipped`, with who and why), or has left the
family (`emancipated`). Everything is read from the apps' own history, so it
can't drift from what happened; the small cache under `.store/lineage` only
saves time, and is rebuilt if it is missing or wrong.

### Taking a template's changes

```bash
clade update apps/hr-portal                       # merge the template's head into main
clade update apps/hr-portal --dry-run             # what would happen; exit 4 if it would conflict
clade update apps/hr-portal --take-upstream package-lock.json   # take the template's lockfile; also settles it in an update in progress
clade update apps/hr-portal --skip -m "uses webpack, not Vite"  # decline it, on the record
```

`update` is `merge` with the template's committed head as the source, so it
has the same safety rules (clean workspace, `--expected-head`, a lock) and the
same conflict handling: markers in the workspace, exit code 4, `clade commit`
to finish, `clade restore --rev HEAD --discard` to abort. A conflict also lists
the template's commits that were not in the app yet, so an agent can see why
the template changed. Paths named in the app's own `.clade-own` file (gitignore
syntax; `!path` takes a path back) keep the app's version and never conflict.
`--skip` writes a commit that says the change was seen and declined; `forks
--missing` then shows the app as `skipped` with the reason. An app made with
`create` has no upstream (`NO_UPSTREAM`).

### Rolling a fix out to every fork

```bash
clade update --all-forks-of templates/react --dry-run     # who would update, conflict or be skipped
clade update --all-forks-of templates/react               # bring the template's head into every fork
clade update --all-forks-of templates/react --conflicts-to-branch react-fix   # conflicts go on a branch of each app
```

The template commit is resolved once and printed, and every app gets exactly
that commit, even if the template moves while the rollout runs. Each app is
updated like `clade update` would, a few at a time (`--jobs`), taking only its
own lock, so one app's trouble never stops the rest. Conflicts are found before
anything is written: by default a conflicting app is left exactly as it was
(`--conflicts-to-branch <name>` makes the update on a new branch of that app
instead, `--leave-conflicts` leaves markers in `main`). Apps with uncommitted
work, a merge in progress, a held lock and the like are skipped and listed.
The report has one line per app and a summary; the exit code is 1
(`ROLLOUT_INCOMPLETE`) if something was skipped, 3 if only because of locks,
4 if apps conflicted, else 0. Run the same command again to retry what is left.
`clade forks templates/react --missing <commit>` then shows who still lacks the
fix and why, from the record each rollout leaves in `.store/rollouts/`.

### Owning files, and leaving the family

Some apps change so much that template updates only get in the way. There are
two ways to step back, and neither rewrites history.

**Own some files.** List paths in a `.clade-own` file at the app's root, in
gitignore syntax (`!path` takes a path back), and commit it. `update` keeps the
app's version of those paths (content, deletion and mode) and never conflicts
on them; `update` and `info` show them, and `status` warns when the file
doesn't parse. The file is always owned itself, so a template's `.clade-own`
never reaches its forks through updates.

**Stop following the parent.**

```bash
clade emancipate apps/tiny-tool -m "full redesign, the template no longer fits"
clade update apps/tiny-tool          # EMANCIPATED, with the command to undo it
clade rejoin apps/tiny-tool          # follow the original parent again
clade update apps/tiny-tool          # catch up on everything missed
```

`emancipate` needs a reason (`-m`) and adds one commit that changes no files,
so the workspace is untouched (it may be dirty). The fork commit and the
template's history stay in the app, and `clade log` still shows them. While
emancipated the app is hidden from `forks` (add `--include-emancipated`;
`--missing` lists it as `emancipated` with the date and reason), `update`
refuses it, and its own forks are unaffected: it is still their parent. Both
commands are safe to repeat: the second run says `already emancipated since …`
or `already follows …` and writes nothing. There is no switching to a
different parent: start a fresh fork of the new template instead.

## Choosing which folders are apps

A `.cladeprojects` file at the root lists which folders count as apps. It
uses gitignore syntax:

```gitignore
# every folder directly under apps/
apps/*/
# apps can also live inside team folders
teams/*/apps/*/
# but not this one
!apps/archive/
```

An app's name is its path, for example `apps/sales-dash` or
`teams/finance/apps/budget`. Names use lowercase letters, digits and hyphens.
Apps can't be nested inside each other.

## Built for AI agents

Agents use `clade` the same way people do, from a shell. The tool is designed
so they get it right on the first try:

- **Plain, stable text output.** No colours or progress bars, and the same
  format every time. Results go to stdout; errors, hints and notes to stderr.
- **Errors say what to run next:**

  ```text
  error: DIRTY_WORKSPACE: project apps/sales-dash has 3 uncommitted changes
    M src/App.tsx (+2 -1)
    A src/chart.tsx (+3 -0)
    D src/old.ts (+0 -2)
  hint: keep them:  clade commit apps/sales-dash -m <message>
  hint: drop them:  clade restore apps/sales-dash --rev HEAD~1 --discard
  ```

- **Exit codes that mean something:** 0 success, 1 error, 2 wrong usage,
  3 "try again" (a lock is busy, or someone else committed first),
  4 "merge or update stopped with conflicts, resolve them", 130 interrupted.
- **Safe to retry.** Committing twice doesn't create two commits. The second
  run prints `nothing to commit`.
- **Bounded output.** Long diffs, logs, listings and files are cut off with a
  note that gives the command to see the rest, instead of flooding the
  agent's context.
- **JSON for programs.** With `--json`, every command prints JSON lines
  instead: full SHAs, RFC 3339 times, numbers as numbers, the next page's
  cursor as the last line, and errors as one object whose hints carry the
  command as an argument list. Fields are only ever added within a schema
  version. See [specs/05-cli.md §7](specs/05-cli.md).
- **Every change records who made it.** The actor (`agent:builder-7`,
  `user:sahil`), an optional session ID and optional `--meta key=value` notes
  are stored in each commit.

## Safety

- **History is never rewritten.** `restore` adds a new commit; it doesn't erase
  anything.
- **Uncommitted work is never thrown away silently.** Dropping changes needs
  `--discard`, and the dropped files stay recoverable for two weeks (`restore`
  prints the command to get them back).
- **Deletes are soft.** A deleted app's history, including its uncommitted
  changes at the time, is kept, and deleting needs `--confirm <name>`.
  `clade undelete` brings it back. Its folders, ignored files included, stay
  in the store's trash for 7 days; after that, undelete rebuilds them from
  history, without ignored files such as `.env`.
- **Concurrent writers are safe.** Commands on different apps run in parallel.
  Commands on the same app take turns, and `--expected-head` stops an agent
  from building on a commit it hasn't seen.
- **Hardened git calls.** `clade` ignores your personal and system git config,
  never runs hooks, and rejects symlinks, nested git repos, files over 10 MB
  and apps with more than 20,000 files.

## Measured results

Tested on an 8-core Apple Silicon laptop (macOS, Git 2.50) with real
open-source example apps. Every app imported, every command worked, and
`git fsck --strict` passed on every store, across about 540 imported apps, 200
forks and over 1,500 commits, with no failed or lost commit.

**Storage.** "Folders" is the size of the app files themselves (dependency
folders excluded); "store" is after `clade maintain`.

| Dataset | Apps | Folders | Store |
|---|---:|---:|---:|
| [Vite](https://github.com/vitejs/vite) templates + 100 forks | 116 | 5.7 MB | **0.26 MB** |
| [Astro](https://github.com/withastro/astro) templates + 100 forks | 125 | 20.3 MB | 3.9 MB |
| [TodoMVC](https://github.com/tastejs/todomvc) | 45 | 17.0 MB | 3.5 MB |
| [vercel/examples](https://github.com/vercel/examples) | 45 | 14.5 MB | 7.7 MB |
| [next.js examples](https://github.com/vercel/next.js/tree/canary/examples) | 202 | 21.1 MB | 13.8 MB |

Apps forked from shared templates compress best. Unrelated apps (next.js,
vercel) shrink only 1.5–2×, mostly because their images and lockfiles differ.

**Speed.**

| Scenario | Result |
|---|---|
| One commit, nothing else running | 0.2–0.3 s |
| Importing an existing app (`create --adopt`) | 0.5–1.1 s per app |
| 45 agents committing to 45 different apps, 5 commits each | 225 commits in 13–19 s |
| 10 agents committing to the same app, 5 commits each | 50 commits in about 13 s; a typical commit waits 0.25–1 s, the slowest 5% wait 7–10 s |

Each commit runs 9 short git processes, so with dozens of agents at once the
limit is CPU, not locking.

To measure at agent-fleet scale (10,000 projects, 500 concurrent agents,
50,000 commits, random SIGKILLs) against independent repos, worktrees and a
monorepo, see [benchmarks/extreme](benchmarks/extreme/README.md).

## FAQ

**Why not git submodules or worktrees?**
Submodules mean one repo per app, which is the problem being avoided.
Worktrees share one repo but are tied to git's own branch checkout and
locking. GitClade uses git's lower-level commands directly, so each app needs
no checkout at all.

**Why not a regular monorepo?**
In a monorepo every app shares one history and one main branch. Here every
app has its own history and its own branch, so apps never block each other,
and an app's log never shows another app's work.

**Can I use plain git on the store?**
Yes, for reading and for backups (for example `git push --mirror`). Changes
should go through `clade`, so its safety checks apply: either its commands, or
`clade clone` and `git push`, which apply the same checks.

## Known limitations

- **Commits to one busy app can wait unevenly.** Waiting commands retry a lock
  rather than queue, so under heavy load on a single app an unlucky commit can
  wait several seconds.
- **Example env files are ignored.** The default `.env.*` rule also skips files
  like `.env.local.example`; only `.env.example` is let through. Add
  `!.env.local.example` to `.store/ignore` to keep one (an app's `.gitignore`
  can't override the store's rules).
- **Windows is not supported.** Linux and macOS are tested on every change
  (CI runs the full suite, with the race detector, on both); on Windows use
  WSL2.
- **Symlinks are refused.** A commit that would include one fails with
  `SYMLINK_NOT_ALLOWED`, so a template that contains symlinks has to be
  edited before it can be imported.
- **`main` is not protected.** Anyone with an actor name can commit to `main`
  directly; actors are self-declared, so `clade` has nothing to enforce a
  review rule with.

## Not built yet

Ideas, most of them written down in
[`specs/roadmap/50-later.md`](specs/roadmap/50-later.md). None is scheduled,
and each needs its own spec first:

- **`clade propose`:** send a fork's fix up to its template as a branch to
  review, so it can reach every sibling through a rollout.
- **Spotting shared changes:** `clade forks --common-changes`, to find the
  same edit made in many forks.
- **Re-parenting:** moving an app to a different template. For now, fork the
  new template and move the work over.
- **A remote CLI:** running `forks`, `update --all-forks-of` and the rest
  against a `clade serve` from another machine. Only `clone`, `fetch` and
  `push` work over the network today.
- **Plain `git clone https://…` without the `clade` binary.**

Dropped for now, with the specs kept in [`specs/roadmap/`](specs/roadmap/)
for reference: a protected `main` (spec 40), symlinks inside an app (41), a
commit-speed pass (42), and Linux/network-filesystem checks (43).

## Requirements

- Git 2.45 or newer
- macOS or Linux (amd64 or arm64), with the store on a local disk
- Go 1.21 or newer, only to build from source

## Docs site

The documentation website is an [Astro Starlight](https://starlight.astro.build)
site in [`docs/site/`](docs/site). It covers install, a quick start, concepts,
guides for every workflow, and a reference for every command, error code and
JSON shape. To run it locally (needs Node.js):

```bash
cd docs/site && npm install && npm run dev
```

`npm run build` makes a static site in `docs/site/dist`. Where it is hosted is
not decided yet. `python3 docs/site/scripts/check-links.py` checks links, the
sidebar and frontmatter without Node.

## License

Apache 2.0. See [LICENSE](LICENSE).
