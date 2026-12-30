#!/usr/bin/env python3
"""Check the docs site source without Node.js.

Run from anywhere:  python3 docs/site/scripts/check-links.py

It uses only the Python standard library and checks:

  * every page has valid frontmatter (valid YAML subset, known Starlight keys,
    a title and a description);
  * every internal link (Markdown links, href="...", hero action links) points
    at a page or a static file that exists, and every #anchor at a heading
    that exists on that page;
  * every `slug:` in the sidebar of astro.config.mjs is a real page, and every
    page is in the sidebar (home page excepted);
  * MDX pitfalls: raw `<tag>` or `{` outside code in .mdx files, components
    used without an import, unknown components;
  * Markdown pitfalls: raw `<word>` outside code (it would vanish as HTML),
    unclosed code fences or `:::` asides, `|` inside code spans in tables,
    unknown code-fence languages;
  * package.json parses and has the scripts and dependencies the site needs.

Exit status 0: nothing found. 1: problems printed (one per line).
"""
import json
import re
import sys
from pathlib import Path

SITE = Path(__file__).resolve().parent.parent
DOCS = SITE / "src" / "content" / "docs"
PUBLIC = SITE / "public"

ALLOWED_KEYS = {
    "title", "description", "slug", "editUrl", "head", "tableOfContents",
    "template", "hero", "banner", "lastUpdated", "prev", "next", "pagefind",
    "draft", "sidebar",
}
ALLOWED_TEMPLATES = {"doc", "splash"}
ALLOWED_COMPONENTS = {"Tabs", "TabItem", "Card", "CardGrid", "Aside", "Steps"}
OWN_COMPONENTS = {"CopyPrompt"}  # src/components/
ALLOWED_LANGS = {"", "bash", "text", "json", "mdx", "md", "js", "ts"}

errors = []


def err(path, line, msg):
    rel = path.relative_to(SITE) if isinstance(path, Path) else path
    errors.append(f"{rel}:{line}: {msg}")


# --------------------------------------------------------------------------
# pages
# --------------------------------------------------------------------------

def page_files():
    return sorted(p for p in DOCS.rglob("*") if p.suffix in (".md", ".mdx"))


def slug_of(path):
    rel = path.relative_to(DOCS).with_suffix("")
    s = rel.as_posix()
    if s == "index":
        return ""
    if s.endswith("/index"):
        s = s[: -len("/index")]
    return s


def url_of(slug):
    return "/" if slug == "" else "/" + slug + "/"


# --------------------------------------------------------------------------
# frontmatter: a small YAML subset parser (no PyYAML needed)
# --------------------------------------------------------------------------

def split_frontmatter(text):
    if not text.startswith("---\n"):
        return None, text, 0
    end = text.find("\n---\n", 4)
    if end == -1:
        return None, text, 0
    fm = text[4:end]
    body_start_line = fm.count("\n") + 3  # lines used by the two --- fences
    return fm, text[end + 5:], body_start_line


def check_scalar(path, lineno, key, value):
    v = value.strip()
    if v == "":
        return
    if v[0] in "\"'":
        q = v[0]
        if len(v) < 2 or v[-1] != q:
            err(path, lineno, f"frontmatter '{key}': unbalanced quote")
        return
    if v[0] in "[{":
        closing = "]" if v[0] == "[" else "}"
        if v[-1] != closing:
            err(path, lineno, f"frontmatter '{key}': unclosed {v[0]}")
        return
    if v[0] in "&*!|>%@`":
        if v[0] in "|>":
            return
        err(path, lineno, f"frontmatter '{key}': plain value starts with '{v[0]}'; quote it")
        return
    if ": " in v or v.endswith(":"):
        err(path, lineno, f"frontmatter '{key}': plain value contains ': '; quote it")
    if " #" in v:
        err(path, lineno, f"frontmatter '{key}': plain value contains ' #' (comment); quote it")


