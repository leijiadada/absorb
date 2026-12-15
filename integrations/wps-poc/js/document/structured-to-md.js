/**
 * structured-to-md.js —— 结构保真转换器 POC（L1）
 *
 * 输入：DOM-like 节点树 {tag, attrs, text, children[]}。
 *   - 预研期由 scripts/extract-xhtml-tree.py 从真实 EPUB 章节提取；
 *   - 正式 WPS 集成时由 DOMParser 解析 doc.WordOpenXML 得到同构树（见文末 note）。
 * 输出：结构化 Markdown + 结构统计（供断言）。
 *
 * 算法与 extension/pageconvert.js 同构：
 *   - h1-h6 → # ...；pre → ``` 代码块；br → 换行
 *   - table → 管道表，colspan 横向占位 / rowspan 纵向复制 / caption 独立行
 *   - ol/ul → 列表，ol 补回序号（支持 start）；嵌套缩进
 *   - img → ![alt|WxH](src) 占位
 * 纯函数、无副作用，可在 WPS WebView / Node 双跑。
 */
(function (global) {
  "use strict";

  var MAX_IMAGES = 20;
  var MAX_CHARS = 100000; // 对齐扩展 grab.js MAX_PAGE_TEXT_CHARS，超限标记 truncated

  function attrNum(node, name, def) {
    var v = parseInt(node.attrs && node.attrs[name], 10);
    return isNaN(v) ? def : v;
  }

  function inlineText(node) {
    var b = [];
    (function walk(n) {
      if (!n) return;
      if (n.nodeType === 3 || n.tag === "#text") { b.push(n.text || ""); return; }
      if (n.tag === "br") { b.push("\n"); return; }
      if (n.text) b.push(n.text);
      var ch = n.children || [];
      for (var i = 0; i < ch.length; i++) walk(ch[i]);
    })(node);
    return b.join("");
  }

  function collapseBlank(s) {
    return s.replace(/\n{3,}/g, "\n\n");
  }

  function renderInline(node, stats) {
    var b = [];
    (function walk(n) {
      if (!n) return;
      if (n.tag === "#text") { b.push(n.text || ""); return; }
      var t = String(n.tag || "").toLowerCase();
      var text = n.text || "";
      if (t === "br") { b.push("\n"); return; }
      if (t === "strong" || t === "b") { b.push("**" + (text || inlineText(n)) + "**"); return; }
      if (t === "em" || t === "i") { b.push("*" + (text || inlineText(n)) + "*"); return; }
      if (t === "code") { b.push("`" + (text || inlineText(n)).replace(/\n/g, " ") + "`"); return; }
      if (t === "a") {
        var href = (n.attrs && n.attrs.href) || "";
        var label = text || inlineText(n);
        b.push(href ? "[" + label + "](" + href + ")" : label);
        return;
      }
      if (t === "img") {
        var src = (n.attrs && (n.attrs.src || n.attrs["data-src"])) || "";
        var alt = (n.attrs && n.attrs.alt) || "";
        stats.images.push({ src: src, alt: alt, id: "img" + stats.images.length });
        if (stats.images.length <= MAX_IMAGES) {
          b.push("![" + alt + "](" + src + ")");
        }
        return;
      }
      if (text) b.push(text);
      var ch = n.children || [];
      for (var i = 0; i < ch.length; i++) walk(ch[i]);
    })(node);
    return b.join("");
  }

  function renderPipeTable(table, stats, opts) {
    var trs = [];
    (function walk(n) {
      if (!n || !n.children) return;
      var t = String(n.tag || "").toLowerCase();
      if (t === "table" && n !== table) return; // 嵌套 table：文本经外层单元格保留
      if (t === "tr") { trs.push(n); return; }
      for (var i = 0; i < n.children.length; i++) walk(n.children[i]);
    })(table);
    if (!trs.length) return false;

    function cellText(cell) {
      return renderInline(cell, stats).split("|").join("").trim();
    }
    function hasBlockChild(n) {
      var found = false;
      (function scan(x) {
        if (found || !x.children) return;
        var t = String(x.tag || "").toLowerCase();
        if (x !== n && (t === "p" || /^h[1-6]$/.test(t))) { found = true; return; }
        for (var i = 0; i < x.children.length; i++) scan(x.children[i]);
      })(n);
      return found;
    }

    // 布局表格判定：>50% 单元格含 p/h1-h6 → 回退散行（与 pageconvert 一致）。
    // L1 修正：EPUB/WordOpenXML 的 td 内**天然**包 <p>/<w:p>，这条网页启发式
    // 会误杀真表格（实测 20 个真表只剩 13 个）。文档源（assumeStructured=true）
    // 关闭此判定——文档里的表格就是要保结构，不存在"用 table 做页面布局"的场景。
    if (!opts || !opts.assumeStructured) {
      var blocky = 0, total = 0;
      trs.forEach(function (tr) {
        tr.children.forEach(function (c) {
          var ct = String(c.tag || "").toLowerCase();
          if (ct !== "td" && ct !== "th") return;
          total++;
          if (hasBlockChild(c)) blocky++;
        });
      });
      if (total > 0 && blocky * 2 > total) return false;
    }

    // 网格填充：colspan 横向占位，rowspan 纵向复制
    var grid = [];
    trs.forEach(function (tr, ri) {
      var col = 0;
      tr.children.forEach(function (c) {
        var ct = String(c.tag || "").toLowerCase();
        if (ct !== "td" && ct !== "th") return;
        while (ri < grid.length && col < grid[ri].length && grid[ri][col] !== "") col++;
        var cs = Math.max(1, attrNum(c, "colspan", 1));
        var rs = Math.max(1, attrNum(c, "rowspan", 1));
        var text = cellText(c);
        for (var dr = 0; dr < rs; dr++) {
          while (grid.length <= ri + dr) grid.push([]);
          for (var dc = 0; dc < cs; dc++) {
            while (grid[ri + dr].length <= col + dc) grid[ri + dr].push("");
            grid[ri + dr][col + dc] = text;
          }
        }
        col += cs;
      });
    });
    var width = 0;
    grid.forEach(function (row) { if (row.length > width) width = row.length; });
    if (!width) return false;

    var out = [];
    // caption 独立行
    (table.children || []).forEach(function (c) {
      if (String(c.tag || "").toLowerCase() === "caption") {
        var cap = renderInline(c, stats).trim();
        if (cap) out.push(cap + "\n\n");
      }
    });
    out.push("\n");
    grid.forEach(function (row, ri) {
      var cells = [];
      for (var ci = 0; ci < width; ci++) cells.push(row[ci] || "");
      out.push("| " + cells.join(" | ") + " |\n");
      if (ri === 0) out.push("|" + new Array(width + 1).join(" --- |") + "\n");
    });
    out.push("\n");
    stats.tables.push({ rows: grid.length, cols: width });
    return out.join("");
  }

  function renderList(node, stats, depth, opts) {
    var ordered = String(node.tag || "").toLowerCase() === "ol";
    var start = attrNum(node, "start", 1);
    var out = [], idx = start;
    (node.children || []).forEach(function (li) {
      if (String(li.tag || "").toLowerCase() !== "li") return;
      var prefix = ordered ? (idx++) + ". " : "- ";
      var body = "";
      (li.children || []).forEach(function (c) {
        var t = String(c.tag || "").toLowerCase();
        if (t === "ul" || t === "ol") return; // 子列表单独递归
        body += renderBlock(c, stats, depth + 1, opts);
      });
      out.push(prefix + body.trim() + "\n");
      (li.children || []).forEach(function (c) {
        var t = String(c.tag || "").toLowerCase();
        if (t === "ul" || t === "ol") out.push(renderList(c, stats, depth + 1, opts));
      });
    });
    return out.join("");
  }

  function renderBlock(node, stats, depth, opts) {
    if (!node) return "";
    if (node.tag === "#text") return (node.text || "");
    var t = String(node.tag || "").toLowerCase();
    var children = node.children || [];

    if (/^h[1-6]$/.test(t)) {
      var level = parseInt(t[1], 10);
      stats.headings.push({ level: level, text: inlineText(node).trim() });
      return "\n" + new Array(level + 1).join("#") + " " + inlineText(node).trim() + "\n\n";
    }
    if (t === "table") {
      var tbl = renderPipeTable(node, stats, opts);
      if (tbl !== false) return tbl;
      // 回退：散行
      return "\n" + children.map(function (c) { return renderBlock(c, stats, depth, opts); }).join("") + "\n";
    }
    if (t === "pre") {
      var code = inlineText(node);
      stats.codeBlocks++;
      return "\n```\n" + code.replace(/\n$/, "") + "\n```\n\n";
    }
    if (t === "ul" || t === "ol") {
      stats.lists++;
      return "\n" + renderList(node, stats, depth || 0, opts) + "\n";
    }
    if (t === "blockquote") {
      var q = renderInline(node, stats).trim().replace(/\n/g, "\n> ");
      return "\n> " + q + "\n\n";
    }
    if (t === "img") {
      var src = (node.attrs && (node.attrs.src || node.attrs["data-src"])) || "";
      var alt = (node.attrs && node.attrs.alt) || "";
      stats.images.push({ src: src, alt: alt, id: "img" + stats.images.length });
      if (stats.images.length > MAX_IMAGES) return "";
      return "\n![" + alt + "](" + src + ")\n\n";
    }
    if (t === "br") return "\n";

    // 容器：p/div/span/section/figure/tbody/thead/tr 等，递归子节点
    var buf = [];
    if (node.text) buf.push(node.text);
    children.forEach(function (c) { buf.push(renderBlock(c, stats, depth, opts)); });
    if (t === "p" || t === "figcaption" || t === "caption") buf.push("\n\n");
    return buf.join("");
  }

  function convert(tree, opts) {
    opts = opts || {};
    var maxChars = opts.maxChars == null ? MAX_CHARS : opts.maxChars;
    // 文档源（EPUB/WordOpenXML）默认按结构表格处理；网页源显式传 assumeStructured:false
    var stats = { headings: [], tables: [], lists: 0, codeBlocks: 0, images: [] };
    var md = renderBlock(tree, stats, 0, opts);
    md = collapseBlank(md).trim() + "\n";
    var truncated = maxChars > 0 && md.length > maxChars;
    if (truncated) md = md.slice(0, maxChars) + "\n\n…（已截断）\n";
    var levels = {};
    stats.headings.forEach(function (h) { levels[h.level] = (levels[h.level] || 0) + 1; });
    return {
      markdown: md,
      stats: {
        chars: md.length,
        truncated: truncated,
        headingCount: stats.headings.length,
        headingLevels: levels,
        tableCount: stats.tables.length,
        tableRows: stats.tables.reduce(function (a, t) { return a + t.rows; }, 0),
        listCount: stats.lists,
        codeBlocks: stats.codeBlocks,
        images: stats.images,
        imageCount: stats.images.length,
        headings: stats.headings.slice(0, 30),
        tables: stats.tables
      }
    };
  }

  var api = { convert: convert, MAX_IMAGES: MAX_IMAGES, MAX_CHARS: MAX_CHARS };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (global) global.StructuredToMd = api;
})(typeof window !== "undefined" ? window : globalThis);

/*
 * WPS 集成 note（L1 落地路径）：
 *   var xml = Application.ActiveDocument.WordOpenXML;
 *   var doc = new DOMParser().parseFromString(xml, "application/xml");
 *   var tree = toNodeTree(doc.documentElement); // 把 w:p/w:tbl/w:pStyle 等映射成
 *     //   {tag:'h1'|'p'|'table'|'tr'|'tc'|'ul'..., text, children}
   														//   w:pStyle[w:val^='Heading'] → h{1-6}
 *   var md = StructuredToMd.convert(tree);
 *   payload.pageMd = md.markdown; // 替换旧的 toLooseMarkdown(fullText)
 */
