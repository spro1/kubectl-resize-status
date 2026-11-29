#!/usr/bin/env python3
"""Render captured terminal output as an SVG for the README.

Usage: hack/term-svg.py OUT.svg 'COMMAND' OUTPUT.txt ['COMMAND' OUTPUT.txt ...]
The text files hold real plugin output; nothing is typed by hand into the images.
"""
import sys
import textwrap
from xml.sax.saxutils import escape

FONT, LINE, CHAR, PAD, BAR, WRAP = 13, 19, 7.9, 18, 34, 104
FG, DIM, BG = "#c9d1d9", "#8b949e", "#0d1117"
NBSP = "\u00a0"
MARKS = {"✓": "#3fb950", "✗": "#f85149", "!": "#d29922", "?": DIM, "•": DIM}


def span(text, fill=FG, bold=False):
    weight = ' font-weight="700"' if bold else ""
    # non-breaking spaces: renderers collapse ordinary ones and the columns would fall apart
    return f'<tspan fill="{fill}"{weight}>{escape(text.replace(" ", NBSP))}</tspan>'


def render(line):
    stripped = line.lstrip()
    indent = line[: len(line) - len(stripped)]
    if line.startswith("    ") and render.in_command:
        return span(line, "#ffffff", True)
    render.in_command = line.startswith("$ ")
    if line.startswith("$ "):
        return span("$ ", "#7ee787", True) + span(line[2:], "#ffffff", True)
    if stripped[:1] in MARKS and stripped[1:2] == " ":
        return span(indent) + span(stripped[0], MARKS[stripped[0]], True) + span(stripped[1:])
    first = stripped.split(" ")[0]
    if first.isupper() and len(first) > 2:  # table header
        return span(line, DIM)
    if stripped.startswith("Verdict:"):
        return span(line, "#ffffff", True)
    if not line.startswith(" ") and stripped and not stripped[0].isdigit() and ":" not in stripped.split(" ")[0] and len(stripped.split("  ")) == 1:
        return span(line, "#58a6ff", True)  # section title such as "Why", "Notes", "Next steps"
    return span(line)


render.in_command = False


def main():
    out, args = sys.argv[1], sys.argv[2:]
    lines = []
    for i in range(0, len(args), 2):
        if lines:
            lines.append("")
        lines += textwrap.wrap("$ " + args[i], WRAP, subsequent_indent="    ")
        for raw in open(args[i + 1], encoding="utf-8").read().rstrip("\n").split("\n"):
            indent = len(raw) - len(raw.lstrip())
            lines += textwrap.wrap(raw, WRAP, subsequent_indent=" " * (indent + 4), drop_whitespace=False,
                                   break_long_words=False, replace_whitespace=False) or [""]
    width = int(max(len(l) for l in lines) * CHAR + 2 * PAD)
    height = BAR + len(lines) * LINE + PAD
    svg = [
        f'<svg xmlns="http://www.w3.org/2000/svg" width="{width}" height="{height}" viewBox="0 0 {width} {height}" role="img">',
        f'<rect width="{width}" height="{height}" rx="8" fill="{BG}"/>',
        *(f'<circle cx="{PAD + 16 * i}" cy="17" r="5.5" fill="{c}"/>' for i, c in enumerate(["#ff5f56", "#ffbd2e", "#27c93f"])),
        f'<g font-family="ui-monospace,SFMono-Regular,Menlo,Consolas,\'Liberation Mono\',monospace" font-size="{FONT}" xml:space="preserve">',
    ]
    for n, line in enumerate(lines):
        if line:
            # textLength pins every line to the grid whatever monospace font the viewer has
            svg.append(f'<text x="{PAD}" y="{BAR + (n + 1) * LINE - 5}" textLength="{len(line) * CHAR:.1f}" '
                       f'lengthAdjust="spacingAndGlyphs">{render(line)}</text>')
    svg += ["</g>", "</svg>", ""]
    open(out, "w", encoding="utf-8").write("\n".join(svg))


if __name__ == "__main__":
    main()
