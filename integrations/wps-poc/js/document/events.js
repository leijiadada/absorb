/**
 * 选区 / 文档窗口事件监听。
 * 原则：只更新本地上下文；绝不因选区变化自动调用 LLM。
 */
var AbsorbDocEvents = (function () {
  var STATE_KEY = "absorb_selection_watch";
  var LAST_SEL_KEY = "absorb_last_selection";
  var STATS_KEY = "absorb_event_stats";
  var listening = false;
  var lastHandler = null;

  function storage() {
    return window.Application && window.Application.PluginStorage;
  }

  function getStats() {
    var ps = storage();
    if (!ps) return { count: 0, lastAt: null };
    try {
      return JSON.parse(ps.getItem(STATS_KEY) || "{\"count\":0}") || { count: 0 };
    } catch (e) {
      return { count: 0, lastAt: null };
    }
  }

  function setStats(stats) {
    var ps = storage();
    if (!ps) return;
    ps.setItem(STATS_KEY, JSON.stringify(stats));
  }

  function onSelectionChange(_selection) {
    var stats = getStats();
    stats.count = (stats.count || 0) + 1;
    stats.lastAt = nowISO();
    setStats(stats);

    var snap = AbsorbDocReader.readSelection();
    var ps = storage();
    if (ps) {
      ps.setItem(LAST_SEL_KEY, JSON.stringify({
        at: snap.at,
        documentIdHint: snap.documentIdHint,
        documentName: snap.documentName,
        textLen: snap.textLen,
        start: snap.start,
        end: snap.end,
        isInsertionPoint: snap.isInsertionPoint,
        preview: snap.preview,
        eventCount: stats.count
      }));
      // 递增版本号，供 Task Pane 轮询感知（跨页面不依赖 postMessage）
      var ver = Number(ps.getItem("absorb_ctx_version") || 0) + 1;
      ps.setItem("absorb_ctx_version", ver);
      ps.setItem("absorb_ctx_kind", "selection_change");
    }
  }

  function onWindowActivate(doc) {
    var ps = storage();
    if (!ps) return;
    var name = "";
    var idHint = "";
    try { name = doc && doc.Name ? String(doc.Name) : ""; } catch (e) { /* ignore */ }
    try {
      if (typeof AbsorbDocReader !== "undefined" && AbsorbDocReader.buildDocIdHint) {
        idHint = AbsorbDocReader.buildDocIdHint(doc) || "";
      }
    } catch (e2) { /* ignore */ }
    var prev = ps.getItem("absorb_active_doc_id") || "";
    ps.setItem("absorb_active_doc", name);
    if (idHint) ps.setItem("absorb_active_doc_id", idHint);
    // 切换文档：清掉跨页选区缓存，避免串线
    if (prev && idHint && prev !== idHint) {
      try { ps.removeItem(LAST_SEL_KEY); } catch (e3) { /* ignore */ }
      try { ps.removeItem("absorb_document_context"); } catch (e4) { /* ignore */ }
      try { ps.removeItem("absorb_pending_action"); } catch (e5) { /* ignore */ }
    }
    var ver = Number(ps.getItem("absorb_ctx_version") || 0) + 1;
    ps.setItem("absorb_ctx_version", ver);
    ps.setItem("absorb_ctx_kind", "window_activate");
  }

  function startWatch() {
    if (listening) return { ok: true, already: true };
    var app = window.Application;
    if (!app || !app.ApiEvent) {
      return { ok: false, error: "ApiEvent 不可用" };
    }
    lastHandler = onSelectionChange;
    app.ApiEvent.AddApiEventListener("WindowSelectionChange", onSelectionChange);
    app.ApiEvent.AddApiEventListener("WindowActivate", onWindowActivate);
    listening = true;
    var ps = storage();
    if (ps) ps.setItem(STATE_KEY, "1");
    return { ok: true, already: false };
  }

  function stopWatch() {
    var app = window.Application;
    if (!app || !app.ApiEvent) {
      listening = false;
      return { ok: false, error: "ApiEvent 不可用" };
    }
    // 官方 RemoveApiEventListener(eventName) 会清除该事件在当前网页的全部回调。
    try { app.ApiEvent.RemoveApiEventListener("WindowSelectionChange"); } catch (e) { /* ignore */ }
    try { app.ApiEvent.RemoveApiEventListener("WindowActivate"); } catch (e) { /* ignore */ }
    listening = false;
    lastHandler = null;
    var ps = storage();
    if (ps) ps.setItem(STATE_KEY, "0");
    return { ok: true };
  }

  function toggleWatch() {
    return listening ? stopWatch() : startWatch();
  }

  function isWatching() {
    return listening;
  }

  function getLastSelection() {
    var ps = storage();
    if (!ps) return null;
    try {
      return JSON.parse(ps.getItem(LAST_SEL_KEY) || "null");
    } catch (e) {
      return null;
    }
  }

  return {
    startWatch: startWatch,
    stopWatch: stopWatch,
    toggleWatch: toggleWatch,
    isWatching: isWatching,
    getStats: getStats,
    getLastSelection: getLastSelection
  };
})();
