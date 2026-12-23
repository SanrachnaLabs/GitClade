# 06 — Testing and Acceptance

All tests run against **real git** (≥ 2.45) in `t.TempDir()` stores. Git itself
is never mocked, because a fake would hide exactly the behaviour this project
depends on.

## 1. Layout

```text
internal/git/*_test.go       executor env and flags, output parsers, rev grammar
internal/patterns/*_test.go  .cladeprojects conformance (§3)
internal/engine/*_test.go    behaviour of each command, called in-process
cmd/clade/*_test.go          CLI: argument parsing, golden output, exit codes, help text
integration/                 tests that run the built binary: multi-process, crash, concurrency (build tag: integration)
benchmarks/                  storage and latency benchmarks
```

CI runs `go test -race -timeout 30m ./...` and `go test -race -tags integration ./integration/...`
on Linux with git 2.45 and the latest git release.

## 2. Behaviour tests (required)

Every command needs a happy-path test and a test for **each error code it can
return**.

**`create`**
- An empty project.
- `--adopt` of an existing folder.
- `PROJECT_EXISTS`.
- `WORKSPACE_EXISTS` when the folder exists without a ref.

**`fork`**
- The new tree equals the source rev's tree.
- `log` continues into the source history.
- Uncommitted source changes are **not** carried over.

