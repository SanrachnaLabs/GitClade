---
title: Run many agents on one repo
description: Let several AI agents build and commit apps in one Git repository at the same time, each with its own folder and history.
---

Say you run an in-house app builder. Someone describes an app, and an agent builds it. Soon you have hundreds of small apps, and many agents committing at once.

One repository per app means hundreds of repositories to manage. In one ordinary shared repository, every agent commits to the same history, and they keep getting in each other’s way.

With GitClade, the apps share one repository, but each app has its own folder, branches, and history. Agents working on different apps commit at the same time.

## Three agents, three apps

[Install clade](/start/install/) first. This script stands in for three agents. Each one creates an app, writes a file, and commits, all at the same time.

```bash
agents_demo="$(mktemp -d)"
export CLADE_ROOT="$agents_demo/store"
clade init

for app in todo booking invoices; do
  (
    export CLADE_ACTOR="agent:$app-builder"
    clade create "apps/$app"
    printf 'The %s app\n' "$app" > "$CLADE_ROOT/apps/$app/README.md"
    clade commit "apps/$app" -m "Build the first version"
  ) &
done
wait
```

Now look at the result:

```bash
clade list
clade log apps/todo
```

`clade list` shows three apps. The log of `apps/todo` shows only that app’s commits, made by `agent:todo-builder`. The other two agents don’t appear in it.

## Two agents on the same app

Give each agent its own branch. Every branch has its own folder, so the agents never edit the same files on disk.

```bash
export CLADE_ACTOR=user:demo
clade branch create apps/todo agent/dark-mode
clade branch create apps/todo agent/search

printf 'theme=dark\n' > "$CLADE_ROOT/.store/branches/apps/todo/_b/agent/dark-mode/theme.conf"
printf 'search=on\n' > "$CLADE_ROOT/.store/branches/apps/todo/_b/agent/search/search.conf"

CLADE_ACTOR=agent:dark-mode clade commit apps/todo -b agent/dark-mode -m "Add dark mode" &
CLADE_ACTOR=agent:search clade commit apps/todo -b agent/search -m "Add search" &
wait

clade merge apps/todo agent/dark-mode
clade merge apps/todo agent/search
clade log apps/todo
```

Both changes are now on the app’s `main`. If two agents change the same lines, the second merge stops and [shows the conflict](/guides/branches-and-merges/).

## Put it in your app builder

| Your builder needs to | Use |
| --- | --- |
| Start a new app | `clade create`, or `clade fork` to [start from a template](/guides/forks/) |
| Save the agent’s work | `clade commit` at the end of each turn |
| Know which agent did what | `CLADE_ACTOR=agent:<id>` for each agent |
| Run agents in containers or on other machines | [`clade serve`](/guides/serving/), with a token that shows an agent only its own apps |
| Deploy when an app changes | [`clade changes` and `clade export`](/guides/getting-apps-out/) |
| Read results in code | `--json` on any command. See [JSON output](/reference/json-output/) |

:::caution
Agents that run directly on the store’s machine can read every app in it. To keep agents apart, run them elsewhere and connect them through [`clade serve`](/guides/serving/).
:::

## Next

- [Open-source app builders](/start/app-builders/): projects to start from if you don’t have a builder yet.
- [Agents and concurrency](/concepts/agents-and-concurrency/): what runs at the same time, what waits, and measured speeds.
- [Fork two apps from a template](/guides/forks/): start apps from the same base, then send a fix to all of them.
