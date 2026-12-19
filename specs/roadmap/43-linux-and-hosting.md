# 43 — Linux support and where a store can live

Status: **not planned** (dropped 2026-12-19) · Size: **S** · Depends on: nothing · Milestone 1

## Why

Linux is the production target (00), but everything so far was tested on
macOS. A pilot team's infrastructure people will also ask where the store
can live and how agents in containers reach it. Those answers belong in the
README, backed by checks in the code.

## 43a. Linux CI

- Run the full test suite (unit, behaviour, CLI, security, concurrency and
  crash tests, 06) on `ubuntu-latest` (ext4) beside macOS on every push and
  pull request.
- Install git ≥ 2.45 in CI (the git-core PPA on Ubuntu, or build from
  source and cache it); fail the job if the version is too old.
- Add an XFS job (a loop-mounted XFS image) if it's cheap; it is the second
  most common production filesystem.
- Re-run the benchmarks on Linux and add the results to the README beside
  the macOS ones.

## 43b. Refuse unsafe filesystems

flock-based locking (04 §2) and git's own locking aren't reliable on
network filesystems. On `init` and on every write command, clade checks the
filesystem of `<root>/.store` with `statfs(2)` and refuses known network
filesystems with `UNSUPPORTED_FILESYSTEM`: NFS, SMB/CIFS, AFS, 9p, FUSE-based
network mounts (sshfs, s3fs, gcsfuse), and macOS `smbfs`/`nfs`/`webdav`.
The magic numbers are listed in code with a test per platform. The result
is cached per process. There is no override flag. Remote agents use
`clade serve` (spec 31).

| Code | When | Hint |
|---|---|---|
| `UNSUPPORTED_FILESYSTEM` | The store is on a network filesystem | "Move the store to a local disk. Agents on other machines can use `clade serve`." |

## 43c. Document where the store can live

A README section answering, plainly:

- **One machine, local disk.** ext4, XFS, Btrfs, APFS.
- **Containers on the same host: yes,** through a bind mount of the whole
  store root. They share one kernel, so locks work. Requirements: every
  container runs as the same UID, or all share a group with the store
  created group-writable (`clade init --shared-group`: `umask 002`, setgid
  folders). Paths inside containers may differ; clade only uses paths
  relative to the root, except `clade.root` in git-native clones (spec 30),
  which must be the path *inside* the container that clones.
- **Network filesystems: no,** and clade refuses them (43b).
- **Agents on other machines:** `clade serve` (spec 31).
- **Backups:** `git push --mirror` from `.store/repo.git`, plus a copy of
  `.store/clade.json`, `.cladeprojects`, `.store/ignore` and
  `.store/protect`. Workspaces are rebuilt from history; uncommitted work
  is not backed up.
- **Minimum git** and how to get it on Debian/Ubuntu, RHEL/Fedora, Alpine,
  macOS.

## 43d. `clade init --shared-group`

Sets `core.sharedRepository=group` in the bare repo, creates `.store/**`
folders with the setgid bit, and makes clade use `umask 002` for every file
it writes in that store (recorded in `clade.json` as `"shared": "group"`).
Needed for the multi-UID container setup above.

## Done when

CI is green on Linux and macOS; the README answers every "where can it
live" question; a store on NFS is refused with a clear error.
