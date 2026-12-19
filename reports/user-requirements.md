# GitClade: requirements from a prospective user

**Who is writing:** the platform team behind an internal app builder. Employees
ask an AI agent for a small app ("a dashboard of Q3 churn") and the agent
builds it. We have about 300 apps, most forked from 5 starter templates, and
dozens of agents editing different apps at the same time.

**Where we stand:** we'd pilot GitClade today. It fits our problem well and
the agent-facing design (exit codes, hints, bounded output, safe retries,
`--expected-head`) is better than what we'd build ourselves. We would not put
it in production until the five gaps below are closed.

This document explains each gap: what we need, why we need it, what we'd
expect the commands to look like, and how we'd know it's done. Command names
and flags are suggestions, not demands. What matters is the behavior.

| # | Requirement | Priority | Blocks |
|---|---|---|---|
| 1 | Push template updates to forks | **Must** | Production rollout |
| 2 | Branches and merging (work → review → publish) | **Must** | Production rollout |
| 3 | A way for apps to leave the store (deploys, CI, remote agents) | **Must** | Even a serious pilot |
| 4 | Machine-readable (JSON) output | **Should** | Our backend integration |
| 5 | Ops gaps: undelete, stats/verify, Linux, symlinks | **Should** | Running it on call |

---

## 1. Push template updates to forks

### The problem

Forking is the main reason we'd use GitClade. Today, once an app is forked
from `templates/react`, it never hears from the template again. When we fix
something in the template (a security patch, a dependency bump, a broken
build config), all 80 apps forked from it keep the old version. Our only
option is to copy files into each app by hand, which defeats the point of
recording the fork.

We also can't answer the simplest question: **which apps came from this
template?** `clade info` shows an app's parent, but nothing shows a
template's children.

### What we need

**1a. List an app's forks.**

```text
clade forks templates/react [--recursive] [--behind]

PROJECT              FORKED AT      BEHIND  UPDATED
apps/sales-dash      9c41e07ab2d3   3       2026-12-11T09:14:52Z
apps/hr-portal       1a2b3c4d5e6f   7       2026-12-02T16:02:11Z
apps/churn-board     d216f15aa7b5   0       2026-12-10T10:00:00Z
```

- `BEHIND` is the number of template commits since the fork point (or since
  the last update).
- `--recursive` also includes forks of forks.
- `--behind` lists only apps that are missing template commits.
- Deleted apps are left out by default.

**1b. Update one app from its template.**

```text
clade update apps/sales-dash [--from <source>] [--rev <rev>] [--dry-run]
             [--expected-head <sha>] [-m <message>]
```

- The default source is the one in the app's `Clade-Forked-From` trailer, so
  usually no flags are needed.
- The fork shares history with the template, so this should be an ordinary
  three-way merge of the template's new head into the app. The app's own
  edits are kept, and the template's changes are applied on top.
- Conflicts should work exactly like `clade merge` conflicts: markers in the
  workspace, `clade status` shows `merging`, `clade commit` finishes it, and
  `restore --rev HEAD --discard` aborts it. We don't want a second conflict
  model to learn.
- The commit should record `Clade-Op: update` and which template commit it
  pulled in, so the next update knows where it left off and `clade log`
  shows it clearly.
- `--dry-run` reports `already up to date`, `clean`, or `conflict` with the
  file list, and changes nothing.
- It refuses to run on a dirty workspace (`DIRTY_WORKSPACE`), like `merge`.

**1c. Update many apps at once.**

```text
clade update --all-forks-of templates/react [--dry-run] [--continue-on-conflict]

updated   apps/sales-dash   new head c4d1e2f3a4b5
up-to-date apps/churn-board
conflict  apps/hr-portal    2 files (app unchanged)
skipped   apps/old-crm      DIRTY_WORKSPACE
4 apps: 1 updated, 1 up to date, 1 conflict, 1 skipped
```

- Each app is updated independently. One app's conflict or dirty workspace
  must not stop the others.
- Exit code 0 only if nothing conflicted or was skipped, so a script can tell.
- The dry run is what we'd show to a human before a big rollout: "this patch
  applies cleanly to 74 apps and conflicts in 6".

**1d. When an update conflicts.**

