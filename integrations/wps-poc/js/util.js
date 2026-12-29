// 官方模板保留的枚举兜底；新版 WPS 通常自带 Application.Enum。
var WPS_Enum = {
  msoCTPDockPositionLeft: 0,
  msoCTPDockPositionRight: 2
};

function GetUrlPath() {
  var e = document.location.toString();
  e = decodeURI(e);
  if (e.indexOf("/") !== -1) {
    e = e.substring(0, e.lastIndexOf("/"));
  }
  return e;
}

function ensureEnum() {
  if (typeof window.Application !== "undefined" && typeof window.Application.Enum !== "object") {
    window.Application.Enum = WPS_Enum;
  }
}

function safeCall(label, fn) {
  try {
    return { ok: true, value: fn() };
  } catch (err) {
    var msg = (err && err.message) ? err.message : String(err);
    console.error("[AbsorbWpsPoc]", label, err);
    return { ok: false, error: msg };
  }
}

function nowISO() {
  return new Date().toISOString();
}

function truncate(text, max) {
  var s = String(text == null ? "" : text);
  if (s.length <= max) return s;
  return s.slice(0, max) + "…(+" + (s.length - max) + ")";
}

function simpleHash(text) {
  // FNV-1a 32-bit：仅用于文档内容变化检测，非密码学哈希。
  var h = 0x811c9dc5;
  var s = String(text || "");
  for (var i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = (h + ((h << 1) + (h << 4) + (h << 7) + (h << 8) + (h << 24))) >>> 0;
  }
  return ("00000000" + h.toString(16)).slice(-8);
}
