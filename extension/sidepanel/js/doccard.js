// Absorb 阅读助手 - 文档工具栏
// 职责：识别活动标签页的文档类型并渲染输入框上方工具栏，调用 /api/page/prepare 提取正文并透传 documentId。
// 状态：idle / reading（内存态）/ ready / error（终态持久化于 DOCCARDS_KEY）。
import { DOCCARDS_KEY } from './config.js';
import {
  prepareDocument,
  getOCRStatus,
  startOCRInstall,
  cancelOCRInstall,
  submitDocumentOCR,
  cancelDocumentOCR,
  streamDocumentOCR,
} from './extension-api.js';
import { t } from './i18n.js';

// 文档类型注册表：浏览器内置查看器非普通 DOM 无法注入脚本，故仅按 URL 路径后缀识别，
// 服务端按 content-type 兜底分类；file:// 协议由服务端本地文件分支读盘提取。
export const DOC_TYPES = {
  pdf: {
    key: 'pdf',
    ext: /\.pdf$/i,
    icon: '../icons/PDF.png',
  },
};

// 支持文档识别的协议：网页 http(s) + 本地 file（各类型共享，file 仅后缀命中者放行）
const DOC_SCHEME_RE = /^(https?|file):$/;

// URL → 类型定义（未命中返回 null）。isPdfUrl 保留给 conversation.js 提问链路。
export function detectDocType(url) {
  try {
    const u = new URL(url);
    if (!DOC_SCHEME_RE.test(u.protocol)) return null;
    for (const k of Object.keys(DOC_TYPES)) {
      if (DOC_TYPES[k].ext.test(u.pathname)) return DOC_TYPES[k];
    }
    return null;
  } catch {
    return null;
  }
}

export function isPdfUrl(url) {
  return detectDocType(url)?.key === 'pdf';
}

// 从 URL 取文件名（读取前 tab.title 可能就是 URL 本身）
function filenameFromUrl(url) {
  try {
    const p = decodeURIComponent(new URL(url).pathname);
    return p.slice(p.lastIndexOf('/') + 1) || p;
  } catch {
    return url;
  }
}

// ---------- 状态表（持久化终态） ----------
let _cards = {}; // url → { url, documentId, title, state, serverStatus, charCount, truncated, message, updatedAt }

async function loadCards() {
  try {
    const d = await chrome.storage.local.get(DOCCARDS_KEY);
    _cards = (d[DOCCARDS_KEY] && typeof d[DOCCARDS_KEY] === 'object') ? d[DOCCARDS_KEY] : {};
  } catch (e) {
    console.warn('[Absorb] 文档卡状态读取失败:', e);
    _cards = {};
  }
}

async function saveCards() {
  // 只保留最近 20 份文档，防 storage 膨胀（记录本身只有元信息，很小）
  const entries = Object.values(_cards)
    .sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0))
    .slice(0, 20);
  _cards = Object.fromEntries(entries.map((r) => [r.url, r]));
  try {
    await chrome.storage.local.set({ [DOCCARDS_KEY]: _cards });
  } catch (e) {
    console.error('[Absorb] 文档卡状态保存失败:', e);
  }
}

// 返回已提取文档的 documentId（ready/partial 态）；缺 documentId 时回退 URL，失败态不透传
export async function readyDocumentId(url) {
  const r = _cards[url];
  if (r && r.state === 'ready' && (r.serverStatus === 'ready' || r.serverStatus === 'partial')) {
    return r.documentId || url;
  }
  return '';
}

// ---------- 读取中 / OCR 进行中（内存态） ----------
let _reading = null; // { url, step: 1|2|3 } 同时只允许一份文档在读取
let _ocr = null;     // { url, mode: 'downloading'|'installing'|'ocr', jobId, phase, currentPage, donePages, totalTargetPages, percent, etaSec, canceled, abortCtrl }
let _stepTimers = [];
let _ocrDraftRange = {}; // url → 用户正在输入的页范围草稿（不持久化）
let _showMoreOcr = {};   // url → 已就绪态是否展开「识别更多页」行内控件

function clearReadingTimers() {
  _stepTimers.forEach(clearTimeout);
  _stepTimers = [];
}