**`commit`**
- "nothing to commit" with exit 0 on a clean workspace.
- Ignored files are never committed (`.env` by default, and whatever the
  app's `.gitignore` lists, such as `node_modules/`).
- A new store commits `build/`, `dist/`, `coverage/` and `*.log` files, and
  `.env.example`.
- `.store/ignore` wins: an app `.gitignore` with `!.env`, or with
  `!node_modules/` against a rule the operator added, still commits neither,
  also when that rule arrives through a merge.
- A snapshot never depends on an earlier command (01 §7): `status`, then a new
  ignore rule, then `commit` leaves the file out; after a refused symlink,
  oversized file or nested repository, ignoring it unblocks `status`, `commit`
  and `restore --discard`.
- A file the head tracks and `.gitignore` matches stays tracked, also after it
  is deleted, seen by `status` and written again.
- During a merge or update: a file the other side tracks and `.gitignore`
  matches is in the merge commit (also with a lost or corrupt index); a new
  ignore rule applies to a file seen before it; the restore preview matches the
  abort, which leaves no merged-in file.
- Executable-bit changes and deletions are detected.
- `--expected-head` mismatch gives `HEAD_MOVED` with exit 3.
- `--meta` and the actor round-trip through `log --full`.
- A message containing a `Clade-Actor:` trailer is rejected.
- A missing actor gives `ACTOR_REQUIRED`.

**`status`**
- `A`, `M` and `D` are classified correctly, and `--limit` truncation adds a
  note.
- A nested `.git` gives `NESTED_REPOSITORY`.
- A file name containing a newline gives `INVALID_PATH`.

**`diff`**
- Summary numbers match `git diff --numstat`.
- `--patch` truncation happens only at file boundaries, and the omitted files
  are listed in a note.
- Binary files are flagged.
- `--from WORKSPACE` is rejected.
- Diffs across branches work (`--from @main`).

**`export`**
- Where hard links fail (`internal/engine/export_link_test.go`): the archive is
  the same, a target created just before the copy is unchanged, and a copy that
  fails or is cancelled partway leaves no target.

**`cat`**
- `--offset` and `--max-bytes` windows don't split a UTF-8 character.
- Following the offsets always advances and gives back the exact file, also
  with `--max-bytes` shorter than a character and with invalid bytes.
- Binary files aren't printed without `--binary`.
- A small page of a big file takes little memory, and every offset gives the
  same answer as reading the whole file.
- `NOT_A_FILE` and `PATH_NOT_FOUND`.

**`ls`**
- `-r`, `-l` and cursor paging.

**`restore`**
- `DIRTY_WORKSPACE` without `--discard`.
- `--discard` prints a discarded tree that the printed recovery command really
  recovers.
- `--dry-run` changes nothing.
- `--rev HEAD --discard` makes no commit.
- Ignored files survive.
- Files added after the target commit are removed.

**`delete`**
- `CONFIRMATION_REQUIRED`.
- Tombstones capture uncommitted changes on every branch.
- The deleted refs exist, and the path can be reused immediately.
- Deleted objects survive `maintain`.
- `maintain` removes expired trash and tmp entries with read-only or unreadable
  folders, never changing anything through a link or a recent entry's modes.
  One it can't remove gets a note and doesn't stop the rest of the run, the
  same for a stuck snapshot or rollout record. Cancellation still stops it.

**`stats` / `verify`**
- `stats` counts projects, branches, deleted projects and branches, merges in
  progress, tracked workspace files and bytes at heads, and trash; object
  counts change after `maintain`.
- A clean store verifies with no issues, with and without `--full`.
- Each kind is reported with the right severity and subject:
  `missing_workspace` (main and branch), `orphan_workspace` (next to a live
  branch group, a whole orphan group, a project with no refs),
  `orphan_project_dir`, `stale_merge_state` (missing branch, moved head; a
  merge in progress is not reported), `corrupt_index` (garbage and a flipped
  checksum byte), `stale_ref_lock` (old, not fresh), `nested_projects`,
  `project_excluded`, `untracked_candidate` (outermost only, never inside
  workspaces, `node_modules` or dot-folders, at most 100 listed),
  `invalid_pattern_file`, and `fsck` with `--full` only.
- Exit 1 with `STORE_UNHEALTHY` only when an error is found.
- `EligibleAll` gives the same results as `Eligible` for every ID.

**`deleted` / `undelete`**
- `deleted` lists project deletions with time, actor and branch count, skips
  branch-only deletions, and pages with `--prefix` and cursors.
- `undelete` restores every branch head, every workspace from trash (ignored
  files included), uncommitted work, a merge in progress and branch creation
  records, and removes the deleted refs and the trash.
- With the trash gone, workspaces are rebuilt from the tombstones, executable
  bits included, with an index cache.
- `AMBIGUOUS_DELETION` without `--at`; `--at` by whole second, exact
  fractional time and stamp; `DELETION_NOT_FOUND`.
- `--as`, and `PROJECT_EXISTS`, `WORKSPACE_EXISTS`, `PROJECT_NESTED` and
  `PROJECT_PATH_NOT_ALLOWED` at the target.
- A failed ref transaction puts every workspace and record back in trash and
  leaves the deleted refs unchanged; a retry then succeeds.

**`list` / `info`**
- Sorting, `--prefix` and cursor paging across more than one page.

**Nested paths**
- `f1/unique1` and `f1/f2/unique1` coexist, each with independent history.

**Patterns**
- A path outside every pattern gives `PROJECT_PATH_NOT_ALLOWED`, and the
  message names the deciding pattern and line.
- An excluded ancestor (`!f1/shared/`) blocks `f1/shared/x` even though
  `f1/**/` matches it, and also blocks a marker at `f1/shared/x/index.json`.
- `PROJECT_NESTED` both ways: creating inside an existing project, and around
  one.
- Edits to `.cladeprojects` apply to the next command.
- A project excluded after creation keeps working, and `verify` reports
  `project_excluded`.
- An invalid pattern file gives `INVALID_PATTERN_FILE` with the line number.
- A pattern without a trailing `/` matches only files: `apps/foo` doesn't make
  the folder `apps/foo` eligible.

**Marker patterns** (rule `f1/**/index.json`)
- A folder containing `index.json` is eligible. `create` without `--adopt`
  gives `WORKSPACE_EXISTS`, and with `--adopt` it succeeds and records
  `Clade-Eligible-By`.
- A folder without the marker gives `PROJECT_PATH_NOT_ALLOWED`, with a hint
  naming the marker file.
- A negated marker rule (`!f1/tmp/**/index.json`) rules out those markers.
- **Outermost wins:** with `f1/a/index.json` and `f1/a/b/index.json`,
  creating `f1/a/b` gives `OUTER_MARKER`, `f1/a` succeeds, and
  `f1/a/b/index.json` is then committed as an ordinary file of `f1/a`.
- **Markers only matter at creation:**
  - Deleting `f1/a/index.json` after creation leaves `f1/a` fully working, and
    `verify` reports `marker_missing`.
  - `f1/a/b` still can't be created (`PROJECT_NESTED`).
  - After `delete f1/a`, `verify` lists `f1/a/b` as a candidate and
    `create f1/a/b --adopt` succeeds.
- **Inner project first:** `f1/a/b` is created first, then `f1/a/index.json`
  is added. `verify` reports `blocked_candidate` for `f1/a`, and creating it
  gives `PROJECT_NESTED`.
- `verify` lists only the outermost candidates, never descends into
  `node_modules`, dot-folders or existing workspaces, and reports
  `inner_marker` for markers found in committed trees.
- `fork` onto a marker path is eligible when the source tree has the marker
  at its root, and not otherwise.

**`branch create` / `branch list` / `branch delete`**
- The workspace is under `.store/branches/` and matches `--from`.
- `BRANCH_EXISTS`, including for `main`.
- The reflog records the actor.
- Ahead and behind counts are correct, and `merging` is shown.
- `CANNOT_DELETE_MAIN`.
- The merged / NOT merged label is correct.
- A dirty or merging workspace produces a tombstone.
- A deleted workspace, however old its files, survives `maintain` with its
  ignored files for 7 days; a failed delete puts it back and leaves no trash.
- `.store/config`: the defaults, both settings changed, `k`/`m`/`g`, a bad
  file, value or key (`INVALID_CONFIG`, and `maintain` removes nothing), 0
  days (also while a delete or undelete is running), and a running server
  that picks up an edit.

**`merge`**
- Already up to date.
- Fast-forward, and a merge commit instead with `--no-ff`.
- A clean three-way merge has parents `[into, from]`.
- `DIRTY_WORKSPACE` on a dirty target.
- Uncommitted source changes are not merged.
- `--dry-run` changes nothing.
- `MERGE_IN_PROGRESS`.
- Updating a branch from main (`merge p main --into feature`).

**`update`** (`internal/engine/update_test.go`, `cmd/clade/update_test.go`,
`internal/ownfile`)
- A clean update keeps the fork's own edits and applies the template's; the
  commit has parents `[I, F]`, `Clade-Op: update`, `Clade-Updated-From`, the
  default message, and the reflog says `clade update`. Lineage is unchanged.
- Running it twice (also after the fork's own commits): already up to date,
  exit 0, nothing written. A second update merges only new template commits
  (the merge base moved) and lists them.
- Conflict flow: markers labelled `<branch>` and `<upstream project>`; the
  merge state has `op` and `source`; `status`, `branch list` and `forks` (and
  `--missing`) show the update; a second update is `MERGE_IN_PROGRESS` with the
  update message; `commit` refuses markers, then finishes with `Clade-Op:
  update` and the trailer; `restore --rev HEAD --discard` aborts it.
- The exact conflict output and hints (golden files): the template changes
  newest first, at most 10 then `… and N more`, the `diff` hint (which works as
  printed), the lockfile hint (also with `-b` and `--rev`), the commit and abort
  hints; the dry run exits 4 and changes nothing.
- Owned paths: kept and reported with no conflict for a changed file, a file
  the fork deleted, a new upstream file and a modify/delete; `!` re-includes;
  a template's `.clade-own` never arrives; the file is read from the branch
  head, not the workspace; `INVALID_OWN_FILE` names the line; the parser has
  its own table of patterns (`internal/ownfile`).
- Pattern matching: hostile patterns (many `*` or `**`, huge classes) finish
  quickly; random and fuzzed patterns give the same answers as a plain
  recursive matcher; the server's owned-path check stops when its request ends.
- `--take-upstream` and `--keep-own` change those paths (files and `dir/`)
  and nothing else; the longest name wins and beats `.clade-own`; the same path
  in both, an invalid path and `--skip` with them are `INVALID_ARGUMENT` or
  `INVALID_PATH`; a path nowhere is `PATH_NOT_FOUND`.
- During an update in progress, `--take-upstream`/`--keep-own` settle only the
  named paths in place (a conflicted file, a cleanly merged one, a deleted and a
  new one, a folder): the other files keep their markers and uncommitted edits,
  `status` lists only what is left, `commit` finishes with the update trailers;
  `--rev` other than `F`, a plain merge in progress and `--skip` are refused,
  `--dry-run` changes nothing, and the lockfile hint runs as printed.
- `--skip`: `-m` required; the tree is unchanged, parents `[I, F]`, `Clade-Op:
  update-skip`, the reason as body; a dirty workspace is fine; the next update
  and a second skip are already up to date; `forks` stops counting it as
  behind and `--missing` says `skipped` with the reason, also after later
  updates; refused while a merge is in progress.
- `NO_UPSTREAM`, `EMANCIPATED` (date and reason from the emancipation commit;
  an update works again after a rejoin), an upstream that was deleted.
- `--rev`: an older commit by SHA and by `HEAD~N`; a commit of another upstream
  branch, of another project, or unknown is `REVISION_NOT_FOUND`.
- A grandchild takes its own parent's head, not the top template's.
- A non-main branch updates from main's upstream and leaves `main` and
  `forks` alone.
- `--expected-head` (`HEAD_MOVED`), `DIRTY_WORKSPACE`, `IGNORED_FILES_IN_THE_WAY`,
  `ACTOR_REQUIRED`, `Clade-*` lines in `-m`.
- `--json`: golden files for the conflict, the clean update, the dry run, the
  skip and "up to date"; `TestJSONEveryCommand` covers the command.

**Conflict flow**
- Exit code 4, with conflict kinds listed correctly for `content`, `add_add`
  and `modify_delete`.
- The workspace contains diff3 markers.
- `status` shows `merging` and the unresolved files.
- `commit` fails with `UNRESOLVED_CONFLICTS` until the markers are removed,
  then writes parents `[base, fromCommit]` and removes the state file.
- `--allow-conflict-markers` overrides the marker check.
- `restore --rev HEAD --discard` aborts the merge, with no commit.

**`changes`**
- No change: the same cursor comes back and no file is written.
- Create, commit, merge, fork, branch create, delete and undelete each show
  once, with the right op and actor, and not again on the next call.
- Two commits between calls: one line with two `updates`; commits from
  before the cursor are not replayed.
- Raw `git update-ref` (and a lookalike reflog message) is `external`; a ref
  that moved with its reflog gone is `unknown`, which is also the "killed
  after the ref update" case. A ref removed by raw git is `external`.
- `--project` patterns (include, `!`, a folder taking its children, more than
  one), `--all-branches`, and a cursor that moves past hidden changes.
- `--limit`: cut lines, `omitted`, the note, and the next calls walking the
  backlog with no repeats and no gaps (also when an omitted branch changes
  again or is deleted meanwhile, which still shows as `delete` with its actor).
- `--wait` wakes on a change, times out with the same cursor, is not woken by
  a change the filters hide, and ends on cancellation (exit 130).
- A malformed cursor is `INVALID_ARGUMENT`; a missing, expired or damaged one
  is `CURSOR_EXPIRED`; a used snapshot's age is refreshed.
- `maintain` removes snapshots idle for more than 7 days
  (`snapshots_removed`); `verify` reports `bad_snapshot`.
- Delta snapshots: random changes, deletions and tombstones rebuild exactly
  (against the previous state and against older ones); a gone, garbled,
  swapped or looping link is `CURSOR_EXPIRED` and shows in `verify`; 120 polls
  of one change each on 400 branches take a small fraction of the same polls
  in full, and every cursor still reads; the 256 MiB cap evicts the least
  recently used first and never leaves a delta without its base; a base lives
  as long as the newest snapshot standing on it.

**`forks` and lineage**
- Lineage of a fork, a fork of a fork and a project that wasn't forked; the
  `emancipate` and `rejoin` commits made with plain git decide `follows`
  (the newest wins; an older one doesn't).
- The first-parent walk is not fooled by a merged branch whose history holds
  a fork or emancipate commit, by an `update` merge whose second parent is the
  template's history, or by the template's own older fork commit.
- The cache: missing, truncated, garbage, wrong-shaped, stale (one bounded
  `git log`), current (no git call), a fast-forward of a branch that merged
  `main` in, an emancipate after the cache was written, and a cache written
  for another head: every case answers as history does, with the cache deleted.
- `verify` reports a lying cache as `stale_lineage` and `maintain` rewrites it.
- `forks`: list, `-b`, `--behind`, `--recursive` (DEPTH, a grandchild behind
  its own upstream), `--include-emancipated`, `--include-deleted` (deleted
  children hidden otherwise; no cache for them), paging, BEHIND cut at 1000
  (`1000+`), a fork whose parent branch is gone.
- `--missing`: `has it`, `skipped` (first commit that brought it in; an old
  skip or a skip of what the child already had doesn't count), `emancipated`,
  `not updated`, each made by a real scenario; `--all`; `HEAD` and short
  SHAs; unreachable and unknown revisions.
- `--templates`: counts per column, a deleted child not counted, a fork of a
  fork making its parent a template, paging.
- `info` shows `parent:`, `upstream:`, `forks:`; `log` shows the new ops.
- `updating` is read from a real conflicted `update` (a branch's update doesn't
  count); `on branch` and the rollout reason come from rollouts (below).

**`update --all-forks-of`** (`internal/engine/rollout_test.go`,
`cmd/clade/rollout_test.go`)
- 30 forks, 3 conflicting: the default policy leaves the 3 byte-for-byte
  unchanged (workspace files, ref, no merge state) and updates the other 27, each
  with a commit of parents `[I, F]`, `Clade-Op: update`, the reflog entry of
  `update` and a complete record; a second run finds 27 up to date and the same 3
  conflicts, and `forks --missing` explains them from the record.
- `--conflicts-to-branch`: the branches exist with markers labelled by the
  branch and an update state, `main` is unchanged, the branch carries
  `--meta rollout=…`, `forks --missing` says `on branch`; a rerun says
  `(already)` and changes nothing, also once the branch was committed; after
  `clade merge` the project is up to date. A branch of that name that doesn't
  hold the update is `BRANCH_EXISTS`.
- `--leave-conflicts`: markers and an update state in `main`; a second run skips
  those projects as `MERGE_IN_PROGRESS`.
- Each skip reason from a real situation (dirty, merge in progress, workspace
  missing, ignored file in the way, bad `.clade-own`, a held lock with
  `--lock-timeout 0`) and the exit code: 1 with `ROLLOUT_INCOMPLETE`, 3 when
  every skip was `LOCKED`; the dirty fork updates on the rerun after a commit;
  `.clade-own` applies as in a single update.
- `F` is pinned: a template commit made by a test hook while the run is going
  isn't brought in, and the next run brings it. `--rev` must be on the template
  branch.
- Rollouts of two templates at once with `--lock-timeout 0` both complete with
  no skips; two of the same template split the work (every project updated once).
- `--recursive`: grandchildren come after their parent and update from its new
  head; without it they are untouched.
- A run cancelled by a hook after three of six projects: those three are
  updated, the record lists them and has no `finishedAt`, the others are
  untouched, and a rerun finishes.
- `--dry-run` changes no ref, workspace, branch or record and has the same exit
  codes; emancipated and deleted forks are left out and counted; `--only`
  patterns (with `!`); bad flags are usage errors or `INVALID_ARGUMENT` before
  anything changes.
- Output: the header, lines, summary and hints (golden files), `--limit` putting
  conflicts and skips first and a `note:`, `--json` objects and summary
  (golden files), help text.
- `maintain` deletes records older than 90 days (and empty template folders),
  keeps newer ones and unrelated files; the record reader picks the newest
  covering record that lists the project, ignores garbage and other branches.

**`emancipate` and `rejoin`** (roadmap 23)
- `emancipate` writes one commit with the head's own tree, one parent,
  `Clade-Op: emancipate`, `Clade-Emancipated-From`, the subject `Emancipate
  from <parent>` and the reason (several lines too) as the body; actor and
  session are recorded and the reflog says `clade emancipate <actor>`. The
  workspace, even dirty, and other branches are untouched; the lineage cache is
  at the new head with the emancipation in it, and answers as history does.
- Safe to repeat: a second `emancipate` (another reason, even a stale
  `--expected-head`) and a second `rejoin` write nothing, exit 0, and say who,
  when and why; `rejoin` of a project that follows says `already follows`.
- `rejoin` writes `Clade-Op: rejoin`, subject `Rejoin <parent>`, `-m` as body
  when given, reports `behind` (as `forks` counts it), and `forks` shows the
  project behind immediately; emancipating again after a rejoin works.
- While emancipated: hidden from `forks` (counted, shown with
  `--include-emancipated`, never behind), `--missing` says `emancipated` with
  date and reason, `update` is `EMANCIPATED` with `clade rejoin` as an `argv`
  hint (also `-b`), a fork of it still updates from it. After `rejoin`, `update`
  catches up on everything missed. `log` still shows the fork commit and the
  template's history, with the emancipate and rejoin commits on top.
- Errors: `NO_UPSTREAM` (both), missing or blank `-m` and `Clade-*` lines in
  `-m` are `INVALID_ARGUMENT`, `ACTOR_REQUIRED`, `PROJECT_NOT_FOUND`,
  `HEAD_MOVED` (nothing written; the right head works, any case), and
  `MERGE_IN_PROGRESS` for an update or merge in progress on `main`.
- `info` shows `upstream: none (…)` and the owned patterns (also as `owned`
  and `owned_error` in JSON, from the committed file only); `status` warns
  with a `note:` (and `notes` in JSON) about a `.clade-own` that doesn't parse
  in the head, in the workspace or both, and stops when it is fixed.
- `--json` for both commands, in `TestJSONEveryCommand`; the goldens of the
  text output.
**`push`** (remotes are local bare repositories, served over `file://` by a
hook only Go tests can set; nothing real is contacted)
- A first push of a fork has the template history and the fork commit, the
  project's files at the root, one branch, and no change in the store.
- A second push is `already up to date` with no `git push` started; a later
  one sends only the new commits, with the lease on the old remote head.
- Uncommitted changes, other branches and tags are not pushed. `-b` and `--as`.
- A remote with an extra commit is `REMOTE_REJECTED` and is unchanged: for a
  head the project has never seen (the hint says so; a commit that only another
  project holds gives the identical error, `known_in_project: false`) and for a
  head of this project that isn't an ancestor (an unmerged branch). The remote moving between `ls-remote` and `push`
  (`stale info`, also on a first push) is `REMOTE_REJECTED`.
- `ext::…`, `fd::`, `file://`, a local path, `http://`, `-oProxyCommand…`, a
  control character, a bad `--as`, a bad timeout or token, and a missing actor
  fail before any git process starts (counted with the observer hooks). The
  built binary refuses `file://` however it is invoked.
- The token is never in argv, output, JSON, error details or stderr, in its
  plain or base64 form, also where the 2 KiB cut would split it; a user or
  password in the URL never reaches git; the token isn't sent over ssh.
- The runner's environment has exactly the documented variables; the child
  sees nothing else from the caller.
- Classification of auth, unreachable and rejected stderr; the timeout kills
  the whole process group (a grandchild is gone); a caller's interrupt is not
  `REMOTE_UNREACHABLE`.
- `push` takes no store lock and leaves the change feed empty.

**Revs**
- `HEAD~N`, `@main`, `@feature~2` and abbreviated SHAs resolve.
- `AMBIGUOUS_REVISION`.
- `@missing` gives `REVISION_NOT_FOUND`.

## 3. Pattern conformance

The `.cladeprojects` matcher MUST agree with git. A table of at least 200
cases, covering:

- `*`, `**/`, `/**`, `/**/`, `?`, `[a-z]` and `[!a]`
- anchored and unanchored patterns
- trailing `/` (folder rules) versus no trailing `/` (marker rules), each
  evaluated only against its own kind
- `!` negation and last-match-wins, kept in line order within each kind
- `\#` and `\!` escapes

Each case is checked against `git check-ignore --no-index` and against the Go
matcher, if one is used. The parent-exclusion rule has its own cases.

## 4. CLI tests (required)

- **Golden output:** every output example in 02 and 05 exists as a golden
  file, and the real output must match it byte for byte. SHAs and times are
  made deterministic with `GIT_AUTHOR_DATE`, `GIT_COMMITTER_DATE` and fixed
  content. Any output change shows up as a golden diff in review.
- **Exit codes:**
  - 0 for "nothing to commit" and "up to date"
  - 1 for every non-retryable error
  - 2 for an unknown flag or a missing argument
  - 3 for `LOCKED` and `HEAD_MOVED`
  - 4 for a merge conflict
- **Streams:** errors, hints and notes go only to stderr, and results go only
  to stdout. `-q` suppresses notes but not errors or hints.
- **Hints are runnable:** for every error with a command in its hint, a test
  runs that exact command and checks it does what the hint says.
- **Help:** every command has `--help` with usage, a description, every flag
  and at least two examples, and each example runs successfully in a fixture
  store.
- **No terminal differences:** output is identical with and without a TTY.
- **JSON output (05 §7):**
  - Every command in the command table runs with `--json` in one workflow,
    and its stdout is kept as a golden file. The test fails when a command
    has no JSON coverage, so a new command can't ship without it.
  - Every stdout and stderr line parses as a JSON object with `"schema": 1`.
  - Paged lists end with a `next_cursor` line; `cat --binary` round-trips
    through base64; a merge conflict prints its result and exits 4 with a
    `MERGE_CONFLICT` object.
  - Errors: usage errors (exit 2, whether `--json` comes before or after the
    bad flag) carry `usage` and a `clade help` hint; `HEAD_MOVED` (exit 3)
    has `retryable`, `expected` and `head`; `DIRTY_WORKSPACE` has `files`
    and hints whose `argv` matches their text.
  - `--json=false` turns it off; help stays text; `-q` drops JSON notes.

## 5. Security tests (required)

| Attack | Expected |
|---|---|
| `cat` path `../other/secret`, `/etc/passwd`, `a/../../b`, `a\\b`, `.git/config` | `INVALID_PATH` |
| `cat` / `log` / `fork --rev` with a SHA from another project's history | `REVISION_NOT_FOUND` |
| A rev of `--output=/tmp/x`, `HEAD^{tree}`, `@{-1}`, `main` | `INVALID_REVISION` |
| A project path of `../x`, `A`, `-x`, `a//b`, `a/_b/c`, `.store/x`, `node_modules/x`, a 64-character segment, 9 segments | `INVALID_PROJECT_ID` |
| A branch name of `-x`, `HEAD`, `head/x`, `a..b`, `a@b`, `a.LOCK`, 201 bytes | `INVALID_BRANCH_NAME` |
| `branch create` of `main/x` or `Main`, `Fix` next to `fix`, or `Agent/x` next to `agent/y`, also at the same time | `BRANCH_NAME_CONFLICT` |
| A workspace `.gitattributes` naming a filter or merge driver | `commit` and `merge` succeed, and no driver runs |
| A workspace containing `sub/.git/hooks/pre-commit` | `NESTED_REPOSITORY`, and the hook never runs |
| A symlink in the workspace pointing outside it | `SYMLINK_NOT_ALLOWED` |
| `$HOME/.gitconfig` with `core.hooksPath` or an alias set | Ignored, so behaviour is unchanged |
| A commit message containing a `Clade-Op:` trailer | `INVALID_ARGUMENT` |

## 6. Concurrency tests (integration, separate `clade` processes)

1. **Parallel projects:** 50 projects × 20 commits, with 50 processes at once.
   Every project ends with exactly 21 commits in linear order, and no
   `LOCKED` errors occur.
2. **Same branch, many writers:** 10 processes each change a different file
   and commit, 10 times each. History is linear, no commit is lost, and every
   file's final content is at head.
3. **`--expected-head` race:** two processes read the same head and both
   commit with `--expected-head`. Exactly one succeeds, and the other exits 3
   with `HEAD_MOVED`.
4. **Maintenance during writes:** `maintain --full` loops while test 1 runs.
   All commits succeed, and `verify --full` is clean afterwards.
5. **Lock timeout:** while a test helper holds a branch flock, `commit`
   with `--lock-timeout 100ms` exits 3 with `LOCKED`.
6. **Branches in parallel:** one project with 10 branches, each committed 20
   times by its own process. There are no `LOCKED` errors, and each branch has
   exactly its own commits.
7. **Merges while committing:** processes commit to `feature-n` and repeatedly
   merge into `main`, while another commits to `main`. Every merge is
   consistent, and `main` contains every merged commit.
8. **Creation race:** many processes create `f1/f2` and `f1/f2/unique1` at
   once. Exactly one of each nested pair succeeds, and the others get
   `PROJECT_NESTED`.
9. **Delete vs branch write:** `delete` runs while `branch create` and `commit`
   run on the same project. Either the writes finish first and end up in
   tombstones, or they fail with `PROJECT_NOT_FOUND` or `BRANCH_NOT_FOUND`. No
   branch is ever left behind without a `main`.

## 7. Crash tests (integration)

The binary is built with the `faultinject` tag. An environment variable names
an injection point, and the process `SIGKILL`s itself there. After each kill,
check:

- Every ref is either its old value or its new value, never anything else.
- `verify` reports only the issue kinds that 04 §6 predicts for that step.
- The documented recovery command brings the project back to clean.
- A leftover `.index.lock` doesn't block the next command.

Cover every row of the table in 04 §6. Also cover interrupts during each write,
at every git command it runs: either nothing changed (`INTERRUPTED`) or
everything happened and the command says so, and no lock is left held. Cover a
ref update that git reports as failed after it moved, one it refuses, and one
whose refs can't be read back.

### Git-native view (clone and the `clade::` remote, roadmap 30)

`test/integration/clone_test.go` builds `clade` once, puts a `git-remote-clade`
link beside it, and drives **real git** against it. The helper's folder is put
in front of `PATH` for the spawned git processes only, with `HOME` and git's
global and system config isolated. Covered:

- Clone shows only this project's branches; the exact config and alternates
  file; no objects of its own; `upstream` for a fork, absent for an
  emancipated project and for a non-fork; target rules (`CLONE_TARGET_EXISTS`,
  `CLONE_TARGET_NOT_ALLOWED` also through a symlink); no actor leaves
  `user.name` unset; `ls-remote` with only `CLADE_ROOT`.
- Commit and push to `main`: ref moves, workspace updated, reflog
  `clade push <actor>`, `log` shows the author as actor, op `commit` and
  `pushed: true`, `pushed by` when the pusher differs, `changes` shows op
  `push`. New branch (`push -u`) with its workspace, branch deletion with a
  tombstone, `main` refused, force push refused, tags and other refs refused,
  a push after someone else's commit refused and then accepted after
  `git pull --no-rebase`. A commit made between git's listing and a branch
  delete (from a pre-push hook) refuses the delete, against a local clone and a
  server.
- Content: `.env` added in an old commit and deleted again is refused with the
  store's refs unchanged, and the hint's commands fix it; pushed `Clade-*`
  trailers, empty author names, symlinks, files over the size limit, ignored
  folders and empty subjects are refused. Any other author name is accepted,
  and an existing repository merged into a clone can be pushed.
- Lineage: a pushed `git merge upstream/main` is accepted and `forks --behind`
  and `--missing` see the fork up to date; the same merge changing an owned path
  is `OWNED_PATH_CHANGED` and the hint fixes it; a commit built on another
  project's history is `CROSS_PROJECT_HISTORY`, and a retry after an earlier
  refused push of the same project is fine; any push to `upstream` is refused.
  A merge with the upstream as its first parent (`git checkout -b x
  upstream/main && git merge main`, also behind a plain commit of its own) is
  `CROSS_PROJECT_HISTORY` with the store unchanged, while `git merge
  upstream/main` on the project's branch, a branch at an upstream commit and a
  plain commit on top of one are accepted.
- Objects: a push of fewer than 100 objects leaves loose objects and no new
  pack; a push of 120 files adds exactly one pack; with 49 packs in the store,
  the second large push takes it over 50 and the helper's automatic maintenance
  repacks it (note on stderr, the push whole); `CLADE_AUTO_MAINTAIN=0` and a push
  that moves no ref don't run it.
- A dirty clade workspace refuses the push and is left untouched.
- `git gc --prune=now` in the clone and `clade maintain --full` in the store:
  the clone keeps working and can push.

`test/integration/clone_target_test.go` checks that a clone never deletes or
overwrites a file it didn't make, with a `git-remote-clade` that puts files in
the target while the clone runs: a missing and an empty folder, `.`, a link to a
folder and a dangling one; two clones at once, 40 times; a taken name and another
name, with the clone failing and succeeding; a failed and a cancelled clone, of
the store and of a server. `internal/engine/clone_target_test.go` checks that
moving a clone into place replaces nothing.

`internal/engine/receive_test.go` also checks the loose/pack split (thin packs included) and `AutoMaintain`'s pack count, and covers what git can't provoke: a kill after
the object copy and before the compare-and-swap (ref and workspace unchanged,
objects present, retry succeeds), a failure between the workspace update and
the swap (workspace put back), `HEAD_MOVED` from a stale expected head (for a
delete too, also when the branch advances just before the lock), and the
ref rules. These use Go-only failure points on `Store`, which no flag or
variable reaches.

### Serving over the network (`clade serve`, roadmap 31)

Two layers. `internal/serve/serve_test.go` drives the handler over loopback HTTP with a
real store, token files and hand-made packs (built with git plumbing and, for the
thin and hostile ones, by writing pack bytes directly); `test/integration/serve_test.go`
starts the built `clade serve` as a process (loopback HTTP, and TLS with a
certificate generated in the test, trusted through `CLADE_CA_FILE`) and drives real git
through `clade clone clade+http(s)://…`. Covered:

- **Scope.** A token scoped to some projects lists, clones, fetches and pushes only those;
  a hidden and a nonexistent project get byte-identical `PROJECT_NOT_FOUND` answers
  (also through git); upstream is readable with its fork and nothing else is.
- **Isolation of fetch.** A want that is another project's commit, or doesn't exist,
  is refused with the same error; a have from another project is ignored: the pack is
  identical to one without that have.
- **Isolation of push.** A push whose tree names another project's blob by SHA, without
  sending it, is refused; a pack with a delta against another project's object (made
  by hand, valid once completed from the store) is refused; a commit built on another
  project's commit is refused; every refusal leaves the store's objects exactly as they were
  and no `quarantine-*` folder behind; in a push of two refs, one good and one refused,
  only the good ref's objects arrive.
- **No oracle.** Each of these is built twice, naming another project's object and one
  that exists nowhere, and the two answers must be the same bytes but for the name the
  client wrote: a tree entry (blob, and a subtree), a commit parent, a delta base, and
  the pushed tip; all are `CROSS_PROJECT_HISTORY`, with the store unchanged and no
  quarantine left. The same for fetch (a foreign and a made-up want, a foreign and a
  made-up have) and for refs (a project the token can't see and one that doesn't exist).
- **The same checks as a local clone.** Author, `Clade-*` trailer, ignored file, force push,
  owned path and symlink are run through a local clone and through the server and must
  give the same code, with the store unchanged.
- **Tokens.** Missing, unknown, expired and removed tokens (also mid-session, between two
  git commands) are `UNAUTHENTICATED`; a read-only token pushes `READ_ONLY_TOKEN`; a
  broken token file serves nobody; the file is 0600 and holds no secret; `token
  add|list|remove` and their errors; a token never appears in the server's log, a
  clone's config or files, or an error.
- **Limits and process.** A push over `--max-body` is `PAYLOAD_TOO_LARGE` (declared by its
  length, or cut while a body of unknown length is read); a request over `--max-concurrent`
  is `SERVER_BUSY`, which the helper's client (`internal/remotehelper/client_test.go`) retries
  4 times and then reports; that test also checks that the token travels only in the
  `Authorization` header, that redirects are not followed, and that plain `http` to a
  non-loopback host is refused before anything is sent; malformed requests are `INVALID_ARGUMENT`; non-loopback
  `--listen` without TLS refuses to start; `SIGTERM` lets a running request finish, then exits 0, and
  forces after the grace period.
- **End to end.** Clone, commit, push, fetch, pull, a new branch and its deletion, and a fork
  with its upstream, over HTTP and over TLS; the reflog, `log` and `changes` name the
  token's actor as the pusher; the TLS client refuses an unknown certificate.

`TestJSONEveryCommand` covers `serve token add`, `list` and `remove` (the secret masked) and the
startup refusal of `serve`; `serve` itself never ends by itself, so its
events are tested in the integration suite instead.

## 8. Benchmarks

Each benchmark uses a fixture **template**: a realistic small React/Vite app
of about 40 source files and about 300 KB, excluding `node_modules`. All
timings are for the whole `clade` process.

| Benchmark | Setup | Report |
|---|---|---|
| commit, small change | 1 project, change 1–5 files | p50 and p95 |
| parallel commits | N ∈ {1, 8, 64} branches at once | commits/s |
| status, clean | 300-file workspace, nothing changed | p50 (shows the index cache working) |
| log / diff summary | 500-commit history | p50 |
| fork | fork the template | time, and bytes added to the store |
| branch create | branch a 300-file project | p50 |
| merge, clean | 300-file project, 5 files changed on each side | p50 and p95 |
| pattern check | 50-line `.cladeprojects`, 1,000 candidates | time |
| storage, identical | 1,000 forks with no edits | store bytes vs 1,000 separate repos |
| storage, similar | 1,000 forks × 20 commits of small random edits, after `maintain --full` | store bytes vs separate repos |
| scale | 10,000 projects × 5 branches, nested up to 4 levels | `list` page, `info`, `branch list` |
| forks | one template with 100 children (`BenchmarkForks100Children` in `internal/engine`: current caches, no caches, and `--missing`); 1,000 projects for `--templates` (`BenchmarkForksTemplates1000`) | time per call; targets under 1 s and under 2 s with current caches |
| changes poll | 10,000 branches, none or one changed (`BenchmarkChangesPoll10000` in `internal/engine`, in-process; also timed as a whole process) | time per call; target under 200 ms |

Results are written to `benchmarks/RESULTS.md` with the machine, OS and git
version.

## 9. Phase 1 acceptance criteria

Phase 1 is done when all of these hold:

- [ ] All 20 commands work as specified in 02, with the output formats and
      exit codes of 05.
- [ ] Every error code in 03 is produced by at least one test.
- [ ] Every test in §2–§7 passes under `-race` on Linux, and §2–§6 also pass
      on macOS.
- [ ] The 04 §7 performance targets are met on the reference machine
      (documented in `RESULTS.md`).
- [ ] Storage: 1,000 similar forks take **at least 10× less** space than
      1,000 separate repos with the same history.
- [ ] Code coverage of `internal/...` and `cmd/clade` is at least 80%.
- [ ] An agent smoke test passes. A scripted, LLM-free agent drives only
      `clade` commands and follows `hint:` lines, without special-case code:
      fork → branch create → edit → status → diff → commit → merge (clean) →
      second branch with a conflicting edit → merge (exit 4) → resolve →
      commit → bad edit → log → restore.
