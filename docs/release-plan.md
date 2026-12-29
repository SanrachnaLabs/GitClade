# Release plan: building, publishing and installing `clade`

Status: **built, not yet released.** The pipeline is in the repo and has been
dry-run locally; no tag has been pushed. See "Before the first release" below.

## Goal

When a maintainer pushes a tag such as `v0.1.0`, GitHub Actions should:

1. run the tests,
2. compile `clade` for every supported platform,
3. publish a GitHub Release with the archives, checksums and changelog,

so that a user can install it with one command:

```bash
curl -fsSL https://github.com/SanrachnaLabs/GitClade/releases/latest/download/install.sh | sh
```

## What the repo looked like before this work

| Fact | Effect on the release setup |
|---|---|
| Pure Go, one `main` at `./cmd/clade`, no third-party modules | Easy to cross-compile with `CGO_ENABLED=0`. |
| `go.mod` says `go 1.21` | Keep 1.21 as the minimum, but **build releases with the current stable Go.** Go 1.21 no longer gets security fixes, and the standard library is compiled into the binary. |
| Uses `syscall.Flock`, `Setpgid` and `syscall.Kill` | **Windows will not compile.** The specs only support Linux and macOS anyway. |
| Needs Git 2.45+ at run time | The binary can't bundle Git. The install script should check the Git version and warn. |
| No `--version` flag or `version` command | Added `clade version` and `--version`, so users and bug reports can tell which build is running. |
| No `.github/` folder, no tags, no releases. The repo is public | We start from nothing. A public repo means `releases/latest/download/...` URLs work without a token. |

## Target platforms

| OS | Arch | Archive name |
|---|---|---|
| Linux | amd64 | `clade_linux_amd64.tar.gz` |
| Linux | arm64 | `clade_linux_arm64.tar.gz` |
| macOS | amd64 (Intel) | `clade_darwin_amd64.tar.gz` |
| macOS | arm64 (Apple Silicon) | `clade_darwin_arm64.tar.gz` |

Archive names leave out the version on purpose. That way
`releases/latest/download/clade_<os>_<arch>.tar.gz` always points at the newest
build, and the install script doesn't need to call the GitHub API.

Each archive holds `clade`, `README.md` and `LICENSE`.

## Can GoReleaser help? Yes. Use it.