// 步骤推进模拟：服务端不细分阶段（校验/下载/提取在一个请求里），前端按
// 经验耗时推进展示步——发起即步骤1，1.2s 后步骤2（下载中，覆盖绝大多数
// 时长），8s 仍未返回推进步骤3（大文件提取）。纯 UI 展示，不影响结果。
function startReading(url) {
  _reading = { url, step: 1 };
  _stepTimers = [
    setTimeout(() => { if (_reading && _reading.url === url) { _reading.step = 2; render(); } }, 1200),
    setTimeout(() => { if (_reading && _reading.url === url) { _reading.step = 3; render(); } }, 8000)
  ];
}

// ---------- UI 态（均内存态，不持久化） ----------
let _expanded = false;    // 面板是否展开
let _dismissed = null;    // × 隐藏的 URL（仅隐藏展示；切到其他 URL 后自动失效）

// ---------- 渲染 ----------
let _container = null;
let _miniEl = null;   // × 隐藏态的迷你圆标挂载点（composer 操作行内，可缺省）
let _current = null;  // { url, title } 当前活动文档标签页；null = 非文档，工具栏隐藏
let _ask = null;      // main.js 注入的提问入口（(text) => void，落输入框并提交）

function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
}

// 文档类型图标（扩展自带，红色圆角方块白字样式）
function fileIcon(type) {
  const img = document.createElement('img');
  img.className = 'db-fileicon';
  img.src = type.icon;
  img.alt = '';
  img.setAttribute('aria-hidden', 'true');
  return img;
}

// 状态 badge：橙色=待读取/需登录，蓝色=进行中，绿色=就绪，灰色=其他失败
function badge(text, tone) {
  return el('span', `db-badge db-badge-${tone}`, text);
}

// 失败态 badge 文案与配色：needs_auth 与 no_text（扫描件可触发 OCR）橙，其余灰
const ERROR_BADGES = {
  needs_auth: ['badgeNeedAuth', 'orange'],
  too_large: ['badgeTooLarge', 'gray'],
  no_text: ['badgeNoText', 'orange'],
  encrypted: ['badgeEncrypted', 'gray'],
  invalid_url: ['badgeInvalidUrl', 'gray'],
  network_error: ['badgeError', 'gray']
};

// 工具栏行内小按钮（展开箭头 / 关闭 ×）
function barBtn(cls, label, svgPath) {
  const b = document.createElement('button');
  b.type = 'button';
  b.className = `db-btn ${cls}`;
  b.title = label;
  b.setAttribute('aria-label', label);
  b.innerHTML = `<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${svgPath}</svg>`;
  return b;
}

// 由持久化/读取态推导五态：ocr / reading（内存优先）> ready > error > idle
function docState(url) {
  if (_ocr && _ocr.url === url) return 'ocr';
  if (_reading && _reading.url === url) return 'reading';
  const rec = _cards[url];
  if (rec && rec.state === 'ready') return 'ready';
  if (rec && rec.state === 'error') return 'error';
  return 'idle';
}

