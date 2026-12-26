// 仅扩展入口使用的附加接口：文档准备、知识保存与可视化告警上报。
import { resolveBridgeCreds, authHeaders, fetchWithRetry } from './net.js';
import { t } from './i18n.js';

async function desktopSession() {
  const creds = await resolveBridgeCreds();
  if (!creds) return null;
  return { base: creds.base, token: creds.token || '' };
}

export async function reportVisualErrors(errors) {
  if (!Array.isArray(errors) || !errors.length) return;
  try {
    const sess = await desktopSession();
    if (!sess) return;
    const events = errors.slice(0, 50).map((e) => ({
      line: Number(e && e.line) || 0,
      component: String((e && e.component) || '').slice(0, 60),
      message: String((e && e.message) || '').slice(0, 300),
      repaired: !!(e && e.repaired),
    }));
    await fetch(sess.base + '/api/telemetry/visual', {
      method: 'POST',
      headers: authHeaders(sess.token, { 'Content-Type': 'application/json' }),
      body: JSON.stringify({ events }),
    });
  } catch {
    // 观测通道失败不影响主链路
  }
}

export async function fetchKnowledgeDraft({ question, answer, quote }) {
  try {
    const sess = await desktopSession();
    if (!sess) return { ok: false, title: '', summary: '' };
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 8000);
    try {
      const resp = await fetch(sess.base + '/api/knowledge/draft', {
        method: 'POST',
        headers: authHeaders(sess.token, { 'Content-Type': 'application/json' }),
        body: JSON.stringify({ question: question || '', answer: answer || '', quote: quote || '' }),
        signal: ctrl.signal
      });
      if (!resp.ok) return { ok: false, title: '', summary: '' };
      return await resp.json();
    } finally {
      clearTimeout(timer);
    }
  } catch (e) {
    console.error('[Absorb] 知识草稿拉取失败（降级为手写）:', e);
    return { ok: false, title: '', summary: '' };
  }
}

export async function saveKnowledge(payload) {
  const sess = await desktopSession();
  if (!sess) throw new Error(t('errors.desktopNotReady'));
  const resp = await fetchWithRetry(sess.base + '/api/knowledge', {
    method: 'POST',
    headers: authHeaders(sess.token, { 'Content-Type': 'application/json' }),
    body: JSON.stringify(payload)
  });
  if (!resp.ok) {
    let msg = '';
    try { msg = (await resp.json())?.message || ''; } catch { /* 非 JSON 使用通用文案 */ }
    const err = new Error(msg || t('errors.knowledge.saveFailed'));
    err.status = resp.status;
    throw err;
  }
  return await resp.json();
}

export async function prepareDocument(url, title, externalSignal) {
  const sess = await desktopSession();
  if (!sess) throw new Error(t('errors.desktopNotReady'));
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 10 * 60 * 1000);
  if (externalSignal) {
    if (externalSignal.aborted) ctrl.abort();
    else externalSignal.addEventListener('abort', () => ctrl.abort(), { once: true });
  }
  try {
    const resp = await fetch(sess.base + '/api/page/prepare', {
      method: 'POST',
      headers: authHeaders(sess.token, { 'Content-Type': 'application/json' }),
      body: JSON.stringify({ url, title: title || '' }),
      signal: ctrl.signal
    });
    if (!resp.ok) {
      let msg = '';
      try { msg = (await resp.json())?.error || ''; } catch { /* 非 JSON */ }
      throw new Error(msg || t('doccard.errorGeneric'));
    }
    return await resp.json();
  } finally {
    clearTimeout(timer);
  }
}
