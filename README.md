# GitClade

**A Git repo of Git repos.**

GitClade is a command-line tool for maintaining many independent apps in one Git
repository. Each app has its own folder, branches, and commit history. Apps that
start from a template can keep receiving fixes from it as they grow apart.

[Quick start](#quick-start) · [Template updates](#maintain-apps-from-templates) ·
[Export an app](#export-clone-or-push-an-app) · [Documentation](#documentation) ·
[Releases](https://github.com/SanrachnaLabs/GitClade/releases)

## Why GitClade?

Suppose you maintain 100 dashboards built from the same starter. Each team has
added its own charts, branding, and reports. Six months later, you find a bug
in the starter's date formatting. Which dashboards need the fix? Which can
take it cleanly?

With `clade`, commit the fix to the template once, preview the result for
each dashboard, then roll it out. You can see which apps still need attention.

| What you can do | How it works |
| --- | --- |
| Manage apps independently | Commit, branch, merge, or restore one app at a time. Git stores identical file contents once. |
| Start from a template | Fork any project. The new app inherits its history and remembers where it came from. |
| Share fixes | Update a single app or roll out a template change to a group of forks. |
| Keep customizations | Mark files such as a client's theme so template updates keep the app's version. |
| Take an app with you | Export a snapshot, work in a Git clone, or push a branch with its history to another repository. |
| Run agents in parallel | Give each branch its own workspace and track which person or agent made each change. |

## How it works

```mermaid
flowchart TB
    subgraph store["One Git repository"]
        template["Dashboard template"]
        template -->|Fork and update| sales["Sales dashboard"]
        template -->|Fork and update| hr["HR portal"]
        template -->|Fork and update| finance["Finance app"]
    end
    sales -->|Export| files["Build directory"]
    hr -->|Push| repo["Standalone Git repo"]
    finance -->|Clone| checkout["Git checkout"]
```

A **store** is a directory containing your app folders and one bare Git
repository at `.store/repo.git`. Each app has its own `main` branch in that
repository. Open the app folder in your editor and run your usual build tools.
Use `clade` to record changes or `clade clone` to work with Git directly.

## Quick start

You'll fork a dashboard twice, customize Sales, fix the template, and export
the updated Sales app. Run the commands in the same terminal.

### Install the CLI

Use macOS or Linux (including WSL2), Git 2.45 or newer, and a local disk.
To build from source, you'll also need Go 1.21 or newer.

```bash
git clone https://github.com/SanrachnaLabs/GitClade.git
cd GitClade
bin_dir="$(mktemp -d)"
go build -o "$bin_dir/clade" ./cmd/clade
ln -s clade "$bin_dir/git-remote-clade"
export PATH="$bin_dir:$PATH"
clade version
```

This puts the CLI and its Git helper on your path for this terminal session.
If you already have a checkout, start at `bin_dir` in the repository root.

### Create a template and two apps

`CLADE_ROOT` tells the CLI where to keep the store. `CLADE_ACTOR` records
who makes each change. This example uses a fresh temporary directory.

```bash
demo="$(mktemp -d)"
export CLADE_ROOT="$demo/store"
export CLADE_ACTOR=user:demo
clade init --pattern 'apps/*/' --pattern 'templates/*/'

clade create templates/dashboard
printf 'date_format=MM/DD/YYYY\n' > "$CLADE_ROOT/templates/dashboard/settings.conf"
clade commit templates/dashboard -m "Set the default date format"

clade fork templates/dashboard apps/sales-dash
clade fork templates/dashboard apps/hr-portal
```

### Customize Sales and fix the template

Give Sales a chart of its own. Then change the date format in the shared
template and try the fix in HR first.

```bash
printf 'Revenue by region\n' > "$CLADE_ROOT/apps/sales-dash/chart.txt"
clade commit apps/sales-dash -m "Add a sales chart"

printf 'date_format=YYYY-MM-DD\n' > "$CLADE_ROOT/templates/dashboard/settings.conf"
clade commit templates/dashboard -m "Use ISO dates"
clade update apps/hr-portal
```

## Maintain apps from templates

The HR portal now uses ISO dates. Sales still uses the original format.
Check which apps are behind and preview the rollout.

```bash
clade forks templates/dashboard --behind
clade update --all-forks-of templates/dashboard --dry-run
```

The preview shows what would happen to each app.

```text
up-to-date         apps/hr-portal
would update       apps/sales-dash
2 forks: 1 would update, 1 up to date, 0 would conflict, 0 would skip
```

Apply the fix and check which apps still lack the template's latest commit.

```bash
clade update --all-forks-of templates/dashboard
clade forks templates/dashboard --missing HEAD
```

Both apps now have the fix. For a larger rollout, use the commit ID printed
by the rollout in place of `HEAD` to track that exact fix as the template evolves.

- **Conflicts.** By default, a rollout leaves conflicting apps untouched and
  continues with the others. You can send conflicts to review branches and
  retry the rollout after resolving them. [Rollout guide](docs/site/src/content/docs/guides/rollouts.md)
- **App-specific files.** List paths in `.clade-own` to keep the app's version
  during updates. [Owned files](docs/site/src/content/docs/guides/taking-updates.md)
- **Independent apps.** Stop following a template with `clade emancipate` and
  resume later with `clade rejoin`. [Leaving and rejoining](docs/site/src/content/docs/guides/leaving-and-rejoining.md)

## Export, clone, or push an app

Export Sales to a dedicated build directory outside the store. Check that
the exported files contain both the shared fix and the Sales customization.

```bash
mkdir "$demo/build"
clade export apps/sales-dash --to "$demo/build/sales"
cat "$demo/build/sales/settings.conf" "$demo/build/sales/chart.txt"
```

```text
date_format=YYYY-MM-DD
Revenue by region
```

| Goal | Command |
| --- | --- |
| Get the tracked files at one commit as a folder or archive | `clade export` |
| Work on one app with Git and push changes back to the store | `clade clone` |
| Copy a branch and its history, including inherited template commits, to an external Git repo | `clade push` |
| Read a branch from CI using its Git ref | `clade ref` |
| Find apps that changed since the last build | `clade changes` |

[Export and CI examples](docs/site/src/content/docs/guides/getting-apps-out.md) ·
[Working with Git](docs/site/src/content/docs/guides/plain-git.md)

## Where GitClade fits

GitClade works best for teams maintaining many related projects, such as
internal tools, client dashboards, or apps generated by coding agents.

| Approach | How projects share work |
| --- | --- |
| Separate repositories | Each app has its own history. Teams can bring in shared fixes through Git remotes or automation. |
| Monorepo with one main branch | Apps share a commit history. One commit can change several apps together. |
| Git submodules | A parent repository pins each separate repository to a specific commit. |
| Git worktrees | Multiple working directories let you check out different branches of one repository at once. |
| GitClade | Each app has its own branches in one repository. GitClade tracks template relationships and rolls out fixes across forks. |

## Built for people and AI agents

A developer can review one branch while an agent edits another in a separate
folder. Use `--expected-head` when merging to check that the target still
points to the commit you reviewed. Scripts can request JSON Lines with
`--json` and use exit codes to distinguish a busy lock from a merge conflict.

[Branches and merges](docs/site/src/content/docs/guides/branches-and-merges.md) ·
[Concurrent agents](docs/site/src/content/docs/concepts/agents-and-concurrency.md) ·
[JSON output](docs/site/src/content/docs/reference/json-output.md) ·
[Exit codes](docs/site/src/content/docs/reference/exit-codes.md)

## Performance and storage

In a benchmark with 16 Vite templates, the packed Git object store used
**61.1 KiB**, compared with **403.6 KiB** across separately packed repositories.
Each fork added an average of **256 bytes** to the store. Each working folder
still holds a full copy of its files. Savings were smaller for unrelated apps.

On the same eight-core Apple M1, eight workers committing to different Vite
projects completed all 40 commits at about **20 commits per second**.
[Vite measurements](reports/metrics/vite.md) · [Results across six datasets](reports/metrics/SUMMARY.md)

## Documentation

| Topic | Guides |
| --- | --- |
| Concepts | [Store and projects](docs/site/src/content/docs/concepts/store-and-projects.md) · [Templates and forks](docs/site/src/content/docs/concepts/templates-and-forks.md) · [History and recovery](docs/site/src/content/docs/concepts/history-and-safety.md) |
| Commands | [Store](docs/site/src/content/docs/reference/commands/store.md) · [Projects](docs/site/src/content/docs/reference/commands/projects.md) · [Versions](docs/site/src/content/docs/reference/commands/versions.md) · [Branches](docs/site/src/content/docs/reference/commands/branches.md) |
| Operations | [Serve over HTTPS](docs/site/src/content/docs/guides/serving.md) · [Maintenance](docs/site/src/content/docs/guides/maintenance.md) · [Errors](docs/site/src/content/docs/reference/errors.md) |
| Development | [Architecture](docs/site/src/content/docs/project/architecture.md) · [Build from source](docs/site/src/content/docs/project/contributing.md) · [Run the docs site](docs/site/README.md) |

## Project status

GitClade is in early development. Commands may change before 1.0.
A file may be up to 100 MiB; `limits.maxFileSize` in `.store/config` changes this.
Symlinks and nested Git repositories are unsupported. Anyone with direct
read access to the store can read every app in it.

GitClade is open source, but it doesn't accept outside contributions. You're
free to fork it and make it your own. Bug reports are welcome. Please report
security problems [privately](SECURITY.md).

[Known issues](docs/site/src/content/docs/project/known-issues.md) ·
[Roadmap](docs/site/src/content/docs/project/roadmap.md) ·
[Apache 2.0 license](LICENSE)
