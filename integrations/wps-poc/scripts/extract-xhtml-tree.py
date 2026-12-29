#!/usr/bin/env python3
"""把真实 EPUB 的某个 XHTML 章节解析成节点树 JSON，作为 L1 结构化转换器的真实输入。

节点格式：{tag, attrs, text, children}；text 为该节点直接文本子节点。
只用标准库 html.parser，无第三方依赖。

用法：python extract-xhtml-tree.py <epub> [chapter-match] [out.json]
"""
import json
import re
import sys
import zipfile
from html.parser import HTMLParser
from pathlib import Path

VOID = {"br", "img", "hr", "meta", "link", "input"}
KEEP = {"h1", "h2", "h3", "h4", "h5", "h6", "p", "table", "thead", "tbody", "tr", "th", "td",
        "ul", "ol", "li", "pre", "code", "blockquote", "div", "span", "a", "strong", "b",
        "em", "i", "figure", "figcaption", "br", "img", "title", "caption"}


class TreeBuilder(HTMLParser):
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.root = {"tag": "#root", "attrs": {}, "text": "", "children": []}
        self.stack = [self.root]

    def handle_starttag(self, tag, attrs):
        node = {"tag": tag.lower(), "attrs": dict(attrs), "text": "", "children": []}
        self.stack[-1]["children"].append(node)
        if tag.lower() not in VOID:
            self.stack.append(node)

    def handle_startendtag(self, tag, attrs):
        self.stack[-1]["children"].append(
            {"tag": tag.lower(), "attrs": dict(attrs), "text": "", "children": []})

    def handle_endtag(self, tag):
        t = tag.lower()
        for i in range(len(self.stack) - 1, 0, -1):
            if self.stack[i]["tag"] == t:
                del self.stack[i:]
                break

    def handle_data(self, data):
        self.stack[-1]["text"] += data

    def result(self):
        return self.root


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        sys.exit(2)
    epub = Path(sys.argv[1])
    match = sys.argv[2] if len(sys.argv) > 2 else "part0001"
    out = Path(sys.argv[3]) if len(sys.argv) > 3 else Path("artifacts/xhtml-tree.json")

    with zipfile.ZipFile(epub) as z:
        htmls = [n for n in z.namelist() if re.search(r"\.(x?html)$", n, re.I)]
        # 选结构最丰富的一章：含 h1/h2/table 且标签数最多
        best = None
        for n in htmls:
            s = z.read(n).decode("utf-8", "ignore")
            if match not in n:
                continue
            score = (len(re.findall(r"<h[12]\b", s, re.I)) * 5
                     + len(re.findall(r"<table\b", s, re.I)) * 3
                     + len(re.findall(r"<pre\b", s, re.I)))
            if best is None or score > best[0]:
                best = (score, n, s)
        if best is None:
            print("no chapter matched", match)
            sys.exit(3)
        score, name, html = best
        print(f"chapter={name} score={score} chars={len(html)}")

    tb = TreeBuilder()
    tb.feed(html)
    tree = tb.result()

    def count(node, acc):
        tag = node["tag"]
        acc[tag] = acc.get(tag, 0) + 1
        for c in node["children"]:
            count(c, acc)
        return acc

    stats = count(tree, {})
    print("node counts:", {k: v for k, v in sorted(stats.items()) if k in KEEP})

    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps({"source": str(epub), "chapter": name,
                               "node_stats": stats, "tree": tree},
                              ensure_ascii=False), encoding="utf-8")
    print("wrote", out, "bytes:", out.stat().st_size)


if __name__ == "__main__":
    main()
