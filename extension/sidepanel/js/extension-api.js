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

function ocrStageError(stage, error) {
  if (error && error.ocrStage) return error;
  const label = t(`doccard.ocrStage_${stage}`);
  const detail = error && error.httpStatus
    ? `${error.message}（HTTP ${error.httpStatus}）`
    : t('doccard.ocrConnectionFailed');
  const wrapped = new Error(`${label}：${detail}`, { cause: error });
  wrapped.ocrStage = stage;
  wrapped.code = (error && error.code) || `ocr.${stage}`;
  console.warn('[Absorb] OCR 请求失败', { stage, httpStatus: error && error.httpStatus });
  return wrapped;
}

async function ocrFetch(stage, path, options = {}) {
  try {
    const sess = await desktopSession();
    if (!sess) throw new Error(t('errors.desktopNotReady'));
    const resp = await fetch(sess.base + path, {
      ...options,
      headers: authHeaders(sess.token, options.headers || {}),
    });
    if (!resp.ok) {
      const err = new Error(await readErrorMessage(resp, t('doccard.errorGeneric')));
      err.httpStatus = resp.status;
      if (resp.status === 409) err.code = 'ocr_not_installed';
      throw err;
    }
    return resp;
  } catch (e) {
    if (options.signal && options.signal.aborted) throw e;
    throw ocrStageError(stage, e);
  }
}

async function ocrJSON(stage, path, options = {}) {
  let received = false;
  try {
    const resp = await ocrFetch(stage, path, options);
    received = true;
    return await resp.json();
  } catch (e) {
    if (options.signal && options.signal.aborted) throw e;
    throw ocrStageError(stage === 'submit' && received ? 'submit_response' : stage, e);
  }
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
  return ocrJSON('status', '/api/ocr/status');
}

export async function startOCRInstall() {
  return ocrJSON('install', '/api/ocr/install', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
  });
}

export async function cancelOCRInstall() {
  return ocrJSON('cancel_install', '/api/ocr/install/cancel', {
    method: 'POST',
  });
}

// ---------- 扫描件异步 OCR 任务 ----------

export async function submitDocumentOCR(url, title, pageRange, forceOcr = false) {
  return ocrJSON('submit', '/api/page/prepare/ocr', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ url, title: title || '', pageRange, forceOcr: !!forceOcr }),
  });
}

// 查询指定 URL 当前是否已有活跃中的 OCR 任务（侧边栏关闭重开或切回时自动恢复后台进度）
export async function getActiveDocumentOCR(url) {
  if (!url) return null;
  try {
    const data = await ocrJSON('active_lookup', '/api/page/prepare/jobs?url=' + encodeURIComponent(url));
    return data && data.active && data.job ? data.job : null;
  } catch {
    return null;
  }
}

export async function cancelDocumentOCR(jobId) {
  if (!jobId) return null;
  return ocrJSON('cancel', '/api/page/prepare/jobs/' + encodeURIComponent(jobId) + '/cancel', {
    method: 'POST',
  });
}

const terminalOCR = snap => snap && ['done', 'failed', 'canceled'].includes(snap.phase);

// SSE 断开不代表后台任务失败，按同一 jobId 查询状态，绝不重发非幂等提交。
async function pollDocumentOCR(jobId, onEvent, signal, failedStage) {
  let failures = 0;
  while (true) {
    if (signal && signal.aborted) throw new DOMException('Aborted', 'AbortError');
    let snap;
    try {
      snap = await ocrJSON('progress_poll', '/api/page/prepare/jobs/' + encodeURIComponent(jobId), { signal });
      failures = 0;
    } catch (e) {
      if (signal && signal.aborted) throw e;
      if (++failures >= 3) {
        e.message = `${t(`doccard.ocrStage_${failedStage}`)}；${e.message}`;
        e.ocrStage = failedStage;
        throw e;
      }
    }
    if (snap) {
      if (onEvent) onEvent(snap);
      if (terminalOCR(snap)) return snap;
    }
    await new Promise(resolve => setTimeout(resolve, 500));
  }
}

// streamDocumentOCR 消费 /api/page/prepare/jobs/{id}/events 的 SSE 流（经 fetch 带鉴权头）。
// 每次收到快照调用 onEvent(snap)，返回最终终态快照（done/failed/canceled）。
export async function streamDocumentOCR(jobId, onEvent, externalSignal) {
  let resp;
  try {
    resp = await ocrFetch('progress_connect', '/api/page/prepare/jobs/' + encodeURIComponent(jobId) + '/events', {
      headers: { Accept: 'text/event-stream' }, signal: externalSignal,
    });
    if (!resp.body) throw new Error('Empty SSE body');
  } catch (e) {
    if (externalSignal && externalSignal.aborted) throw e;
    console.warn('[Absorb] OCR 进度流连接失败，改用状态查询', { jobId, stage: 'progress_connect' });
    return pollDocumentOCR(jobId, onEvent, externalSignal, 'progress_connect');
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
        let snap;
        try { snap = JSON.parse(line.slice(6)); } catch { continue; }
        lastSnap = snap;
        if (onEvent) onEvent(snap);
        if (terminalOCR(snap)) return snap;
      }
    }
  } catch (e) {
    if (externalSignal && externalSignal.aborted) throw e;
    console.warn('[Absorb] OCR 进度流读取中断，改用状态查询', { jobId, stage: 'progress_read' });
  } finally {
    try { await reader.cancel(); } catch { /* 流可能已经断开 */ }
    try { reader.releaseLock(); } catch { /* ignore */ }
  }
  if (terminalOCR(lastSnap)) return lastSnap;
  return pollDocumentOCR(jobId, onEvent, externalSignal, 'progress_read');
}