Example: we fix a broken Vite config in `templates/react`. `apps/hr-portal`
edited the same lines of `vite.config.ts` after forking. Git can't decide
which version wins, so the update conflicts.

*Single app (`clade update apps/hr-portal`).* Someone chose to run this on
this one app, so leaving the conflict in its workspace is fine. It's the
`merge` flow:

```text
CONFLICT updating apps/hr-portal from templates/react (1a2b3c4d..e5f6a7b8)
  content        vite.config.ts
  content        package-lock.json
template change: "Fix build output path for Vite 6" (e5f6a7b8)
workspace: /srv/clade/apps/hr-portal
hint: see what the template changed:  clade diff templates/react --from 1a2b3c4d --to e5f6a7b8 --path vite.config.ts --patch
hint: resolve the markers, then:      clade commit apps/hr-portal -m "Update from templates/react"
hint: to abort:                       clade restore apps/hr-portal --rev HEAD --discard
```

- The output should include the template commit message(s) and a hint to
  view the template's own diff. The agent resolving the conflict needs to
  know *why* the template changed, not only the two versions of the file.
- While the app is `merging`, other commits to it fail with
  `MERGE_IN_PROGRESS`. Running `update` again fails the same way. This is
  correct, but the error must say an update is in progress, who started it
  and when.

*Many apps (`--all-forks-of`).* Here we don't want conflict markers dropped
into 6 live apps that agents may be working in right now. So:

- By default a conflicting app is **left unchanged**. It is reported as
  `conflict` with its file list, and the run moves on.
- `--leave-conflicts` keeps the single-app behaviour (markers in the
  workspace) for operators who will resolve them right away.
- Once branches (#2) exist, `--conflicts-to-branch <name>` should put each
  conflict on a branch with the name we give, such as `react-fix`. An agent or human
  resolves it there and merges it into `main` through the normal review
  flow, and the app's `main` is never left in a broken state.
- Re-running the same bulk update skips apps that are already up to date or
  have an update in progress, and retries only the ones that conflicted or
  were skipped.

*Ways to resolve.* Besides editing the markers by hand, we want shortcuts
for the common cases:

| Situation | What we want |
| --- | --- |
| The template's version is right (it's a security or build fix) | `clade update <app> --take-template <path>...`: use the template's version of these files |
| The app's version is right (the app deliberately changed this) | `clade update <app> --keep-app <path>...`: keep the app's version |
| Lockfile conflicts (`package-lock.json`, `pnpm-lock.yaml`) | A hint to take one side and regenerate the lockfile, not to hand-edit markers |
| This app doesn't want this template change at all | `clade update <app> --skip -m "<reason>"` (below) |

*Skipping an update on purpose.* Some apps have diverged so far that a
template fix doesn't apply to them. We need to record "we saw this change
and declined it":

- `--skip` writes a commit that marks the template commits as merged but
  keeps the app's files as they are (like git's `-s ours` merge). It records
  `Clade-Op: update-skip` and the reason.
- After that, `clade forks --behind` no longer lists the app for those
  commits, and the next update doesn't raise the same conflict again.
- Without this, an app that refuses one fix stays "behind" forever and
  conflicts on every future update.

*Tracking a specific fix.* For a security patch, "behind by N commits"
isn't enough. We need to know who still lacks *that* commit:

```text
clade forks templates/react --missing e5f6a7b8

PROJECT          STATE
apps/hr-portal   update in progress (conflict, 2 files)
apps/old-crm     not updated (DIRTY_WORKSPACE)
apps/legacy-ui   skipped on 2026-12-12: "uses webpack, not Vite"
```

- Every app shows up until the fix is merged in, or skipped with a recorded
  reason. That list is our security sign-off.

**1e. Several templates, each with its own forks.**

We'll run several starter templates side by side, for example four:
`templates/react`, `templates/vue`, `templates/dashboard` and
`templates/form`. Each app is forked from exactly one of them. A fix to one
template must reach only the apps that came from it:

```text
clade update --all-forks-of templates/react      # touches react apps only
clade update --all-forks-of templates/dashboard  # touches dashboard apps only
```