// 收起态单行工具栏：图标 | 文件名 | badge | 字数 | ⌄ | ×
function renderBar(type, name, state) {
  const url = _current.url;
  const rec = _cards[url];
  const bar = el('div', 'db-bar');

  bar.append(fileIcon(type));
  const nameEl = el('span', 'db-name', name);
  nameEl.title = name;
  bar.append(nameEl);

  let tone = 'orange';
  let text = t('doccard.badgeIdle');
  if (state === 'ocr') {
    tone = 'blue';
    const pct = _ocr && _ocr.percent > 0 ? ` ${_ocr.percent}%` : '';
    text = (_ocr && _ocr.mode !== 'ocr' ? t('doccard.badgeOcrDownloading') : t('doccard.badgeOcrRunning')) + pct;
  } else if (state === 'reading') { tone = 'blue'; text = t('doccard.badgeReading'); }
  else if (state === 'ready') { tone = 'green'; text = t('doccard.badgeReady'); }
  else if (state === 'error') {
    const [key, tn] = ERROR_BADGES[rec.serverStatus] || ERROR_BADGES.network_error;
    tone = tn; text = t(`doccard.${key}`);
  }
  bar.append(badge(text, tone));

  if (state === 'ready') {
    bar.append(el('span', 'db-chars', t('docbar.chars', { chars: (rec.charCount || 0).toLocaleString() })));
  }

  // 未读取态：主入口直接放工具栏行内（收起时也要一眼可见）
  if (state === 'idle') {
    const read = el('button', 'db-bar-cta', t('doccard.read'));
    read.type = 'button';
    read.addEventListener('click', () => startRead());
    bar.append(read);
  }

  const toggle = barBtn('db-toggle', _expanded ? t('docbar.collapse') : t('docbar.expand'),
    '<path d="m6 9 6 6 6-6"/>');
  toggle.setAttribute('aria-expanded', String(_expanded));
  toggle.addEventListener('click', () => { _expanded = !_expanded; render(); });
  bar.append(toggle);

  const close = barBtn('db-close', t('docbar.hide'), '<path d="M18 6 6 18M6 6l12 12"/>');
  close.addEventListener('click', () => {
    _dismissed = url;
    _expanded = false;
    render();
  });
  bar.append(close);

  return bar;
}

// 展开面板：按状态分发（信息行/建议问题/读取进度/错误重试）
// 默认建议页范围：小文档直接 1-N，大文档建议先扫 1-20 快速开始
function defaultPageRange(rec) {
  const total = rec && rec.totalPages > 0 ? rec.totalPages : 0;
  if (total > 0) {
    const ranges = String(rec.recognizedPages || '').split(',').map(part => {
      const m = part.trim().match(/^(\d+)(?:-(\d+))?$/);
      return m ? [Number(m[1]), Number(m[2] || m[1])] : null;
    }).filter(r => r && r[0] > 0 && r[1] >= r[0]).sort((a, b) => a[0] - b[0]);
    let first = 1;
    let last = total;
    for (const [start, end] of ranges) {
      if (start > first) { last = start - 1; break; }
      first = Math.max(first, end + 1);
    }
    if (first <= total) return `${first}-${Math.min(first + 19, last, total)}`;
    return `1-${Math.min(20, total)}`;
  }
  return '1-20';
}

// 渲染扫描件页范围选择与触发按钮（no_text 引导态与 ready 补扫态共用）
function buildOcrControls(url, rec) {
  const box = el('div', 'db-ocr-box');
  const row = el('div', 'db-ocr-range-row');
  const label = el('label', 'db-ocr-label', t('doccard.ocrRangeLabel'));
  const input = document.createElement('input');
  input.type = 'text';
  input.className = 'db-ocr-input';
  input.placeholder = t('doccard.ocrRangePlaceholder');
  input.value = _ocrDraftRange[url] !== undefined ? _ocrDraftRange[url] : defaultPageRange(rec);
  input.addEventListener('input', () => { _ocrDraftRange[url] = input.value; });
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      startOCR(input.value.trim() || defaultPageRange(rec));
    }
  });
  row.append(label, input);
  box.append(row);

  const actions = el('div', 'db-actions');
  const runRange = el('button', 'db-cta', t('doccard.ocrRunRange'));
  runRange.type = 'button';
  runRange.addEventListener('click', () => startOCR(input.value.trim() || defaultPageRange(rec)));
  const runAll = el('button', 'db-act-btn', t('doccard.ocrRunAll'));
  runAll.type = 'button';
  runAll.addEventListener('click', () => startOCR('all'));
  actions.append(runRange, runAll);
  box.append(actions);

  if (rec && rec.ocrInstalled === false) {
    box.append(el('div', 'db-hint', t('doccard.ocrNeedDownloadHint')));
  }
  return box;
}

