/**
 * Absorb 本机桥端口发现（WPS 侧，无 Native Messaging）。
 * 读桌面 bridge.port / CLI cli.port，再经 /health 验活。
 */
var AbsorbPortDiscovery = (function () {
  var HEALTH_MS = 1000;
  var CACHE_KEY = "absorb_bridge_resolved";

  function fs() {
    return window.Application && window.Application.FileSystem;
  }

  function env() {
    return window.Application && window.Application.Env;
  }

  function joinPath() {
    var parts = [];
    for (var i = 0; i < arguments.length; i++) {
      var p = String(arguments[i] || "").replace(/[\\/]+$/, "");
      if (p) parts.push(p);
    }
    return parts.join("\\");
  }

  /** Go UserConfigDir ≈ %APPDATA%（Roaming） */
  function absorbAgentRoot() {
    var e = env();
    if (!e) throw new Error("Application.Env 不可用");
    if (typeof e.GetAppDataPath === "function") {
      var appData = e.GetAppDataPath();
      if (appData) return joinPath(appData, "absorb-agent");
    }
    if (typeof e.GetHomePath === "function") {
      var home = e.GetHomePath();
      if (home) return joinPath(home, "AppData", "Roaming", "absorb-agent");
    }
    throw new Error("无法解析 AppData 路径");
  }

  function candidateFiles() {
    var root = absorbAgentRoot();
    return [
      { source: "bridge.port", path: joinPath(root, "bridge.port") },
      { source: "cli.port", path: joinPath(root, "data", "cli.port") }
    ];
  }

  function readTextFile(path) {
    var f = fs();
    if (!f) throw new Error("Application.FileSystem 不可用");
    // 绝对路径必须用 ReadFile / readAsBinaryString。
    // 旧 API readFileString 只接受「文件名」，传含 \ / 的路径会抛：
    // path cannot contains "/" or "\"
    if (typeof f.Exists === "function" && !f.Exists(path)) return null;
    var raw = null;
    if (typeof f.ReadFile === "function") {
      raw = f.ReadFile(path);
    } else if (typeof f.readAsBinaryString === "function") {
      raw = f.readAsBinaryString(path);
    } else {
      throw new Error("FileSystem 无 ReadFile（勿用 readFileString 读绝对路径）");
    }
    if (raw == null || raw === "") return null;
    return String(raw);
  }

  function parsePort(text) {
    var n = parseInt(String(text || "").trim(), 10);
    if (!n || n < 1 || n > 65535) return 0;
    return n;
  }

  function baseUrl(port) {
    return "http://127.0.0.1:" + String(port);
  }

  /**
   * 对齐扩展 net.js：桌面 JSON {service,ok}；CLI 纯文本 ok 一并接受（仅 wps-poc 客户端兼容）。
   */
  function acceptHealthBody(statusOk, body) {
    if (!statusOk) return { ok: false, reason: "http" };
    var text = String(body == null ? "" : body).trim();
    try {
      var data = JSON.parse(text);
      if (data && data.service === "absorb-agent" && data.ok === true) {
        return { ok: true, kind: "desktop-json", version: data.version || "" };
      }
    } catch (e) { /* not json */ }
    if (/^ok$/i.test(text)) {
      return { ok: true, kind: "cli-text" };
    }
    return { ok: false, reason: "identity" };
  }

  async function probeHealth(port, timeoutMs) {
    timeoutMs = timeoutMs || HEALTH_MS;
    var ctrl = new AbortController();
    var timer = setTimeout(function () { ctrl.abort(); }, timeoutMs);
    try {
      var resp = await fetch(baseUrl(port) + "/health", {
        signal: ctrl.signal,
        cache: "no-store"
      });
      var body = await resp.text();
      var id = acceptHealthBody(resp.ok, body);
      return {
        ok: id.ok,
        status: resp.status,
        body: body,
        kind: id.kind || id.reason || "",
        version: id.version || ""
      };
    } catch (err) {
      var msg = (err && err.message) ? err.message : String(err);
      var offline = /Failed to fetch|NetworkError|ECONNREFUSED|AbortError|aborted/i.test(msg) ||
        (err && err.name === "AbortError");
      return {
        ok: false,
        error: offline ? "服务未响应" : msg,
        kind: offline ? "offline" : "unknown"
      };
    } finally {
      clearTimeout(timer);
    }
  }

  function remember(result) {
    try {
      var ps = window.Application && window.Application.PluginStorage;
      if (!ps) return;
      if (result && result.ok) {
        ps.setItem(CACHE_KEY, JSON.stringify({
          port: result.port,
          source: result.source,
          at: new Date().toISOString()
        }));
      } else {
        ps.removeItem(CACHE_KEY);
      }
    } catch (e) { /* ignore */ }
  }

  function lastResolved() {
    try {
      var ps = window.Application && window.Application.PluginStorage;
      if (!ps) return null;
      var raw = ps.getItem(CACHE_KEY);
      if (!raw) return null;
      return JSON.parse(raw);
    } catch (e) {
      return null;
    }
  }

  /**
   * @returns {Promise<{ok:boolean, port?:number, source?:string, healthKind?:string, version?:string, path?:string, tried?:Array, error?:string}>}
   */
  async function resolve() {
    var tried = [];
    var candidates;
    try {
      candidates = candidateFiles();
    } catch (err) {
      return {
        ok: false,
        error: (err && err.message) ? err.message : String(err),
        tried: tried
      };
    }

    for (var i = 0; i < candidates.length; i++) {
      var c = candidates[i];
      var entry = { source: c.source, path: c.path, port: 0, exists: false, health: null };
      try {
        var text = readTextFile(c.path);
        entry.exists = text != null;
        var port = parsePort(text);
        entry.port = port;
        if (!port) {
          tried.push(entry);
          continue;
        }
        var health = await probeHealth(port);
        entry.health = health.ok ? health.kind : (health.kind || health.error || "fail");
        tried.push(entry);
        if (health.ok) {
          var root = absorbAgentRoot();
          var tok = AbsorbBridgeAuth.loadToken(root);
          if (!tok.ok || !tok.token) {
            entry.health = "no-token";
            return {
              ok: false,
              error: "已找到端口但缺少 bridge.token（请升级/重启 Absorb 桌面端或 CLI）",
              tried: tried,
              port: port,
              source: c.source
            };
          }
          var result = {
            ok: true,
            port: port,
            source: c.source,
            path: c.path,
            healthKind: health.kind,
            version: health.version || "",
            body: health.body,
            tokenSource: tok.source,
            tried: tried
          };
          remember(result);
          return result;
        }
      } catch (readErr) {
        entry.error = (readErr && readErr.message) ? readErr.message : String(readErr);
        tried.push(entry);
      }
    }

    var fail = {
      ok: false,
      error: "未检测到可用的 Absorb 桥（请启动桌面端或 absorb-cli）",
      tried: tried
    };
    remember(fail);
    return fail;
  }

  return {
    resolve: resolve,
    probeHealth: probeHealth,
    candidateFiles: candidateFiles,
    lastResolved: lastResolved,
    baseUrl: baseUrl,
    absorbAgentRoot: absorbAgentRoot
  };
})();
