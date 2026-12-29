// Absorb 阅读助手 - 共享入口：DOM 事件绑定与初始化编排。
import {
  state, getStreaming, loadState, loadSettings, loadDraft,
  saveState, clearDraft, currentSession, consumePendingQuotes, refreshCapabilities
} from './state.js';
import {
  els, renderComposerChips, appendNewQuoteChip, renderMessages, renderHistoryList,
  updateAskBtn, updatePlaceholder, updateScrollBottomBtn, placeCaretAtEnd, restoreDraft, syncDraft,
  ICON_COPY, ICON_CHECK, getMsgCopyText, openLightbox, showToast
} from './render.js';
import { t, applyDomI18n, initI18n } from './i18n.js';
import { getBridgePort } from './net.js';
import {
  submitQuestion, startFullDocument, stopStreaming, consumeAndRenderChips,
  isSubmitting, invalidateActiveRequestForDocumentSwitch
} from './conversation.js';
import { getHost } from './host/index.js';
import { getAppExtras } from './extras.js';

let _initDone = null;
let _domBound = false;
let _appOptions = {};

function copyText(text) {
  try {
    return navigator.clipboard.writeText(text).then(() => true).catch(() => fallbackCopy(text));
  } catch {
    return Promise.resolve(fallbackCopy(text));
  }
}

function fallbackCopy(text) {
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand && document.execCommand('copy');
    ta.remove();
    return !!ok;
  } catch (e) {
    console.error('[Absorb] 复制失败:', e);
    return false;
  }
}

function requestRemoteIndex() {
  const extras = getAppExtras();
  if (getHost().capabilities.historySync && extras.history && typeof extras.history.refreshRemoteIndex === 'function') {
    return extras.history.refreshRemoteIndex();
  }
  return Promise.resolve(null);
}

function hideElement(id) {
  const el = document.getElementById(id);
  if (el) el.style.display = 'none';
}

function applyHostUi() {
  const caps = getHost().capabilities;
  if (!caps.imageAttach) {
    hideElement('imageBtn');
    hideElement('attachments');
  }
  if (!caps.desktopGuide) hideElement('desktopGuide');
  if (!caps.docCard) {
    hideElement('docCard');
    hideElement('fileAccessCard');
    hideElement('docMiniSlot');
  }
  if (!caps.webChips) hideElement('webChips');
}