function renderPanel(type, name, state) {
  const url = _current.url;
  const rec = _cards[url];
  const panel = el('div', 'db-panel');

  // ---------- OCR 识别 / 下载组件进行中 ----------
  if (state === 'ocr' && _ocr) {
    const pct = Math.max(0, Math.min(100, Number(_ocr.percent) || 0));
    let phaseText = t('doccard.ocrPhaseProbing');
    if (_ocr.mode === 'downloading') {
      phaseText = t('doccard.ocrDownloading', { pct });
    } else if (_ocr.mode === 'installing') {
      phaseText = t('doccard.ocrInstalling');
    } else if (_ocr.phase === 'rendering') {
      phaseText = t('doccard.ocrPhaseRendering', { page: _ocr.currentPage || 1 });
    } else if (_ocr.phase === 'ocr') {
      phaseText = t('doccard.ocrPhaseRunning', {
        done: _ocr.donePages || 0,
        total: _ocr.totalTargetPages || 1,
      });
    } else if (_ocr.phase === 'indexing') {
      phaseText = t('doccard.ocrPhaseIndexing');
    }

    panel.append(el('div', 'db-desc', phaseText));
    if (_ocr.notice) panel.append(el('div', 'db-ocr-notice', _ocr.notice));
    const track = el('div', 'db-progress');
    const bar = el('div', 'db-progress-bar');
    bar.style.transform = `scaleX(${pct / 100})`;
    track.append(bar);
    panel.append(track);

    if (_ocr.etaSec > 0 && _ocr.mode === 'ocr') {
      panel.append(el('div', 'db-hint', t('doccard.ocrEta', { sec: _ocr.etaSec })));
    }
    const actions = el('div', 'db-actions');
    const cancel = el('button', 'db-act-btn', t('doccard.ocrCancel'));
    cancel.type = 'button';
    cancel.disabled = !!_ocr.canceling;
    cancel.addEventListener('click', () => cancelActiveOCR());
    actions.append(cancel);
    panel.append(actions);
    return panel;
  }

  // ---------- 读取中 ----------
  if (state === 'reading') {
    const steps = el('div', 'db-steps');
    [t('doccard.step1'), t('doccard.step2'), t('doccard.step3')].forEach((label, i) => {
      const stepNo = i + 1;
      const row = el('div', `db-step${stepNo === _reading.step ? ' active' : stepNo < _reading.step ? ' done' : ''}`);
      row.append(el('span', 'db-stepnum', String(stepNo)), el('span', 'db-steplabel', label));
      steps.appendChild(row);
    });
    panel.append(steps, el('div', 'db-hint', t('doccard.processing')));
    return panel;
  }

  // ---------- 已就绪（ready/partial）：文档信息 + 建议问题 + 操作 ----------
  if (state === 'ready') {
    const partial = rec.serverStatus === 'partial';
    if (rec.ocrNotice) panel.append(el('div', 'db-ocr-notice', rec.ocrNotice));
    panel.append(el('div', 'db-sec', t('docbar.infoTitle')));
    const info = el('div', 'db-info');
    info.append(
      infoRow(t('docbar.rowName'), name),
      infoRow(t('docbar.rowChars'), t('docbar.chars', { chars: (rec.charCount || 0).toLocaleString() }))
    );
    if (rec.ocrUsed && rec.recognizedPages) {
      info.append(infoRow(t('docbar.rowPages'), t('docbar.pagesCoverage', {
        pages: rec.recognizedPages,
        total: rec.totalPages || '?',
      })));
    }
    info.append(infoRow(t('docbar.rowStatus'), partial ? t('docbar.statusPartial') : t('docbar.statusReady')));
    panel.append(info);

    if (rec.ocrUsed) {
      panel.append(el('div', 'db-hint', t('doccard.ocrDiagramHint')));
    }

    // 服务端返回的动态建议问题；不足 2 条时不渲染
    const suggestions = Array.isArray(rec.suggestions) ? rec.suggestions : [];
    if (suggestions.length >= 2) {
      panel.append(el('div', 'db-sec', t('doccard.suggestTitle')));
      const list = el('div', 'db-suggest');
      suggestions.forEach((question) => {
        const item = el('button', 'db-suggest-item');
        item.type = 'button';
        item.append(el('span', 'db-suggest-text', question), el('span', 'arr', '→'));
        item.addEventListener('click', () => { if (_ask) _ask(question); });
        list.appendChild(item);
      });
      panel.append(list);
    }

    if (_showMoreOcr[url]) {
      panel.append(buildOcrControls(url, rec));
    }

    const actions = el('div', 'db-actions');
    if (rec.ocrUsed && partial) {
      const more = el('button', 'db-cta', t('doccard.ocrMorePages'));
      more.type = 'button';
      more.addEventListener('click', () => {
        _showMoreOcr[url] = !_showMoreOcr[url];
        render();
      });
      actions.append(more);
    }
    const reread = el('button', 'db-act-btn', t('doccard.reread'));
    reread.type = 'button';
    reread.addEventListener('click', () => startRead());
    actions.append(reread);
    panel.append(actions);
    return panel;
  }

  // ---------- 扫描件引导态（no_text）：选页范围 + 本地离线 OCR ----------
  if (state === 'error' && rec.serverStatus === 'no_text') {
    const descText = rec.totalPages > 0
      ? t('doccard.scanDescPages', { total: rec.totalPages })
      : t('doccard.scanDesc');
    panel.append(el('div', 'db-desc', descText));
    if (rec.ocrNotice) {
      panel.append(el('div', 'db-ocr-notice', rec.ocrNotice));
    }
    panel.append(buildOcrControls(url, rec));
    return panel;
  }

  // ---------- 失败态：原因说明 + 重试 ----------
  if (state === 'error') {
    panel.append(el('div', 'db-desc', rec.message || t('doccard.errorGeneric')));
    const actions = el('div', 'db-actions');
    const retry = el('button', 'db-cta', t('doccard.retry'));
    retry.type = 'button';
    retry.addEventListener('click', () => startRead());
    actions.appendChild(retry);
    panel.append(actions);
    return panel;
  }

  // ---------- 未读取（idle）：仅说明文案，读取入口在工具栏行内（db-bar-cta） ----------
  panel.append(el('div', 'db-desc', t('doccard.descIdle')));
  return panel;
}

