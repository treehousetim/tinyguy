"""A small Markdown to HTML renderer for this repository's own docs (no packages).

Covers what the docs use: #-headings (with anchors), paragraphs, fenced code blocks,
tables, bullet and numbered lists (one level, with continuation lines), block quotes,
and inline `code`, **bold**, *italic* and [links](url). Everything is HTML-escaped
first, so nothing in a doc becomes markup it didn't ask for."""
from __future__ import annotations

import html
import re


def slug(text: str) -> str:
    """A heading's id, as GitHub makes it for these pages: apostrophes dropped (doesn't ->
    doesnt), every other run of characters that aren't letters or digits a hyphen."""
    plain = re.sub(r"['\u2019]", "", re.sub(r"<[^>]+>", "", text))
    return re.sub(r"[^a-z0-9]+", "-", plain.lower()).strip("-")


def _inline(text: str) -> str:
    # Code spans first, set aside under placeholders (nothing inside them is markup), so
    # bold, italic and links can wrap them: **`.tinyguy.toml`** is bold code.
    codes: list[str] = []

    def keep(m: re.Match) -> str:
        codes.append(f"<code>{html.escape(m[1], quote=False)}</code>")
        return f"\x00{len(codes) - 1}\x00"
    p = re.sub(r"`([^`]+)`", keep, text.replace("\x00", ""))
    p = html.escape(p, quote=False)
    p = re.sub(r"\*\*(.+?)\*\*", r"<strong>\1</strong>", p)
    p = re.sub(r"(?<![\w*])\*(?!\s)(.+?)(?<!\s)\*(?![\w*])", r"<em>\1</em>", p)

    def link(m: re.Match) -> str:
        url = m[2]
        if not re.match(r"^(https?://|/|#)", url):  # no javascript: and the like
            return m[0]
        return f'<a href="{html.escape(url)}">{m[1]}</a>'
    p = re.sub(r"\[([^\]]+)\]\(([^)\s]+)\)", link, p)
    return re.sub(r"\x00(\d+)\x00", lambda m: codes[int(m[1])], p)


def _cells(line: str) -> list[str]:
    line = line.strip()
    if line.startswith("|"):
        line = line[1:]
    if line.endswith("|"):
        line = line[:-1]
    # split on | not inside a code span
    cells, cur, in_code = [], "", False
    for ch in line:
        if ch == "`":
            in_code = not in_code
        if ch == "|" and not in_code:
            cells.append(cur.strip())
            cur = ""
        else:
            cur += ch
    cells.append(cur.strip())
    return cells


def render(md: str) -> str:
    lines = md.splitlines()
    out: list[str] = []
    i = 0
    para: list[str] = []

    def flush():
        if para:
            out.append(f"<p>{_inline(' '.join(x.strip() for x in para))}</p>")
            para.clear()

    while i < len(lines):
        line = lines[i]
        if line.startswith("```"):
            flush()
            lang = line[3:].strip()
            body = []
            i += 1
            while i < len(lines) and not lines[i].startswith("```"):
                body.append(lines[i])
                i += 1
            i += 1
            cls = f' class="lang-{html.escape(lang)}"' if lang else ""
            out.append(f"<pre><code{cls}>{html.escape(chr(10).join(body), quote=False)}</code></pre>")
            continue
        m = re.match(r"^(#{1,6})\s+(.*)$", line)
        if m:
            flush()
            n, text = len(m[1]), _inline(m[2].strip())
            out.append(f'<h{n} id="{slug(text)}">{text}</h{n}>')
            i += 1
            continue
        if line.lstrip().startswith("|") and i + 1 < len(lines) and re.match(r"^\s*\|?\s*:?-{3,}", lines[i + 1]):
            flush()
            head = _cells(line)
            i += 2
            rows = []
            while i < len(lines) and lines[i].lstrip().startswith("|"):
                rows.append(_cells(lines[i]))
                i += 1
            th = "".join(f"<th>{_inline(c)}</th>" for c in head)
            # each cell names its column (data-label), for a narrow screen that shows a row as lines
            labels = [html.escape(html.unescape(re.sub(r"<[^>]+>", "", _inline(c))).strip(), quote=True) for c in head]
            cell = lambda k, c: f'<td data-label="{labels[k]}">' if k < len(labels) and labels[k] else "<td>"
            trs = "".join("<tr>" + "".join(f"{cell(k, c)}{_inline(c)}</td>" for k, c in enumerate(r)) + "</tr>" for r in rows)
            out.append(f"<div class=\"table\"><table><thead><tr>{th}</tr></thead><tbody>{trs}</tbody></table></div>")
            continue
        lm = re.match(r"^(\s*)([-*]|\d+\.)\s+(.*)$", line)
        if lm:
            flush()
            ordered = lm[2][0].isdigit()
            items: list[list[str]] = []
            while i < len(lines):
                cur = re.match(r"^(\s*)([-*]|\d+\.)\s+(.*)$", lines[i])
                if cur and cur[2][0].isdigit() == ordered:
                    items.append([cur[3]])
                    i += 1
                elif items and lines[i].startswith((" ", "\t")) and lines[i].strip():
                    items[-1].append(lines[i].strip())   # a continuation of the item
                    i += 1
                else:
                    break
            tag = "ol" if ordered else "ul"
            out.append(f"<{tag}>" + "".join(f"<li>{_inline(' '.join(it))}</li>" for it in items) + f"</{tag}>")
            continue
        if line.startswith(">"):
            flush()
            quote = []
            while i < len(lines) and lines[i].startswith(">"):
                quote.append(lines[i][1:].strip())
                i += 1
            out.append(f"<blockquote><p>{_inline(' '.join(quote))}</p></blockquote>")
            continue
        if not line.strip():
            flush()
        else:
            para.append(line)
        i += 1
    flush()
    return "\n".join(out)
