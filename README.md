# GitClade

**One repository. Independent histories. Shared storage.**

GitClade is a command-line tool, `clade`, for versioning many small, similar
apps inside a **single Git repository**. Each app keeps its own history and
its own folder, and all apps share one storage.

It's built for app workbenches where people and AI agents create lots of
small apps (internal tools, dashboards, prototypes, generated mini-apps),
either from scratch or by forking a template.

> **Status: early design, not yet implemented.** This README describes the
> planned tool. The full design is in [`specs/`](specs/).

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
  files against each other, so apps that look alike cost little extra. For
  example, 1,000 apps forked from one template cost little more than the
  template.
- **Separate histories.** `clade log` on an app shows that app's commits and
  nothing else.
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
- **A commit snapshots the whole folder.** `.gitignore` files are respected,
  and common build and dependency folders (`node_modules/`, `dist/`, `.env`)
  are ignored by default.
- **Updates can't overwrite each other.** Every branch update is checked
  against the value it is replacing, so two writers can never silently
  overwrite each other's work.
- **It's ordinary git underneath.** No custom format. If `clade` disappeared,
  the repo would still be a normal git repository.

## Example

```bash
export CLADE_ROOT=/srv/clade CLADE_ACTOR=agent:builder-7

clade init                                     # create a new store
clade create apps/sales-dash                   # new, empty app
#   or: clade fork templates/react apps/sales-dash   (start from a template)
# ... edit files in apps/sales-dash with any tool ...
clade status apps/sales-dash                   # what changed?
clade diff apps/sales-dash --patch             # review it
clade commit apps/sales-dash -m "Add revenue chart"
clade log apps/sales-dash                      # history of this app only
clade restore apps/sales-dash --rev HEAD~1     # undo, as a new commit
```

Sample output:

```text
$ clade status apps/sales-dash
project: apps/sales-dash
branch: main
head: 5d0e7b19c2aa4f6e8d0c1b3a5f7e9d2c4b6a8f0e
state: dirty, 3 files changed (+42 -7)
  M src/App.tsx (+30 -5)
  A src/chart.tsx (+12 -0)
  D src/old.ts (+0 -2)

$ clade log apps/sales-dash
5d0e7b19c2aa  2026-12-11T08:02:40Z  agent:builder-7  commit  Add revenue chart
9c41e07ab2d3  2026-12-10T10:00:00Z  user:sahil       create  Create project
```

## Commands

| Command | What it does |
|---|---|
| `clade init` | Create a new store. |
| `clade create <app>` | Start a new, empty app, or start tracking an existing folder with `--adopt`. |
| `clade fork <source> <app>` | Optionally, start an app from a template or any other app. History is shared, not copied. |
| `clade list` / `clade info <app>` | List apps / show one app. |
| `clade status <app>` | Show uncommitted changes. |
| `clade diff <app>` | Show changes between commits, or against the working folder. |
| `clade commit <app> -m "…"` | Snapshot the app's folder. |
| `clade log <app>` | Show the app's history. |
| `clade cat <app> <file>` / `clade ls <app>` | Read a file or list files at any commit. |
| `clade restore <app> --rev <commit>` | Go back to an earlier version, recorded as a new commit. |
| `clade delete <app> --confirm <app>` | Delete an app. This is a soft delete, so the history is kept. |

Every command has `--help` with examples.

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
`teams/finance/apps/budget`. Apps can't be nested inside each other.

## Built for AI agents

Agents use `clade` the same way people do, from a shell. The tool is designed
so they get it right on the first try:

- **Plain, stable text output.** No colours or progress bars, and the same
  format every time.
- **Errors say what to run next:**

  ```text
  error: DIRTY_WORKSPACE: branch main of apps/sales-dash has 3 uncommitted changes
  hint: keep them:  clade commit apps/sales-dash -m "<message>"
  hint: drop them:  clade restore apps/sales-dash --rev HEAD~1 --discard
  ```

- **Exit codes that mean something:** 0 success, 1 error, 2 wrong usage,
  3 "try again later".
- **Safe to retry.** Committing twice doesn't create two commits. The second
  run prints `nothing to commit`.
- **Bounded output.** Long diffs, logs and files are cut off with a note that
  gives the command to see the rest, instead of flooding the agent's context.
- **Every change records who made it.** The actor (`agent:builder-7`,
  `user:sahil`) and an optional session ID are stored in each commit.

## Safety

- **History is never rewritten.** `restore` adds a new commit; it doesn't erase
  anything.
- **Uncommitted work is never thrown away silently.** Dropping changes needs
  `--discard`.
- **Deletes are soft.** A deleted app's history is kept, and deleting needs
  `--confirm <name>`.
- **Concurrent writers are safe.** Commands on different apps run in parallel.
  Commands on the same app take turns, and `--expected-head` stops an agent
  from building on a commit it hasn't seen.

## FAQ

**Why not git submodules or worktrees?**
Submodules mean one repo per app, which is the problem being avoided.
Worktrees share one repo but are tied to git's own branch checkout and
locking. GitClade uses git's lower-level commands directly, so each app needs
no checkout at all.

**Why not a regular monorepo?**
In a monorepo every app shares one history and one main branch. Here every
app has its own history and its own branch, so apps never block each other,
and an app's log only shows that app.

**Can I use plain git on the store?**
Yes, for reading and for backups (for example `git push --mirror`). Changes
should go through `clade`, so its safety checks apply.

## Planned for later

- Branches inside an app, with merging back.
- Pulling template updates into apps that were forked from it.
- Undelete, backup and restore commands.

## Requirements (planned)

- Git 2.45 or newer
- Linux or macOS, with the store on a local disk
- Go 1.21 or newer to build

## License

Apache 2.0. See [LICENSE](LICENSE).
