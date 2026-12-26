/**
 * 文档读取探针：选区 / 全文 Text / WordOpenXML / 段落摘要。
 * 仅读取，不改写文档内容、不改变选区（除非显式调用 probe 中注明的操作）。
 */
var AbsorbDocReader = (function () {
  function getApp() {
    return window.Application || window.wps;
  }

  function activeDocument() {
    var app = getApp();
    if (!app) throw new Error("Application 不可用");
    return app.ActiveDocument;
  }

  function isPdfDocument(doc) {
    return !!doc && typeof doc.PageText === "function" && typeof doc.PageCount === "number";
  }

  function readPdfText(doc) {
    // The desktop host can return a provisional count until DocumentText has been read.
    var text = doc.DocumentText;
    return typeof text === "string" && Number(doc.DocumentTextCount) > 0 ? text : "";
  }

  function readSelection() {
    var app = getApp();
    var doc = activeDocument();
    if (!doc) {
      return {
        ok: false,
        error: "no_active_document",
        at: nowISO()
      };
    }
    var pdf = isPdfDocument(doc);
    var sel = pdf ? doc.Selection : app.Selection;
    var range = !pdf && sel && sel.Range ? sel.Range : null;
    var text = "";
    var start = null;
    var end = null;
    var selType = null;
    var paragraphCount = null;

    if (sel) {
      try { selType = sel.Type; } catch (e) { /* ignore */ }
      try { text = String((pdf ? sel.Text() : sel.Text) || ""); } catch (e) { text = ""; }
    }
    if (range) {
      try { start = range.Start; } catch (e) { /* ignore */ }
      try { end = range.End; } catch (e) { /* ignore */ }
      try {
        paragraphCount = range.Paragraphs ? range.Paragraphs.Count : null;
      } catch (e) { /* ignore */ }
    }

    // 纯插入点：Start==End，Text 常为空或仅含段落标记
    var isInsertionPoint = (start != null && end != null && start === end) ||
      (text.replace(/\r|\n|\u0007/g, "").trim() === "");

    return {
      ok: true,
      at: nowISO(),
      documentName: safeName(doc),
      documentPath: safeFullName(doc),
      documentIdHint: buildDocIdHint(doc),
      selectionType: selType,
      text: text,
      textLen: text.length,
      start: start,
      end: end,
      paragraphCount: paragraphCount,
      isInsertionPoint: isInsertionPoint,
      preview: truncate(text.replace(/\r/g, "\n"), 400)
    };
  }

  function readFullText(opts) {
    opts = opts || {};
    var maxChars = opts.maxChars || 500000;
    var doc = activeDocument();
    if (!doc) {
      return { ok: false, error: "no_active_document", at: nowISO() };
    }
    var t0 = performance.now ? performance.now() : Date.now();
    var pdf = isPdfDocument(doc);
    // DocumentText may contain separators or book metadata even when the text layer is empty.
    var text = pdf ? readPdfText(doc) : String(doc.Range().Text || "");
    var truncated = false;
    if (text.length > maxChars) {
      text = text.slice(0, maxChars);
      truncated = true;
    }
    var t1 = performance.now ? performance.now() : Date.now();
    return {
      ok: true,
      at: nowISO(),
      documentName: safeName(doc),
      documentPath: safeFullName(doc),
      documentIdHint: buildDocIdHint(doc),
      mode: pdf ? "DocumentText" : "Range.Text",
      text: text,
      textLen: text.length,
      truncated: truncated,
      contentHash: simpleHash(text),
      elapsedMs: Math.round(t1 - t0),
      preview: truncate(text.replace(/\r/g, "\n"), 600)
    };
  }

  function readWordOpenXML(opts) {
    opts = opts || {};
    var maxChars = opts.maxChars || 800000;
    var fromSelection = !!opts.fromSelection;
    var doc = activeDocument();
    if (!doc) {
      return { ok: false, error: "no_active_document", at: nowISO() };
    }
    var t0 = performance.now ? performance.now() : Date.now();
    var xml = "";
    var source = "";
    try {
      if (fromSelection) {
        var app = getApp();
        var rg = app.Selection && app.Selection.Range;
        xml = String(rg.WordOpenXML || "");
        source = "Selection.Range.WordOpenXML";
      } else {
        xml = String(doc.WordOpenXML || "");
        source = "Document.WordOpenXML";
      }
    } catch (err) {
      return {
        ok: false,
        error: (err && err.message) ? err.message : String(err),
        at: nowISO(),
        documentName: safeName(doc)
      };
    }
    var truncated = false;
    if (xml.length > maxChars) {
      xml = xml.slice(0, maxChars);
      truncated = true;
    }
    var t1 = performance.now ? performance.now() : Date.now();
    return {
      ok: true,
      at: nowISO(),
      documentName: safeName(doc),
      documentIdHint: buildDocIdHint(doc),
      mode: source,
      xml: xml,
      xmlLen: xml.length,
      truncated: truncated,
      elapsedMs: Math.round(t1 - t0),
      hasHeadingHint: /w:pStyle[^>]*w:val="Heading/i.test(xml) || /w:outlineLvl/i.test(xml),
      hasTableHint: /<w:tbl[\s>]/i.test(xml),
      hasDrawingHint: /<w:drawing[\s>]|<a:blip[\s>]/i.test(xml),
      preview: truncate(xml, 500)
    };
  }

  function readParagraphSummary(limit) {
    limit = limit || 20;
    var doc = activeDocument();
    if (!doc) {
      return { ok: false, error: "no_active_document", at: nowISO() };
    }
    var paras = [];
    try {
      var count = doc.Paragraphs.Count;
      var n = Math.min(count, limit);
      for (var i = 1; i <= n; i++) {
        var p = doc.Paragraphs.Item(i);
        var pr = p.Range;
        var txt = String(pr.Text || "").replace(/\r|\n|\u0007/g, "");
        paras.push({
          index: i,
          start: pr.Start,
          end: pr.End,
          style: safeStyle(p),
          preview: truncate(txt, 120)
        });
      }
      return {
        ok: true,
        at: nowISO(),
        documentName: safeName(doc),
        totalParagraphs: count,
        sampled: paras.length,
        paragraphs: paras
      };
    } catch (err) {
      return {
        ok: false,
        error: (err && err.message) ? err.message : String(err),
        at: nowISO()
      };
    }
  }

  function buildContextPayload(mode) {
    // mode: selection | full | selection+page
    var doc = activeDocument();
    if (!doc) throw new Error("no_active_document");
    var sel = readSelection();
    var docId = buildDocIdHint(doc);
    var url = "wps://document/" + encodeURIComponent(docId);
    var payload = {
      source: "wps",
      documentType: isPdfDocument(doc) ? "pdf" : "docx",
      documentName: safeName(doc),
      documentPath: safeFullName(doc),
      documentId: docId,
      url: url,
      selectedText: sel.isInsertionPoint ? "" : sel.text,
      start: sel.start,
      end: sel.end,
      contentHash: null,
      fullText: null,
      pageMd: null,
      capturedAt: nowISO(),
      mode: mode || "selection"
    };

    if (mode === "full" || mode === "selection+page") {
      var full = readFullText({ maxChars: 100000 });
      if (full.ok) {
        payload.fullText = full.text;
        payload.pageMd = toLooseMarkdown(full.text);
        payload.contentHash = full.contentHash;
        payload.fullTextLen = full.textLen;
        payload.fullTextElapsedMs = full.elapsedMs;
        payload.fullTextTruncated = full.truncated;
      }
    }
    return payload;
  }

  function toLooseMarkdown(plain) {
    // Range.Text 用 \r 分段；转成宽松 markdown 供 Absorb pageMd 通道复用。
    return String(plain || "")
      .replace(/\u0007/g, "")
      .split(/\r+/)
      .map(function (line) { return line.trimEnd(); })
      .filter(function (line, idx, arr) {
        return line.length > 0 || (idx > 0 && arr[idx - 1].length > 0);
      })
      .join("\n\n");
  }

  function safeName(doc) {
    try { return String(doc.Name || ""); } catch (e) { return ""; }
  }
  function safeFullName(doc) {
    try { return String(doc.FullName || doc.Path || ""); } catch (e) { return ""; }
  }
  function safeStyle(p) {
    try {
      var s = p.Range.Style;
      if (s && s.NameLocal) return String(s.NameLocal);
      return String(s || "");
    } catch (e) { return ""; }
  }
  function buildDocIdHint(doc) {
    var path = safeFullName(doc);
    var name = safeName(doc);
    var raw = path || name || ("untitled-" + Date.now());
    return simpleHash(raw) + "-" + simpleHash(name);
  }

  function getDocumentIdentity(doc) {
    var d = doc;
    if (!d) {
      try { d = activeDocument(); } catch (e) { return null; }
    }
    if (!d) return null;
    var instanceId = buildDocIdHint(d);
    if (!instanceId) return null;
    var path = safeFullName(d);
    var saved = /[\\/]/.test(path);
    return {
      instanceId: instanceId,
      fileKey: saved ? instanceId : "",
      url: "wps://document/" + encodeURIComponent(instanceId),
      title: safeName(d)
    };
  }

  function compareTextVsOpenXML() {
    var textRes = readFullText({ maxChars: 200000 });
    var xmlRes = readWordOpenXML({ maxChars: 400000 });
    return {
      at: nowISO(),
      text: textRes,
      openXml: xmlRes,
      ratioXmlOverText: (textRes.ok && xmlRes.ok && textRes.textLen)
        ? (xmlRes.xmlLen / textRes.textLen)
        : null
    };
  }

  return {
    isPdfDocument: isPdfDocument,
    hasPdfText: function (doc) { return readPdfText(doc).trim() !== ""; },
    readSelection: readSelection,
    readFullText: readFullText,
    readWordOpenXML: readWordOpenXML,
    readParagraphSummary: readParagraphSummary,
    buildContextPayload: buildContextPayload,
    compareTextVsOpenXML: compareTextVsOpenXML,
    toLooseMarkdown: toLooseMarkdown,
    buildDocIdHint: buildDocIdHint,
    getDocumentIdentity: getDocumentIdentity
  };
})();
