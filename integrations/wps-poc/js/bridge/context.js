/**
 * WPS Context Bridge：主网页（ribbon 宿主）与 Task Pane 之间的上下文传递。
 *
 * 官方机制优先使用 Application.PluginStorage（同加载项多网页共享，非持久化）。
 * 不预设 window.postMessage 一定可用；Task Pane 通过轮询版本号读取。
 */
var AbsorbContextBridge = (function () {
  var CTX_KEY = "absorb_document_context";
  var ACTION_KEY = "absorb_pending_action";
  var VER_KEY = "absorb_ctx_version";
  var LOG_KEY = "absorb_bridge_log";

  function ps() {
    return window.Application && window.Application.PluginStorage;
  }

  function bump(kind) {
    var store = ps();
    if (!store) return 0;
    var ver = Number(store.getItem(VER_KEY) || 0) + 1;
    store.setItem(VER_KEY, ver);
    store.setItem("absorb_ctx_kind", kind || "context");
    return ver;
  }

  function appendLog(entry) {
    var store = ps();
    if (!store) return;
    var list = [];
    try { list = JSON.parse(store.getItem(LOG_KEY) || "[]"); } catch (e) { list = []; }
    list.push(Object.assign({ at: nowISO() }, entry));
    if (list.length > 50) list = list.slice(list.length - 50);
    store.setItem(LOG_KEY, JSON.stringify(list));
  }

  /** 仅小型状态：禁止把 fullText/pageMd 当总线（ask 时现读文档）。 */
  function toStorageRef(ctx) {
    var payload = ctx || {};
    var sel = String(payload.selectedText || "");
    var previewCap = 800;
    return {
      source: payload.source,
      documentId: payload.documentId,
      documentName: payload.documentName,
      url: payload.url,
      selectedText: sel.length > previewCap ? sel.slice(0, previewCap) : sel,
      selectedTruncated: sel.length > previewCap,
      selectedLen: sel.length,
      start: payload.start,
      end: payload.end,
      contentHash: payload.contentHash,
      fullTextOmitted: true,
      pageMdOmitted: true,
      fullTextLen: payload.fullTextLen || (payload.fullText ? payload.fullText.length : 0),
      mode: payload.mode,
      capturedAt: payload.capturedAt
    };
  }

  function publishContext(ctx, action) {
    var store = ps();
    if (!store) {
      return { ok: false, error: "PluginStorage 不可用" };
    }
    var payload = ctx || {};
    var slim = toStorageRef(payload);
    try {
      store.setItem(CTX_KEY, JSON.stringify(slim));
    } catch (err) {
      appendLog({ level: "warn", event: "context_write_failed", reason: (err && err.message) || String(err) });
      return { ok: false, error: (err && err.message) || String(err) };
    }
    if (action) {
      store.setItem(ACTION_KEY, JSON.stringify({
        action: action,
        at: nowISO(),
        documentId: payload.documentId
      }));
    }
    var ver = bump(action || "publish_context");
    appendLog({ level: "info", event: "publish_ref", action: action || "", ver: ver, doc: payload.documentId });
    return { ok: true, version: ver, slim: true };
  }

  function clearForDocumentSwitch(fromKey, toKey) {
    var store = ps();
    if (!store) return;
    store.removeItem(CTX_KEY);
    store.removeItem(ACTION_KEY);
    store.removeItem("absorb_last_selection");
    bump("document_switch");
    appendLog({ level: "info", event: "document_switch", from: fromKey || "", to: toKey || "" });
  }

  function readContext() {
    var store = ps();
    if (!store) return null;
    try {
      return JSON.parse(store.getItem(CTX_KEY) || "null");
    } catch (e) {
      return null;
    }
  }

  function consumeAction() {
    var store = ps();
    if (!store) return null;
    var raw = store.getItem(ACTION_KEY);
    if (!raw) return null;
    store.removeItem(ACTION_KEY);
    try { return JSON.parse(raw); } catch (e) { return null; }
  }

  function version() {
    var store = ps();
    if (!store) return 0;
    return Number(store.getItem(VER_KEY) || 0);
  }

  function getLog() {
    var store = ps();
    if (!store) return [];
    try { return JSON.parse(store.getItem(LOG_KEY) || "[]"); } catch (e) { return []; }
  }

  return {
    publishContext: publishContext,
    readContext: readContext,
    consumeAction: consumeAction,
    version: version,
    getLog: getLog,
    clearForDocumentSwitch: clearForDocumentSwitch,
    toStorageRef: toStorageRef
  };
})();