function infoRow(k, v) {
  const row = el('div', 'db-row');
  row.append(el('span', 'db-row-k', k), el('span', 'db-row-v', v));
  return row;
}

// 迷你圆标（× 隐藏态渲染进 composer 操作行；点击恢复完整工具栏）
function renderMini(type) {
  if (!_miniEl) return;
  _miniEl.hidden = false;
  _miniEl.textContent = '';
  const mini = document.createElement('button');
  mini.type = 'button';
  mini.className = 'db-mini';
  mini.title = t('docbar.restore');
  mini.setAttribute('aria-label', t('docbar.restore'));
  mini.append(fileIcon(type));
  mini.addEventListener('click', () => { _dismissed = null; render(); });
  _miniEl.append(mini);
}

function clearMini() {
  if (!_miniEl) return;
  _miniEl.hidden = true;
  _miniEl.textContent = '';
}

function render() {
  if (!_container || !_current) return;
  const url = _current.url;
  const { title } = _current;
  const type = detectDocType(url) || DOC_TYPES.pdf;
  const name = title || filenameFromUrl(url);
  const state = docState(url);

  // × 隐藏态：完整工具栏隐藏，迷你圆标进 composer 操作行
  if (_dismissed === url) {
    _container.hidden = true;
    _container.textContent = '';
    _container.classList.remove('expanded');
    renderMini(type);
    return;
  }

  clearMini();
  _container.textContent = '';
  _container.hidden = false;
  _container.classList.toggle('expanded', _expanded);
  _container.append(renderBar(type, name, state));
  // 展开面板：收起态不渲染内容（动画由 .db-expand 的 grid-rows 过渡承担）
  const expand = el('div', 'db-expand');
  const clip = el('div');
  if (_expanded) clip.appendChild(renderPanel(type, name, state));
  expand.appendChild(clip);
  _container.append(expand);
}

