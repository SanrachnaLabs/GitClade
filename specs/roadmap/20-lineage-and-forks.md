# 20 — Lineage and `clade forks`

Status: **planned** · Size: **M** · Depends on: nothing · Milestone 2 (genes)

## Why

Forking is the main reason to use GitClade, but today a fork never hears
from its template again, and nothing answers "which apps came from this
template, and who is out of date?" This spec defines **lineage**: who a
project's parent is, and how to ask about a family. Specs 21–23 build on it.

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

1. The first commit found with `Clade-Op: emancipate` → the project is
   emancipated; it has no upstream. Keep walking only to find the parent.
2. The first commit found with `Clade-Op: rejoin`, before any emancipate
   → the project follows its parent again. Keep walking.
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
- The cache is valid while `checked_head` is an ancestor of the current
  `main` head **and** no commit in `checked_head..head` (first-parent) has a
  lineage op. Checking that is one bounded `rev-list` over new commits only.
- `fork`, `emancipate` and `rejoin` write it (temp, `fsync`, rename) after
  their ref update. A missing, stale or unreadable cache is rebuilt by
  walking; it is never trusted over history.
- `verify` reports a cache that disagrees with history (`stale_lineage`,
  info) and `maintain` refreshes it.

## Command: `clade forks`

```text
clade forks <project> [-b <branch>] [--recursive] [--behind] [--include-emancipated]
            [--include-deleted] [--limit <n>] [--cursor <c>]
clade forks <project> --missing <rev> [--recursive] [--all]
clade forks --templates
```

Lists the children of `<project>` whose parent branch is `-b` (default
`main`). Read-only, no lock.

```text
PROJECT              FORKED AT      BEHIND  STATE          UPDATED
apps/sales-dash      9c41e07ab2d3   3       follows        2026-12-11T09:14:52Z
apps/hr-portal       1a2b3c4d5e6f   7       updating       2026-12-02T16:02:11Z
apps/churn-board     d216f15aa7b5   0       follows        2026-12-10T10:00:00Z
3 forks: 1 up to date, 2 behind
```

- `FORKED AT`: the parent commit the fork started from.
- `BEHIND`: as defined above, capped at 1000 (shown `1000+`).
- `STATE`: `follows`, `updating` (an update merge is in progress on `main`,
  spec 21), `emancipated` (only with `--include-emancipated`), `deleted`
  (only with `--include-deleted`).
- `UPDATED`: time of the child's `main` head.
- `--behind`: only children with `BEHIND > 0`.
- `--recursive`: also grandchildren and deeper, shown with a `DEPTH` column.
  A grandchild's `BEHIND` is against **its own** upstream, not the top
  template; a fix reaches it in two hops (template → child → grandchild).
- Paging and `--limit` (default 200) as `list` does.

### `--missing <rev>`: who still lacks this fix

`<rev>` must resolve in `<project>` (reachability rule, 01 §4). For each
child, the state is the first that applies:

| State | Meaning |
|---|---|
| `has it` | `<rev>` is an ancestor of the child's `main`, brought in by an update or a pushed merge. Children in this state are **not listed** unless `--all`. |
| `skipped` | The first update commit that brought `<rev>` in was an `update-skip` (spec 21). Shows its date, actor and reason. |
| `updating` | An update merge with `<rev>` in its source is in progress on `main`. |
| `on branch <b>` | A branch of the child has the update in progress or finished but not merged (left by a rollout's `--conflicts-to-branch`, spec 22). |
| `emancipated` | The child doesn't follow its parent. |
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
commit or has declined it on the record.

### `--templates`: the whole fleet

```text
TEMPLATE             FORKS  UP TO DATE  BEHIND  UPDATING  EMANCIPATED
templates/react      82     74          6       2         1
templates/vue        41     41          0       0         0
```

Every project with at least one (non-deleted) child, by direct children.

## Errors (new)

None. `PROJECT_NOT_FOUND`, `BRANCH_NOT_FOUND`, `REVISION_NOT_FOUND` as usual.

## JSON

- `forks`: per child `project`, `depth`, `parent` `{project, branch}`,
  `forked_at`, `behind`, `behind_capped`, `state`, `updated`, `emancipated`
  (`{commit, at, actor, reason}` when set). Then `next_cursor`.
- `--missing`: per child `project`, `state`, `since`, `actor`, `reason`,
  `branch`, `conflicts` (count). Then a summary object `{missing, total}`.
- `--templates`: per template `project`, `forks`, `up_to_date`, `behind`,
  `updating`, `emancipated`.

## Changes to existing specs

- `info` (02): adds `parent:` and `upstream:` lines (or `upstream: none
  (emancipated <date>)`), and `forks: N` when the project is a template.
  JSON adds `parent`, `upstream`, `emancipated`, `forks`.
- `log` (02): recognises the new ops `update`, `update-skip`, `emancipate`,
  `rejoin` and their trailers.
- 01 §5: `Clade-Op` gains `update | update-skip | emancipate | rejoin`;
  new trailers are listed in the roadmap README.
- `verify`: `stale_lineage` (info).

## Performance

- Building the family of a template reads one cache file per project and
  runs one `rev-list --count` per child. Target: `forks --templates` on 1,000
  projects in under 2 s; `forks <t>` with 100 children in under 1 s.
- `--missing` uses `merge-base --is-ancestor` per child, batched where git
  allows.

## Tests

- Fork, fork of a fork, and a project created without a fork: parents right.
- First-parent walk is not fooled by a merge from a branch, by an update
  merge, or by the template's own fork commit further back.
- Cache deleted, corrupted, or stale after new commits: same answers.
- `--missing` states, each produced by a real scenario.
- Deleted children hidden unless `--include-deleted`.
