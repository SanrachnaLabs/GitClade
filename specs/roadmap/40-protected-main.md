# 40 — Protected `main`

Status: **not planned** (dropped 2026-12-19) · Size: **S** · Depends on: nothing (21, 30 add rules) · Milestone 5

## Why

For sensitive projects (payroll, anything customer-facing), changes should
reach `main` only through a branch that someone looked at, never by a
direct commit. This is a **process guardrail**, not access control: clade
has no identities it can verify (actors are self-declared, 00).

## Configuration

`.store/protect`, gitignore syntax over **project paths**, edited by the
operator (like `.store/ignore`, it isn't versioned):

```gitignore
apps/payroll-*
teams/finance/**
!teams/finance/apps/sandbox
```

Read on every write that touches `main`; a missing file protects nothing. A
file that doesn't parse fails those writes with `INVALID_PATTERN_FILE`,
naming the line (fail closed).

## Rules for a protected project's `main`

| Operation | Allowed? |
|---|---|
| `commit` on main | **No.** `MAIN_PROTECTED`. This includes finishing a conflicted merge on main: resolve conflicts on the branch instead (merge `main` into it first). |
| `restore` on main | **No.** |
| `merge <branch>` into main, fast-forward or clean | Yes, with `--expected-head` **and** `--expected-from <sha>` (the branch head that was reviewed). Without them: `MAIN_PROTECTED` with a hint showing both values. A merge that would conflict is refused, not left with markers. |
| `update` (spec 21) into main | Clean only. A would-be conflict is refused; run it on a branch (`update -b <branch>`) and merge after review. |
| Rollout (spec 22) | Clean updates land. Conflicts follow the chosen policy except `--leave-conflicts`, which is treated as the default (left unchanged) for protected projects, with a note. |
| `emancipate`, `rejoin` | Yes (no file changes). |
| Git-native push to main (spec 30) | **No.** Push a branch instead. |
| `delete` | Unchanged (needs `--confirm`). |

`--expected-from` is new on `merge` for every project: it fails with
`HEAD_MOVED` (retryable) if `<from>`'s head isn't the given commit. It's what
makes "merge what was reviewed" exact for unprotected projects too.

## Errors (new)

| Code | Retry | When | Hint |
|---|---|---|---|
| `MAIN_PROTECTED` | | A refused operation on a protected main | "`<project>` has a protected main. Work on a branch: `clade branch create <project> <name>`, then `clade merge <project> <name> --expected-head <main> --expected-from <branch head>` after review." |

## JSON

`info` adds `protected: true|false`. The `MAIN_PROTECTED` error adds
`project`, `rule` (the matching line).

## Tests

- Each row of the table, both protected and unprotected.
- Pattern file with `!` exclusion.
- Unparseable `.store/protect`: writes to main fail closed; other branches
  unaffected.
- `--expected-from` mismatch: `HEAD_MOVED`.

## Done when

On a protected project, `main` only ever moves by a conflict-free merge of
an exact, named branch commit, or a clean template update.