def check_frontmatter(path, text):
    fm, body, body_line = split_frontmatter(text)
    if fm is None:
        err(path, 1, "missing frontmatter block (--- ... ---)")
        return {}, text, 0
    keys = {}
    for i, line in enumerate(fm.split("\n"), start=2):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if "\t" in line[: len(line) - len(line.lstrip())]:
            err(path, i, "tab used for indentation in frontmatter")
        stripped = line.lstrip()
        indent = len(line) - len(stripped)
        if stripped.startswith("- "):
            stripped = stripped[2:]
            m = re.match(r"^([A-Za-z_][\w-]*):(?:\s+(.*))?$", stripped)
            if m and m.group(2) is not None:
                check_scalar(path, i, m.group(1), m.group(2))
            elif not m and stripped:
                check_scalar(path, i, "list item", stripped)
            continue
        m = re.match(r"^([A-Za-z_][\w-]*):(?:\s+(.*))?$", stripped)
        if not m:
            err(path, i, f"frontmatter line is not 'key: value': {line!r}")
            continue
        key, value = m.group(1), m.group(2)
        if indent == 0:
            if key in keys:
                err(path, i, f"duplicate frontmatter key '{key}'")
            keys[key] = (i, value)
            if key not in ALLOWED_KEYS:
                err(path, i, f"unknown frontmatter key '{key}' (Starlight docsSchema)")
        if value is not None:
            check_scalar(path, i, key, value)
    if "title" not in keys or not (keys["title"][1] or "").strip():
        err(path, 1, "frontmatter needs a non-empty 'title'")
    if "description" not in keys or not (keys["description"][1] or "").strip():
        err(path, 1, "frontmatter needs a non-empty 'description'")
    if "template" in keys and (keys["template"][1] or "").strip() not in ALLOWED_TEMPLATES:
        err(path, keys["template"][0], "template must be 'doc' or 'splash'")
    return keys, body, body_line


# --------------------------------------------------------------------------
# body scanning
# --------------------------------------------------------------------------

FENCE = re.compile(r"^(\s*)(`{3,}|~{3,})(.*)$")


def strip_code(body):
    """Return (lines_without_code, fences_ok). Code fences and inline code
    spans are blanked so that markup checks only see prose. Keeps line count."""
    out = []
    in_fence = None
    for raw in body.split("\n"):
        m = FENCE.match(raw)
        if in_fence:
            if m and m.group(2)[0] == in_fence[0] and len(m.group(2)) >= len(in_fence) and not m.group(3).strip():
                in_fence = None
            out.append("")
            continue
        if m:
            in_fence = m.group(2)
            out.append("")
            continue
        out.append(re.sub(r"`+[^`\n]*`+", lambda mm: " " * len(mm.group(0)), raw))
    return out, in_fence is None


def heading_slugs(body):
    slugs = set()
    seen = {}
    in_fence = None
    for raw in body.split("\n"):
        m = FENCE.match(raw)
        if in_fence:
            if m and m.group(2)[0] == in_fence[0]:
                in_fence = None
            continue
        if m:
            in_fence = m.group(2)
            continue
        h = re.match(r"^(#{1,6})\s+(.*?)\s*#*\s*$", raw)
        if not h:
            continue
        text = h.group(2)
        text = re.sub(r"!\[[^\]]*\]\([^)]*\)", "", text)
        text = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", text)
        text = text.replace("`", "")
        text = re.sub(r"[*_]{1,2}([^*_]+)[*_]{1,2}", r"\1", text)
        text = text.lower()
        text = re.sub(r"[^\w\- ]", "", text, flags=re.UNICODE)
        slug = text.replace(" ", "-")
        n = seen.get(slug, 0)
        seen[slug] = n + 1
        slugs.add(slug if n == 0 else f"{slug}-{n}")
    return slugs


LINK_MD = re.compile(r"(?<!\!)\[[^\]]*\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")
LINK_HREF = re.compile(r"""href=["']([^"']+)["']""")
LANG_RE = re.compile(r"^\s*(`{3,}|~{3,})\s*([A-Za-z0-9_+-]*)")


