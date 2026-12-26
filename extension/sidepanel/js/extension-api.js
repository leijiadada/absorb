// 仅扩展入口使用的附加接口：文档准备与可视化告警上报。
import { resolveBridgeCreds, authHeaders } from './net.js';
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