function bindDomEvents() {
  if (_domBound) return;
  _domBound = true;

  els.questionInput.addEventListener('input', () => {
    if (!els.questionInput.textContent.trim() && els.questionInput.dataset) {
      delete els.questionInput.dataset.compareItemId;
    }
    updatePlaceholder();
    updateAskBtn();
    syncDraft();
  });

  els.questionInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      waitForInit().then(() => submitQuestion());
    }
  });

  if (els.messages) {
    els.messages.addEventListener('scroll', updateScrollBottomBtn, { passive: true });
  }
  if (els.scrollBottomBtn) {
    els.scrollBottomBtn.addEventListener('click', () => {
      if (!els.messages) return;
      els.messages.scrollTo({ top: els.messages.scrollHeight, behavior: 'smooth' });
    });
  }

  els.askBtn.addEventListener('click', () => {
    if (getStreaming()) stopStreaming();
    else waitForInit().then(() => submitQuestion());
  });

  els.questionInput.addEventListener('click', async (e) => {
    const x = e.target.closest('.chip-x');
    if (!x) return;
    const chip = x.closest('.quote-chip');
    if (!chip) return;
    const qid = chip.dataset.qid;
    chip.remove();
    const s = currentSession();
    if (s && s.quotes) s.quotes = s.quotes.filter((q) => String(q.id) !== qid);
    await saveState();
    updatePlaceholder();
    updateAskBtn();
    syncDraft();
    placeCaretAtEnd(els.questionInput);
  });

  els.newSession.addEventListener('click', () => {
    if (getStreaming()) return;
    state.currentSessionId = null;
    saveState();
    els.questionInput.textContent = '';
    renderComposerChips();
    renderMessages();
    els.historyDrawer.hidden = true;
    renderHistoryList();
    els.questionInput.focus();
  });

  els.toggleHistory.addEventListener('click', (e) => {
    e.stopPropagation();
    els.historyDrawer.hidden = !els.historyDrawer.hidden;
    if (!els.historyDrawer.hidden) {
      renderHistoryList();
      requestRemoteIndex().then((idx) => {
        if (idx && idx.length) renderHistoryList();
      });
    }
  });

  els.closeHistory.addEventListener('click', (e) => {
    e.stopPropagation();
    els.historyDrawer.hidden = true;
  });

  document.addEventListener('click', (e) => {
    if (els.historyDrawer.hidden) return;
    if (els.historyDrawer.contains(e.target)) return;
    if (els.toggleHistory.contains(e.target)) return;
    els.historyDrawer.hidden = true;
  });

  els.messages.addEventListener('click', async (e) => {
    const figBtn = e.target.closest('.fig-btn');
    if (figBtn) {
      const figHost = figBtn.closest('[data-fig-toolbar]');
      const act = figBtn.dataset.act;
      const extras = getAppExtras();
      if (figHost && act && typeof extras.handleFigAction === 'function') {
        try {
          const ok = await extras.handleFigAction(act, figHost);
          if (ok && act === 'copy') {
            figBtn.innerHTML = ICON_CHECK;
            figBtn.classList.add('done');
            setTimeout(() => {
              figBtn.innerHTML = ICON_COPY;
              figBtn.classList.remove('done');
            }, 1200);
          }
        } catch (err) {
          console.warn('[Absorb] 图导出失败:', err);
          showToast({
            text: act === 'copy' ? t('fig.copyFailed') : t('fig.exportFailed'),
            variant: 'warn',
          });
        }
      }
      return;
    }
    const fig = e.target.closest('.mermaid-figure');
    if (fig) {
      const svg = fig.querySelector('svg');
      if (svg) openLightbox(svg);
      return;
    }
    const msgCopyBtn = e.target.closest('.msg-copy');
    if (msgCopyBtn) {
      const msgNode = msgCopyBtn.closest('.msg.assistant');
      const raw = getMsgCopyText(msgNode) || msgNode?.querySelector('.bubble')?.innerText || '';
      if (!raw) return;
      const copied = await copyText(raw);
      if (copied) {
        msgCopyBtn.innerHTML = ICON_CHECK;
        msgCopyBtn.title = t('copy.copied');
        msgCopyBtn.classList.add('done');
        setTimeout(() => {
          msgCopyBtn.innerHTML = ICON_COPY;
          msgCopyBtn.title = t('copy.copyMsg');
          msgCopyBtn.classList.remove('done');
        }, 1200);
      }
      return;
    }
    const btn = e.target.closest('.code-copy');
    if (!btn) return;
    const pre = btn.closest('pre');
    const codeEl = pre?.querySelector('code');
    if (!codeEl) return;
    const copied = await copyText(codeEl.textContent || '');
    if (copied) {
      btn.innerHTML = ICON_CHECK;
      btn.title = t('copy.copied');
      btn.classList.add('done');
      setTimeout(() => {
        btn.innerHTML = ICON_COPY;
        btn.title = t('copy.copy');
        btn.classList.remove('done');
      }, 1200);
    }
  });

  els.reconnectBtn.addEventListener('click', async () => {
    const bar = els.reconnectBar;
    const btn = els.reconnectBtn;
    btn.disabled = true;
    bar.classList.remove('error');
    els.reconnectMsg.textContent = t('process.testing');
    try {
      const port = await getBridgePort();
      if (!port) {
        bar.classList.add('error');
        els.reconnectMsg.textContent = t('errors.desktopNotReady');
      } else {
        const base = getHost().bridge.baseUrl(port);
        const resp = await fetch(`${base}/health`);
        if (resp.ok) {
          bar.hidden = true;
          els.reconnectMsg.textContent = '';
        } else {
          bar.classList.add('error');
          els.reconnectMsg.textContent = t('errors.testConnError', { status: resp.status });
        }
      }
    } catch (e) {
      bar.classList.add('error');
      els.reconnectMsg.textContent = (e instanceof TypeError || (e && e.name === 'AbortError'))
        ? t('errors.desktopNotReady')
        : t('errors.testConnFailed');
    }
    btn.disabled = false;
  });
}