// ---------- 读取流程 ----------
async function startRead() {
  if (!_current || _reading || _ocr) return;
  const { url, title } = _current;
  startReading(url);
  render();
  try {
    const res = await prepareDocument(url, title);
    const status = res && res.status;
    if (status === 'ready' || status === 'partial') {
      _cards[url] = {
        url,
        documentId: res.documentId || '',
        title: (res.title || title || filenameFromUrl(url)),
        state: 'ready',
        serverStatus: status,
        charCount: res.charCount || 0,
        truncated: !!res.truncated,
        totalPages: res.totalPages || 0,
        recognizedPages: res.recognizedPages || '',
        ocrUsed: !!res.ocrUsed,
        suggestions: Array.isArray(res.suggestions) ? res.suggestions : [],
        updatedAt: Date.now()
      };
    } else {
      _cards[url] = {
        url, title,
        state: 'error',
        serverStatus: status || 'network_error',
        message: (res && res.message) || '',
        totalPages: (res && res.totalPages) || 0,
        recognizedPages: (res && res.recognizedPages) || '',
        ocrInstalled: res && typeof res.ocrInstalled === 'boolean' ? res.ocrInstalled : undefined,
        updatedAt: Date.now()
      };
    }
  } catch (e) {
    // 桌面端未就绪/网络失败/10 分钟超时（AbortError）统一按错误态落卡，可重试
    _cards[url] = {
      url, title,
      state: 'error',
      serverStatus: 'network_error',
      message: e && e.name === 'AbortError' ? t('doccard.errorTimeout') : (e && e.message) || '',
      updatedAt: Date.now()
    };
  } finally {
    clearReadingTimers();
    _reading = null;
    await saveCards();
    // 读取期间用户可能已切走标签页：仅仍在同一文档时刷新；就绪或扫描件引导态自动展开
    if (_current && _current.url === url) {
      const rec = _cards[url];
      if (rec && (rec.state === 'ready' || rec.serverStatus === 'no_text')) _expanded = true;
      render();
    }
  }
}

// ---------- 扫描件按需安装组件 + 异步 OCR 流程 ----------
function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function ensureOCRInstalled(url) {
  let st = await getOCRStatus();
  if (st && st.installed) return true;

  _ocr = { url, mode: 'downloading', percent: (st && st.percent) || 0, canceled: false };
  render();
  st = await startOCRInstall();
  while (_ocr && _ocr.url === url && !_ocr.canceled) {
    if (st && st.installed) return true;
    if (st && st.state === 'error') {
      throw new Error(st.error || t('doccard.ocrInstallError'));
    }
    _ocr.mode = st && st.state === 'installing' ? 'installing' : 'downloading';
    _ocr.percent = (st && st.percent) || 0;
    render();
    await sleep(500);
    if (!_ocr || _ocr.canceled) return false;
    st = await getOCRStatus();
  }
  return false;
}

