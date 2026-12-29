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
  getActiveDocumentOCR,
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

// 提问时自动收起已就绪文档卡，把阅读区空间还给对话流（未读取 / 扫描件选页 / 前台 OCR 态保持展开）
export function collapseIfReady() {
  if (!_current || !_expanded) return;
  if (docState(_current.url) === 'ready') {
    _expanded = false;
    render();
  }
}

// ---------- 读取中 / OCR 进行中（内存态） ----------
let _reading = null; // { url, step: 1|2|3 } 同时只允许一份文档在读取
let _ocr = null;     // { seq, url, mode: 'downloading'|'installing'|'ocr', background, jobId, phase, currentPage, donePages, totalTargetPages, totalRecognizedPages, percent, etaSec, canceled, abortCtrl }
let _ocrSeq = 0;     // 代际令牌：插队/抢占时避免旧流 finally 误清理新 _ocr
let _stepTimers = [];
let _ocrDraftRange = {}; // url → 用户正在输入的页范围草稿（不持久化）
let _showMoreOcr = {};   // url → 已就绪态是否展开「优先识别其他页 / 继续识别」行内控件
let _resumeInFlight = ''; // 正在向后端查询活跃 OCR 任务的 URL，防止重复重连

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

function isBlockingOcr(url) {
  return !!(_ocr && _ocr.url === url && !_ocr.background);
}

function isBackgroundOcr(url) {
  return !!(_ocr && _ocr.url === url && _ocr.background);
}

// 由持久化/读取态推导五态：前台阻塞 OCR / reading（内存优先）> ready（可并发后台续扫）> error > idle
function docState(url) {
  if (isBlockingOcr(url)) return 'ocr';
  if (_reading && _reading.url === url) return 'reading';
  const rec = _cards[url];
  if (rec && rec.state === 'ready') return 'ready';
  if (rec && rec.state === 'error') return 'error';
  return 'idle';
}

