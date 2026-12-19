# 20 — Lineage and `clade forks`

Status: **done** · Size: **M** · Depends on: nothing · Milestone 2 (genes)

## Why

Forking is the main reason to use GitClade, but today a fork never hears
from its template again, and nothing answers "which apps came from this
template, and who is out of date?" This spec defines **lineage**: who a
project's parent is, and how to ask about a family. Specs 21–23 build on it.

**What is built.** Everything below works now. Three states were first
left to later specs: `updating` (an update in progress; filled by spec 21),
`on branch <b>` (a branch left by a rollout) and the rollout reason in `not
updated` (both filled by spec 22). They come from internal seams, `updateInProgress` in
`lineage_seams.go` and `updateBranch` and `rolloutReason` in
`rollout_record.go`. `skipped` and `emancipated` are read from history, and
`forks`, `info` and `log` recognise the `update`, `update-skip`, `emancipate`
and `rejoin` commits even where no command writes them yet (`emancipate` and
`rejoin` wait for spec 23; tests make them with plain git). The merged text of this spec is in `02-commands.md`, `clade
forks`; where it differs from the first plan, the notes below say why.

## Terms

| Term | Meaning |
|---|---|
| **Parent** | The project and branch a project was forked from, as recorded in its fork commit's `Clade-Forked-From`. Every fork has exactly one parent, forever. |
| **Upstream** | The parent, **while the project follows it**. An emancipated project (spec 23) has a parent but no upstream. |
| **Child / fork** | A project whose parent is a given project. |
| **Template** | Any project that has at least one child. Templates are not marked specially. |
| **Behind** | Commits on the upstream branch head that aren't in the child's `main`. Pure git ancestry: `rev-list --count <child-main>..<upstream-head>`. |

## The lineage rule: history is the source of truth

A project's lineage is read from **its own `main` history**, walking
first-parent from the head:

1. The first commit found with `Clade-Op: emancipate` or `rejoin` decides
   (the newest wins). `emancipate` → the project is emancipated: it has no
   upstream. `rejoin` → it follows its parent again. Keep walking only to
   find the parent.
3. The first commit with `Clade-Op: fork` → its `Clade-Forked-From` gives the
   parent `<project>@<branch>@<sha>`. Stop.
4. Reaching a root commit without a fork commit → not a fork (no parent).

Why first-parent works: every clade merge and update keeps the target as the
first parent, so the first-parent chain of `main` only ever runs through this
project's own commits until its fork commit. Pushed commits (spec 30) can't
carry `Clade-*` trailers, so they can't fake a fork, emancipate or rejoin.

### Lineage cache

Walking every project's history for every `forks` call would be slow. The
result is cached in `.store/lineage/<project>.json`:

```json
{ "fork_commit": "<sha>", "parent": {"project": "templates/react", "branch": "main", "commit": "<sha>"},
  "emancipated": null, "checked_head": "<sha>" }
```

- `emancipated` is `{commit, at, actor, reason}` or null.
- The cache is valid while `checked_head` is **on the first-parent chain** of
  the current `main` head **and** no commit in `checked_head..head`
  (first-parent) has the op `fork`, `emancipate` or `rejoin` (`update` and
  `update-skip` don't change lineage). Checking that is one bounded `git log`
  over new commits only, and no git call when `main` hasn't moved. (The first
  plan said "an ancestor"; that is not enough: a fast-forward of a branch
  that had merged `main` in leaves the old head only as a second parent, and a
  cache naming an emancipate commit there would outlive it.)
- `create`, `fork`, `emancipate` and `rejoin` write it (temp, `fsync`,
  rename) after their ref update (`emancipate` and `rejoin` arrive with spec
  23). `forks` and `info` also bring a cache up to date when they had to
  check it (without `fsync`: see Performance), which is the one write a read-only command makes: it can't change
  an answer and a lost race is harmless. A missing, stale, unreadable or
  malformed cache is rebuilt by walking; it is never trusted over history.
- `verify` and `maintain` don't take the cache's word for anything: they walk
  history and compare. `verify` reports a cache that disagrees
  (`stale_lineage`, info) and `maintain` rewrites it (`lineage refreshed: N`).
  The automatic maintenance after a write skips this, to stay cheap.

## Command: `clade forks`

```text
clade forks <project> [-b <branch>] [--recursive] [--behind] [--include-emancipated]
            [--include-deleted] [--limit <n>] [--cursor <c>]
clade forks <project> --missing <rev> [-b <branch>] [--recursive] [--all]
            [--limit <n>] [--cursor <c>]
clade forks --templates [--limit <n>] [--cursor <c>]
```

