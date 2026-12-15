/**
 * Task Pane / 宿主生命周期：init、dispose、文档切换时清上下文。
 * 事件监听所有权：默认仅 Ribbon 宿主注册；Task Pane 可只读。
 */
var AbsorbLifecycle = (function () {
  var panePollTimer = null;
  var disposed = false;
  var lastDocKey = "";

  function currentDocKey() {
    try {
      var snap = AbsorbDocReader.readSelection();
      if (snap && snap.ok) return String(snap.documentIdHint || snap.documentName || "");
    } catch (e) { /* ignore */ }
    return "";
  }

  function onDocumentMaybeChanged(handlers) {
    handlers = handlers || {};
    var key = currentDocKey();
    if (!key) return;
    if (lastDocKey && key !== lastDocKey) {
      try {
        AbsorbContextBridge.clearForDocumentSwitch(lastDocKey, key);
      } catch (e) { /* ignore */ }
      if (handlers.onDocumentSwitch) handlers.onDocumentSwitch(lastDocKey, key);
    }
    lastDocKey = key;
  }

  /**
   * Task Pane 初始化：不注册选区监听（由 Ribbon 拥有）；只轮询 bridge + 文档切换。
   */
  function initTaskPane(opts) {
    opts = opts || {};
    disposed = false;
    lastDocKey = currentDocKey();
    if (panePollTimer) clearInterval(panePollTimer);
    panePollTimer = setInterval(function () {
      if (disposed) return;
      onDocumentMaybeChanged(opts);
      if (opts.onPoll) opts.onPoll();
    }, opts.pollMs || 500);
    return { ok: true, docKey: lastDocKey };
  }

  function disposeTaskPane() {
    disposed = true;
    if (panePollTimer) {
      clearInterval(panePollTimer);
      panePollTimer = null;
    }
  }

  /** Ribbon：确保监听只注册一次；关闭加载项时 stop */
  function initRibbonHost() {
    return AbsorbDocEvents.startWatch();
  }

  function disposeRibbonHost() {
    return AbsorbDocEvents.stopWatch();
  }

  return {
    initTaskPane: initTaskPane,
    disposeTaskPane: disposeTaskPane,
    initRibbonHost: initRibbonHost,
    disposeRibbonHost: disposeRibbonHost,
    currentDocKey: currentDocKey,
    onDocumentMaybeChanged: onDocumentMaybeChanged
  };
})();
