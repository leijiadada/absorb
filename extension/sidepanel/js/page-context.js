// 页面快照共享缓存：单页多处复用（无划词提问采集 / 建议 chips），避免重复注入扫描。
// 按 tabId+url 缓存（30s TTL）；新划词消费时可复用其整页文本覆盖同页快照。

const PAGE_SNAPSHOT_TTL_MS = 30 * 1000;

// 注入文件序列与 grab.js 采集链路一致；grabPageOnly 产出 { url, pageMd, contentStatus, images }
const GRAB_FILES = ['sidepanel/vendor/defuddle.min.js', 'html-pruner.js', 'pageconvert.js', 'grab.js'];

// 单条快照（内存态，不进 storage）：{ tabId, url, capturedAt, page }
let _snapshot = null;

// 命中返回缓存的 page；键不匹配或过期返回 null
export function getCachedPageSnapshot(tabId, url) {
  if (!_snapshot) return null;
  if (_snapshot.tabId !== tabId || _snapshot.url !== url) return null;
  if (Date.now() - _snapshot.capturedAt > PAGE_SNAPSHOT_TTL_MS) return null;
  return _snapshot.page;
}

// 采集当前页（带缓存）；注入失败向上抛错，由调用方决定降级策略
export async function captureActivePage(tab) {
  const cached = getCachedPageSnapshot(tab.id, tab.url);
  if (cached) return cached;
  const page = { url: tab.url, title: tab.title || '', pageMd: '', contentStatus: '', images: [] };
  const results = await chrome.scripting.executeScript({ target: { tabId: tab.id }, files: GRAB_FILES });
  const r = results && results[0] && results[0].result;
  if (r && r.pageMd) page.pageMd = r.pageMd;
  if (r && r.contentStatus) page.contentStatus = r.contentStatus;
  if (r && Array.isArray(r.images)) page.images = r.images;
  _snapshot = { tabId: tab.id, url: tab.url, capturedAt: Date.now(), page };
  return page;
}

// 新划词覆盖同页快照并续期；无既有快照时不预采（此处无 tab 上下文）
export function refreshPageSnapshot(quote) {
  if (!_snapshot || !quote || !quote.url || !quote.pageMd) return;
  if (quote.url !== _snapshot.url) return;
  _snapshot.page.pageMd = quote.pageMd;
  if (quote.contentStatus) _snapshot.page.contentStatus = quote.contentStatus;
  _snapshot.capturedAt = Date.now();
}