Lists the children of `<project>` whose parent branch is `-b` (default
`main`). Read-only, no lock.

```text
PROJECT              FORKED AT      BEHIND  STATE          UPDATED
apps/churn-board     d216f15aa7b5   0       follows        2026-12-10T10:00:00Z
apps/hr-portal       1a2b3c4d5e6f   7       updating       2026-12-02T16:02:11Z
apps/sales-dash      9c41e07ab2d3   3       follows        2026-12-11T09:14:52Z
3 forks: 1 up to date, 2 behind
```

- `FORKED AT`: the parent commit the fork started from.
- `BEHIND`: as defined above, capped at 1000 (shown `1000+`; JSON `1000` with
  `behind_capped`). `-` when it doesn't apply: emancipated, deleted, or a
  fork whose parent branch has been deleted.
- `STATE`: `follows`, `updating` (an update merge is in progress on `main`,
  spec 21), `emancipated` (only with `--include-emancipated`), `deleted`
  (only with `--include-deleted`).
- `UPDATED`: time of the child's `main` head (for a deleted one, of its
  deletion).
- `--behind`: only children with `BEHIND > 0`.
- `--recursive`: also grandchildren and deeper, shown with a `DEPTH` column.
  A grandchild's `BEHIND` is against **its own** upstream, not the top
  template; a fix reaches it in two hops (template → child → grandchild).
  Deeper levels follow the parent project on any branch, and an emancipated
  child's own forks are still listed (the child itself only with
  `--include-emancipated`). Rows come in tree order, each project right after
  its parent.
- `--include-deleted` rows are found from the tombstones of the deleted
  project's `main`, not from the cache (the path may be in use again by
  another project); they are leaves with no `BEHIND`.
- Paging and `--limit` (default 200, at most 1000) as `list` does, in the
  order above; `--cursor` is opaque. The same flags page `--missing` and
  `--templates`.
- When emancipated children are left out, a `note:` on stderr says how many.

### `--missing <rev>`: who still lacks this fix

`<rev>` must resolve in `<project>` (reachability rule, 01 §4). For each
child, the state is the first that applies:

