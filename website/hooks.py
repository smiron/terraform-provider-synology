"""Turns docs/, laid out for the Terraform Registry, into a site.

The registry builds its menu from each page's front matter. MkDocs does not, so
this builds the menu, adds an overview of each kind of page, and adapts links.
"""

import re
from pathlib import Path

import yaml
from mkdocs.structure.files import File

ASSETS = Path(__file__).parent / "assets"
KINDS = {
    "resources": ("Resources", "What the provider can manage."),
    "data-sources": ("Data Sources", "What the provider can read. A data source never changes DSM."),
    "actions": ("Actions", "What Terraform 1.14 or later can do once, on request."),
    "functions": ("Functions", "Functions for expressions, in Terraform 1.8 or later."),
}
# The order of reading; a guide that is not named here comes after them.
GUIDES = ["getting-started", "importing-an-existing-nas", "dsm-settings", "secrets", "upgrading-to-0.7", "troubleshooting"]
GROUPS = {"Api": "Any DSM API", "Filestation": "File Station", "": "Other"}


def _meta(path):
    return yaml.safe_load(path.read_text(encoding="utf-8").split("---\n", 2)[1]) or {}


def _pages(docs, kind):
    """(group, name, summary, path) of each page of a kind, by group and name."""
    pages = []
    for path in sorted((docs / kind).glob("*.md")):
        meta = _meta(path)
        prefix = "" if kind == "functions" else "synology_"
        summary = (meta.get("description") or "").strip().split("\n")[0]
        summary = re.split(r"(?<=[^.]{3}[.])\s", summary)[0]
        group = meta.get("subcategory") or ""
        pages.append((GROUPS.get(group, group), prefix + path.stem, summary, f"{kind}/{path.name}"))
    return sorted(pages, key=lambda p: (p[0] == "Other", p[0], p[1]))


def _overview(kind, pages):
    title, intro = KINDS[kind]
    lines = [f"# {title}", "", intro]
    groups = list(dict.fromkeys(p[0] for p in pages))
    for group in groups:
        if len(groups) > 1:
            lines += ["", f"## {group}"]
        lines += ["", "| Name | What it is |", "| --- | --- |"]
        for g, name, summary, path in pages:
            if g == group:
                text = summary.replace("|", "\\|").replace("<", "&lt;")
                lines.append(f"| [`{name}`]({Path(path).name}) | {text} |")
    return "\n".join(lines) + "\n"


def on_config(config):
    docs = Path(config.docs_dir)
    guides = {p.stem: p for p in (docs / "guides").glob("*.md")}
    order = [g for g in GUIDES if g in guides] + sorted(set(guides) - set(GUIDES))
    nav = [
        {"Provider": "index.md"},
        {"Guides": [{_meta(guides[g])["page_title"]: f"guides/{g}.md"} for g in order]},
    ]
    for kind, (title, _) in KINDS.items():
        pages = _pages(docs, kind)
        items = [f"{kind}/index.md"]
        groups = list(dict.fromkeys(p[0] for p in pages))
        for group in groups:
            entries = [{name: path} for g, name, _, path in pages if g == group]
            items += [{group: entries}] if len(groups) > 1 else entries
        nav.append({title: items})
    config.nav = nav
    return config


def on_files(files, config):
    docs = Path(config.docs_dir)
    for kind in KINDS:
        files.append(File.generated(config, f"{kind}/index.md", content=_overview(kind, _pages(docs, kind))))
    for asset in ASSETS.iterdir():
        files.append(File.generated(config, f"assets/{asset.name}", abs_src_path=str(asset)))
    return files


def on_page_markdown(markdown, page, config, files):
    # The registry wants links without ".md"; MkDocs checks only those with it.
    return re.sub(r"\]\((\.\./(?:guides|resources|data-sources|actions|functions)/[\w.-]+?)(#[\w-]+)?\)", r"](\1.md\2)", markdown)
