function OnAddinLoad(ribbonUI) {
  if (typeof window.Application.ribbonUI !== "object") {
    window.Application.ribbonUI = ribbonUI;
  }
  ensureEnum();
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
    if (base && /https?:\/\//i.test(base)) return base + "/ui/taskpane.html";
  } catch (e) { /* ignore */ }
  return "http://127.0.0.1:3890/ui/taskpane.html";
}

function openOrToggleTaskPane() {
  ensureEnum();
  var tsId = window.Application.PluginStorage.getItem("taskpane_id");
  try {
    if (!tsId) {
      var url = taskPaneUrl();
      var pane = window.Application.CreateTaskPane(url, "Absorb PoC");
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
      ensureTaskPaneVisible();
      if (typeof AbsorbRuntimeEnv !== "undefined") {
        AbsorbRuntimeEnv.probe("ribbon");
      }
      var selCtx = AbsorbDocReader.buildContextPayload("selection");
      AbsorbContextBridge.publishContext(selCtx, "explain_selection");
      break;
    }
    case "btnUnderstandDoc": {
      ensureTaskPaneVisible();
      var fullCtx = AbsorbDocReader.buildContextPayload("full");
      AbsorbContextBridge.publishContext(fullCtx, "understand_full");
      break;
    }
    case "btnToggleSelectionWatch": {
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
    case "btnRunReadProbe": {
      ensureTaskPaneVisible();
      var probe = {
        selection: AbsorbDocReader.readSelection(),
        compare: AbsorbDocReader.compareTextVsOpenXML(),
        paragraphs: AbsorbDocReader.readParagraphSummary(15)
      };
      window.Application.PluginStorage.setItem("absorb_last_probe", JSON.stringify(probe));
      AbsorbContextBridge.publishContext(
        AbsorbDocReader.buildContextPayload("selection"),
        "show_probe"
      );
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
function OnGetVisible() { return true; }