async function handleHostAction(evt) {
  if (!evt || evt.action !== 'understand_full') return 'invalid';
  if (isSubmitting()) {
    showToast({ text: t('wps.busyTip'), variant: 'warn' });
    return 'rejected';
  }
  await waitForInit();
  if (isSubmitting()) {
    showToast({ text: t('wps.busyTip'), variant: 'warn' });
    return 'rejected';
  }
  const res = await startFullDocument(evt.instanceId);
  if (res && res.ok) return 'accepted';
  if (res && res.reason === 'busy') {
    showToast({ text: t('wps.busyTip'), variant: 'warn' });
    return 'rejected';
  }
  showToast({ text: t('wps.fullDocumentFailed'), variant: 'warn' });
  return 'invalid';
}

async function prunePendingQuotesForDocument(toKey) {
  try {
    const host = getHost();
    const data = await host.storage.get(['pendingQuotes', 'pendingCursor']);
    const list = Array.isArray(data.pendingQuotes) ? data.pendingQuotes : [];
    const keepUrl = toKey ? `wps://document/${encodeURIComponent(toKey)}` : null;
    const kept = keepUrl ? list.filter((q) => q && q.url === keepUrl) : [];
    if (kept.length !== list.length) {
      await host.storage.set({ pendingQuotes: kept });
    }
  } catch {
    // 清理失败时保留原队列
  }
}

function handleDocumentSwitch(from, to) {
  if (from === to) return;
  invalidateActiveRequestForDocumentSwitch();
  state.currentSessionId = null;
  els.questionInput.textContent = '';
  renderComposerChips();
  clearDraft();
  renderMessages();
  renderHistoryList();
  updateAskBtn();
  saveState();
  prunePendingQuotesForDocument(to);
}

async function init() {
  const host = getHost();
  applyHostUi();
  applyDomI18n();
  console.log('[Absorb] sidepanel init 开始, isStreaming =', getStreaming());
  await loadSettings();
  await loadState();

  const fresh = await consumePendingQuotes();
  els.historyDrawer.hidden = true;

  const hasPreInitInput = els.questionInput.childNodes.length > 0;
  if (!hasPreInitInput) renderComposerChips();
  else updatePlaceholder();
  const draft = await loadDraft();
  if (draft && !hasPreInitInput) restoreDraft(draft);
  if (Array.isArray(fresh)) fresh.forEach((q) => {
    const exists = els.questionInput.querySelector(`.quote-chip[data-qid="${q.id}"]`);
    if (!exists) appendNewQuoteChip(q);
  });
  renderMessages();
  renderHistoryList();
  updateAskBtn();

  const askViaComposer = (text) => {
    const elx = els.questionInput;
    elx.appendChild(document.createTextNode(text));
    elx.dispatchEvent(new InputEvent('input', { bubbles: true }));
    waitForInit().then(() => submitQuestion());
  };
  let setImageGate = null;
  if (typeof _appOptions.initExtras === 'function') {
    const hooks = await _appOptions.initExtras({ askViaComposer, host });
    if (hooks && typeof hooks.setImageGate === 'function') setImageGate = hooks.setImageGate;
  }

  refreshCapabilities().then((caps) => {
    if (caps !== null && setImageGate) setImageGate(caps);
  });
  requestRemoteIndex().then((idx) => {
    if (idx && idx.length) renderHistoryList();
  });
  placeCaretAtEnd(els.questionInput);
  document.body.dataset.panelReady = '1';
}

function waitForInit() {
  if (!_initDone) _initDone = init();
  return _initDone;
}

export function initApp(options) {
  if (_initDone) return _initDone;
  _appOptions = options && typeof options === 'object' ? options : {};
  const host = getHost();
  initI18n(host.ui.language());
  bindDomEvents();

  host.events.onQuotesAvailable(() => {
    if (getStreaming()) return;
    waitForInit().then(() => consumeAndRenderChips()).then((fresh) => {
      if (!fresh || fresh.length === 0) return;
      els.questionInput.focus();
      placeCaretAtEnd(els.questionInput);
    });
  });
  host.events.onAction((evt) => handleHostAction(evt));
  host.events.onDocumentSwitch((from, to) => {
    handleDocumentSwitch(from, to);
  });

  _initDone = init();
  return _initDone;
}
