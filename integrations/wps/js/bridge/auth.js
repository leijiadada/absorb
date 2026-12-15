/**
 * 桥鉴权：与端口文件同目录读取 bridge.token，请求头附带 Bearer / X-Absorb-Bridge-Token。
 * 不把 token 长期写入 PluginStorage。
 */
var AbsorbBridgeAuth = (function () {
  var memToken = "";
  var memSource = "";

  function joinPath() {
    var parts = [];
    for (var i = 0; i < arguments.length; i++) {
      var p = String(arguments[i] || "").replace(/[\\/]+$/, "");
      if (p) parts.push(p);
    }
    return parts.join("\\");
  }

  function fs() {
    return window.Application && window.Application.FileSystem;
  }

  function readText(path) {
    var f = fs();
    if (!f) return null;
    try {
      // 绝对路径用 ReadFile；readFileString 禁止路径含 \ / 
      if (typeof f.Exists === "function" && !f.Exists(path)) return null;
      if (typeof f.ReadFile === "function") return f.ReadFile(path);
      if (typeof f.readAsBinaryString === "function") return f.readAsBinaryString(path);
    } catch (e) {
      return null;
    }
    return null;
  }

  /** 与 port-discovery 候选目录对齐：agent 根 与 data 子目录 */
  function tokenCandidates(agentRoot) {
    return [
      { source: "bridge.token@root", path: joinPath(agentRoot, "bridge.token") },
      { source: "bridge.token@data", path: joinPath(agentRoot, "data", "bridge.token") }
    ];
  }

  function loadToken(agentRoot) {
    var list = tokenCandidates(agentRoot);
    for (var i = 0; i < list.length; i++) {
      var raw = readText(list[i].path);
      if (raw == null) continue;
      var t = String(raw).trim();
      if (!t) continue;
      memToken = t;
      memSource = list[i].source;
      return { ok: true, token: t, source: list[i].source, path: list[i].path };
    }
    memToken = "";
    memSource = "";
    return { ok: false, error: "未找到 bridge.token" };
  }

  function currentToken() {
    return memToken;
  }

  function currentSource() {
    return memSource;
  }

  function authHeaders(extra) {
    var headers = extra ? Object.assign({}, extra) : {};
    if (memToken) {
      headers["Authorization"] = "Bearer " + memToken;
      headers["X-Absorb-Bridge-Token"] = memToken;
    }
    return headers;
  }

  function clear() {
    memToken = "";
    memSource = "";
  }

  return {
    loadToken: loadToken,
    currentToken: currentToken,
    currentSource: currentSource,
    authHeaders: authHeaders,
    clear: clear,
    tokenCandidates: tokenCandidates
  };
})();