[GoReleaser](https://goreleaser.com) is the standard tool for releasing Go CLIs.
It handles almost all of this plan from one config file:

| Need | GoReleaser feature | Do it ourselves? |
|---|---|---|
| Cross-compile the 4 targets | `builds` (goos × goarch matrix) | No |
| Put the version into the binary | `ldflags: -X main.version={{.Version}}` | No |
| Reproducible builds | `-trimpath` and `mod_timestamp` | No |
| tar.gz archives | `archives` | No |
| `checksums.txt` | `checksum` | No |
| Create the GitHub Release and upload assets | `release` (uses `GITHUB_TOKEN`) | No |
| Changelog | `changelog` (from commits or GitHub's generator) | No |
| Attach `install.sh` to each release | `release.extra_files` | No |
| Homebrew install (optional) | `homebrew_casks` | No (needs a tap repo) |
| Build provenance (optional) | Writes digests; `actions/attest-build-provenance` signs them | One extra step |
| Local dry run | `goreleaser release --snapshot --clean` | No |
| The `curl … \| sh` install script | **Not provided.** The old `godownloader` is archived | **Yes, ~80 lines of sh** |

What else you could do: a hand-written Actions matrix running `go build`, then
`gh release create`. That's more YAML for less: no changelog, no checksums file,
no Homebrew, and the archive naming is up to us. Not worth it.

**GoReleaser notes to keep in mind (late 2026):**
- Use config `version: 2` and pin the CLI with `version: "~> v2"` in the action.
- `brews` (Homebrew formulas) is deprecated. As of v2.16, `goreleaser check`
  fails on it. Use `homebrew_casks`.
- `archives.format` is deprecated in favour of `formats: [...]`.
- Every action in the workflows is pinned to a commit SHA, with the version in
  a comment. Bump them deliberately (or let Dependabot do it).

## What was built

| File | What it does |
|---|---|
| [`.goreleaser.yaml`](../.goreleaser.yaml) | Builds the 4 targets with `CGO_ENABLED=0 -trimpath`, stamps version, commit and commit date into the binary, packs `clade_<os>_<arch>.tar.gz` (with `clade` and `git-remote-clade`, a second build of the same program that git runs for `clade::` remotes; spec 30), writes `checksums.txt`, and publishes the GitHub Release with a changelog and `install.sh` attached. Tags with a suffix become pre-releases. |
| [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) | On push to `main` and on PRs: `go vet` and `go test -race` on Linux (failing early if Git is older than 2.45), a build with the minimum Go from `go.mod`, `goreleaser check`, a snapshot build of all targets, and a run of `install.sh` against that snapshot. |
| [`.github/workflows/release.yml`](../.github/workflows/release.yml) | On a `v*` tag: runs all of `ci.yml` first, then `goreleaser release`, then signs build provenance for every archive with `actions/attest-build-provenance`. Only this job gets write permissions. |
| [`install.sh`](../install.sh) | POSIX `sh`. Detects OS and CPU, downloads the archive and `checksums.txt` with curl or wget, **stops on a checksum mismatch**, installs `clade` to `CLADE_INSTALL_DIR`, else `/usr/local/bin` if writable, else `~/.local/bin`, with a `git-remote-clade` symlink next to it (a copy where links fail), then prints the installed version, a `PATH` hint if needed, and a warning if Git is missing or older than 2.45. Never calls `sudo`. `CLADE_VERSION` pins a release. |
| [`cmd/clade/buildinfo.go`](../cmd/clade/buildinfo.go) | `clade version` / `clade --version`: `clade 0.1.0 (commit abc1234, built 2026-12-12)`. Release builds get the values from ldflags; `go install` and `go build` fall back to what Go records, so they still show the module version or commit. |
| `specs/02-commands.md`, `specs/05-cli.md`, `README.md` | Document `version`, `--version` and the new install methods. |

### How it was checked

- `goreleaser check` passes, and `goreleaser release --snapshot --clean`
  builds all 4 archives (GoReleaser 2.20.6).
- `install.sh` installed and ran the snapshot build on macOS arm64, Debian
  (curl, Git 2.39, so it warned) and Alpine (busybox `sh` and `wget`, no Git,
  so it warned), on both amd64 and arm64, as root and as a normal user
  (falls back to `~/.local/bin`). A wrong checksum and a missing file both stop
  the install with exit 1.
- `shellcheck` is clean on `install.sh`, and `actionlint` is clean on both
  workflows.
- The workflows themselves have **not run on GitHub yet.** The first push
  runs `ci.yml`.

## How a maintainer cuts a release

First run the full tests on a Mac, on the commit you will tag. GitHub tests
only on Linux, because it often has no Mac free, and Macs treat file names
differently.

```bash
go test -race -timeout 30m ./...
```

If they pass, tag that commit and push the tag:

```bash
git tag -a v0.1.0 -m "v0.1.0"
```

```bash
git push origin v0.1.0
```

The workflow tests, builds, and publishes. Tags with a suffix (`v0.2.0-rc.1`)
become pre-releases, which `releases/latest` skips.

Local dry run:

```bash
goreleaser release --snapshot --clean && ls dist/
```

## Optional, later

| Item | Why wait |
|---|---|
| **Homebrew tap** (`brew install sanrachnalabs/tap/clade`) via `homebrew_casks` | Needs a second repo (`SanrachnaLabs/homebrew-tap`) and a fine-grained PAT secret with write access to it. Unsigned binaries installed through a cask get macOS's quarantine flag, so we'd need a `postflight` hook that removes it (the GoReleaser docs show how), or notarization. |
| **macOS signing and notarization** | Needs a paid Apple Developer account. Files fetched with `curl` don't get the quarantine flag, so the install script works without it. |
| **Linux packages** (`.deb`/`.rpm` via `nfpms`) | Only worth it if someone wants to install with apt/yum. That's a few lines of GoReleaser config. |
| **Container image** | Would need to ship Git 2.45+ inside it. Not needed for a CLI that agents run on the host. |
| **SBOM** (`sboms`) | Cheap to add with syft once there are users who ask for it. |

## Decisions made

1. **`clade version` and `--version`:** added, with tests and spec updates.
2. **First version:** `v0.1.0`, which matches the "early version" status.
3. **Homebrew:** later. curl-install first, tap once releases have run a few
   times.
4. **Provenance attestations:** on.
5. **Windows:** not supported. Windows users can use WSL2.

## Before the first release

1. Commit and push to `main`, then check that `ci.yml` passes on GitHub. That
   is the first real run of the workflows, including the Linux test suite.
2. Push `v0.1.0-rc.1` and check the release. Because it's a pre-release,
   `latest` stays empty, so install it with:
   `curl -fsSL https://github.com/SanrachnaLabs/GitClade/releases/download/v0.1.0-rc.1/install.sh | CLADE_VERSION=v0.1.0-rc.1 sh`
3. If that works, push `v0.1.0`. The README's install command works from then
   on.
4. Once Linux CI is green, drop "Tested on macOS only so far" from the README's
   known limitations.