// 收起态单行工具栏：图标 | 文件名 | badge | 字数/页覆盖 | ⌄ | ×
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
  const bgOcr = state === 'ready' && isBackgroundOcr(url);
  if (state === 'ocr') {
    tone = 'blue';
    const pct = _ocr && _ocr.percent > 0 ? ` ${_ocr.percent}%` : '';
    text = (_ocr && _ocr.mode !== 'ocr' ? t('doccard.badgeOcrDownloading') : t('doccard.badgeOcrRunning')) + pct;
  } else if (state === 'reading') { tone = 'blue'; text = t('doccard.badgeReading'); }
  else if (bgOcr) {
    tone = 'green';
    const done = _ocr.totalRecognizedPages || _ocr.donePages || 0;
    const total = _ocr.totalTargetPages || (rec && rec.totalPages) || '?';
    text = t('doccard.ocrBgBadge', { done, total });
  } else if (state === 'ready') { tone = 'green'; text = t('doccard.badgeReady'); }
  else if (state === 'error') {
    const [key, tn] = ERROR_BADGES[rec.serverStatus] || ERROR_BADGES.network_error;
    tone = tn; text = t(`doccard.${key}`);
  }
  bar.append(badge(text, tone));

  if (state === 'ready') {
    if (!bgOcr && rec.ocrUsed && rec.serverStatus === 'partial' && rec.recognizedPages) {
      bar.append(el('span', 'db-chars', t('docbar.pagesCoverage', {
        pages: rec.recognizedPages,
        total: rec.totalPages || '?',
      })));
    } else if (!bgOcr) {
      bar.append(el('span', 'db-chars', t('docbar.chars', { chars: (rec.charCount || 0).toLocaleString() })));
    }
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

// 渲染扫描件页范围选择与触发按钮（no_text 引导态、暂停续扫态与同文档插队态共用）
// 无论输入什么范围，扫完后后端始终自动在后台继续识别剩余全本，故仅保留单一主按钮。
function buildOcrControls(url, rec, opts = {}) {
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
  const btnText = opts.jump ? t('doccard.ocrRunJump') : t('doccard.ocrRunRange');
  const runRange = el('button', 'db-cta', btnText);
  runRange.type = 'button';
  runRange.addEventListener('click', () => startOCR(input.value.trim() || defaultPageRange(rec)));
  actions.append(runRange);
  box.append(actions);

  box.append(el('div', 'db-hint', t('doccard.ocrRangeHint')));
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

  // ---------- 已就绪（ready/partial）：文档信息 + 可选后台续扫条 + 建议问题 + 操作 ----------
  if (state === 'ready') {
    const partial = rec.serverStatus === 'partial';
    const bgOcr = isBackgroundOcr(url);
    if (rec.ocrNotice) panel.append(el('div', 'db-ocr-notice', rec.ocrNotice));
    panel.append(el('div', 'db-sec', t('docbar.infoTitle')));
    const info = el('div', 'db-info');
    info.append(
      infoRow(t('docbar.rowName'), name),
      infoRow(t('docbar.rowChars'), t('docbar.chars', { chars: (rec.charCount || 0).toLocaleString() }))
    );
    if (rec.ocrUsed && (rec.recognizedPages || rec.totalPages > 0)) {
      const pageText = !partial && rec.totalPages > 0
        ? t('docbar.pagesAll', { total: rec.totalPages })
        : t('docbar.pagesCoverage', { pages: rec.recognizedPages, total: rec.totalPages || '?' });
      info.append(infoRow(t('docbar.rowPages'), pageText));
    }
    info.append(infoRow(t('docbar.rowStatus'), partial ? t('docbar.statusPartial') : t('docbar.statusReady')));
    panel.append(info);

    if (bgOcr) {
      const bgCard = el('div', 'db-bg-card');
      const head = el('div', 'db-bg-head');
      const done = _ocr.totalRecognizedPages || _ocr.donePages || 0;
      const total = _ocr.totalTargetPages || rec.totalPages || 1;
      head.append(el('span', 'db-bg-text', t('doccard.ocrBgRunning', { done, total })));
      const pauseBtn = el('button', 'db-bg-pause', t('doccard.ocrPause'));
      pauseBtn.type = 'button';
      pauseBtn.disabled = !!_ocr.canceling;
      pauseBtn.addEventListener('click', () => cancelActiveOCR());
      head.append(pauseBtn);
      bgCard.append(head);

      const pct = Math.max(0, Math.min(100, Number(_ocr.percent) || 0));
      const track = el('div', 'db-progress');
      const bar = el('div', 'db-progress-bar');
      bar.style.transform = `scaleX(${pct / 100})`;
      track.append(bar);
      bgCard.append(track);
      if (_ocr.notice) bgCard.append(el('div', 'db-ocr-notice', _ocr.notice));
      const etaEl = el('div', 'db-hint db-bg-eta', _ocr.etaSec > 0 ? t('doccard.ocrEta', { sec: _ocr.etaSec }) : '');
      etaEl.hidden = !(_ocr.etaSec > 0);
      bgCard.append(etaEl);
      panel.append(bgCard);
    }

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

    if (_showMoreOcr[url] && (partial || bgOcr)) {
      panel.append(buildOcrControls(url, rec, { jump: bgOcr }));
    }

    const actions = el('div', 'db-actions');
    if (rec.ocrUsed && (partial || bgOcr)) {
      const more = el('button', 'db-cta', bgOcr ? t('doccard.ocrMorePages') : t('doccard.ocrResumePages'));
      more.type = 'button';
      more.addEventListener('click', () => {
        _showMoreOcr[url] = !_showMoreOcr[url];
        render();
      });
      actions.append(more);
    }
    // OCR 扫描件不展示「重新读取」（/api/page/prepare 仅抽文本层，会将已 OCR 文档打回 no_text）；
    // 普通文字层 PDF 保留弱化入口用于同名文件更新或调整上限后重拉。
    if (!rec.ocrUsed) {
      const reread = el('button', 'db-link-btn', t('doccard.reread'));
      reread.type = 'button';
      reread.addEventListener('click', () => startRead());
      actions.append(reread);
    }
    if (actions.childElementCount > 0) {
      panel.append(actions);
    }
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

// 后台续扫进度推送原地局部更新：仅刷新进度文字、进度条与 ETA，避免整棵销毁重建
// 导致 .db-panel 滚动条弹回顶部或打断用户在 .db-ocr-input 中输入页范围。
function patchBackgroundProgress(url) {
  if (!_container || !_current || _current.url !== url || _dismissed === url) return false;
  if (docState(url) !== 'ready' || !isBackgroundOcr(url)) return false;
  if (_container.dataset.renderUrl !== url || _container.dataset.renderState !== 'ready' || _container.dataset.renderBg !== '1') {
    return false;
  }
  const rec = _cards[url];
  const done = _ocr.totalRecognizedPages || _ocr.donePages || 0;
  const total = _ocr.totalTargetPages || (rec && rec.totalPages) || 1;
  const pct = Math.max(0, Math.min(100, Number(_ocr.percent) || 0));

  const badgeEl = _container.querySelector('.db-badge');
  if (badgeEl) badgeEl.textContent = t('doccard.ocrBgBadge', { done, total });

  if (_expanded) {
    const bgCard = _container.querySelector('.db-bg-card');
    if (!bgCard) return false;
    const textEl = bgCard.querySelector('.db-bg-text');
    if (textEl) textEl.textContent = t('doccard.ocrBgRunning', { done, total });
    const barEl = bgCard.querySelector('.db-progress-bar');
    if (barEl) barEl.style.transform = `scaleX(${pct / 100})`;
    const pauseEl = bgCard.querySelector('.db-bg-pause');
    if (pauseEl) pauseEl.disabled = !!_ocr.canceling;
    const etaEl = bgCard.querySelector('.db-bg-eta');
    if (etaEl) {
      if (_ocr.etaSec > 0) {
        etaEl.hidden = false;
        etaEl.textContent = t('doccard.ocrEta', { sec: _ocr.etaSec });
      } else {
        etaEl.hidden = true;
        etaEl.textContent = '';
      }
    }
  }
  return true;
}

function render() {
  if (!_container || !_current) return;
  const url = _current.url;
  const { title } = _current;
  const type = detectDocType(url) || DOC_TYPES.pdf;
  const name = title || filenameFromUrl(url);
  const state = docState(url);
  const bgOcr = state === 'ready' && isBackgroundOcr(url);

  // × 隐藏态：完整工具栏隐藏，迷你圆标进 composer 操作行
  if (_dismissed === url) {
    _container.hidden = true;
    _container.textContent = '';
    delete _container.dataset.renderUrl;
    delete _container.dataset.renderState;
    delete _container.dataset.renderBg;
    _container.classList.remove('expanded');
    renderMini(type);
    return;
  }

  // 全量重建前快照同文档面板的滚动位置与页范围输入框焦点，重建后恢复防跳顶/丢焦点
  const sameDoc = _container.dataset.renderUrl === url;
  const oldPanel = sameDoc ? _container.querySelector('.db-panel') : null;
  const prevScrollTop = oldPanel ? oldPanel.scrollTop : 0;
  const oldInput = sameDoc ? _container.querySelector('.db-ocr-input') : null;
  const hadInputFocus = !!(oldInput && document.activeElement === oldInput);
  const selStart = hadInputFocus ? oldInput.selectionStart : null;
  const selEnd = hadInputFocus ? oldInput.selectionEnd : null;

  clearMini();
  _container.textContent = '';
  _container.hidden = false;
  _container.dataset.renderUrl = url;
  _container.dataset.renderState = state;
  _container.dataset.renderBg = bgOcr ? '1' : '0';
  _container.classList.toggle('expanded', _expanded);
  _container.append(renderBar(type, name, state));
  // 展开面板：收起态不渲染内容（动画由 .db-expand 的 grid-rows 过渡承担）
  const expand = el('div', 'db-expand');
  const clip = el('div');
  if (_expanded) clip.appendChild(renderPanel(type, name, state));
  expand.appendChild(clip);
  _container.append(expand);

  if (sameDoc && _expanded) {
    const newPanel = _container.querySelector('.db-panel');
    if (newPanel && prevScrollTop > 0) newPanel.scrollTop = prevScrollTop;
    if (hadInputFocus) {
      const newInput = _container.querySelector('.db-ocr-input');
      if (newInput) {
        newInput.focus({ preventScroll: true });
        if (selStart !== null && selEnd !== null) {
          try { newInput.setSelectionRange(selStart, selEnd); } catch { /* ignore */ }
        }
      }
    }
  }
}

// ---------- 读取流程 ----------
async function startRead() {
  if (!_current || _reading || (_ocr && !_ocr.background)) return;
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

// 将后端返回的 PrepareResult 合并写入本地文档卡并持久化（优先段就绪、后台检查点与终态共用）
function applyOcrResult(url, title, prevCard, res) {
  if (!res || !res.documentId) return;
  if (res.status === 'ready') {
    delete _showMoreOcr[url];
    delete _ocrDraftRange[url];
  } else if (!_showMoreOcr[url]) {
    delete _ocrDraftRange[url];
  }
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
    suggestions: Array.isArray(res.suggestions) ? res.suggestions : ((prevCard && prevCard.suggestions) || []),
    updatedAt: Date.now()
  };
}

// 消费指定 jobId 的 SSE 进度流并同步 _ocr / _cards 状态（新建任务与面板重开恢复共用）
async function trackOCRJob(seq, url, title, prevCard, jobId, abortCtrl) {
  let savedDocId = (prevCard && prevCard.documentId) || '';
  let savedPages = (prevCard && prevCard.recognizedPages) || '';
  const finalSnap = await streamDocumentOCR(
    jobId,
    (snap) => {
      if (!_ocr || _ocr.seq !== seq || _ocr.url !== url) return;
      const prevBg = _ocr.background;
      _ocr.phase = snap.phase || 'ocr';
      _ocr.background = !!snap.background || snap.phase === 'continuing';
      _ocr.currentPage = snap.currentPage || 0;
      _ocr.donePages = snap.donePages || 0;
      _ocr.totalTargetPages = snap.totalTargetPages || _ocr.totalTargetPages || 0;
      _ocr.totalRecognizedPages = snap.totalRecognizedPages || _ocr.totalRecognizedPages || 0;
      _ocr.percent = snap.percent || 0;
      _ocr.etaSec = snap.etaSec || 0;
      let resultChanged = false;
      if (snap.result && snap.result.documentId) {
        const nextPages = snap.result.recognizedPages || '';
        const prevCardNow = _cards[url];
        resultChanged = !prevCardNow ||
          prevCardNow.state !== 'ready' ||
          prevCardNow.documentId !== snap.result.documentId ||
          (prevCardNow.recognizedPages || '') !== nextPages ||
          (prevCardNow.charCount || 0) !== (snap.result.charCount || 0) ||
          (prevCardNow.serverStatus || '') !== (snap.result.status || 'partial');
        applyOcrResult(url, title, prevCardNow || prevCard, snap.result);
        if (snap.result.documentId !== savedDocId || nextPages !== savedPages) {
          savedDocId = snap.result.documentId;
          savedPages = nextPages;
          saveCards();
        }
      }
      if (!resultChanged && prevBg && _ocr.background && patchBackgroundProgress(url)) {
        return;
      }
      render();
    },
    abortCtrl.signal
  );

  if (!_ocr || _ocr.seq !== seq) return; // 已被新任务插队抢占

  const curCard = _cards[url] || prevCard;
  if (finalSnap && finalSnap.phase === 'done' && finalSnap.result) {
    applyOcrResult(url, title, curCard, finalSnap.result);
  } else if (finalSnap && finalSnap.phase === 'canceled') {
    if (finalSnap.result && finalSnap.result.documentId) {
      applyOcrResult(url, title, curCard, finalSnap.result);
    }
    const after = _cards[url] || curCard;
    if (after && after.state === 'ready') {
      _cards[url] = { ...after, ocrNotice: t('doccard.ocrPaused'), updatedAt: Date.now() };
    } else if (after && after.state === 'error' && after.serverStatus === 'no_text') {
      _cards[url] = { ...after, ocrInstalled: true, ocrNotice: t('doccard.ocrCanceled'), updatedAt: Date.now() };
    }
  } else {
    const errMsg = `${t('doccard.ocrTaskFailed')}：${(finalSnap && finalSnap.error) || t('doccard.errorGeneric')}`;
    if (curCard && curCard.state === 'ready') {
      _cards[url] = { ...curCard, ocrNotice: errMsg };
    } else {
      _cards[url] = {
        ...(curCard || { url, title, state: 'error', serverStatus: 'no_text' }),
        ocrNotice: errMsg,
        updatedAt: Date.now()
      };
    }
  }
}

async function ensureOCRInstalled(url, seq) {
  let st = await getOCRStatus();
  if (st && st.installed) return true;

  _ocr = { seq, url, mode: 'downloading', background: false, percent: (st && st.percent) || 0, canceled: false };
  render();
  st = await startOCRInstall();
  while (_ocr && _ocr.seq === seq && _ocr.url === url && !_ocr.canceled) {
    if (st && st.installed) return true;
    if (st && st.state === 'error') {
      throw new Error(st.error || t('doccard.ocrInstallError'));
    }
    _ocr.mode = st && st.state === 'installing' ? 'installing' : 'downloading';
    _ocr.percent = (st && st.percent) || 0;
    render();
    await sleep(500);
    if (!_ocr || _ocr.seq !== seq || _ocr.canceled) return false;
    st = await getOCRStatus();
  }
  return false;
}

async function startOCR(pageRange) {
  // 允许在后台续扫期间触发新任务（支持同文档插队与跨文档抢占）；仅阻塞前台读取或前台优先段
  if (!_current || _reading || (_ocr && !_ocr.background)) return;
  const { url, title } = _current;
  const prevCard = _cards[url] ? { ..._cards[url] } : null;
  _expanded = true;
  _showMoreOcr[url] = false;

  // 若存在后台续扫流，先断开本地旧 SSE 监听（后端 submitDocumentOCR 会原子取消并等待旧任务退出）
  if (_ocr && _ocr.background && _ocr.abortCtrl) {
    _ocr.abortCtrl.abort();
  }

  const seq = ++_ocrSeq;
  const abortCtrl = new AbortController();
  _ocr = {
    seq,
    url,
    mode: 'ocr',
    background: false,
    jobId: '',
    phase: 'probing',
    currentPage: 0,
    donePages: 0,
    totalTargetPages: 0,
    totalRecognizedPages: 0,
    percent: 0,
    etaSec: 0,
    canceled: false,
    abortCtrl,
  };
  render();

  try {
    const installed = await ensureOCRInstalled(url, seq);
    if (!installed || !_ocr || _ocr.seq !== seq || _ocr.canceled) {
      if (_ocr && _ocr.seq === seq && prevCard && prevCard.state === 'error' && prevCard.serverStatus === 'no_text') {
        _cards[url] = { ...prevCard, ocrNotice: t('doccard.ocrCanceled'), updatedAt: Date.now() };
      }
      return;
    }

    _ocr = {
      seq,
      url,
      mode: 'ocr',
      background: false,
      jobId: '',
      phase: 'probing',
      currentPage: 0,
      donePages: 0,
      totalTargetPages: 0,
      totalRecognizedPages: 0,
      percent: 0,
      etaSec: 0,
      canceled: false,
      abortCtrl,
    };
    render();

    const job = await submitDocumentOCR(url, title, pageRange);
    if (!_ocr || _ocr.seq !== seq || _ocr.canceled) {
      if (job && job.jobId) await cancelDocumentOCR(job.jobId);
      return;
    }
    _ocr.jobId = job.jobId;
    render();

    await trackOCRJob(seq, url, title, prevCard, job.jobId, abortCtrl);
  } catch (e) {
    if (!_ocr || _ocr.seq !== seq) return; // 已被后续任务接管
    const curCard = _cards[url] || prevCard;
    if (e && e.name === 'AbortError') {
      if (curCard && curCard.state === 'ready') {
        _cards[url] = { ...curCard, ocrNotice: _ocr.background ? t('doccard.ocrPaused') : curCard.ocrNotice, updatedAt: Date.now() };
      } else if (curCard && curCard.state === 'error' && curCard.serverStatus === 'no_text') {
        _cards[url] = { ...curCard, ocrNotice: t('doccard.ocrCanceled'), updatedAt: Date.now() };
      }
    } else if (curCard && curCard.state === 'ready') {
      _cards[url] = { ...curCard, ocrNotice: (e && e.message) || t('doccard.errorGeneric') };
    } else {
      _cards[url] = {
        ...(curCard || { url, title, state: 'error', serverStatus: 'no_text' }),
        ocrNotice: (e && e.message) || t('doccard.errorGeneric'),
        updatedAt: Date.now()
      };
    }
  } finally {
    if (_ocr && _ocr.seq === seq) {
      _ocr = null;
      await saveCards();
      if (_current && _current.url === url) render();
    }
  }
}

// 面板重开或切回 PDF 标签页时，若后端该 URL 正在跑后台 OCR，则自动重连 SSE 进度流
async function resumeActiveOCRIfNeeded(url, title) {
  if (!url || _reading || (_ocr && _ocr.url === url) || _resumeInFlight === url) return;
  _resumeInFlight = url;
  try {
    const active = await getActiveDocumentOCR(url);
    if (!active || !active.jobId || !_current || _current.url !== url || _reading || _ocr) return;
    const prevCard = _cards[url] ? { ..._cards[url] } : null;
    if (active.result && active.result.documentId) {
      applyOcrResult(url, title, prevCard, active.result);
      await saveCards();
    }
    const seq = ++_ocrSeq;
    const abortCtrl = new AbortController();
    _ocr = {
      seq,
      url,
      mode: 'ocr',
      background: !!active.background || active.phase === 'continuing',
      jobId: active.jobId,
      phase: active.phase || 'ocr',
      currentPage: active.currentPage || 0,
      donePages: active.donePages || 0,
      totalTargetPages: active.totalTargetPages || 0,
      totalRecognizedPages: active.totalRecognizedPages || 0,
      percent: active.percent || 0,
      etaSec: active.etaSec || 0,
      canceled: false,
      abortCtrl,
    };
    render();
    try {
      await trackOCRJob(seq, url, title, _cards[url] || prevCard, active.jobId, abortCtrl);
    } catch (e) {
      if (_ocr && _ocr.seq === seq && !(e && e.name === 'AbortError')) {
        const curCard = _cards[url] || prevCard;
        if (curCard) _cards[url] = { ...curCard, ocrNotice: (e && e.message) || t('doccard.errorGeneric') };
      }
    } finally {
      if (_ocr && _ocr.seq === seq) {
        _ocr = null;
        await saveCards();
        if (_current && _current.url === url) render();
      }
    }
  } finally {
    if (_resumeInFlight === url) _resumeInFlight = '';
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
      const snap = await cancelDocumentOCR(active.jobId);
      if (snap && snap.result && snap.result.documentId) {
        applyOcrResult(active.url, (_current && _current.url === active.url && _current.title) || '', _cards[active.url], snap.result);
      }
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
  if (_current) {
    resumeActiveOCRIfNeeded(_current.url, _current.title);
  }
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
