# GitClade code review

Reviewed local `main` at `61bc234`.

## P1 findings

### Export can delete unrelated files

Cleanup recursively removes any sibling whose name starts with `<target>.clade-tmp-` and whose modification time is over 24 hours old. Exporting to `output` deleted a pre-existing `output.clade-tmp-personal` directory in a disposable store. Restrict cleanup to artifacts the exporter can identify as its own. [Export cleanup](../internal/engine/export.go#L528)

### Maintenance can immediately purge a newly deleted branch’s workspace

Branch deletion renames the workspace into trash and preserves its old modification time. Maintenance uses that time for retention. In a disposable store, the next maintenance run removed a just-deleted branch’s ignored `.env` file. Start trash retention at deletion time. [Branch deletion](../internal/engine/branches.go#L334) · [Trash cleanup](../internal/engine/maintenance.go#L101)

### A stale network push can delete a branch that has advanced

The server passes the client’s expected head to `Receive`, but the deletion path discards it. `DeleteBranch` then locks the branch and deletes its current head. Check the client’s expected head under that same lock before moving the workspace or ref. [Push deletion path](../internal/engine/receive.go#L127) · [Branch locking and head lookup](../internal/engine/branches.go#L281)

## P2 findings

### Concurrent clones can interfere with each other’s cleanup

Local and remote clones check the destination, then use `MkdirAll` without claiming exclusive ownership. On failure, cleanup removes the destination or all of its contents. Two concurrent local clones were observed to both fail and leave no checkout. Build in a private directory and publish the finished clone as the final step. [Local clone](../internal/engine/clone.go#L104) · [Cleanup](../internal/engine/clone.go#L255) · [Remote clone](../internal/remotehelper/clone.go#L91)

### A canceled push can leave the workspace ahead of its ref

If cancellation occurs after checkout and before the ref update, rollback reuses the canceled context. The Git executor rejects that context before running the rollback. Use a bounded cleanup context while the branch lock is still held, and confirm the ref outcome before reverting the workspace. [Push update and rollback](../internal/engine/receive.go#L308) · [Executor cancellation](../internal/git/executor.go#L143)

### A refused network push can leave objects in the shared store

Objects are copied out of quarantine before the branch lock, head recheck, and dirty-workspace check. A push rejected by one of those checks can leave objects or a pack behind. This violates the documented quarantine guarantee. Keep objects quarantined until the locked workspace and ref checks succeed. [Object copy](../internal/engine/receive.go#L212) · [Quarantine guarantee](../internal/engine/serve.go#L240)

## P3 finding

### `cat` pagination can return an offset that never advances

Reading a file beginning with `é` using `--max-bytes 1` returned empty content, `end: 0`, and `truncated: true`. A client following the continuation offset repeats the same page indefinitely. Return a clear error when the next character cannot fit. [UTF-8 truncation](../internal/engine/browse.go#L94)

## Verification

`go vet`, focused engine tests, installer syntax, and docs link checks passed. The export, trash retention, clone concurrency, and UTF-8 pagination reproductions used disposable stores. The remaining findings are based on inspection of the code paths cited above.