def check_body(path, text, keys, body, body_line, pages, public_files, anchors):
    is_mdx = path.suffix == ".mdx"
    lines, fences_ok = strip_code(body)
    if not fences_ok:
        err(path, 0, "unclosed code fence")

    # code fence languages
    in_fence = False
    for i, raw in enumerate(body.split("\n"), start=body_line + 1):
        m = LANG_RE.match(raw)
        if m and not in_fence:
            in_fence = True
            if m.group(2) not in ALLOWED_LANGS:
                err(path, i, f"code fence language '{m.group(2)}' is not in the allowed list {sorted(ALLOWED_LANGS - {''})}")
        elif m and in_fence and not raw.strip().strip("`~"):
            in_fence = False

    # asides
    depth = 0
    for i, raw in enumerate(lines, start=body_line + 1):
        s = raw.strip()
        if re.match(r"^:::(note|tip|caution|danger)(\[.*\])?$", s):
            depth += 1
        elif s == ":::":
            depth -= 1
            if depth < 0:
                err(path, i, "':::' closes an aside that was not opened")
                depth = 0
        elif s.startswith(":::"):
            err(path, i, f"unknown aside syntax {s!r}")
    if depth != 0:
        err(path, 0, "unclosed ':::' aside")

    # components in mdx
    imported = set()
    if is_mdx:
        for m in re.finditer(r"^import\s+\{([^}]*)\}\s+from\s+['\"]([^'\"]+)['\"]", body, flags=re.M):
            if m.group(2) != "@astrojs/starlight/components":
                err(path, 0, f"import from '{m.group(2)}': only @astrojs/starlight/components is allowed")
            for name in m.group(1).split(","):
                imported.add(name.strip())
        for m in re.finditer(r"^import\s+(\w+)\s+from\s+['\"]([^'\"]+)['\"]", body, flags=re.M):
            if m.group(1) not in OWN_COMPONENTS or not (path.parent / m.group(2)).is_file():
                err(path, 0, f"import {m.group(1)} from '{m.group(2)}': not one of this site's components")
            imported.add(m.group(1))
        for name in imported - ALLOWED_COMPONENTS - OWN_COMPONENTS:
            err(path, 0, f"component '{name}' is not one of the allowed built-ins {sorted(ALLOWED_COMPONENTS)}")

    used = set()
    for i, raw in enumerate(lines, start=body_line + 1):
        line = raw
        if is_mdx and re.match(r"^import\s", raw):
            continue
        for m in re.finditer(r"</?([A-Za-z][\w.]*)", line):
            tag = m.group(1)
            if is_mdx and tag in ALLOWED_COMPONENTS | OWN_COMPONENTS:
                used.add(tag)
                continue
            if is_mdx:
                err(path, i, f"raw '<{tag}' outside code in .mdx (wrap in backticks or write &lt;)")
            else:
                err(path, i, f"raw '<{tag}' outside code (it would be swallowed as HTML; wrap in backticks)")
        if is_mdx and re.search(r"[{}]", line):
            err(path, i, "raw '{' or '}' outside code in .mdx (it starts a JS expression; wrap in backticks)")
        if re.search(r"<(?![A-Za-z/!])", line) and "&lt;" not in line:
            err(path, i, "stray '<' outside code")
    for tag in used - imported:
        err(path, 0, f"component <{tag}> is used but not imported")

    # table cells: '|' inside inline code breaks the table
    for i, raw in enumerate(body.split("\n"), start=body_line + 1):
        pass
    in_fence = None
    for i, raw in enumerate(body.split("\n"), start=body_line + 1):
        m = FENCE.match(raw)
        if in_fence:
            if m and m.group(2)[0] == in_fence[0]:
                in_fence = None
            continue
        if m:
            in_fence = m.group(2)
            continue
        if raw.lstrip().startswith("|"):
            for code in re.findall(r"`+([^`\n]+)`+", raw):
                if "|" in code and "\\|" not in code:
                    err(path, i, f"'|' inside a code span in a table row ({code!r}); it splits the cell")

    # links
    links = []
    for i, raw in enumerate(lines, start=body_line + 1):
        for m in LINK_MD.finditer(raw):
            links.append((i, m.group(1)))
        for m in LINK_HREF.finditer(raw):
            links.append((i, m.group(1)))
    # raw links inside code are not links, but hero action links are in frontmatter
    fm_text = text.split("\n---\n", 1)[0]
    for i, raw in enumerate(fm_text.split("\n"), start=1):
        m = re.match(r"^\s*(?:-\s+)?link:\s*(\S+)\s*$", raw)
        if m:
            links.append((i, m.group(1).strip("'\"")))

    own_slugs = anchors.get(path, set())
    for i, target in links:
        if target.startswith(("http://", "https://", "mailto:")):
            continue
        if target.startswith("#"):
            if target[1:] not in own_slugs:
                err(path, i, f"anchor '{target}' not found on this page")
            continue
        if not target.startswith("/"):
            err(path, i, f"relative link '{target}': use an absolute path like /guides/forks/")
            continue
        path_part, _, anchor = target.partition("#")
        path_part = path_part.split("?")[0]
        if path_part in public_files:
            continue
        norm = path_part if path_part.endswith("/") else path_part + "/"
        if norm != path_part:
            err(path, i, f"link '{target}' should end with '/' (Starlight URLs do)")
        slug = norm.strip("/")
        target_page = pages.get(slug)
        if target_page is None:
            err(path, i, f"link '{target}' points at a page that does not exist")
            continue
        if anchor and anchor not in anchors.get(target_page, set()):
            err(path, i, f"anchor '#{anchor}' not found on {url_of(slug)}")


