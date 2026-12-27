// 仅扩展入口使用的附加接口：文档准备、本地 OCR 组件管理、扫描件异步 OCR 与可视化告警上报。
import { resolveBridgeCreds, authHeaders } from './net.js';
import { t } from './i18n.js';

async function desktopSession() {
  const creds = await resolveBridgeCreds();
  if (!creds) return null;
  return { base: creds.base, token: creds.token || '' };
}

async function readErrorMessage(resp, fallback) {
  try {
    const data = await resp.json();
    if (data && data.error) return data.error;
  } catch { /* 非 JSON */ }
  return fallback;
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
      throw new Error(await readErrorMessage(resp, t('doccard.errorGeneric')));
    }
    return await resp.json();
  } finally {
    clearTimeout(timer);
  }
}

// ---------- 本地 OCR 组件按需安装 ----------

export async function getOCRStatus() {
  const sess = await desktopSession();
  if (!sess) throw new Error(t('errors.desktopNotReady'));
  const resp = await fetch(sess.base + '/api/ocr/status', {
    method: 'GET',
    headers: authHeaders(sess.token),
  });
  if (!resp.ok) {
    throw new Error(await readErrorMessage(resp, t('doccard.ocrStatusError')));
  }
  return await resp.json();
}

export async function startOCRInstall() {
  const sess = await desktopSession();
  if (!sess) throw new Error(t('errors.desktopNotReady'));
  const resp = await fetch(sess.base + '/api/ocr/install', {
    method: 'POST',
    headers: authHeaders(sess.token, { 'Content-Type': 'application/json' }),
    body: '{}',
  });
  if (!resp.ok) {
    throw new Error(await readErrorMessage(resp, t('doccard.ocrInstallError')));
  }
  return await resp.json();
}

export async function cancelOCRInstall() {
  const sess = await desktopSession();
  if (!sess) return null;
  const resp = await fetch(sess.base + '/api/ocr/install/cancel', {
    method: 'POST',
    headers: authHeaders(sess.token),
  });
  if (!resp.ok) return null;
  return await resp.json();
}

// ---------- 扫描件异步 OCR 任务 ----------

export async function submitDocumentOCR(url, title, pageRange, forceOcr = false) {
  const sess = await desktopSession();
  if (!sess) throw new Error(t('errors.desktopNotReady'));
  const resp = await fetch(sess.base + '/api/page/prepare/ocr', {
    method: 'POST',
    headers: authHeaders(sess.token, { 'Content-Type': 'application/json' }),
    body: JSON.stringify({ url, title: title || '', pageRange, forceOcr: !!forceOcr }),
  });
  if (resp.status === 409) {
    let data = {};
    try { data = await resp.json(); } catch { /* ignore */ }
    const err = new Error(data.error || t('doccard.ocrNotInstalled'));
    err.code = data.code || 'ocr_not_installed';
    throw err;
  }
  if (!resp.ok) {
    throw new Error(await readErrorMessage(resp, t('doccard.errorGeneric')));
  }
  return await resp.json();
}

export async function cancelDocumentOCR(jobId) {
  const sess = await desktopSession();
  if (!sess || !jobId) return null;
  const resp = await fetch(sess.base + '/api/page/prepare/jobs/' + encodeURIComponent(jobId) + '/cancel', {
    method: 'POST',
    headers: authHeaders(sess.token),
  });
  if (!resp.ok) return null;
  return await resp.json();
}

// streamDocumentOCR 消费 /api/page/prepare/jobs/{id}/events 的 SSE 流（经 fetch 带鉴权头）。
// 每次收到快照调用 onEvent(snap)，返回最终终态快照（done/failed/canceled）。
export async function streamDocumentOCR(jobId, onEvent, externalSignal) {
  const sess = await desktopSession();
  if (!sess) throw new Error(t('errors.desktopNotReady'));
  const resp = await fetch(sess.base + '/api/page/prepare/jobs/' + encodeURIComponent(jobId) + '/events', {
    method: 'GET',
    headers: authHeaders(sess.token, { Accept: 'text/event-stream' }),
    signal: externalSignal,
  });
  if (!resp.ok || !resp.body) {
    throw new Error(await readErrorMessage(resp, t('doccard.errorGeneric')));
  }
  const reader = resp.body.getReader();
  const decoder = new TextDecoder('utf-8');
  let buffer = '';
  let lastSnap = null;
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      let idx;
      while ((idx = buffer.indexOf('\n')) !== -1) {
        const line = buffer.slice(0, idx).replace(/\r$/, '');
        buffer = buffer.slice(idx + 1);
        if (!line.startsWith('data: ')) continue;
        try {
          const snap = JSON.parse(line.slice(6));
          lastSnap = snap;
          if (onEvent) onEvent(snap);
        } catch {
          // 忽略非 JSON 心跳或损坏行
        }
      }
    }
  } finally {
    try { reader.releaseLock(); } catch { /* ignore */ }
  }
  return lastSnap;
}
