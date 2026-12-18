# 50 — Later: ideas that aren't planned yet

Status: **ideas** · Each needs its own spec before it's built.

These came up while designing the roadmap. They're written down so they
aren't lost, with what we know about each, but none is scheduled.

## Genes flowing up: `clade propose`

A child finds a fix every sibling needs. Today it can only be copied by
hand into the template.

```text
clade propose apps/sales-dash <commit> --to-parent [--branch <name>]
```

- Creates a branch on the **parent** (default `propose/<child>/<short>`)
  holding the child's change applied on the parent's head (a three-way
  "cherry-pick" via `merge-tree --merge-base=<commit>^ <parent-head> <commit>`).
- Someone reviews and merges it in the parent; from there it reaches every
  sibling through a normal rollout (spec 22).
- The child gets the change back with its next update, without a conflict,
  because it already has the same content.
- Open: changes that span several commits; changes that touch owned paths;
  should the parent's maintainers be notified (a `changes` op?).

## Spotting shared changes

Every project's files live in one object store, so finding the same change
in many forks is a lookup, not a crawl:

```text
clade forks templates/react --common-changes [--min 5]

12 forks changed vite.config.ts to the same content (blob 3fa9c0…)
   apps/sales-dash, apps/hr-portal, apps/leads, … 9 more
hint: propose it:  clade propose apps/sales-dash 7d2e118 --to-parent
```

- Compare, per path, each child's blob with the template's blob at the
  child's merge base; group identical non-template blobs across children.
- Cheap first version: exact blob matches only. Similar-but-not-identical
  changes (same diff hunks) come later, if ever.

## New parents (re-parenting)

Switching a project to a different template. Technically a merge with the
new template's history plus a new lineage record, but the result is
confusing (two unrelated histories in one project) and rarely what people
want. Today's answer: fork the new template and move the work over.
Revisit only with real demand.

## Remote CLI (`CLADE_URL`)

Let every `clade` command run against a `clade serve` server (spec 31), so
fleet commands (`forks`, `update --all-forks-of`, `stats`) work from
anywhere. Needs per-token rights for fleet operations.

## Plain git over HTTPS

Serve git's own smart-HTTP protocol so `git clone https://…` works without
the clade binary (see spec 31, Open questions).

## Docs site

Turn the two explainers in `docs/mockups/` (the technical one and the plain
words one) into the project's documentation pages, with the specs as the
reference section.
