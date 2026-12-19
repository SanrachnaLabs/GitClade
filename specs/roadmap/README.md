# Roadmap specs

What GitClade builds after Phase 1, one spec per feature, in the order to
build them. The Phase 1 specs (`specs/00`–`06`) describe what exists today
and stay the reference for it. Each roadmap spec lists the **changes to
existing specs** it brings; those are folded into `00`–`06` when the feature
ships, and the roadmap spec is then marked **done**.

Plain-language background: `docs/mockups/plain-words.html` (everything as a
family tree) and `docs/mockups/next-steps.html` (the technical tour).

## The idea in one paragraph

Every project should feel like an ordinary git repo to whoever works on it,
person or agent. What GitClade adds on top is what a normal repo can't do:
**genes**, everything a project inherits from its parent template (its
history, and the fixes and upgrades that keep flowing down), plus a fleet
that shares one store, one set of safety checks and one audit trail.

## Build order

| # | Spec | Size | Needs | What it unlocks |
|---|---|---|---|---|
| **Milestone 1: getting apps out** (pilot blocker) |||||
| 10 | [Export and `clade ref`](10-export-and-ref.md) | S | | Deploys and CI can read any project at any version. ✓ done |
| 12 | [Change feed: `clade changes`](12-changes-feed.md) | M | | Deploy services learn when `main` moves. ✓ done |
| 11 | [Push to an outside repo](11-push-remote.md) | M | | A project can move out to GitHub with its history. ✓ done |
| 43 | [Linux support and where a store can live](43-linux-and-hosting.md) | S | | CI on Linux; refuse network filesystems; README answers. Not planned. |
| **Milestone 2: genes** (why people pick GitClade) |||||
| 20 | [Lineage and `clade forks`](20-lineage-and-forks.md) | M | | Who came from whom; who's behind; who lacks a fix. ✓ done |
| 21 | [`clade update`](21-update.md) | L | 20 | One project takes its template's changes; `--skip` declines one. ✓ done |
| 22 | [Rollout to every fork](22-rollout.md) | L | 20, 21 | One command updates a whole family, safely. ✓ done |
| 23 | [Emancipation](23-emancipation.md) | M | 20, 21 | Owned paths; stop following a parent; rejoin. ✓ done |
| **Milestone 3: git-native view** |||||
| 30 | [`clade clone` and the `clade::` remote](30-git-native-clone.md) | L | 20, 23 | Agents use plain git; every push passes clade's checks. ✓ done |
| **Milestone 4: reach** |||||
| 31 | [`clade serve`](31-serve.md) | L | 30 | Agents on other machines; real per-project isolation. ✓ done |
| **Milestone 5: hardening** (not planned) |||||
| 41 | [Symlinks inside a project](41-symlinks.md) | S | | Real templates import without hand-editing. Not planned. |
| 40 | [Protected `main`](40-protected-main.md) | S | | Sensitive projects change only through reviewed branches. Not planned. |
| 42 | [Performance](42-performance.md) | M | | Commit p95 from 316 ms to 150 ms; fewer processes. Can run in parallel with anything. Not planned. |
| — | [Later: ideas not planned yet](50-later.md) | | | `propose` upstream, spotting shared changes, remote CLI, docs site. |

Why this order: the pilot team can't deploy anything until Milestone 1
exists, so it goes first even though it's the least exciting. Genes come
before the git-native view because a clone's `upstream` remote and its push
checks (owned paths, upstream merges) are defined by specs 20–23. Specs 40–43
were dropped on 2026-12-19; they stay here for reference only.

## Rules every roadmap spec keeps

These come from Phase 1 and don't change:

- **History is never rewritten.** No force pushes, no amended commits in the
  store, no rebases. Even emancipation adds a commit.
- **The ref update is the commit point** (04 §6). Objects and workspaces
  first, compare-and-swap on the ref last.
- **Same locks, same order** (04 §2): creation → project → branch name →
  branch. New commands take only these.
- **Errors say what to run next** (03), with stable codes, and `--json`
  gives the same result as JSON lines (05 §7).
- **Store rules win over project files**: `.store/ignore` over `.gitignore`;
  `.store/protect` and `.store/serve/tokens.json` are operator files, never
  versioned.
- **Agents never see raw git errors**, except under `GIT_FAILED` and the
  remote push errors of spec 11.

## New names introduced by the roadmap

### Commit trailers and ops (01 §5)

| Trailer | Written by | Spec |
|---|---|---|
| `Clade-Op: update` / `update-skip` | `update`, rollouts | 21, 22 |
| `Clade-Updated-From: <project>@<branch>@<sha>` | `update` | 21 |
| `Clade-Op: emancipate` / `rejoin` | `emancipate`, `rejoin` | 23 |
| `Clade-Emancipated-From: <project>@<branch>` | `emancipate` | 23 |

Pushed commits (spec 30) carry **no** `Clade-*` trailers. Their actor is
their author name.

### Files in the store

| Path | Spec |
|---|---|
| `.store/changes/<id>.snap` | 12 |
| `.store/lineage/<project>.json` (cache) | 20 |
| `.store/rollouts/<template>/<unixNano>.json` | 22 |
| `.store/protect` | 40 |
| `.store/serve/tokens.json` | 31 |
| `.store/cache/git.json` | 42 |
| `<project>/.clade-own` (versioned, in the project) | 23 |

### Error codes

| Code | Spec |
|---|---|
| `EXPORT_TARGET_EXISTS` | 10 |
| `REMOTE_REJECTED`, `REMOTE_AUTH_FAILED`, `REMOTE_UNREACHABLE` (retry) | 11 |
| `CURSOR_EXPIRED` | 12 |
| `NO_UPSTREAM`, `EMANCIPATED` | 21 |
| `ROLLOUT_INCOMPLETE` (retry if only `LOCKED`) | 22 |
| `INVALID_OWN_FILE` | 23 (built with 21) |
| `OWNED_PATH_CHANGED` | 23, built with 30 |
| `CLONE_TARGET_EXISTS`, `CLONE_TARGET_NOT_ALLOWED`, `NON_FAST_FORWARD`, `UPSTREAM_READ_ONLY`, `REF_NOT_ALLOWED`, `CROSS_PROJECT_HISTORY`, `INVALID_AUTHOR`, `TRAILER_NOT_ALLOWED`, `IGNORED_FILE_PUSHED` | 30 |
| `UNAUTHENTICATED`, `READ_ONLY_TOKEN`, `PAYLOAD_TOO_LARGE`, `SERVER_BUSY` (retry) | 31 |
| `MAIN_PROTECTED` | 40 |
| `UNSUPPORTED_FILESYSTEM` | 43 |

### Commands

Phase 1 has 22 commands. The roadmap adds `export`, `ref`, `push`,
`changes`, `forks`, `update`, `emancipate`, `rejoin`, `clone`, `serve`
(with `serve token …`), and the `git-remote-clade` helper. Existing commands
gain `merge --expected-from` (spec 40) and new fields in `info` and `log`
(specs 20, 23, 30).

## How to build one

1. Read the spec and the Phase 1 sections it names.
2. Write the tests listed under **Tests** first; they're the acceptance
   criteria together with **Done when**.
3. Build it, with help text and `--json` from the start (05 §6 checklist).
4. Fold the spec's **Changes to existing specs** into `00`–`06`, update the
   README, and mark the spec **done** in the table above.