async function startOCR(pageRange) {
  if (!_current || _reading || _ocr) return;
  const { url, title } = _current;
  const prevCard = _cards[url] ? { ..._cards[url] } : null;
  _expanded = true;
  _showMoreOcr[url] = false;

  const abortCtrl = new AbortController();
  _ocr = {
    url,
    mode: 'ocr',
    jobId: '',
    phase: 'probing',
    currentPage: 0,
    donePages: 0,
    totalTargetPages: 0,
    percent: 0,
    etaSec: 0,
    canceled: false,
    abortCtrl,
  };
  render();

  try {
    const installed = await ensureOCRInstalled(url);
    if (!installed || !_ocr || _ocr.canceled) {
      if (prevCard && prevCard.state === 'error' && prevCard.serverStatus === 'no_text') {
        _cards[url] = { ...prevCard, ocrNotice: t('doccard.ocrCanceled'), updatedAt: Date.now() };
      }
      return;
    }

    _ocr = {
      url,
      mode: 'ocr',
      jobId: '',
      phase: 'probing',
      currentPage: 0,
      donePages: 0,
      totalTargetPages: 0,
      percent: 0,
      etaSec: 0,
      canceled: false,
      abortCtrl,
    };
    render();

    const job = await submitDocumentOCR(url, title, pageRange);
    if (!_ocr || _ocr.canceled) {
      if (job && job.jobId) await cancelDocumentOCR(job.jobId);
      return;
    }
    _ocr.jobId = job.jobId;
    render();

    const finalSnap = await streamDocumentOCR(
      job.jobId,
      (snap) => {
        if (!_ocr || _ocr.url !== url) return;
        _ocr.phase = snap.phase || 'ocr';
        _ocr.currentPage = snap.currentPage || 0;
        _ocr.donePages = snap.donePages || 0;
        _ocr.totalTargetPages = snap.totalTargetPages || 0;
        _ocr.percent = snap.percent || 0;
        _ocr.etaSec = snap.etaSec || 0;
        render();
      },
      abortCtrl.signal
    );

    if (finalSnap && finalSnap.phase === 'done' && finalSnap.result) {
      const res = finalSnap.result;
      delete _ocrDraftRange[url];
      _cards[url] = {
        url,
        documentId: res.documentId || '',
        title: (res.title || title || filenameFromUrl(url)),
        state: 'ready',
        serverStatus: res.status || 'partial',
        charCount: res.charCount || 0,
        truncated: !!res.truncated,
        totalPages: res.totalPages || (prevCard && prevCard.totalPages) || 0,
        recognizedPages: res.recognizedPages || '',
        ocrUsed: true,
        ocrInstalled: true,
        suggestions: Array.isArray(res.suggestions) ? res.suggestions : [],
        updatedAt: Date.now()
      };
    } else if (finalSnap && finalSnap.phase === 'canceled') {
      if (prevCard && prevCard.state === 'error' && prevCard.serverStatus === 'no_text') {
        _cards[url] = { ...prevCard, ocrInstalled: true, ocrNotice: t('doccard.ocrCanceled'), updatedAt: Date.now() };
      }
    } else {
      const errMsg = `${t('doccard.ocrTaskFailed')}：${(finalSnap && finalSnap.error) || t('doccard.errorGeneric')}`;
      if (prevCard && prevCard.state === 'ready') {
        _cards[url] = { ...prevCard, ocrNotice: errMsg };
      } else {
        _cards[url] = {
          ...(prevCard || { url, title, state: 'error', serverStatus: 'no_text' }),
          ocrNotice: errMsg,
          updatedAt: Date.now()
        };
      }
    }
  } catch (e) {
    if (e && e.name === 'AbortError') {
      if (prevCard && prevCard.state === 'error' && prevCard.serverStatus === 'no_text') {
        _cards[url] = { ...prevCard, ocrNotice: t('doccard.ocrCanceled'), updatedAt: Date.now() };
      }
    } else if (prevCard && prevCard.state === 'ready') {
      _cards[url] = { ...prevCard, ocrNotice: (e && e.message) || t('doccard.errorGeneric') };
    } else {
      _cards[url] = {
        ...(prevCard || { url, title, state: 'error', serverStatus: 'no_text' }),
        ocrNotice: (e && e.message) || t('doccard.errorGeneric'),
        updatedAt: Date.now()
      };
    }
  } finally {
    _ocr = null;
    await saveCards();
    if (_current && _current.url === url) render();
  }
}

async function cancelActiveOCR() {
  if (!_ocr || _ocr.canceling) return;
  const active = _ocr;
  active.canceling = true;
  render();
  try {
    if (active.mode === 'downloading' || active.mode === 'installing') {
      await cancelOCRInstall();
    } else if (active.jobId) {
      await cancelDocumentOCR(active.jobId);
    }
    active.canceled = true;
    if (active.abortCtrl) active.abortCtrl.abort();
  } catch (e) {
    active.notice = (e && e.message) || t('doccard.errorGeneric');
  } finally {
    active.canceling = false;
    if (_ocr === active) render();
  }
}

// ---------- 本地文件访问引导卡 ----------
// tab.url 缺失或为内置查看器 chrome-extension:// 页且未授权"允许访问文件网址"时展示引导。
// Chrome 无 API 可程序化授予该权限，引导用户进扩展详情页后每秒轮询状态自动收卡。
let _faTimer = null;

function isAllowedFileScheme() {
  return new Promise((resolve) => {
    try {
      chrome.extension.isAllowedFileSchemeAccess((ok) => resolve(!!ok));
    } catch {
      resolve(true); // API 不可用的环境按已授权处理，不弹引导
    }
  });
}

// 页面地址不可识别：扩展页（内置 PDF 查看器自报形态）或地址缺失。
function isUnidentifiableUrl(url) {
  return !url || /^chrome-extension:\/\//i.test(url);
}