| State | Meaning |
|---|---|
| `has it` | `<rev>` is an ancestor of the child's `main`, brought in by an update or a pushed merge. Children in this state are **not listed** unless `--all`. |
| `skipped` | The first update commit that brought `<rev>` in was an `update-skip` (spec 21). Shows its date, actor and reason (the commit's message body). Read from history, so it works now. |
| `updating` | An update merge with `<rev>` in its source is in progress on `main`. |
| `on branch <b>` | A branch of the child has the update in progress or finished but not merged (left by a rollout's `--conflicts-to-branch`, spec 22). |
| `emancipated` | The child doesn't follow its parent. Shows its date and reason. |
| `not updated` | None of the above; with the last rollout's reason when one is recorded (spec 22), for example `DIRTY_WORKSPACE`. |

```text
clade forks templates/react --missing e5f6a7b8

PROJECT          STATE
apps/hr-portal   updating (conflict, 2 files) since 2026-12-12 by agent:fixer-3
apps/old-crm     not updated (DIRTY_WORKSPACE in rollout 2026-12-12T10:00Z)
apps/legacy-ui   skipped 2026-12-12 by user:sahil: "uses webpack, not Vite"
apps/tiny-tool   emancipated 2026-11-30: "full redesign"
4 of 82 forks don't have e5f6a7b8
```

That list is a security sign-off: every child appears until it has the
commit or has declined it on the record. `skipped` counts as missing.
`--behind`, `--include-emancipated` and `--include-deleted` are usage errors
with `--missing`. The summary counts every child (and with `--recursive`
deeper ones), not the page.

### `--templates`: the whole fleet

```text
TEMPLATE             FORKS  UP TO DATE  BEHIND  UPDATING  EMANCIPATED
templates/react      82     74          6       2         1
templates/vue        41     41          0       0         0
```

Every project with at least one (non-deleted) child, by direct children,
whatever their parent branch. `FORKS` counts all those children; `UP TO DATE`
and `BEHIND` split the ones that follow the template, `UPDATING` (spec 21) is
part of `BEHIND`, and `EMANCIPATED` is separate, so
`FORKS = UP TO DATE + BEHIND + EMANCIPATED` except that a child whose parent
branch was deleted counts only in `FORKS`. It takes no project, no `-b` and no
other flag than `--limit` and `--cursor`.

## Errors (new)

None. `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND` as usual.

## JSON

- `forks`: per child `project`, `depth`, `parent` `{project, branch}`,
  `forked_at`, `behind`, `behind_capped`, `state`, `updated`, `emancipated`
  (`{commit, at, actor, reason}` when set). Then `next_cursor`.
- `--missing`: per child `project`, `depth`, `state` (`has_it`, `skipped`,
  `updating`, `on_branch`, `emancipated`, `not_updated`), `since`, `actor`,
  `reason`, `branch`, `conflicts` (count). Then a summary object
  `{summary: {missing, total}, commit}` (the full SHA of `<rev>`), and
  `next_cursor` last when more is left.
- `--templates`: per template `project`, `forks`, `up_to_date`, `behind`,
  `updating`, `emancipated`.

## Changes to existing specs

- `info` (02): adds `parent:` and `upstream:` lines (or `upstream: none
  (emancipated <date> by <actor>: "<reason>")`, the form spec 23 asks for),
  and `forks: N` when the project is a template.
  JSON adds `parent`, `upstream`, `emancipated`, `forks`.
- `log` (02): recognises the new ops `update`, `update-skip`, `emancipate`,
  `rejoin` and their trailers (`--full` prints `updated from:` and
  `emancipated from:`; JSON has `updated_from` and `emancipated_from`).
- 01 §5: `Clade-Op` gains `update | update-skip | emancipate | rejoin`;
  new trailers are listed in the roadmap README.
- `verify`: `stale_lineage` (info).

## Performance

- Building the family of a template reads one cache file per project and
  counts every child's `BEHIND` in one `for-each-ref` with
  `%(ahead-behind:<head>)` per parent branch (git 2.41 or later). Target:
  `forks --templates` on 1,000 projects in under 2 s; `forks <t>` with 100
  children in under 1 s. Measured in-process on an Apple M1
  (`BenchmarkForks100Children`, `BenchmarkForksTemplates1000`): 50 ms with
  current caches and 73 ms with none for 100 children; 120 ms and 0.21 s for
  `--templates` on 1,000 projects.
- A cold read (caches lost: a fresh clone of the store, `maintain`, first
  use) used to take 5.9 s for 1,000 projects (0.65 s for 100 children). Two
  things were slow, measured by timing the pieces: one `git log` process per
  project (about 16 ms each), and the write-back of each cache, whose
  `fsync` of the file and of the folder cost about 5 ms apiece and did not
  run in parallel (about 5 s of the 5.9). Now a whole-fleet read (`forks`,
  `forks --templates`, `maintain`, `verify`, and the tombstone walk of
  `--include-deleted`) walks every project through at most `lineageWorkers`
  (8) long-running `git cat-file --batch` processes (`git.CommitReader`,
  `lineageBatch` in `internal/engine/lineage_batch.go`): one commit at a time
  along first parents, stopping at each project's fork commit, so memory is
  the commits in flight and projects that share a head are walked once. The
  decision is the same state machine as the per-project walk (`lineageWalk`),
  and the cache validity rule is the same walk bounded by
  `lineageCheckLimit`. A cache that is current still costs no git process.
  The bulk write-back of caches skips `fsync` (the rename stays atomic): a
  cache is only a saved walk, and a file a crash left empty or torn fails
  decoding and is rebuilt from history like a missing one. Single-project
  writers (`create`, `fork`, `emancipate`, `rejoin`, `update`) keep `fsync`.
  `TestLineageBatchMatchesPerProject` compares the batched path with the
  per-project one on a fleet with forks of forks, emancipated, rejoined,
  updated, skipped and deleted projects.
- `--missing` finds the children that have `<rev>` with one
  `for-each-ref --contains`, and only for those looks for an `update-skip`
  (one `git log` and a few `merge-base --is-ancestor` each). 100 children:
  about 0.45 s.

## Tests

- Fork, fork of a fork, and a project created without a fork: parents right.
- First-parent walk is not fooled by a merge from a branch, by an update
  merge, or by the template's own fork commit further back.
- Cache deleted, corrupted, or stale after new commits: same answers.
- `--missing` states, each produced by a real scenario.
- Deleted children hidden unless `--include-deleted`.

Done: these are in `internal/engine/lineage_test.go`,
`internal/engine/forks_test.go`, `cmd/clade/forks_test.go` and
`cmd/clade/json_test.go`, with the benchmarks in
`internal/engine/forks_bench_test.go`.
