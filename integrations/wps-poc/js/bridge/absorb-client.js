/**
 * 连接 Absorb 本机 HTTP 桥（对齐 extension/sidepanel/js/net.js SSE 协议）。
 * 端口经 AbsorbPortDiscovery 自动发现，无手填。
 */
var AbsorbClient = (function () {
  var activeAsk = null; // { controller, sessionId, port }

  function baseUrl(port) {
    return AbsorbPortDiscovery.baseUrl(port);
  }

  function classifyFetchError(err) {
    var msg = (err && err.message) ? err.message : String(err);
    if (err && err.name === "AbortError") return { kind: "cancelled", message: "已取消" };
    if (/Failed to fetch|NetworkError|ECONNREFUSED|连接/i.test(msg)) {
      return { kind: "offline", message: "无法连接 Absorb 服务：请确认桌面端或 absorb-cli 已启动。" };
    }
    return { kind: "unknown", message: msg };
  }

  async function resolvePort() {
    var r = await AbsorbPortDiscovery.resolve();
    if (!r.ok) {
      var e = new Error(r.error || "Absorb 未就绪");
      e.kind = "offline";
      e.discovery = r;
      throw e;
    }
    return r;
  }

  async function probeHealth() {
    return AbsorbPortDiscovery.resolve();
  }

  function toAskPayload(question, ctx, sessionId) {
    ctx = ctx || {};
    var selected = String(ctx.selectedText || "").trim();
    var pageMd = ctx.pageMd || (ctx.fullText ? AbsorbDocReader.toLooseMarkdown(ctx.fullText) : "");
    var url = ctx.url || ("wps://document/" + encodeURIComponent(ctx.documentId || "unknown"));

    var context = null;
    if (selected || pageMd) {
      context = {
        text: selected,
        paragraph: "",
        pageContext: "",
        url: url,
        pageMd: pageMd || "",
        contentStatus: pageMd ? "full" : (selected ? "selected_only" : "unavailable"),
        quoteTexts: selected ? [selected] : []
      };
    }

    return {
      question: question || (selected ? "请解释这段文字" : "请理解这篇文档的核心内容"),
      context: context,
      page: {
        url: url,
        title: ctx.documentName || "WPS 文档",
        documentId: ""
      },
      sessionId: sessionId || ""
    };
  }

  function parseSseBuffer(buf, handlers) {
    var broken = false;
    while (true) {
      var idx = buf.indexOf("\n\n");
      if (idx < 0) break;
      var rawEvent = buf.slice(0, idx);
      buf = buf.slice(idx + 2);
      var dataLine = rawEvent.split("\n").find(function (l) { return l.indexOf("data:") === 0; });
      if (!dataLine) continue;
      var evt;
      try { evt = JSON.parse(dataLine.slice(5).trim()); } catch (e) { continue; }

      if (evt.type === "reasoning" && handlers.onReasoning) {
        handlers.onReasoning(evt.content || "");
      } else if (evt.type === "token") {
        if (handlers.onToken) handlers.onToken(evt.content || "");
      } else if (evt.type === "session") {
        if (handlers.onSession) handlers.onSession(evt.sessionId || "");
      } else if (evt.type === "error") {
        var text = evt.message || evt.code || "智能体错误";
        var err = new Error(text);
        if (evt.code) err.code = evt.code;
        throw err;
      } else if (evt.done) {
        return {
          finished: true,
          sessionId: evt.sessionId || handlers.sessionId || "",
          requestId: evt.requestId || "",
          pending: !!evt.pending,
          broken: false,
          restBuf: buf
        };
      }
    }
    return { finished: false, restBuf: buf, broken: broken };
  }

  async function ask(question, ctx, sessionId, handlers) {
    handlers = handlers || {};
    var resolved = await resolvePort();
    var port = resolved.port;
    var payload = toAskPayload(question, ctx, sessionId);
    var ctrl = new AbortController();
    activeAsk = { controller: ctrl, sessionId: sessionId || "", port: port };

    var resp;
    try {
      resp = await fetch(baseUrl(port) + "/api/ask", {
        method: "POST",
        headers: AbsorbBridgeAuth.authHeaders({ "Content-Type": "application/json" }),
        body: JSON.stringify(payload),
        signal: ctrl.signal
      });
    } catch (err) {
      activeAsk = null;
      var c = classifyFetchError(err);
      var e = new Error(c.message);
      e.kind = c.kind;
      throw e;
    }

    if (!resp.ok) {
      activeAsk = null;
      var ehttp = new Error(resp.status >= 500 ? "Absorb 服务错误 (HTTP " + resp.status + ")" : "请求被拒绝 (HTTP " + resp.status + ")");
      ehttp.kind = "http";
      throw ehttp;
    }

    if (!resp.body || !resp.body.getReader) {
      activeAsk = null;
      var text = await resp.text();
      return { sessionId: sessionId || "", answer: text, payload: payload, raw: true, port: port, discovery: resolved };
    }

    var reader = resp.body.getReader();
    var decoder = new TextDecoder();
    var buf = "";
    var answer = "";
    var gotSession = sessionId || "";

    try {
      while (true) {
        var chunk = await reader.read();
        if (chunk.done) break;
        buf += decoder.decode(chunk.value, { stream: true });
        var parsed;
        try {
          parsed = parseSseBuffer(buf, {
            sessionId: gotSession,
            onToken: function (tok) {
              answer += tok;
              if (handlers.onToken) handlers.onToken(tok, answer);
            },
            onReasoning: handlers.onReasoning,
            onSession: function (sid) {
              gotSession = sid || gotSession;
              if (handlers.onSession) handlers.onSession(gotSession);
            }
          });
        } catch (sseErr) {
          activeAsk = null;
          throw sseErr;
        }
        buf = parsed.restBuf || "";
        if (parsed.finished) {
          activeAsk = null;
          return {
            sessionId: parsed.sessionId || gotSession,
            requestId: parsed.requestId,
            answer: answer,
            payload: payload,
            pending: parsed.pending,
            port: port,
            discovery: resolved
          };
        }
      }
    } catch (err) {
      activeAsk = null;
      throw err;
    }

    activeAsk = null;
    return { sessionId: gotSession, answer: answer, payload: payload, broken: true, port: port, discovery: resolved };
  }

  async function cancel(sessionId) {
    var port = activeAsk && activeAsk.port;
    if (activeAsk && activeAsk.controller) {
      try { activeAsk.controller.abort(); } catch (e) { /* ignore */ }
    }
    if (!port) {
      try {
        var r = await AbsorbPortDiscovery.resolve();
        port = r.ok ? r.port : 0;
      } catch (e) {
        port = 0;
      }
    }
    if (!sessionId || !port) {
      activeAsk = null;
      return { ok: true, localOnly: true };
    }
    try {
      await fetch(baseUrl(port) + "/api/cancel", {
        method: "POST",
        headers: AbsorbBridgeAuth.authHeaders({ "Content-Type": "application/json" }),
        body: JSON.stringify({ sessionId: sessionId })
      });
      return { ok: true };
    } catch (e) {
      return { ok: false, error: (e && e.message) ? e.message : String(e) };
    } finally {
      activeAsk = null;
    }
  }

  function isAsking() {
    return !!activeAsk;
  }

  return {
    resolvePort: resolvePort,
    probeHealth: probeHealth,
    toAskPayload: toAskPayload,
    ask: ask,
    cancel: cancel,
    isAsking: isAsking,
    baseUrl: baseUrl
  };
})();
