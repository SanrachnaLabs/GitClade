# 30 — Git-native view: `clade clone` and the `clade::` remote

Status: **done** · Size: **L** · Depends on: 20 (for `upstream`), 23 (owned-path check) · Milestone 3

**What is built.** Everything below. The merged text is in `02-commands.md`
(`clade clone` and "The `clade::` remote"), with `00`, `01` §9, `03`
(the "Git-native view" errors), `04` §6, `05` (JSON rows for `clone` and `log`),
`06` and the README ("Working with plain git"). The code is
`internal/engine/clone.go` (clone), `receive.go` (ref rules and the update
under locks), `receive_check.go` (the checks of new commits),
`receive_view.go` (what `list` and `fetch` show), `internal/git/receive.go`
(the git calls), `internal/remotehelper` (the protocol) and `cmd/clade/clone.go`.
The side that takes a push is called **receive** in code and docs, because
`clade push` (spec 11) already means pushing *out*; the two share nothing.
Decisions where the plan was silent:

- **The checks run in the clone, before any object is copied**, through the
  hardened executor pointed at the clone's git directory (its objects include the
  store's through alternates). A refused push therefore leaves the store with no
  new object at all. Only the content rules that need the store's own files
  (`.store/ignore`, `info/exclude`) read the store: `git check-ignore --no-index`
  with an empty scratch work tree, so a project's `.gitignore` never counts.
