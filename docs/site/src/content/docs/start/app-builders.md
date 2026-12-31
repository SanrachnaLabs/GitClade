---
title: Open-source app builders
description: Open-source projects to start from if you want your own in-house version of Lovable, Base44, or a similar app builder.
---

Want your own in-house version of Lovable, Base44, or something similar? These projects give you the part people see: describe an app, and AI builds it. GitClade can be the part underneath that stores every app and its history in one Git repo.

:::note
None of these projects uses GitClade today, and we haven't tested them together. You'd connect them yourself. GitClade isn't affiliated with any of them.
:::

## Projects to start from

Links open in a new tab.

| Project | What it is | Check first | License |
| --- | --- | --- | --- |
| [Dyad](https://github.com/dyad-sh/dyad) | An app builder that runs on your own Mac or Windows computer. | It's a desktop app, not a shared website for a team. | Apache 2.0, except the `src/pro` folder |
| [bolt.diy](https://github.com/stackblitz-labs/bolt.diy) | Builds full-stack web apps in the browser, with a choice of 22+ AI providers. | It uses WebContainers, which has its own terms for commercial use. | MIT |
| [Tinykit](https://github.com/tinykit-studio/tinykit) | Builds and hosts many small apps on one server, with a database included. | It's an early alpha. Each app is a single Svelte file. | MIT |
| [Cloudflare VibeSDK](https://github.com/cloudflare/vibesdk) | A full platform for building and deploying apps on Cloudflare. | It needs a paid Cloudflare plan, and already keeps Git history in Cloudflare Artifacts. | MIT |
| [Adorable](https://github.com/freestyle-sh/Adorable) | Builds apps in virtual machines, with live previews and publishing. | It needs a Freestyle key. Each app's code lives on its own machine. | MIT |
| [Open Lovable](https://github.com/firecrawl/open-lovable) | An example app that builds React apps through chat. | It needs a Firecrawl key, and a Vercel or E2B sandbox. | MIT |
| [Fragments](https://github.com/e2b-dev/fragments) | A Next.js starting point for apps written by AI, including Python and Vue apps. | It needs an E2B key to run the generated code. | Apache 2.0 |
| [AI App Builder Open](https://github.com/totalumlabs/ai-app-builder-open) | A ready-made builder you can put inside your own product. | Totalum's service writes the code and hosts the apps, free to start and then paid. This repo is the interface. | MIT |

We read each project's README in December 2026. Check the project itself before you choose, because these change quickly.

## Connect one to GitClade

Look for the place where the builder saves an app's files, then add these steps:

1. **When someone starts an app**, run `clade create apps/<name>`.
2. **When the agent finishes a change**, write the app's files into that app's folder and run `clade commit apps/<name> -m "What changed"`.
3. **When you deploy**, run `clade export` to get the app's files.

This is easiest when the builder runs on a server you control and you can reach the app's files there. If the files live in a browser or a remote sandbox, copy them out first, or let the sandbox push through [`clade serve`](/guides/serving/).

Your AI agent can do most of this. Open the builder's code and use the [ready-made prompt](/start/prompts/#add-gitclade-to-your-app-builder). For what each step maps to, see [Put it in your app builder](/start/many-agents/#put-it-in-your-app-builder).
