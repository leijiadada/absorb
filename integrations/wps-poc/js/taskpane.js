(function () {
  var sessionId = "";
  var lastSeenVer = -1;
  var currentCtx = null;
  var lastDiscovery = null;

  function $(id) { return document.getElementById(id); }

  function setText(id, text) {
    var el = $(id);
    if (el) el.textContent = text;
  }

  function setConnState(state, detail) {
    var el = $("healthStatus");
    if (!el) return;
    el.setAttribute("data-state", state || "");
    el.textContent = detail || state || "";
  }

  function formatDiscovery(r) {
    if (!r) return "未探测";
    if (r.ok) {
      var ver = r.version ? (" · v=" + r.version) : "";
      var tok = r.tokenSource ? (" · token=" + r.tokenSource) : "";
      return "已连接 · source=" + r.source +
        " · " + AbsorbClient.baseUrl(r.port) +
        " · health=" + (r.healthKind || "?") + tok + ver;
    }
    var detail = r.error || "未知错误";
    if (r.tried && r.tried.length) {
      detail += " · tried=" + r.tried.map(function (t) {
        return t.source + (t.exists ? ("@" + t.port) : ":missing") +
          (t.health ? ("/" + t.health) : "") +
          (t.error ? ("!" + t.error) : "");
      }).join(", ");
    }
    return "未就绪 · " + detail;
  }

  function showCtx(ctx, title) {
    currentCtx = ctx;
    var meta = [];
    if (title) meta.push(title);
    if (ctx) {
      meta.push("doc=" + (ctx.documentName || "?"));
      meta.push("id=" + (ctx.documentId || "?"));
      meta.push("selLen=" + String((ctx.selectedText || "").length));
      meta.push("fullLen=" + String(ctx.fullTextLen || (ctx.fullText || "").length || 0));
      if (ctx.fullTextOmitted) meta.push("FULL_OMITTED");
    }
    setText("ctxMeta", meta.join(" · "));
    setText("ctxPreview", JSON.stringify({
      source: ctx && ctx.source,
      documentId: ctx && ctx.documentId,
      documentName: ctx && ctx.documentName,
      url: ctx && ctx.url,
      mode: ctx && ctx.mode,
      start: ctx && ctx.start,
      end: ctx && ctx.end,
      contentHash: ctx && ctx.contentHash,
      selectedPreview: truncate((ctx && ctx.selectedText) || "", 500),
      pageMdPreview: truncate((ctx && ctx.pageMd) || "", 500),
      fullTextOmitted: ctx && ctx.fullTextOmitted
    }, null, 2));
  }

  function refreshWatchLabel() {
    var btn = $("btnWatch");
    if (!btn) return;
    btn.textContent = AbsorbDocEvents.isWatching() ? "停止选区监听" : "开始选区监听";
    var stats = AbsorbDocEvents.getStats();
    var last = AbsorbDocEvents.getLastSelection();
    setText("eventMeta",
      "events=" + (stats.count || 0) +
      " · lastAt=" + (stats.lastAt || "-") +
      " · lastSel=" + truncate((last && last.preview) || "-", 80)
    );
  }

  async function probeHealth() {
    setConnState("loading", "发现中…");
    var res = await AbsorbClient.probeHealth();
    lastDiscovery = res;
    setConnState(res.ok ? "ready" : "offline", formatDiscovery(res));
    return res;
  }

  function persistAskTrace(rec) {
    try {
      var ps = window.Application && window.Application.PluginStorage;
      if (!ps) return;
      ps.setItem("absorb_last_ask_trace", JSON.stringify(rec));
      var list = [];
      try { list = JSON.parse(ps.getItem("absorb_ask_trace_log") || "[]"); } catch (e) { list = []; }
      list.push(rec);
      if (list.length > 20) list = list.slice(list.length - 20);
      ps.setItem("absorb_ask_trace_log", JSON.stringify(list));
    } catch (e) { /* ignore */ }
  }

  async function askAbsorb(mode) {
    var ctx;
    try {
      ctx = AbsorbDocReader.buildContextPayload(mode === "full" ? "full" : "selection");
    } catch (err) {
      setText("askMeta", "读取文档失败: " + ((err && err.message) || err));
      return;
    }
    showCtx(ctx, mode === "full" ? "全文上下文" : "选区上下文");
    AbsorbContextBridge.publishContext(ctx, mode === "full" ? "understand_full" : "explain_selection");

    if (mode !== "full" && !(ctx.selectedText || "").trim()) {
      // Task Pane 获焦后 WPS 常把 Selection 收成插入点；优先用 Ribbon/监听写入的上下文。
      // 必须校验 documentId，防止旧文档选区串线。
      var bridged = AbsorbContextBridge.readContext();
      var sameDoc = bridged && ctx && bridged.documentId && ctx.documentId &&
        bridged.documentId === ctx.documentId;
      if (sameDoc && (bridged.selectedText || "").trim()) {
        ctx = Object.assign({}, bridged, ctx, {
          selectedText: bridged.selectedText,
          start: bridged.start,
          end: bridged.end
        });
        showCtx(ctx, "选区上下文（PluginStorage 回退 · 同文档）");
      } else {
        setText("askMeta", "当前无有效选区（插入点）。请先在正文选中文字并点 Ribbon「解释选区」，或改用「理解全文」。");
        return;
      }
    }

    var q = $("questionInput").value.trim();
    var startedAt = nowISO();
    setConnState("asking", (lastDiscovery && lastDiscovery.ok) ? formatDiscovery(lastDiscovery) : "请求中…");
    setText("askMeta", "请求中…（自动发现端口 · 仅本次主动操作发送）");
    setText("answerBox", "");
    var handlers = {
      onToken: function (_tok, full) { setText("answerBox", full); }
    };
    try {
      var result = await AbsorbClient.ask(q, ctx, sessionId, handlers);
      sessionId = result.sessionId || sessionId;
      lastDiscovery = result.discovery || lastDiscovery;
      if (lastDiscovery) setConnState("ready", formatDiscovery(lastDiscovery));
      setText("answerBox", result.answer || "(空回答)");
      setText("askMeta", "完成 · port=" + (result.port || "-") +
        " · sessionId=" + (sessionId || "-") +
        " · chars=" + (result.answer || "").length);
      persistAskTrace({
        at: startedAt,
        finishedAt: nowISO(),
        ok: true,
        mode: mode,
        port: result.port,
        source: result.discovery && result.discovery.source,
        sessionId: sessionId,
        answerChars: (result.answer || "").length,
        payload: result.payload,
        answerPreview: truncate(result.answer || "", 1200)
      });
    } catch (err) {
      var kind = (err && err.kind) ? err.kind : "error";
      if (err && err.discovery) {
        lastDiscovery = err.discovery;
        setConnState("offline", formatDiscovery(err.discovery));
      } else {
        setConnState("error", (err && err.message) || String(err));
      }
      setText("askMeta", (kind === "offline" ? "网络/服务不可用：" : "失败：") + ((err && err.message) || err));
      persistAskTrace({
        at: startedAt,
        finishedAt: nowISO(),
        ok: false,
        mode: mode,
        kind: kind,
        error: (err && err.message) ? err.message : String(err)
      });
    }
  }

  async function cancelAsk() {
    var res = await AbsorbClient.cancel(sessionId);
    setText("askMeta", res.ok ? "已请求取消" : ("取消失败: " + (res.error || "?")));
  }

  function pollBridge() {
    try {
      var ver = AbsorbContextBridge.version();
      if (ver !== lastSeenVer) {
        lastSeenVer = ver;
        var action = AbsorbContextBridge.consumeAction();
        var ctx = AbsorbContextBridge.readContext();
        if (ctx) showCtx(ctx, action ? ("action:" + action.action) : "context sync");

        var probeRaw = window.Application && window.Application.PluginStorage
          ? window.Application.PluginStorage.getItem("absorb_last_probe")
          : null;
        if (probeRaw) {
          try {
            var probe = JSON.parse(probeRaw);
            setText("probeBox", JSON.stringify({
              selectionPreview: probe.selection && probe.selection.preview,
              selectionLen: probe.selection && probe.selection.textLen,
              textLen: probe.compare && probe.compare.text && probe.compare.text.textLen,
              textMs: probe.compare && probe.compare.text && probe.compare.text.elapsedMs,
              xmlLen: probe.compare && probe.compare.openXml && probe.compare.openXml.xmlLen,
              xmlMs: probe.compare && probe.compare.openXml && probe.compare.openXml.elapsedMs,
              ratio: probe.compare && probe.compare.ratioXmlOverText,
              xmlHints: probe.compare && probe.compare.openXml && {
                heading: probe.compare.openXml.hasHeadingHint,
                table: probe.compare.openXml.hasTableHint,
                drawing: probe.compare.openXml.hasDrawingHint
              },
              paragraphsSampled: probe.paragraphs && probe.paragraphs.sampled,
              totalParagraphs: probe.paragraphs && probe.paragraphs.totalParagraphs
            }, null, 2));
          } catch (e) {
            setText("probeBox", probeRaw);
          }
        }
      }
      refreshWatchLabel();
    } catch (e) {
      // Task Pane 可能在 Application 未就绪时轮询
    }
  }

  window.onload = function () {
    ensureEnum();

    AbsorbLifecycle.initTaskPane({
      onPoll: pollBridge,
      onDocumentSwitch: function (fromKey, toKey) {
        sessionId = "";
        currentCtx = null;
        setText("ctxMeta", "文档已切换 · 已清空会话与旧选区缓存");
        setText("ctxPreview", "from=" + (fromKey || "?") + " → to=" + (toKey || "?"));
        setText("askMeta", "");
        setText("answerBox", "回答将显示在这里");
      }
    });
    window.addEventListener("unload", function () {
      AbsorbLifecycle.disposeTaskPane();
    });

    $("btnProbe").onclick = function () { probeHealth(); };
    $("btnReadSel").onclick = function () {
      showCtx(AbsorbDocReader.buildContextPayload("selection"), "本地读取选区");
    };
    $("btnReadFull").onclick = function () {
      showCtx(AbsorbDocReader.buildContextPayload("full"), "本地读取全文");
    };
    $("btnCompare").onclick = function () {
      var cmp = AbsorbDocReader.compareTextVsOpenXML();
      setText("probeBox", JSON.stringify({
        textOk: cmp.text && cmp.text.ok,
        textLen: cmp.text && cmp.text.textLen,
        textMs: cmp.text && cmp.text.elapsedMs,
        xmlOk: cmp.openXml && cmp.openXml.ok,
        xmlLen: cmp.openXml && cmp.openXml.xmlLen,
        xmlMs: cmp.openXml && cmp.openXml.elapsedMs,
        xmlError: cmp.openXml && cmp.openXml.error,
        ratio: cmp.ratioXmlOverText,
        hints: cmp.openXml && {
          heading: cmp.openXml.hasHeadingHint,
          table: cmp.openXml.hasTableHint,
          drawing: cmp.openXml.hasDrawingHint
        }
      }, null, 2));
    };
    $("btnWatch").onclick = function () {
      var res = AbsorbDocEvents.toggleWatch();
      if (!res.ok) alert(res.error);
      refreshWatchLabel();
    };
    $("btnAskSel").onclick = function () { askAbsorb("selection"); };
    $("btnAskFull").onclick = function () { askAbsorb("full"); };
    $("btnCancelAsk").onclick = function () { cancelAsk(); };

    try {
      var env = AbsorbRuntimeEnv.probe("taskpane");
      setText("runtimeMeta", "surface=taskpane · jsApiSelection=" + (env.jsApiSelection && env.jsApiSelection.ok) +
        " · href=" + truncate(env.href || "", 60));
      setText("runtimeBox", JSON.stringify(env, null, 2));
    } catch (envErr) {
      setText("runtimeMeta", "runtime probe failed: " + ((envErr && envErr.message) || envErr));
    }

    setTimeout(function () { probeHealth(); }, 400);
    pollBridge();
  };
})();
