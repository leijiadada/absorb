// 扩展宿主适配：将 chrome.* 能力收敛为 Host Contract。
import { isPdfUrl, readyDocumentId, collapseIfReady as collapseDocCardIfReady } from '../doccard.js';
import { captureActivePage } from '../page-context.js';
import { notifyAsked as notifyWebChipsAsked } from '../webchips.js';

const CAPABILITIES = Object.freeze({
  screenshots: true,
  imageAttach: true,
  pageImages: true,
  docCard: true,
  webChips: true,
  desktopGuide: true,
  knowledge: true,
  visual: true,
  clipboardHtml: true,
  documentSwitch: false,
  historySync: true,
  cancelIsolation: false
});

const HEALTH_PROBE_TIMEOUT_MS = 1000;

function queryBridge() {
  if (!chrome || !chrome.runtime || typeof chrome.runtime.sendMessage !== 'function') {
    return Promise.resolve({ port: 0, token: '', hostStatus: 'unknown' });
  }
  return chrome.runtime.sendMessage({ type: 'get-bridge-port' })
    .then((resp) => ({
      port: resp && typeof resp.port === 'number' ? resp.port : 0,
      token: (resp && typeof resp.token === 'string') ? resp.token : '',
      hostStatus: (resp && resp.hostStatus) || 'unknown'
    }))
    .catch(() => ({ port: 0, token: '', hostStatus: 'unknown' }));
}

async function probeHealth(port, timeoutMs) {
  if (!port) return false;
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs || HEALTH_PROBE_TIMEOUT_MS);
  try {
    const resp = await fetch(`http://localhost:${port}/health`, {
      signal: ctrl.signal,
      cache: 'no-store'
    });
    if (!resp.ok) return false;
    const data = await resp.json().catch(() => null);
    return !!(data && data.service === 'absorb-agent' && data.ok === true);
  } catch {
    return false;
  } finally {
    clearTimeout(timer);
  }
}

async function getActivePage() {
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (!tab || !tab.url) return null;
    if (/^file:\/\//i.test(tab.url)) {
      if (!isPdfUrl(tab.url)) return null;
      return {
        url: tab.url,
        title: tab.title || '',
        pageMd: '',
        documentId: await readyDocumentId(tab.url)
      };
    }
    if (!/^https?:\/\//i.test(tab.url)) return null;
    if (isPdfUrl(tab.url)) {
      return {
        url: tab.url,
        title: tab.title || '',
        pageMd: '',
        documentId: await readyDocumentId(tab.url)
      };
    }
    let page = { url: tab.url, title: tab.title || '', pageMd: '', contentStatus: '' };
    try {
      page = await captureActivePage(tab);
    } catch (e) {
      console.warn('[Absorb] 无划词页面采集失败，回退 fetch_page:', e);
    }
    return page;
  } catch {
    return null;
  }
}

function onQuotesAvailable(cb) {
  if (typeof cb !== 'function') return () => {};
  if (!chrome || !chrome.storage || !chrome.storage.onChanged) return () => {};
  const listener = (changes, area) => {
    if (area !== 'local') return;
    if (changes && changes.pendingQuotes && changes.pendingQuotes.newValue) cb();
  };
  chrome.storage.onChanged.addListener(listener);
  return () => {
    try {
      chrome.storage.onChanged.removeListener(listener);
    } catch {
      // 监听器已移除时忽略
    }
  };
}

function noopEvent() {
  return () => {};
}

const storage = {
  get(keys) {
    return chrome.storage.local.get(keys);
  },
  set(items) {
    return chrome.storage.local.set(items);
  },
  remove(keys) {
    return chrome.storage.local.remove(keys);
  }
};

const bridge = {
  query: queryBridge,
  probeHealth,
  baseUrl(port) {
    return `http://localhost:${String(port)}`;
  }
};

const documentApi = {
  getActivePage,
  toPagePayload(page) {
    return page;
  },
  async getIdentity() {
    return null;
  }
};

const events = {
  onQuotesAvailable,
  onAction: noopEvent,
  onDocumentSwitch: noopEvent,
  notifyAsked() {
    if (typeof notifyWebChipsAsked === 'function') notifyWebChipsAsked();
    if (typeof collapseDocCardIfReady === 'function') collapseDocCardIfReady();
  }
};

const ui = {
  language() {
    try {
      if (chrome && chrome.i18n && typeof chrome.i18n.getUILanguage === 'function') {
        return chrome.i18n.getUILanguage();
      }
    } catch {
      // 非扩展环境回退到浏览器语言
    }
    if (typeof navigator !== 'undefined' && navigator.language) return navigator.language;
    return 'zh-CN';
  },
  openExternal(url) {
    chrome.tabs.create({ url });
  },
  onPersistError(message) {
    // 延迟动态加载避免循环依赖，在存储配额耗尽时给用户显式 toast 提示
    import('../render.js').then(({ showToast }) => {
      if (typeof showToast === 'function') {
        showToast({ text: message, variant: 'warn' });
      }
    }).catch(() => {});
  }
};

export function createExtensionHost() {
  return {
    kind: 'extension',
    capabilities: CAPABILITIES,
    storage,
    bridge,
    document: documentApi,
    events,
    ui
  };
}