function fileAccessCardEl() {
  return document.getElementById('fileAccessCard');
}

function hideFileAccess() {
  stopFileAccessPoll();
  const card = fileAccessCardEl();
  if (card) {
    card.hidden = true;
    card.textContent = '';
  }
}

// 渲染引导卡（dock 内复用 docbar 白底卡片视觉）：图标 + 标题/说明 + 去设置
function showFileAccess() {
  const card = fileAccessCardEl();
  if (!card) return;
  if (!card.hidden && card.childElementCount) {
    startFileAccessPoll(); // 已在展示，仅确保轮询在跑
    return;
  }
  card.textContent = '';
  card.hidden = false;
  card.append(fileIcon(DOC_TYPES.pdf));
  const body = el('div', 'fa-body');
  body.append(el('div', 'fa-title', t('fileaccess.title')));
  body.append(el('div', 'fa-desc', t('fileaccess.desc')));
  const btn = el('button', 'fa-btn', t('fileaccess.btn'));
  btn.type = 'button';
  btn.addEventListener('click', () => {
    chrome.tabs.create({ url: `chrome://extensions/?id=${chrome.runtime.id}` });
  });
  body.append(btn);
  card.append(body);
  card.append(el('div', 'fa-hint', t('fileaccess.hint')));
  startFileAccessPoll();
}

function startFileAccessPoll() {
  if (_faTimer) return;
  _faTimer = setInterval(async () => {
    if (await isAllowedFileScheme()) {
      hideFileAccess();
      refresh(); // 授权后重新识别：file:// 地址现在应可见，文档卡接管
    }
  }, 1000);
}

function stopFileAccessPoll() {
  if (_faTimer) {
    clearInterval(_faTimer);
    _faTimer = null;
  }
}

// ---------- 标签页跟踪 ----------
async function refresh() {
  if (!_container) return;
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    const type = tab && tab.url ? detectDocType(tab.url) : null;
    if (tab && tab.url && type) {
      hideFileAccess(); // 可识别文档页：引导卡让位文档卡
      // 读取完成回填过服务端标题（res.title），但展示名优先用标签页实时标题
      const prevUrl = _current && _current.url;
      _current = { url: tab.url, title: tab.title || '' };
      // 活动文档变化（含从非文档页切回）：× 隐藏自动失效；同一文档原地刷新
      // （如标题更新）不恢复，避免误触 × 后立刻复显
      if (prevUrl !== tab.url) _dismissed = null;
      if (_dismissed === tab.url) {
        render();
        return;
      }
    } else {
      _current = null;
      _container.hidden = true;
      _container.textContent = '';
      clearMini();
      // 引导卡判定：地址不可识别 + 开关未授权 → 引导；其余（普通网页/chrome://
      // 页/已授权异常态）保持隐藏不弹
      // 导航过渡态（loading / pendingUrl 在途）不作为引导证据：新开 tab 的 url
      // 短暂为空是正常加载窗口，此时弹卡会闪现误报，等导航完成后再判定
      const navigating = tab && (tab.status === 'loading' || tab.pendingUrl);
      if (!navigating && isUnidentifiableUrl(tab && tab.url) && !(await isAllowedFileScheme())) {
        showFileAccess();
      } else {
        hideFileAccess();
      }
      return;
    }
  } catch {
    _current = null;
    _container.hidden = true;
    clearMini();
    return;
  }
  render();
}

// init（main.js 调用）：注入提问入口、恢复持久化状态、挂标签页监听。
// ask(text)：main.js 提供——把建议问题追加进输入框并走 submitQuestion 全链路。
export async function initDocCard({ ask }) {
  _ask = ask || null;
  _container = document.getElementById('docCard');
  _miniEl = document.getElementById('docMiniSlot');
  if (!_container) return;
  await loadCards();
  await refresh();
  // 切换/导航标签页实时刷新工具栏（SW 不参与，监听在面板页自身上下文）
  chrome.tabs.onActivated.addListener(() => { refresh(); });
  chrome.tabs.onUpdated.addListener((_tabId, info) => {
    if (info.url || info.title) refresh();
  });
}