- An app's template is the one recorded when it was forked
  (`Clade-Forked-From`). We never tag apps by hand or keep a separate list.
- A bulk update for one template never changes an app of another template,
  even when two templates have files with the same names (`vite.config.ts`,
  `package.json`).
- With `--recursive`, an app forked from another app still counts as a fork
  of the original template, so fixes reach it too.
- We need one overview of the whole fleet by template:

  ```text
  clade forks --templates

  TEMPLATE             FORKS  UP TO DATE  BEHIND  UPDATE IN PROGRESS
  templates/react      82     74          6       2
  templates/vue        41     41          0       0
  templates/dashboard  120    97          23      0
  templates/form       57     55          2       0
  ```

  A template is any project that has forks. We don't want to mark templates
  specially.
- Two templates can receive fixes at the same time: running
  `--all-forks-of templates/react` and `--all-forks-of templates/vue`
  together must be safe, because no app belongs to both.
- An app that moves to a different template (rare) is out of scope. It can
  be re-forked from the new template.

### Done when

- After a template fix, we can bring 80 forks up to date with one command
  and get a per-app report.
- Apps with their own edits keep them.
- Conflicts are handled the same way as `merge` conflicts.
- A bulk update never leaves conflict markers in an app unless asked to.
- An app can decline a template change, with a recorded reason, and is not
  asked again.
- `clade forks --missing <commit>` shows every app that doesn't have a given
  fix yet, and why.
- `clade forks` answers "who uses this template, and who's out of date".
- With several templates, a fix to one template reaches only that
  template's forks, and one command shows every template's forks and how
  many are behind.

---

## 2. Branches and merging (work → review → publish)

### The problem

Today every agent edit lands on `main`, and `main` is what we deploy. We
want the agent to work on a separate branch, have a person look at it, and
only then publish it. `restore` lets us undo after the fact, but our users see the
broken version first.

Your spec (`specs/02-commands.md`) already designs `branch create`,
`branch list`, `branch delete` and `merge`. The README says they aren't
built yet. We'd be happy with the design as written; this section explains
how we'd use it, so you know which parts matter most to us.

### How we'd use it

```text
clade branch create apps/sales-dash region-filter       # agent starts a branch
# agent edits files in the branch workspace and commits:
clade commit apps/sales-dash -b region-filter -m "Add region filter"
clade diff apps/sales-dash -b region-filter --from @main --to HEAD   # reviewer looks
clade merge apps/sales-dash region-filter               # reviewer publishes
clade branch delete apps/sales-dash region-filter --confirm region-filter
```

### Branch names

`main` is the only reserved name. Every other branch is just a sub-branch of
the app, and its name is up to whoever creates it: `fix-login`,
`agent-run-8812`, `ticket-431`, `sahil/new-chart`. GitClade shouldn't
impose a word like "draft", a prefix, or a naming rule.

- **Any name that is safe as a git ref and a folder name is accepted.** The
  only limits are technical ones (for example, lowercase only, because macOS
  file names ignore case). The error for a bad name should say exactly which
  character or rule failed.
- **Slashes are allowed.** Phase 1 forbids them, but people naturally group
  branches as `agent/run-8812` or `sahil/new-chart`. Git can't have both
  `agent` and `agent/x` as branches; that should be a clear error
  (`BRANCH_NAME_CONFLICT`), not a raw git failure.
- **GitClade never picks a name on its own.** Where a command creates a
  branch for us (such as `--conflicts-to-branch` in 1d), we pass the name.
- **Details live beside the name, not in it.** Who created a branch and why
  are recorded at creation (`CLADE_ACTOR`, `--meta`) and shown by
  `branch list`, so names can be as short or as long as people like.

### What matters most to us

- **The branch workspace path is easy to get.** The agent needs to know which
  folder to edit. `branch create` printing `workspace:` is enough, as long as
  it's also in `info` and `branch list` (and in the JSON output, see #4).
- **Comparing a branch with `main` is one command.** Reviewers will mostly use
  the `diff --from @main --to HEAD` form above.
- **Merging into `main` checks `--expected-head`.** The reviewer approved a
  specific version of `main`, and the merge should fail if `main` moved.
- **Many branches at once.** Two agents may each have a branch of the same app.
  There should be no fixed cap on branches per app.
