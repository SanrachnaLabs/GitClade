---
title: Build and contribute
description: Build GitClade from a checkout, run focused and full tests, and verify changes to the documentation.
---

## Build from a checkout

Use Go 1.21 or newer and Git 2.45 or newer on macOS or Linux. From the repository root, build into a temporary directory and put that directory on your `PATH` for the current shell.

```bash
clade_build=$(mktemp -d)
go build -o "$clade_build/clade" ./cmd/clade
ln -s clade "$clade_build/git-remote-clade"
export PATH="$clade_build:$PATH"
clade version
```

The symlink lets Git find the remote helper when you test `clade clone`, `git fetch`, or `git push`. Use a disposable store when trying commands against the checkout.

```bash
export CLADE_ROOT=$(mktemp -d)
export CLADE_ACTOR=agent:dev
clade init
clade create apps/demo
clade verify
```

## Run checks

Run focused tests while iterating, then run the full suite. The server integration tests listen on loopback. The tests use temporary stores and invoke real Git.

```bash
go test ./internal/engine -run 'TestChanges' -count=1
go test ./cmd/clade -run 'TestJSONEveryCommand' -count=1
go vet ./...
go test ./... -count=1 -timeout 30m
```

Use `go test -race -timeout 30m ./...` to match the CI test command. For an intentional CLI output change, regenerate the affected golden output with `UPDATE_CLADE_GOLDEN=1 go test ./cmd/clade -run '<test name>'` and review the resulting diff. See [how GitClade is tested](/project/testing/) for the test layers.

## Edit the documentation

The Astro Starlight site lives under `docs/site`. Add content under `src/content/docs/` and register new pages in the sidebar in `astro.config.mjs`. Use `clade help <command>` and output from a temporary store to check command examples.

```bash
python3 docs/site/scripts/check-links.py
cd docs/site
npm install
npm run build
npm run dev
```

The Python check validates links, frontmatter, and sidebar slugs. The build uses Node.js and npm to generate the static site in `dist/`.
