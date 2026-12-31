# GitClade

**Too many small apps for a repo each? Keep them all in one.**

GitClade is a command-line tool that keeps many apps in one Git repository.
Each app has its own folder, branches, and commit history, and many AI agents
can work on different apps at the same time.

<sub>For in-house app builders like Lovable, Base44, etc.
[Open-source ones to start from](https://sanrachnalabs.github.io/GitClade/start/app-builders/)</sub>

<a href="https://sanrachnalabs.github.io/GitClade/"><img src="docs/read-the-docs.svg" alt="Read the docs" width="260" height="60"></a>

[Quick start](#quick-start) · [Connect your agents](#connect-your-agents) ·
[Template updates](#maintain-apps-from-templates) ·
[Documentation](#documentation) ·
[Releases](https://github.com/SanrachnaLabs/GitClade/releases)

## Why GitClade?

Say you run an in-house app builder. Someone describes an app, and an agent
builds it. Soon you have hundreds of apps, most of them small.

One repository per app means hundreds of repositories to create and manage. In
one ordinary shared repository, every app's commits land in the same history,
and the agents building them keep getting in each other's way.

With GitClade, the apps share one repository but keep separate histories.
Agents working on different apps commit at the same time. When many apps need
the same fix, commit it to their template once and roll it out to all of them.

| What you can do | How it works |
| --- | --- |
| Run agents in parallel | Agents on different apps, or on different branches of one app, commit at the same time. |
| See who did what | Every commit made with `clade` records which person or agent made it. |
| Manage apps independently | Commit, branch, merge, or restore one app at a time. Git stores identical file contents once. |
| Keep remote agents apart | Serve the store over HTTPS with tokens that show an agent only its own apps. |
| Fix many apps at once | Start apps from a template, then preview and roll out a template fix to all of them. |
| Take an app with you | Export a snapshot, work in a Git clone, or push a branch with its history to another repository. |

## How it works

```mermaid
flowchart LR
    a1["Agent 1"] -->|Commit| todo
    a2["Agent 2"] -->|Commit| booking
    a3["Agent 3"] -->|Commit| invoices
    subgraph store["One Git repository"]
        todo["To-do app"]
        booking["Booking app"]
        invoices["Invoices app"]
    end
    todo -->|Export| files["Build directory"]
    booking -->|Clone| checkout["Git checkout"]
    invoices -->|Push| repo["Standalone Git repo"]
```

A **store** is a directory containing your app folders and one bare Git
repository at `.store/repo.git`. Each app has its own `main` branch in that
repository. Open the app folder in your editor and run your usual build tools.
Use `clade` to record changes or `clade clone` to work with Git directly.

## Quick start

You'll have three agents build three apps at once, then two agents work on the
same app. Run the commands in the same terminal.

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

### Three agents, three apps

`CLADE_ROOT` tells the CLI where to keep the store. `CLADE_ACTOR` records
who makes each change. This script stands in for three agents. Each one creates
an app, writes a file, and commits, all at the same time.

```bash
demo="$(mktemp -d)"
export CLADE_ROOT="$demo/store"
clade init --pattern 'apps/*/' --pattern 'templates/*/'

for app in todo booking invoices; do
  (
    export CLADE_ACTOR="agent:$app-builder"
    clade create "apps/$app"
    printf 'The %s app\n' "$app" > "$CLADE_ROOT/apps/$app/README.md"
    clade commit "apps/$app" -m "Build the first version"
  ) &
done
wait

clade list
clade log apps/todo
```

The log of `apps/todo` shows only that app's commits, made by
`agent:todo-builder`. The other two agents don't appear in it.

### Two agents on the same app

Give each agent its own branch. Every branch has its own folder, so the agents
never edit the same files on disk.

```bash
export CLADE_ACTOR=user:demo
clade branch create apps/todo agent/dark-mode
clade branch create apps/todo agent/search

branches="$CLADE_ROOT/.store/branches/apps/todo/_b"
printf 'theme=dark\n' > "$branches/agent/dark-mode/theme.conf"
printf 'search=on\n' > "$branches/agent/search/search.conf"

CLADE_ACTOR=agent:dark-mode clade commit apps/todo -b agent/dark-mode -m "Add dark mode" &
CLADE_ACTOR=agent:search clade commit apps/todo -b agent/search -m "Add search" &
wait

clade merge apps/todo agent/dark-mode
clade merge apps/todo agent/search
```

Both changes are now on the app's `main`. If two agents change the same lines,
the second merge stops and shows the conflict.

## Connect your agents

| Your app builder needs to | Use |
| --- | --- |
| Save an agent's work | `clade commit` at the end of each turn |
| Avoid building on a stale version | `--expected-head`, which stops a commit or merge if the branch has moved |
| Run agents in containers or on other machines | `clade serve`, with a token for each agent |
| Read results in code | `--json`, and exit codes that tell a busy lock from a merge conflict |
| Deploy when an app changes | `clade changes`, then `clade export` |

Agents that run directly on the store's machine can read every app in it. To
keep agents apart, run them elsewhere and connect them through `clade serve`.

[Run many agents on one repo](docs/site/src/content/docs/start/many-agents.md) ·
[Concurrent agents](docs/site/src/content/docs/concepts/agents-and-concurrency.md) ·
[Serve over HTTPS](docs/site/src/content/docs/guides/serving.md) ·
[JSON output](docs/site/src/content/docs/reference/json-output.md) ·
[Exit codes](docs/site/src/content/docs/reference/exit-codes.md)

## Maintain apps from templates

Agents can start new apps from a template instead of an empty folder. When you
fix the template, you can send the fix to every app that came from it.

Fork a dashboard twice and give Sales a chart of its own. Then change the date
format in the template and try the fix in HR first.

```bash
clade create templates/dashboard
printf 'date_format=MM/DD/YYYY\n' > "$CLADE_ROOT/templates/dashboard/settings.conf"
clade commit templates/dashboard -m "Set the default date format"

clade fork templates/dashboard apps/sales-dash
clade fork templates/dashboard apps/hr-portal
printf 'Revenue by region\n' > "$CLADE_ROOT/apps/sales-dash/chart.txt"
clade commit apps/sales-dash -m "Add a sales chart"

printf 'date_format=YYYY-MM-DD\n' > "$CLADE_ROOT/templates/dashboard/settings.conf"
clade commit templates/dashboard -m "Use ISO dates"
clade update apps/hr-portal
```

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

GitClade works best when you have many apps and many people or agents changing
them, such as an in-house app builder, internal tools, or client dashboards.

| Approach | How it handles many apps |
| --- | --- |
| Separate repositories | Each app has its own history. Teams can bring in shared fixes through Git remotes or automation. |
| Monorepo with one main branch | Apps share a commit history. One commit can change several apps together. |
| Git submodules | A parent repository pins each separate repository to a specific commit. |
| Git worktrees | Multiple working directories let you check out different branches of one repository at once. |
| GitClade | Each app has its own history and branches in one repository, so agents commit side by side. Template fixes roll out across apps. |

## Performance and storage

On an eight-core Apple M1, eight workers committing to different Vite
projects completed all 40 commits at about **20 commits per second**.

In a benchmark with 16 Vite templates, the packed Git object store used
**61.1 KiB**, compared with **403.6 KiB** across separately packed repositories.
Each fork added an average of **256 bytes** to the store. Each working folder
still holds a full copy of its files. Savings were smaller for unrelated apps.
[Vite measurements](reports/metrics/vite.md) · [Results across six datasets](reports/metrics/SUMMARY.md)

## Documentation

| Topic | Guides |
| --- | --- |
| App builders | [Open-source app builders](docs/site/src/content/docs/start/app-builders.md) · [Prompts for your AI agent](docs/site/src/content/docs/start/prompts.mdx) |
| Concepts | [Many agents](docs/site/src/content/docs/start/many-agents.md) · [Store and projects](docs/site/src/content/docs/concepts/store-and-projects.md) · [Templates and forks](docs/site/src/content/docs/concepts/templates-and-forks.md) · [History and recovery](docs/site/src/content/docs/concepts/history-and-safety.md) |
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