- **Abandoned branches are easy to find.** `branch list` should show when each
  branch was last updated so we can clean up stale ones. A store-wide
  "branches not updated in N days" listing would help.
- **`main` can be protected (nice to have).** An option to reject direct
  `commit` on `main` for an app, so all changes must come through
  `merge`, would let us enforce review for sensitive apps.

### Done when

- An agent can work on a branch without changing what's deployed.
- A person can see the branch's diff against `main` and publish it with one
  command.
- Conflicts and aborts behave as specified in `specs/02-commands.md`.

---

## 3. A way for apps to leave the store

### The problem

The README explains how to put apps into the store, but not how to get them
out. This is the first question our infrastructure team would ask, and we
can't run a pilot without an answer. Three cases:

1. **Deploys and CI.** Our build service needs one app's files at one
   version.
2. **Agents in separate containers or machines.** Our agents run in
   sandboxes. The README says the store must be on a local disk. Do they all
   have to run on one host? Can a container mount the store? Is a network
   filesystem allowed or forbidden?
3. **Sending an app to a normal git repo.** Sometimes an app "graduates": a
   real team takes it over and wants it in its own GitHub repo with full
   history.

### What we need

**3a. Export a version of an app.**

```text
clade export apps/sales-dash [--rev <rev>] [-b <branch>] --to <dir>
clade export apps/sales-dash [--rev <rev>] --format tar > app.tar
```

- Writes exactly the tracked files at that commit: nothing ignored, no
  `.clade` internals.
- Prints the full commit SHA, so the deploy can record which version it
  shipped.
- Read-only and takes no lock, so it can run while agents are committing.

**3b. Give plain git a supported way in.**

```text
clade ref apps/sales-dash [-b <branch>]
refs/heads/projects/apps/sales-dash/_b/main
```

- A stable, documented ref name for each app and branch, so CI can run
  `git fetch /srv/clade/.store/repo.git <ref>` or
  `git archive` without guessing your internal layout.
- If the layout ever changes, this command keeps working.

**3c. Publish an app to an outside git repo.**

```text
clade push apps/sales-dash --remote git@github.com:acme/sales-dash.git
            [-b <branch>] [--as main]
```

- Pushes the app's branch, with its full history including the template
  history it was forked from, to a normal repo where the app's files are at
  the root.
- Safe to run again: if the remote is already up to date, it says so.
- A one-way push is enough for us. We don't need to pull changes back in.

**3d. Document where the store can live and who can reach it.**

We need a clear answer in the README to these questions:

- Can several containers on one host share the store through a bind mount?
  (Our likely setup.)
- Is NFS, SMB or another network filesystem supported, unsupported, or known
  to break the locking?
- If agents must be on the same host as the store, say so plainly. We'd plan
  around it.
- Longer term, a small server mode (`clade serve`, with the CLI talking to
  it over the network) would remove the single-host limit. That's a future
  wish, not a blocker, if the single-host setup is documented.

**3e. Let deploys know when something changed.**

`clade` deliberately runs no hooks, and we agree with that. But our deploy
service needs to know when `main` moves. Something we can poll would do:

```text
clade changes --since <cursor>
2026-12-11T09:14:52Z  apps/sales-dash  main  5d0e7b19c2aa..c4d1e2f3a4b5  commit
2026-12-11T09:15:03Z  apps/hr-portal   main  a81c03f2e9d1..0c9d2e4f1a7b  merge
note: next: clade changes --since <cursor>
```

Without this, we'd have to run `clade list` every few seconds and diff the
heads ourselves.

### Done when

- A build service can get any app at any version with one command.
- The README says where the store can live and how agents in containers
  reach it.
- An app can be handed to a normal git repo with its history.
- A deploy service can find out what changed since it last checked.

---

## 4. Machine-readable (JSON) output

### The problem

The text output is good for agents and people. But our backend, not an
agent, also calls `clade`: to fill the app catalog, show history in our UI,
and run bulk updates. Today it would have to parse tables like `clade list`
and `clade log` with regular expressions. "Stable format" helps, but one new
column or a commit message containing two spaces breaks a parser.

### What we need

**A global `--json` flag** (or `--format json`) supported by every command.

