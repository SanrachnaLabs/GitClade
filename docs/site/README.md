# GitClade docs site

The source of the GitClade documentation, built with
[Astro Starlight](https://starlight.astro.build).

```bash
cd docs/site
npm install
npm run dev        # http://localhost:4321/GitClade/
npm run build      # static site in dist/
npm run preview    # serve dist/
```

The site is at <https://sanrachnalabs.github.io/GitClade/>. A push to `main` that
changes `docs/site` publishes it (`.github/workflows/docs.yml`). To move it to
another address, change `site` and `base` in `astro.config.mjs`.

## Layout

| Path | What |
|---|---|
| `src/content/docs/` | The pages (`.md`, and `.mdx` where Starlight components are used). A file's path is its URL: `guides/forks.md` is `/guides/forks/`. |
| `astro.config.mjs` | Site title and the sidebar. Every page must be listed by `slug`. |
| `src/content.config.ts` | Starlight's docs collection. |
| `src/prompts/` | The prompts people can copy for their AI agent, one text file each. `index.ts` says which page shows which. |
| `public/` | Static files. `public/explainers/` holds the two illustrated explainers, copied from `docs/mockups/`. |
| `scripts/check-links.py` | Checks frontmatter, internal links and anchors, sidebar slugs and MDX pitfalls. Needs only Python 3. |

## Writing pages

- Plain Markdown plus Starlight's built-in components (`Tabs`, `TabItem`, `Card`, `CardGrid`, `Aside`, `Steps`, imported from `@astrojs/starlight/components`, in `.mdx` files only). Asides can also be written as `:::note` blocks in `.md`.
- Link to other pages with absolute paths that end in `/`: `[forks](/guides/forks/)`. The build puts `/GitClade` in front.
- Put `<placeholders>` and `{braces}` in backticks. Outside code they are HTML or JavaScript to MDX.
- Quote a frontmatter `description` that contains `: `.
- Command output shown in the docs comes from real runs. Flags come from `clade help <command>`. Keep them in step with the specs in `specs/` and the code.

Run `python3 scripts/check-links.py` after every change. Run `npm run build`
to verify the generated site when the dependencies are installed.

The site includes a [source build and contributor guide](src/content/docs/project/contributing.md),
an [architecture overview](src/content/docs/project/architecture.md), and
[known issues from the repository review](src/content/docs/project/known-issues.md).
