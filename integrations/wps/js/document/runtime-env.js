/**
 * 记录当前网页在 WPS 加载项中的执行环境与 JS API 探针结果。
 * 用于区分：Ribbon 宿主页 / Task Pane / 外部 COM（COM 不得写入此日志）。
 */
var AbsorbRuntimeEnv = (function () {
  var LOG_KEY = "absorb_runtime_env_log";

  function storage() {
    return window.Application && window.Application.PluginStorage;
  }

  function probe(hostLabel) {
    var rec = {
      hostLabel: hostLabel || "unknown",
      at: nowISO(),
      href: (typeof location !== "undefined" && location.href) ? location.href : "",
      pathname: (typeof location !== "undefined" && location.pathname) ? location.pathname : "",
      userAgent: (typeof navigator !== "undefined" && navigator.userAgent) ? navigator.userAgent : "",
      hasApplication: typeof window.Application !== "undefined",
      hasWpsAlias: typeof window.wps !== "undefined",
      executionSurface: "wps-jsapi-webview"
    };

    if (rec.hasApplication) {
      try {
        rec.thisBrowser = window.Application.ThisBrowser ? "present" : "missing";
      } catch (e) { rec.thisBrowser = "error:" + e.message; }
      try {
        rec.currentAddIn = window.Application.CurrentWPSAddIn ? "present" : "missing";
      } catch (e) { /* ignore */ }
    }

    // 核心验证：本页面内直接调用 WPS JS API 读文档（非 COM）
    try {
      var sel = AbsorbDocReader.readSelection();
      rec.jsApiSelection = {
        ok: sel.ok,
        textLen: sel.textLen,
        documentName: sel.documentName,
        start: sel.start,
        end: sel.end,
        error: sel.error || null,
        apiPath: "Application.ActiveDocument + Application.Selection"
      };
    } catch (err) {
      rec.jsApiSelection = {
        ok: false,
        error: (err && err.message) ? err.message : String(err),
        apiPath: "Application.ActiveDocument + Application.Selection"
      };
    }

    try {
      var full = AbsorbDocReader.readFullText({ maxChars: 8000 });
      rec.jsApiFullText = {
        ok: full.ok,
        textLen: full.textLen,
        elapsedMs: full.elapsedMs,
        error: full.error || null,
        apiPath: "ActiveDocument.Range().Text"
      };
    } catch (err2) {
      rec.jsApiFullText = {
        ok: false,
        error: (err2 && err2.message) ? err2.message : String(err2)
      };
    }

    appendLog(rec);
    return rec;
  }

  function appendLog(rec) {
    var ps = storage();
    if (!ps) return;
    var list = [];
    try { list = JSON.parse(ps.getItem(LOG_KEY) || "[]"); } catch (e) { list = []; }
    list.push(rec);
    if (list.length > 30) list = list.slice(list.length - 30);
    ps.setItem(LOG_KEY, JSON.stringify(list));
    ps.setItem("absorb_runtime_latest", JSON.stringify(rec));
  }

  function latest() {
    var ps = storage();
    if (!ps) return null;
    try { return JSON.parse(ps.getItem("absorb_runtime_latest") || "null"); } catch (e) { return null; }
  }

  function allLogs() {
    var ps = storage();
    if (!ps) return [];
    try { return JSON.parse(ps.getItem(LOG_KEY) || "[]"); } catch (e) { return []; }
  }

  return { probe: probe, latest: latest, allLogs: allLogs };
})();