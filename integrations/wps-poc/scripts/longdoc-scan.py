#!/usr/bin/env python3
"""扫描真实电子书目录，产出长文档文本层/结构可提取性基准清单（L4）。

- PDF：pdfinfo 取页数，pdftotext 抽样若干页测文本层字符数，判定 text/scanned/mixed。
- EPUB：zip 内 OPF 取 spine 章节数与标题，抽取 XHTML 统计标题/表格/列表标签。
- 只读，不改动源文档；结果写 artifacts/longdoc-scan.json。

用法：python scripts/longdoc-scan.py <dir> [output.json]
"""
import json
import os
import re
import subprocess
import sys
import time
import zipfile
from pathlib import Path

SAMPLE_PAGES = (3, 10, 30, 60)       # PDF 抽样页（1-based）
SCANNED_THRESHOLD = 50               # 单页 < 50 字符视为扫描页
TEXT_THRESHOLD = 200                 # 单页 >= 200 字符视为文本页


def run(cmd, timeout=20):
    try:
        return subprocess.run(cmd, capture_output=True, timeout=timeout)
    except (subprocess.TimeoutExpired, FileNotFoundError):
        return None


def probe_pdf(path):
    t0 = time.time()
    rec = {"kind": "pdf", "file": os.path.basename(path),
           "size_mb": round(path.stat().st_size / 1024 / 1024, 2)}
    info = run(["pdfinfo", str(path)])
    pages, encrypted = 0, False
    if info and info.returncode == 0:
        for line in info.stdout.decode("utf-8", "ignore").splitlines():
            low = line.lower()
            if low.startswith("pages:"):
                try:
                    pages = int(line.split(":", 1)[1].strip())
                except ValueError:
                    pass
            elif low.startswith("encrypted:"):
                encrypted = "yes" in low
    per_page = {}
    for p in SAMPLE_PAGES:
        if pages and p > pages:
            continue
        r = run(["pdftotext", "-f", str(p), "-l", str(p), str(path), "-"])
        if r and r.returncode == 0:
            per_page[p] = len(r.stdout.decode("utf-8", "ignore").strip())
    counts = list(per_page.values())
    if encrypted:
        layer = "encrypted"
    elif not counts:
        layer = "unknown"
    elif all(c < SCANNED_THRESHOLD for c in counts):
        layer = "scanned"
    elif all(c >= TEXT_THRESHOLD for c in counts):
        layer = "text"
    else:
        layer = "mixed"
    rec.update({"pages": pages, "encrypted": encrypted, "layer": layer,
                "sample_chars": per_page, "probe_ms": round((time.time() - t0) * 1000)})
    return rec


def probe_epub(path):
    t0 = time.time()
    rec = {"kind": "epub", "file": os.path.basename(path),
           "size_kb": round(path.stat().st_size / 1024)}
    try:
        with zipfile.ZipFile(path) as z:
            names = z.namelist()
            opf = next((n for n in names if n.endswith(".opf")), None)
            spine, title = 0, ""
            if opf:
                xml = z.read(opf).decode("utf-8", "ignore")
                spine = len(re.findall(r"<itemref\b", xml))
                m = re.search(r"<dc:title[^>]*>([^<]+)</dc:title>", xml)
                if m:
                    title = m.group(1).strip()
            html_names = [n for n in names if re.search(r"\.(x?html|htm)$", n, re.I)]
            h = tbl = lst = chars = 0
            for n in html_names[:40]:
                s = z.read(n).decode("utf-8", "ignore")
                h += len(re.findall(r"<h[1-6]\b", s, re.I))
                tbl += len(re.findall(r"<table\b", s, re.I))
                lst += len(re.findall(r"<(ul|ol)\b", s, re.I))
                chars += len(re.sub(r"<[^>]+>", "", s).strip())
            rec.update({"title": title, "spine": spine, "h_tags": h, "table_tags": tbl,
                        "list_tags": lst, "sample_chars": chars, "layer": "text",
                        "probe_ms": round((time.time() - t0) * 1000)})
    except Exception as e:
        rec.update({"layer": "error", "error": str(e)[:120]})
    return rec


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        sys.exit(2)
    root = Path(sys.argv[1])
    out = (Path(sys.argv[2]) if len(sys.argv) > 2
           else Path(__file__).resolve().parents[3] / "docs" / "research" / "wps-integration" / "artifacts" / "longdoc-scan.json")

    files = [p for p in root.rglob("*")
             if p.suffix.lower() in (".pdf", ".epub") and not p.name.startswith("~")]
    print(f"found {len(files)} pdf/epub files")
    items = []
    for i, p in enumerate(files):
        try:
            rec = probe_pdf(p) if p.suffix.lower() == ".pdf" else probe_epub(p)
        except Exception as e:
            rec = {"kind": p.suffix.lower().lstrip("."), "layer": "error", "error": str(e)[:120]}
        rec["rel"] = str(p.relative_to(root))
        items.append(rec)
        if (i + 1) % 20 == 0:
            print(f"  scanned {i+1}/{len(files)}")

    summary = {
        "scanned_at": time.strftime("%Y-%m-%d %H:%M:%S"),
        "source_dir": str(root),
        "totals": {
            "files": len(items),
            "pdf_text": sum(1 for x in items if x.get("kind") == "pdf" and x.get("layer") == "text"),
            "pdf_mixed": sum(1 for x in items if x.get("kind") == "pdf" and x.get("layer") == "mixed"),
            "pdf_scanned": sum(1 for x in items if x.get("kind") == "pdf" and x.get("layer") == "scanned"),
            "pdf_other": sum(1 for x in items if x.get("kind") == "pdf" and x.get("layer") in ("unknown", "encrypted", "error")),
            "epub": sum(1 for x in items if x.get("kind") == "epub"),
        },
        "items": items,
    }
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(summary, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"\nwrote {out}")
    print(json.dumps(summary["totals"], ensure_ascii=False))


if __name__ == "__main__":
    main()