# --------------------------------------------------------------------------
# sidebar
# --------------------------------------------------------------------------

def check_sidebar(pages):
    cfg = SITE / "astro.config.mjs"
    if not cfg.exists():
        err("astro.config.mjs", 0, "missing")
        return
    text = cfg.read_text()
    # drop comments so that a commented-out slug is not counted
    text_nc = re.sub(r"//[^\n]*", "", text)
    slugs = re.findall(r"slug:\s*['\"]([^'\"]+)['\"]", text_nc)
    seen = set()
    for s in slugs:
        if s in seen:
            err("astro.config.mjs", 0, f"sidebar slug '{s}' appears twice")
        seen.add(s)
        if s not in pages:
            err("astro.config.mjs", 0, f"sidebar slug '{s}' is not a page under src/content/docs")
    for s in pages:
        if s != "" and s not in seen:
            err("astro.config.mjs", 0, f"page '{s}' is not in the sidebar")
    for needed in ("starlight(", "title:", "sidebar:"):
        if needed not in text_nc:
            err("astro.config.mjs", 0, f"expected '{needed}' in the config")
    if "site:" in text_nc and "TODO" not in text:
        pass  # a real site URL may be set later


def check_package():
    pkg = SITE / "package.json"
    try:
        data = json.loads(pkg.read_text())
    except Exception as e:  # noqa: BLE001
        err("package.json", 0, f"does not parse: {e}")
        return
    if data.get("type") != "module":
        err("package.json", 0, '"type" must be "module"')
    for s in ("dev", "build", "preview"):
        if s not in data.get("scripts", {}):
            err("package.json", 0, f"missing script '{s}'")
    for d in ("astro", "@astrojs/starlight"):
        if d not in data.get("dependencies", {}):
            err("package.json", 0, f"missing dependency '{d}'")
    for f in ("tsconfig.json", "src/content.config.ts", ".gitignore"):
        if not (SITE / f).exists():
            err(f, 0, "missing")
    cc = SITE / "src" / "content.config.ts"
    if cc.exists():
        t = cc.read_text()
        for needle in ("docsLoader()", "docsSchema()", "defineCollection"):
            if needle not in t:
                err("src/content.config.ts", 0, f"expected '{needle}'")
    tsc = SITE / "tsconfig.json"
    if tsc.exists():
        try:
            if "astro/tsconfigs/strict" not in json.loads(tsc.read_text()).get("extends", ""):
                err("tsconfig.json", 0, "should extend astro/tsconfigs/strict")
        except Exception as e:  # noqa: BLE001
            err("tsconfig.json", 0, f"does not parse: {e}")


# --------------------------------------------------------------------------

def main():
    files = page_files()
    if not files:
        print("no pages found under", DOCS)
        return 1
    pages = {}
    for p in files:
        s = slug_of(p)
        if s in pages:
            err(p, 0, f"two files produce the slug '{s or '/'}'")
        pages[s] = p
    public_files = {"/" + f.relative_to(PUBLIC).as_posix() for f in PUBLIC.rglob("*") if f.is_file()}

    parsed = {}
    anchors = {}
    for p in files:
        text = p.read_text()
        keys, body, body_line = check_frontmatter(p, text)
        parsed[p] = (text, keys, body, body_line)
        anchors[p] = heading_slugs(body)
    for p in files:
        text, keys, body, body_line = parsed[p]
        check_body(p, text, keys, body, body_line, pages, public_files, anchors)

    check_sidebar(pages)
    check_package()

    for need in ("/explainers/plain-words.html", "/explainers/next-steps.html"):
        if need not in public_files:
            err("public", 0, f"missing {need}")

    if errors:
        print("\n".join(errors))
        print(f"\n{len(errors)} problem(s) in {len(files)} page(s).")
        return 1
    print(f"ok: {len(files)} pages, sidebar and links consistent.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
