/**
 * WPS Context Bridge：Ribbon 宿主与 Task Pane 之间的动作事件队列。
 * 通过 Application.PluginStorage 共享，Task Pane 轮询版本号读取。
 */
var AbsorbContextBridge = (function () {
  var VER_KEY = "absorb_ctx_version";
  var QUEUE_KEY = "absorb_event_queue";
  var SEQ_KEY = "absorb_event_seq";
  var MAX_EVENTS = 20;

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

  function readQueue(store) {
    try {
      var list = JSON.parse(store.getItem(QUEUE_KEY) || "[]");
      return Array.isArray(list) ? list : [];
    } catch (e) {
      return [];
    }
  }

  function enqueueEvent(evt) {
    var store = ps();
    if (!store) return { ok: false, error: "PluginStorage 不可用" };
    var list = readQueue(store);
    if (list.length >= MAX_EVENTS) {
      return { ok: false, error: "待处理事件过多，请先打开 Absorb 面板" };
    }
    var seq = Number(store.getItem(SEQ_KEY) || 0) + 1;
    var item = Object.assign({
      id: "evt-" + seq + "-" + Date.now(),
      seq: seq,
      at: nowISO()
    }, evt || {});
    list.push(item);
    store.setItem(QUEUE_KEY, JSON.stringify(list));
    store.setItem(SEQ_KEY, String(seq));
    bump("enqueue_" + (item.action || "event"));
    return { ok: true, event: item, pending: list.length };
  }

  function listEvents() {
    var store = ps();
    if (!store) return [];
    return readQueue(store).slice().sort(function (a, b) {
      return (Number(a && a.seq) || 0) - (Number(b && b.seq) || 0);
    });
  }

  function ackEvent(id) {
    var store = ps();
    if (!store || !id) return { ok: false };
    var list = readQueue(store);
    var next = list.filter(function (e) { return !e || e.id !== id; });
    if (next.length === list.length) return { ok: false, error: "事件不存在" };
    store.setItem(QUEUE_KEY, JSON.stringify(next));
    bump("ack");
    return { ok: true, pending: next.length };
  }

  function version() {
    var store = ps();
    if (!store) return 0;
    return Number(store.getItem(VER_KEY) || 0);
  }

  function clearForDocumentSwitch() {
    var store = ps();
    if (!store) return;
    try { store.removeItem("absorb_last_selection"); } catch (e) { /* ignore */ }
    bump("document_switch");
  }

  return {
    enqueueEvent: enqueueEvent,
    listEvents: listEvents,
    ackEvent: ackEvent,
    version: version,
    clearForDocumentSwitch: clearForDocumentSwitch
  };
})();
