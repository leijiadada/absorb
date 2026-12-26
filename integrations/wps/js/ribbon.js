var MAX_SELECTION_CHARS = 8000;

function isPdfHost() {
  return AbsorbDocReader.isPdfDocument(window.Application.ActiveDocument);
}

function OnAddinLoad(ribbonUI) {
  if (typeof window.Application.ribbonUI !== "object") {
    window.Application.ribbonUI = ribbonUI;
  }
  ensureEnum();
  if (isPdfHost()) return true;
  window.Application.PluginStorage.setItem("selection_watch", "0");
  // 事件所有权在 Ribbon 宿主：只注册一次；Task Pane 不重复 AddApiEventListener
  try {
    if (typeof AbsorbLifecycle !== "undefined") AbsorbLifecycle.initRibbonHost();
    else if (typeof AbsorbDocEvents !== "undefined") AbsorbDocEvents.startWatch();
  } catch (e) { /* ignore */ }
  return true;
}

function taskPaneUrl() {
  // debug 下主页面 location 偶发异常时，回退到已知 vite 源
  try {
    var base = GetUrlPath();
    if (base && /https?:\/\//i.test(base)) return base + "/ui/taskpane.html" + (isPdfHost() ? "?host=pdf" : "");
  } catch (e) { /* ignore */ }
  return "http://127.0.0.1:3890/ui/taskpane.html";
}

function openOrToggleTaskPane() {
  ensureEnum();
  var tsId = window.Application.PluginStorage.getItem("taskpane_id");
  try {
    if (!tsId) {
      var url = taskPaneUrl();
      var pane = window.Application.CreateTaskPane(url, "Absorb");
      if (!pane) {
        alert("CreateTaskPane 返回空: " + url);
        return null;
      }
      window.Application.PluginStorage.setItem("taskpane_id", pane.ID);
      try {
        pane.DockPosition = window.Application.Enum.msoCTPDockPositionRight;
      } catch (e) {
        try {
          pane.DockPosition = window.Application.Enum.JSKsoEnum_msoCTPDockPositionRight || 2;
        } catch (e2) { /* default right */ }
      }
      pane.Visible = true;
      return pane;
    }
    var existing = window.Application.GetTaskPane(Number(tsId) || tsId);
    if (!existing) {
      window.Application.PluginStorage.removeItem("taskpane_id");
      return openOrToggleTaskPane();
    }
    existing.Visible = !existing.Visible;
    return existing;
  } catch (err) {
    alert("打开 Task Pane 失败: " + ((err && err.message) || err));
    return null;
  }
}

function ensureTaskPaneVisible() {
  var tsId = window.Application.PluginStorage.getItem("taskpane_id");
  if (!tsId) {
    return openOrToggleTaskPane();
  }
  var pane = window.Application.GetTaskPane(tsId);
  pane.Visible = true;
  return pane;
}

function OnAction(control) {
  var id = control.Id;
  switch (id) {
    case "btnOpenAbsorb":
      openOrToggleTaskPane();
      break; // CreateTaskPane 失败时 openOrToggleTaskPane 内已 alert
    case "btnExplainSelection": {
      var selIdentity = AbsorbDocReader.getDocumentIdentity ? AbsorbDocReader.getDocumentIdentity() : null;
      if (!selIdentity || !selIdentity.instanceId) {
        alert("无法识别当前文档实例，请确认文档窗口正常后重试");
        break;
      }
      var selCtx = AbsorbDocReader.buildContextPayload("selection");
      if (!selCtx || !selCtx.selectedText || !String(selCtx.selectedText).trim()) {
        if (isPdfHost()) {
          alert("请先选择 PDF 中可复制的文字。扫描页可先在 WPS 中识别文字，再粘贴到 Absorb 提问。");
          ensureTaskPaneVisible();
        } else {
          alert("请先在正文中选中要解释的文字");
        }
        break;
      }
      if (Array.from(String(selCtx.selectedText)).length > MAX_SELECTION_CHARS) {
        alert("选区过长（上限 " + MAX_SELECTION_CHARS + " 字），请缩小选区后重试");
        break;
      }
      var selQueued = AbsorbContextBridge.enqueueEvent({
        action: "explain_selection",
        instanceId: selIdentity.instanceId,
        documentId: selIdentity.instanceId,
        documentName: selCtx.documentName,
        url: selIdentity.url,
        selectedText: selCtx.selectedText,
        start: selCtx.start,
        end: selCtx.end
      });
      if (!selQueued.ok) {
        alert("解释选区失败: " + selQueued.error);
        break;
      }
      ensureTaskPaneVisible();
      break;
    }
    case "btnUnderstandDoc": {
      var doc = window.Application && window.Application.ActiveDocument;
      if (!doc) {
        alert("当前没有打开的文档");
        break;
      }
      if (AbsorbDocReader.isPdfDocument(doc)) {
        if (!AbsorbDocReader.hasPdfText(doc)) {
          alert("此 PDF 没有可用的文字层。可先在 WPS 中识别所需页面，再将文字粘贴到 Absorb 提问。");
          ensureTaskPaneVisible();
          break;
        }
        if (!confirm("将使用 PDF 文字层提问，最多提交前 30,000 个字符。未识别的扫描页不会纳入。是否继续？")) break;
      }
      var fullIdentity = AbsorbDocReader.getDocumentIdentity ? AbsorbDocReader.getDocumentIdentity(doc) : null;
      if (!fullIdentity || !fullIdentity.instanceId) {
        alert("无法识别当前文档实例，请确认文档窗口正常后重试");
        break;
      }
      var fullQueued = AbsorbContextBridge.enqueueEvent({
        action: "understand_full",
        instanceId: fullIdentity.instanceId
      });
      if (!fullQueued.ok) {
        alert("理解全文失败: " + fullQueued.error);
        break;
      }
      ensureTaskPaneVisible();
      break;
    }
    case "btnToggleSelectionWatch": {
      if (isPdfHost()) break;
      var res = AbsorbDocEvents.toggleWatch();
      window.Application.PluginStorage.setItem(
        "selection_watch",
        AbsorbDocEvents.isWatching() ? "1" : "0"
      );
      if (window.Application.ribbonUI) {
        window.Application.ribbonUI.InvalidateControl("btnToggleSelectionWatch");
      }
      if (!res.ok) {
        alert("选区监听失败: " + res.error);
      }
      break;
    }
    default:
      break;
  }
  return true;
}

function GetImage(control) {
  switch (control.Id) {
    case "btnOpenAbsorb":
      return "images/3.svg";
    case "btnExplainSelection":
      return "images/1.svg";
    case "btnUnderstandDoc":
      return "images/2.svg";
    default:
      return "images/newFromTemp.svg";
  }
}

function OnGetLabel(control) {
  if (control.Id === "btnToggleSelectionWatch") {
    var on = window.Application.PluginStorage.getItem("selection_watch") === "1";
    return on ? "停止选区监听" : "开始选区监听";
  }
  return "";
}

function OnGetEnabled() { return true; }
function OnGetVisible(control) { return control.Id !== "btnToggleSelectionWatch" || !isPdfHost(); }
