#!/usr/bin/env python3
"""分析基准清单里结构最丰富的 EPUB，抽取章节 XHTML 结构供 L1 转换器预研。"""
import json
import re
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
scan = json.loads((ROOT / "docs/research/wps-integration/artifacts/longdoc-scan.json").read_text(encoding="utf-8"))
champs = [x for x in scan["items"] if x.get("kind") == "epub" and "大规模数据处理" in x["file"]]
if not champs:
    print("champion epub not found")
    raise SystemExit(1)
champ = champs[0]
src = ROOT.parent / "电子书" / champ["rel"]  # ROOT = d:/lj/absorb ; parent = d:/lj
# champ rel 是相对电子书目录的路径
src = ROOT.parent / "电子书" / champ["rel"]
print("champion:", champ["file"])
print("h/tbl/lst:", champ.get("h_tags"), champ.get("table_tags"), champ.get("list_tags"),
      "sample_chars:", champ.get("sample_chars"))
print("src exists:", src.exists(), src)

if not src.exists():
    raise SystemExit(2)

with zipfile.ZipFile(src) as z:
    htmls = [n for n in z.namelist() if re.search(r"\.(x?html)$", n, re.I)]
    print("html files:", len(htmls), "sample:", htmls[:3])
    # 找一个含 h1/h2/table 的章节
    target = None
    for n in htmls:
        s = z.read(n).decode("utf-8", "ignore")
        if "<h1" in s.lower() and ("<table" in s.lower() or "<h2" in s.lower()):
            target = (n, s)
            break
    if not target:
        target = (htmls[0], z.read(htmls[0]).decode("utf-8", "ignore"))
    n, s = target
    print("target chapter:", n, "len:", len(s))
    counts = {t: len(re.findall(r"<" + t + r"\b", s, re.I))
              for t in ("h1", "h2", "h3", "h4", "table", "tr", "ul", "ol", "li", "pre", "img")}
    print("tag counts:", counts)
    # 结构化标签样例
    for tag in ("h1", "h2", "table", "pre"):
        m = re.search(r"<" + tag + r"[^>]*>.*?</" + tag + r">", s, re.I | re.S)
        if m:
            snippet = m.group(0)[:220].replace("\n", " ")
            print(f"  <{tag}> sample:", snippet)
    # 输出一份纯文本+标签统计供报告引用
    out = ROOT / "docs/research/wps-integration/artifacts/epub-chapter-structure.json"
    out.write_text(json.dumps({
        "source_file": champ["file"], "chapter": n, "tag_counts": counts,
        "chapter_chars": len(s),
    }, ensure_ascii=False, indent=2), encoding="utf-8")
    print("wrote", out)
