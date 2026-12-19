---
title: Repository architecture
description: Follow a GitClade command from its entry point to the workspace, Git objects, and refs it reads or writes.
---

GitClade is a Go CLI backed by a bare Git repository. Each project has a main branch, optional named branches, and a workspace and index for every live branch. The repository shares objects across projects. The engine decides which refs and revisions each operation can use.

## Where the code lives

| Area | Responsibility |
| --- | --- |
| `cmd/clade` | Command dispatch, flags, text and JSON output, and exit status. |
| `internal/engine` | Project, branch, and workspace operations. Template updates, rollouts, exports, and maintenance live here. |
| `internal/git` | Executes Git with explicit repository and workspace settings, parses Git output, and implements ref and object operations. |
| `internal/lock` | Advisory file locks for coordinating writers and maintenance across processes. |
| `internal/patterns`, `internal/ownfile`, `internal/validate` | Project selection, owned-file rules, and input validation. |
| `internal/remotehelper`, `internal/serve`, `internal/serveproto` | The Git remote helper, HTTP server, and the protocol they share. |
| `internal/clierr` | Error codes, hints, and structured error output shared by the CLI and remotes. |
| `specs`, `test/integration` | Behavior contracts and tests that exercise the built CLI with real Git. |

## Follow a commit

1. The CLI parses flags, opens the store, and passes the actor, project, branch, and commit options to the engine.
2. The engine acquires the workspace locks and reads the current branch head under those locks.
3. Git stages the workspace into the branch index. The engine applies the store's ignore rules and checks the resulting entries before writing a tree.
4. The engine writes a commit object and updates the ref using the old head as the expected value. The ref update is the commit point.

A committed read such as `clade cat` resolves a revision in the selected project's history and reads a Git object. A workspace operation such as `clade status` also examines the files on disk and acquires the workspace locks it needs. See [history and safety](/concepts/history-and-safety/) and [agents and concurrency](/concepts/agents-and-concurrency/).

## Follow a clone or push

When Git invokes the executable as `git-remote-clade`, it enters the helper instead of the CLI parser. A local clone uses the store as a Git object alternate. A network clone downloads a pack through `clade serve`. Both routes use the engine's receive path to apply supported pushes. See [plain Git](/guides/plain-git/) and [serving over the network](/guides/serving/).

## Durable state and derived state

Git refs and objects hold committed history. Workspace files can also hold uncommitted work and ignored files, so a backup of the bare repository only covers the committed part. Lineage caches are rebuilt from history when necessary. Change-feed cursors depend on saved snapshots and can expire when maintenance evicts them. See the [storage layout](/reference/storage-layout/) and [maintenance](/guides/maintenance/) for the on-disk state and recovery commands.