- **`CROSS_PROJECT_HISTORY`** as written ("every parent is new or reachable")
  is true of every commit `rev-list` returns, so it is read this way: a new commit
  that the store *already has* under another project's refs or tombstones is the
  other project's, and nothing may build on it. Commits the store has only as
  unreferenced objects (the copy of this project's own earlier failed push) don't
  count, so a retry works. It is also given to a merge that makes the upstream's
  own history its first-parent line. For an emancipated project, upstream commits
  are not "its" history, so they are cross-project too.
- **Error priority.** One error per ref, the first rule that fails, in the order
  of the table; every commit and path of that rule is listed (50 lines at most).
- **Reading a push's author.** git's own `user.name` decides who the push is made
  as when `CLADE_ACTOR` is unset; a `user.name` that isn't an actor means
  `ACTOR_REQUIRED` for a push before any check (reads never need one). The
  authors of the commits don't matter for this.
- **`HEAD_MOVED` is a race.** git sees the listed head, and a head that isn't an
  ancestor is refused by git itself ("fetch first") before the helper hears
  of it, because the object is in the clone already. The helper's `HEAD_MOVED`
  fires when the store moves between `list` and the update, or a branch appears
  under a new-branch push. A forced push over a newer head is `NON_FAST_FORWARD`.
  Hints say `git pull --no-rebase`: clone sets no `pull.rebase`, because the
  config is exactly as listed, and git won't pull a diverged branch without a choice.
- **Pushing nothing new.** A push whose commit is already in the upstream's
  history, or equals the head, adds no commits and changes only the ref (or
  nothing).
- **`pushed by`.** Found from the branch's reflog (every entry, with one `git
  rev-list` however many there are), only for commits without a `Clade-Op` on the
  page of `log`; a commit that arrived by a later merge of another branch, or
  whose reflog entry is gone, shows no pusher. A branch created by a push has
  no `push` entry for that push: its creation record names the actor and says
  which commits the push brought (01 §6).
- **Tests' hooks.** The kill tests are in-process (`Store.afterReceiveObjects` and
  `beforeReceiveRef`); no flag or variable of the binary can fail a push.
- `fetch` is implemented and checked, but git rarely calls it: the objects are
  already in the clone through alternates, so it finds nothing to fetch.
- **Objects of a push are stored like git's `receive-pack` does.** The pack's
  header count decides: under 100 objects (`transfer.unpackLimit`) become loose
  objects (`unpack-objects --strict`, which completes a thin pack from the store),
  100 or more are kept as one pack (`index-pack --stdin --fix-thin --strict`). So
  many small pushes do not pile up packs. `AutoMaintain` also counts packs now
  (`objects/pack/*.pack` > 50, git's `gc.autoPackLimit`), and the helper runs it
  at the end of a session in which a push moved a ref, after every lock is
  released, honouring `CLADE_AUTO_MAINTAIN=0`; a note goes to stderr only.
- **A merge may not have the upstream as its base.** The `CROSS_PROJECT_HISTORY`
  rule for a merge follows first parents through the push to the first commit the
  store has; if that is an upstream commit that is not in the project's own
  history (`git checkout -b x upstream/main && git merge main`), it is refused.
  The first version of the rule only ran for merges that also had an upstream
  commit as a later parent, so it missed exactly this case; it is now tested.
- **Not built / noted.** `clone` writes no `pre-push` hook (open question kept
  below). Objects of a deleted branch a clone still
  points at can be pruned after the 2-week grace; run `git fetch --prune`. Windows
  is not supported.

## Why

Agents already know plain git very well, and they don't know `clade`. Each
project should feel like an ordinary repo to the agent working on it:
`git status`, `diff`, `log`, `commit`, `checkout -b`, `pull` and `push` just
work. Behind it, the shared store still holds everything, and every push
goes through the same checks as a `clade` command.

**This is a convenience and a guardrail, not a security boundary.** An
agent on the same machine with file access to the store can read all of it.
Real isolation between agents needs `clade serve` (spec 31).

## What the agent gets

```bash
clade clone apps/sales-dash ~/work/sales-dash
cd ~/work/sales-dash
git branch -a        # main, region-filter, remotes/origin/*, remotes/upstream/main
git log --oneline    # the app's history, then the template's
git checkout -b fix && …edit… && git commit -am "Fix chart" && git push -u origin fix
git fetch upstream && git merge upstream/main && git push      # take the template's fixes
```

- `origin` is the project. Its branches have their plain names: `main`,
  `region-filter`. Other projects don't exist as far as the agent can tell.
- `upstream` is the parent's branch (spec 20), read-only. It's missing when
  the project has no parent or is emancipated.

## `clade clone`

```text
clade clone <project> <dir> [-b <branch>]
```

1. `<dir>` must not exist or be empty (`CLONE_TARGET_EXISTS`), and must not
   be inside the store root (`CLONE_TARGET_NOT_ALLOWED`): a clone inside a
   project folder would be versioned as a nested repo. Steps 2 and later run
   in a private folder `<dir>/.clade-tmp-<random>`, whose entries are moved up
   into `<dir>` at the end, `.git` first, replacing nothing. A name taken by
   then is `CLONE_TARGET_EXISTS`. A failure removes only what the clone made
   (02, `clade clone`).
2. `git init <dir>`, then write `<dir>/.git/objects/info/alternates`
   containing `<root>/.store/repo.git/objects`. **No objects are copied.**
   The clone reads the store's objects directly.
3. Config in the clone:

   ```text
   remote.origin.url      = clade::apps/sales-dash
   remote.origin.fetch    = +refs/heads/*:refs/remotes/origin/*
   remote.upstream.url    = clade::templates/react
   remote.upstream.fetch  = +refs/heads/main:refs/remotes/upstream/main
   clade.root             = /srv/clade
   clade.project          = apps/sales-dash
   user.name              = agent:builder-7          # the actor, in clade's format
   user.email             = builder-7@agent.clade.invalid
   ```

   The actor comes from `--actor`/`CLADE_ACTOR` as usual. It's written so the
   agent's own commits carry it as their author.
4. `git fetch origin` (and `upstream`), then check out `-b` (default `main`)
   with tracking set.

Not a write to the store: it needs an actor only to fill `user.name`; with
none, `user.*` is left unset and the first `git commit` will ask for it.

## The `clade::` remote helper

git runs `git-remote-clade` for any `clade::` URL. It is the `clade`
binary itself: `install.sh` and release archives add a `git-remote-clade`
link to it, and `clade` acts as the helper when started under that name.
The store root comes from `clade.root` in the clone's config, else
`CLADE_ROOT`. A `clade::` URL naming any project other than the clone's
`clade.project` is **read-only** for that clone: that's how `upstream` stays
read-only without extra config. The actor for pushes comes from `CLADE_ACTOR`, else
`user.name` if it is a valid actor.

The helper implements git's remote-helper protocol with the capabilities
`list`, `list for-push`, `fetch`, `push` and `option`:

- **`list`**: the project's branches as `refs/heads/<branch>`, with
  `@refs/heads/main HEAD`. For an upstream URL, only the parent branch, as
  `refs/heads/<branch>`.
- **`fetch`**: the objects are already reachable through alternates, so
  this only checks that each wanted commit exists and is reachable from the
  listed refs. Then it answers. Nothing is copied.
- **`push`**: see below.

The helper never runs `git receive-pack` or hooks in the store. A push is
applied by clade's own code, under clade's own locks, like any other write.

## Applying a push

For each `push <src>:<dst>` line, the helper reports `ok` or
`error <dst> <CODE>: <message>` per ref, which git prints to the agent. Each
ref is applied on its own. There is no all-or-nothing `--atomic` push.

### 1. Ref rules

| Push | Meaning | Rule |
|---|---|---|
| `X:refs/heads/main` | Update main | Fast-forward only |
| `X:refs/heads/<b>`, `<b>` exists | Update that branch | Fast-forward only |
| `X:refs/heads/<b>`, new name | `branch create` at `X` | Name grammar and clashes as 01 §4 |
| `:refs/heads/<b>` | `branch delete` (soft, with tombstone) | Not `main` (`CANNOT_DELETE_MAIN`) |
| anything to `upstream` | | `UPSTREAM_READ_ONLY` |
| tags, notes, other refs | | `REF_NOT_ALLOWED` |

- **No forced pushes.** A `+` refspec or `--force` that isn't a fast-forward
  is `NON_FAST_FORWARD`, hint `git pull` then push. History is never
  rewritten.
- **Expected old value:** the head the helper listed. If the store moved
  since then, the push fails with `HEAD_MOVED` (retryable) and the hint
  `git pull`, then push again. Same guarantee as `--expected-head`.
  A delete is held to it as well, under the branch lock: a branch that advanced
  since the listing is not deleted (02 "Applying a push").

### 2. New commits are checked

"New commits" are those in `rev-list X --not <all refs of this project>
<upstream head>`. Each must pass:

| Check | Error |
|---|---|
| Every parent is a new commit, or reachable from this project's refs, or (if not emancipated) from the upstream branch | `CROSS_PROJECT_HISTORY` |
| Author name is not empty; any name is accepted (01 §5) | `INVALID_AUTHOR` (hint: `git config user.name '<your name>'`) |
| No `Clade-*` trailers in the message: only clade writes those | `TRAILER_NOT_ALLOWED` |
| Message rules of 01 §4 (non-empty subject, size, no NUL) | `INVALID_ARGUMENT` |
| Every path **added or changed** by the commit (vs its first parent; for merges, vs each parent) passes 01 §4 path rules, isn't matched by the store's ignore rules (01 §8 sources 2 and 3), isn't a symlink escaping the project (spec 41), a gitlink (`NESTED_REPOSITORY`), larger than `MaxFileBytes` | `IGNORED_FILE_PUSHED`, `SYMLINK_NOT_ALLOWED`, `NESTED_REPOSITORY`, `FILE_TOO_LARGE`, `INVALID_PATH` |
| A merge whose second parent is in the upstream's history leaves owned paths (spec 23) as in its first parent | `OWNED_PATH_CHANGED` |

Every commit is checked, not just the last one: a secret committed and then
deleted would otherwise sit in history forever. The error lists the commit
and paths, and the hint gives the git commands to fix history **locally**
before pushing (for example
`git rm --cached .env && git commit --amend`, or an interactive rebase for
older commits). Rewriting unpushed local history is the agent's business;
the store only ever receives clean commits.

### 3. The branch is checked, the objects are copied, the branch is updated

1. Take the project lock shared and the branch lock exclusive (04 §2).
2. Check the expected old value again under the lock (`HEAD_MOVED`).
3. The branch workspace must be clean against the old head
   (`DIRTY_WORKSPACE`) with no merge in progress (`MERGE_IN_PROGRESS`).
   Someone may be using the `clade` CLI on the same branch; their unsaved
   work always wins.
4. `IGNORED_FILES_IN_THE_WAY` check against the new tree (01 §8).
5. Copy the new objects into the store: in the clone,
   `git pack-objects --revs --stdout` with `X` and `^<every listed ref>`,
   piped to `git unpack-objects` (under 100 objects) or
   `git index-pack --stdin --fix-thin` (100 or more) in the store. A refused
   push copies nothing. A crash or an I/O error after the copy may leave
   unreferenced objects, which are protected for 2 weeks (04 §5).
6. Update the workspace from old to new tree (`read-tree -m -u`), then
   compare-and-swap (CAS) the ref, with reflog message
   `clade push <actor>`. On a CAS failure, put the workspace back. For a new
   branch: build its workspace in `tmp/`, write the branch creation record
   (`from: "push"`), then create the ref, exactly as `branch create` does.

This is the same order as a fast-forward `merge` (04 §6), with the same
recovery: `restore --rev HEAD --discard`.

## How the rest of clade sees pushed commits

- `clade log` shows a pushed commit with op `commit`, actor = its author
  name, and `pushed by <actor>` when the reflog says someone else pushed it.
  JSON adds `pushed: true` for commits without a `Clade-Op` trailer.
- A pushed merge from `upstream` is an update for every lineage purpose
  (spec 20): "behind" and `--missing` use ancestry, not trailers.
- `clade changes` (spec 12) shows these ref moves with op `push`.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `CLONE_TARGET_EXISTS` | | `<dir>` exists and isn't empty, or a name the clone needs was taken in it during the clone | "Choose a new folder." |
| `CLONE_TARGET_NOT_ALLOWED` | | `<dir>` is inside the store root | "Clone outside `<root>`, for example `~/work/<name>`." |
| `NON_FAST_FORWARD` | | Push isn't a fast-forward | "Run `git pull`, then push again. clade never rewrites history." |
| `UPSTREAM_READ_ONLY` | | Push to `upstream` | "`upstream` is the template and is read-only here. Change it in its own project." |
| `REF_NOT_ALLOWED` | | Tag, note or other ref pushed | "Only branches can be pushed." |
| `CROSS_PROJECT_HISTORY` | | A parent comes from outside this project and its upstream | "This commit builds on history from another project. Recreate the change on top of `origin/<branch>`." |
| `INVALID_AUTHOR` | | Author name is empty | "`git config user.name '<your name>'`, then `git commit --amend --reset-author`." |
| `TRAILER_NOT_ALLOWED` | | A `Clade-*` trailer in a pushed message | "Remove the `Clade-…` lines from the commit message: `git commit --amend`." |
| `IGNORED_FILE_PUSHED` | | A pushed commit adds a file the store ignores | Lists commits and paths, then the local fix commands. |

## JSON

`clone`: `project`, `dir`, `branch`, `origin`, `upstream` (or absent),
`actor`. Pushes are reported through git's own output (the helper protocol
has no JSON); the store side is visible in `changes` and `log`.

## Changes to existing specs

- 00: command table gains `clone`; "Push, pull, fetch and remote sync" moves
  out of the out-of-scope list for the git-native view.
- 01 §9: the helper's git calls use the same hardened environment.
- README: a "Working with plain git" section; install adds `git-remote-clade`.

## Open questions

- Should `clade clone` also install a `pre-push` hook in the clone that runs
  the content checks locally, so agents learn about a secret before
  pushing? (The store still checks; the hook only saves a round trip.)
- Push throughput: copying objects with `pack-objects` costs a few
  processes per push. Measure before optimising.

## Tests

- Clone shows only this project's branches; `upstream` present for a fork
  and absent for an emancipated or non-fork project.
- Commit and push to main: ref moves, workspace updated, `log` shows author
  as actor.
- `git push -u origin new-branch` creates a clade branch with a workspace.
- Push deleting a branch makes a tombstone; deleting main refused.
- Force push refused; push after someone else's commit gives `HEAD_MOVED`.
- `.env` added in an old commit then deleted: refused, nothing in store refs.
- Pushed commit with a `Clade-Op` trailer: refused.
- `git merge upstream/main` then push: accepted; `forks --behind` drops to 0.
- Same merge changing an owned path: `OWNED_PATH_CHANGED`.
- Dirty clade workspace on that branch: push refused, workspace untouched.
- Kill during push after object copy, before CAS: ref unchanged; retry works.
- Two clones into one folder: exactly one succeeds. A file put in the folder
  during a clone survives, whether the clone fails or succeeds.
- `git gc` in the clone and `clade maintain` in the store: the clone keeps
  working.
