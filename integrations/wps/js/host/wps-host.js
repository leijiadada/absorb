// WPS 宿主适配：实现 Host Contract，包装 WPS 底座模块与本地持久化。
const CAPABILITIES = Object.freeze({
  screenshots: false,
  imageAttach: false,
  pageImages: false,
  docCard: false,
  webChips: false,
  desktopGuide: false,
  knowledge: false,
  visual: false,
  clipboardHtml: false,
  documentSwitch: true,
  historySync: false,
  cancelIsolation: true
});

const PAGE_TEXT_MAX_RUNES = 30000;
const PAGE_READABLE_RUNES = 6000;
const MAX_PENDING_QUOTES = 30;

function runeArray(text) {
  return Array.from(String(text || ''));
}

function truncateRunes(text, max) {
  const chars = runeArray(text);
  if (chars.length <= max) return { text: String(text || ''), truncated: false, length: chars.length };
  return { text: chars.slice(0, max).join(''), truncated: true, length: chars.length };
}

export function createWpsHost(options) {
  const opts = options || {};
  const win = opts.window || (typeof window !== 'undefined' ? window : globalThis);
  const pollMs = Number(opts.pollMs) > 0 ? Number(opts.pollMs) : 350;
  const storagePrefix = opts.storagePrefix == null ? 'absorb-wps.' : String(opts.storagePrefix);

  function localStore() {
    try {
      return win.localStorage || null;
    } catch {
      return null;
    }
  }

  function storageKeys(keys) {
    const defaults = {};
    let list = [];
    if (keys == null) {
      const ls = localStore();
      if (ls) {
        for (let i = 0; i < ls.length; i++) {
          const key = ls.key(i);
          if (key && key.indexOf(storagePrefix) === 0) list.push(key.slice(storagePrefix.length));
        }
      }
    } else if (typeof keys === 'string') {
      list = [keys];
    } else if (Array.isArray(keys)) {
      list = keys.slice();
    } else if (typeof keys === 'object') {
      for (const key of Object.keys(keys)) {
        list.push(key);
        defaults[key] = keys[key];
      }
    }
    return { list, defaults };
  }

  const storage = {
    async get(keys) {
      const ls = localStore();
      if (!ls) return {};
      const { list, defaults } = storageKeys(keys);
      const out = Object.assign({}, defaults);
      for (const key of list) {
        const raw = ls.getItem(storagePrefix + key);
        if (raw == null) continue;
        try {
          out[key] = JSON.parse(raw);
        } catch {
          out[key] = raw;
        }
      }
      return out;
    },
    async set(items) {
      const ls = localStore();
      if (!ls) throw new Error('WPS 本地存储不可用');
      for (const [key, value] of Object.entries(items || {})) {
        try {
          ls.setItem(storagePrefix + key, JSON.stringify(value));
        } catch (e) {
          throw new Error('WPS 本地存储写入失败: ' + ((e && e.message) || e));
        }
      }
    },
    async remove(keys) {
      const ls = localStore();
      if (!ls) return;
      const list = typeof keys === 'string' ? [keys] : Array.isArray(keys) ? keys : [];
      for (const key of list) ls.removeItem(storagePrefix + key);
    }
  };

  function currentDoc() {
    try {
      const app = win.Application || win.wps;
      return app && app.ActiveDocument ? app.ActiveDocument : null;
    } catch {
      return null;
    }
  }

  function instanceIdOf(doc) {
    const reader = win.AbsorbDocReader;
    if (!doc || !reader || typeof reader.buildDocIdHint !== 'function') return '';
    try {
      return String(reader.buildDocIdHint(doc) || '');
    } catch {
      return '';
    }
  }

  function currentInstanceId() {
    return instanceIdOf(currentDoc());
  }

  function identityOf(doc) {
    if (!doc) return null;
    const reader = win.AbsorbDocReader;
    if (reader && typeof reader.getDocumentIdentity === 'function') {
      try {
        const identity = reader.getDocumentIdentity(doc);
        if (identity && identity.instanceId) return identity;
      } catch {
        // 回退到 docId 推导
      }
    }
    const instanceId = instanceIdOf(doc);
    if (!instanceId) return null;
    let title = '';
    try {
      title = String(doc.Name || '');
    } catch {
      title = '';
    }
    return {
      instanceId,
      fileKey: '',
      url: 'wps://document/' + encodeURIComponent(instanceId),
      title
    };
  }

  const bridge = {
    async query() {
      const discovery = win.AbsorbPortDiscovery;
      const auth = win.AbsorbBridgeAuth;
      if (!discovery || typeof discovery.resolve !== 'function') {
        return { port: 0, token: '', hostStatus: 'unknown' };
      }
      try {
        const res = await discovery.resolve();
        if (!res || !res.ok || !res.port) return { port: 0, token: '', hostStatus: 'unknown' };
        const token = auth && typeof auth.currentToken === 'function'
          ? String(auth.currentToken() || '')
          : '';
        if (!token) return { port: 0, token: '', hostStatus: 'unknown' };
        return { port: Number(res.port) || 0, token, hostStatus: 'installed' };
      } catch {
        return { port: 0, token: '', hostStatus: 'unknown' };
      }
    },
    async probeHealth(port, timeoutMs) {
      const discovery = win.AbsorbPortDiscovery;
      if (!discovery || typeof discovery.probeHealth !== 'function') return false;
      try {
        const res = await discovery.probeHealth(port, timeoutMs);
        return !!(res && res.ok);
      } catch {
        return false;
      }
    },
    baseUrl(port) {
      const discovery = win.AbsorbPortDiscovery;
      if (discovery && typeof discovery.baseUrl === 'function') return discovery.baseUrl(port);
      return 'http://127.0.0.1:' + String(port);
    }
  };

  const documentApi = {
    async getActivePage(intent) {
      if (!intent || intent.kind !== 'full' || !intent.instanceId) return null;
      const reader = win.AbsorbDocReader;
      if (!reader || typeof reader.buildContextPayload !== 'function') return null;
      const doc = currentDoc();
      if (!doc) return null;
      const beforeId = instanceIdOf(doc);
      if (!beforeId || beforeId !== intent.instanceId) return null;
      try {
        const payload = reader.buildContextPayload('full');
        if (!payload) return null;
        if (payload.documentId && payload.documentId !== intent.instanceId) return null;
        if (currentInstanceId() !== intent.instanceId) return null;
        const sourceMd = String(payload.pageMd || '');
        const cut = truncateRunes(sourceMd, PAGE_TEXT_MAX_RUNES);
        const contentStatus = (payload.fullTextTruncated || cut.truncated || cut.length > PAGE_READABLE_RUNES)
          ? 'partial'
          : 'full';
        return {
          url: payload.url || ('wps://document/' + encodeURIComponent(intent.instanceId)),
          title: payload.documentName || '',
          pageMd: cut.text,
          contentStatus
        };
      } catch {
        return null;
      }
    },
    toPagePayload(page) {
      if (!page) return page;
      return { url: page.url, title: page.title };
    },
    async getIdentity() {
      return identityOf(currentDoc());
    }
  };

  const quoteSubs = new Set();
  const actionSubs = new Set();
  const switchSubs = new Set();
  let eventTimer = null;
  let switchTimer = null;
  let lastVersion = null;
  let lastSwitchKey = null;
  let polling = false;

  function contextBridge() {
    return win.AbsorbContextBridge || null;
  }

  function hasEventSubs() {
    return quoteSubs.size > 0 || actionSubs.size > 0;
  }

  async function enqueuePendingQuote(event) {
    const state = await storage.get(['pendingQuotes', 'pendingCursor']);
    let list = Array.isArray(state.pendingQuotes) ? state.pendingQuotes.slice() : [];
    const cursor = Number(state.pendingCursor) || 0;
    const url = event.url || ('wps://document/' + encodeURIComponent(event.instanceId || ''));
    const text = String(event.selectedText || '');
    if (!text.trim()) return { ok: true, added: false };
    const dup = list.some((q) => q && q.url === url && q.text === text && typeof q.id === 'number' && q.id > cursor);
    if (dup) return { ok: true, added: false };
    let id = Date.now();
    for (const q of list) {
      if (q && typeof q.id === 'number' && q.id >= id) id = q.id + 1;
    }
    list.push({
      id,
      text,
      paragraph: '',
      pageContext: '',
      url,
      pageMd: '',
      contentStatus: 'selected_only'
    });
    if (list.length > MAX_PENDING_QUOTES) list = list.slice(list.length - MAX_PENDING_QUOTES);
    await storage.set({ pendingQuotes: list });
    return { ok: true, added: true };
  }

  async function pollEvents() {
    if (polling) return;
    const api = contextBridge();
    if (!api || typeof api.version !== 'function') return;
    const version = Number(api.version() || 0);
    if (version === lastVersion) return;
    const events = typeof api.listEvents === 'function' ? api.listEvents() : [];
    if (!events || !events.length) {
      lastVersion = version;
      return;
    }
    polling = true;
    let quoteAdded = false;
    let completed = true;
    try {
      for (const evt of events) {
        if (!evt || !evt.id || !evt.action) {
          if (evt && evt.id && typeof api.ackEvent === 'function') api.ackEvent(evt.id);
          continue;
        }
        const activeId = currentInstanceId();
        if (!activeId || (evt.instanceId && String(evt.instanceId) !== activeId)) {
          if (typeof api.ackEvent === 'function') api.ackEvent(evt.id);
          continue;
        }
        if (evt.action === 'explain_selection') {
          const res = await enqueuePendingQuote(evt);
          if (!res.ok) {
            completed = false;
            break;
          }
          if (res.added) quoteAdded = true;
          if (typeof api.ackEvent === 'function') api.ackEvent(evt.id);
          continue;
        }
        if (evt.action === 'understand_full') {
          if (!actionSubs.size) {
            completed = false;
            break;
          }
          const payload = {
            id: evt.id,
            action: 'understand_full',
            instanceId: evt.instanceId || activeId
          };
          let retry = false;
          let definitive = false;
          for (const cb of Array.from(actionSubs)) {
            try {
              const result = await cb(payload);
              if (result === 'retry' || (result && result.retry === true)) {
                retry = true;
              } else {
                definitive = true;
              }
            } catch {
              retry = true;
            }
          }
          if (retry && !definitive) {
            completed = false;
            break;
          }
          if (typeof api.ackEvent === 'function') api.ackEvent(evt.id);
          continue;
        }
        if (typeof api.ackEvent === 'function') api.ackEvent(evt.id);
      }
    } catch {
      completed = false;
    } finally {
      polling = false;
    }
    if (completed) lastVersion = version;
    if (quoteAdded) {
      for (const cb of Array.from(quoteSubs)) {
        try {
          cb();
        } catch {
          // 单个订阅回调失败不影响其余回调
        }
      }
    }
  }

  function scheduleEventPoll(delayMs) {
    if (eventTimer || !hasEventSubs()) return;
    eventTimer = setTimeout(async () => {
      eventTimer = null;
      await pollEvents();
      if (hasEventSubs()) scheduleEventPoll(pollMs);
    }, delayMs == null ? 0 : delayMs);
  }

  function stopEventPollIfIdle() {
    if (hasEventSubs()) return;
    if (eventTimer) {
      clearTimeout(eventTimer);
      eventTimer = null;
    }
    lastVersion = null;
  }

  function readSwitchKey() {
    try {
      const lifecycle = win.AbsorbLifecycle;
      if (lifecycle && typeof lifecycle.currentDocKey === 'function') {
        return String(lifecycle.currentDocKey() || '');
      }
    } catch {
      // 回退到直接读取当前活动文档
    }
    return currentInstanceId();
  }

  function startSwitchPoll() {
    if (switchTimer || !switchSubs.size) return;
    lastSwitchKey = readSwitchKey() || null;
    switchTimer = setInterval(() => {
      const next = readSwitchKey() || null;
      if (next === lastSwitchKey) return;
      const prev = lastSwitchKey;
      lastSwitchKey = next;
      for (const cb of Array.from(switchSubs)) {
        try {
          cb(prev, next);
        } catch {
          // 单个订阅回调失败不影响其余回调
        }
      }
    }, pollMs);
  }

  function stopSwitchPollIfIdle() {
    if (switchSubs.size) return;
    if (switchTimer) {
      clearInterval(switchTimer);
      switchTimer = null;
    }
    lastSwitchKey = null;
  }

  const events = {
    onQuotesAvailable(cb) {
      if (typeof cb !== 'function') return () => {};
      quoteSubs.add(cb);
      scheduleEventPoll(0);
      return () => {
        quoteSubs.delete(cb);
        stopEventPollIfIdle();
      };
    },
    onAction(cb) {
      if (typeof cb !== 'function') return () => {};
      actionSubs.add(cb);
      scheduleEventPoll(0);
      return () => {
        actionSubs.delete(cb);
        stopEventPollIfIdle();
      };
    },
    onDocumentSwitch(cb) {
      if (typeof cb !== 'function') return () => {};
      switchSubs.add(cb);
      startSwitchPoll();
      return () => {
        switchSubs.delete(cb);
        stopSwitchPollIfIdle();
      };
    },
    notifyAsked() {}
  };

  const ui = {
    language() {
      return (win.navigator && win.navigator.language) ? String(win.navigator.language) : 'zh-CN';
    },
    openExternal(url) {
      if (typeof win.open === 'function') win.open(String(url), '_blank');
    },
    onPersistError(message) {
      if (typeof opts.onPersistError === 'function') opts.onPersistError(String(message || ''));
    }
  };

  return {
    kind: 'wps',
    capabilities: CAPABILITIES,
    storage,
    bridge,
    document: documentApi,
    events,
    ui
  };
}