- **Results go to stdout as JSON.** Lists (`list`, `log`, `ls`, `forks`,
  `changes`) use one JSON object per line (NDJSON), so large outputs can be
  streamed.
- **Errors go to stderr as one JSON object**, with the same codes as today:

  ```json
  {"error": {"code": "DIRTY_WORKSPACE",
             "message": "project apps/sales-dash has 3 uncommitted changes",
             "files": [{"status": "M", "path": "src/App.tsx", "added": 2, "removed": 1}],
             "hints": [{"label": "keep them", "argv": ["clade", "commit", "apps/sales-dash", "-m", "<message>"]}]}}
  ```

  Hints are given as argument lists, not shell strings, so a program can
  run them without worrying about quoting.
- **Pagination is in the data.** When output is cut off, the last record
  says so, for example `{"next_cursor": "…"}`, instead of only a `note:` line
  on stderr.
- **Full values.** Full 40-character SHAs, ISO 8601 timestamps, numbers as
  numbers, and every field the text output shows (workspace path, forked
  from, actor, session, meta).
- **A versioned schema.** Every object carries a `"schema": 1` field, or the
  docs promise that fields are only ever added. We need to know an upgrade
  won't break our parser.
- **The same exit codes** as the text mode.

### Done when

- Our backend can call every command we use and parse the result with a
  JSON parser alone.
- The fields are documented, with a promise about how they may change.

---

## 5. Ops gaps

These don't change what GitClade does. They decide whether our on-call
engineers can run it.

### 5a. Undelete

Soft delete is good, but recovery is currently "manual from the deleted
refs". At 2 a.m., after an agent deleted the wrong app, we need this:

```text
clade deleted [--prefix apps/]
PROJECT          DELETED AT             BY                BRANCHES
apps/sales-dash  2026-12-11T09:20:00Z   agent:builder-7   3

clade undelete apps/sales-dash [--at <deleted-timestamp>] [--as apps/sales-dash-restored]
```

- Brings back every branch and its workspace, including the uncommitted
  changes captured by the tombstone commit.
- `--as` restores under a new name when the original path has been reused.
- `--at` picks one deletion when the same path was deleted more than once.
- The deletion record shows who deleted it (the actor).

### 5b. `stats` and `verify`

Your spec already designs these; we need them built.

- `clade stats` tells us when to add disk or run `maintain --full`.
- `clade verify` is what our nightly health check would run. We'd alert on
  exit code 1.
- With `--json` (see #4), both feed our monitoring directly.

### 5c. Linux support

Our servers run Linux. "Should work" isn't enough for production. We'd want:

- The test suite run on Linux in CI (one recent Ubuntu or Debian, ext4, and
  ideally XFS).
- The README's measured results repeated on Linux, at least the concurrency
  tests, since locking behavior can differ between operating systems.
- The minimum git version checked on the distributions we use. Some LTS
  releases ship older git than 2.45, and the README should say how to get a
  newer one.

### 5d. Symlinks

Some of our templates contain symlinks (a shared `config` folder linked into
a few places, a `README` linking to docs). Today any symlink stops the
commit.

What we'd like:

- **Allow symlinks that stay inside the app.** Store them as git symlinks, so
  a link from `src/config` to `../shared/config` works.
- **Keep rejecting symlinks that point outside the app,** or to an absolute
  path. That's a real security risk, and we agree with blocking it.
- If you keep rejecting all symlinks, the error should list every offending
  link and give the fix in a hint. Then we'll remove them from our templates
  once, ahead of time.

### Done when

- An on-call engineer can list deleted apps and bring one back with one
  command.
- A nightly job can check the store's health and alert on errors.
- CI runs the test suite on Linux.
- Our templates import without hand-editing.

---

## What would move us from pilot to production

1. **#3, getting apps out of the store.** Without it we can't even run a real
   pilot, because nothing can deploy.
2. **#2, branches and merging.** This is what makes it safe to let agents
   edit live apps.
3. **#1, template updates.** This is the reason to choose GitClade over
   one repo per app.
4. **#4 and #5.** These turn it from a tool we try into a tool we run.

We're happy to test early builds of any of these against our real app
catalog.
