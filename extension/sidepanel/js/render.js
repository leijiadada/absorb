// Absorb 阅读助手 - 渲染层
// 职责：DOM 引用、消息/引用条/历史列表渲染、滚动控制、提问按钮状态、toast 提示
import { state, currentSession, getStreaming, saveState, saveDraftSoon, composerAssets } from './state.js';


import { t } from './i18n.js';
import { getAppExtras } from './extras.js';



import { getHost, hasHost } from './host/index.js';

const ALL_CAPABILITIES = Object.freeze({ visual: true, knowledge: true, imageAttach: true, historySync: true });

function caps() {
  return hasHost() ? getHost().capabilities : ALL_CAPABILITIES;
}

function historyExtras() {
  if (!caps().historySync) return null;
  const extras = getAppExtras();
  return extras.history && typeof extras.history === 'object' ? extras.history : null;
}

// 初始化 Markdown 渲染（marked + DOMPurify 已通过 <script> 加载为全局变量）
marked.setOptions({ breaks: true, gfm: true });

// 代码块复制按钮图标（SVG，跟随 currentColor，由 .code-copy 颜色控制）
export const ICON_COPY = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 9h10a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H9a1 1 0 0 1-1-1V10a1 1 0 0 1 1-1Z"/><path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1"/></svg>';
export const ICON_CHECK = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>';
export const ICON_IMAGE = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="8.5" cy="8.5" r="1.5"/><path d="M21 15l-5-5L5 21"/></svg>';

// 语法高亮：覆写 code 渲染器，产出色词 <span class="hljs-…">（DOMPurify 默认保留 class 属性）
// lang 缺失/无匹配语言时退化为自动识别；识别失败按纯文本转义，保证永不引入未转义 HTML。
function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
  })[c]);
}
// 流式帧高亮开关：false 时代码只转义不上色（hljs 是全量重渲的最大开销，流式期间跳过），
// 由 renderMarkdown 设定并在解析后复位
let _highlightCode = true;

marked.use({
  renderer: {
    code({ text, lang }) {
      const language = (lang || '').toLowerCase();
      const cls = language ? `hljs language-${language}` : 'hljs';
      let html;
      if (!_highlightCode) {
        html = escapeHtml(text);
      } else {
        try {
          if (language && hljs.getLanguage(language)) {
            html = hljs.highlight(text, { language }).value;
          } else {
            html = hljs.highlightAuto(text).value;
          }
        } catch {
          html = escapeHtml(text);
        }
      }
      // 结构：<pre> > [工具条(语言标签 + 复制按钮)] + <code>
      // 工具条独占一行、按钮右上角；复制内容取 <code> 的文本（事件委托见 main.js）
      const langLabel = language || '';
      return `<pre class="code-block"><div class="code-toolbar">` +
        (langLabel ? `<span class="code-lang">${escapeHtml(langLabel)}</span>` : '') +
        `<button class="code-copy" type="button" tabindex="-1" title="${t('copy.copy')}" aria-label="${t('copy.copy')}">${ICON_COPY}</button>` +
        `</div><code class="${cls}">${html}</code></pre>`;
    }
  }
});

// 渲染 Markdown（供流式增量/历史重建共用同一套逻辑）
// opts.highlight=false 供流式帧使用：跳过 hljs 只转义，终帧与历史重建默认高亮
export function renderMarkdown(content, sessionId, opts = {}) {
  _highlightCode = opts.highlight !== false;
  try {
    const html = DOMPurify.sanitize(marked.parse(String(content || '')));
    const tmp = document.createElement('div');
    tmp.innerHTML = html;
    // 链接协议白名单 + 新窗口隔离（防 reverse tabnabbing 及危险协议跳转）
    tmp.querySelectorAll('a[href]').forEach((a) => {
      const raw = (a.getAttribute('href') || '').trim();
      if (raw.startsWith('#')) return;
      try {
        const parsed = new URL(raw, 'https://absorb.invalid');
        if (parsed.protocol === 'http:' || parsed.protocol === 'https:' || parsed.protocol === 'mailto:') {
          a.setAttribute('target', '_blank');
          a.setAttribute('rel', 'noopener noreferrer');
          return;
        }
      } catch { /* 非法 URL 下方剥除 */ }
      a.removeAttribute('href');
      a.removeAttribute('target');
      a.removeAttribute('rel');
    });
    // 剥除 Markdown 中的外链 <img>（防止 LLM 输出或提示词注入携带外链跟踪像素/数据外泄请求）
    tmp.querySelectorAll('img').forEach((img) => {
      const src = (img.getAttribute('src') || '').trim();
      if (/^(?:https?:|\/\/)/i.test(src)) {
        const alt = (img.getAttribute('alt') || '').trim();
        img.replaceWith(document.createTextNode(alt ? `[图片: ${alt}]` : ''));
      }
    });
    return tmp.innerHTML;
  } finally {
    _highlightCode = true;
  }
}

// 助手正文渲染：有 visual 扩展能力时切分 :::absorb-visual 块，否则回退普通 Markdown。
// opts.final=false（流式帧）时可视化块仅显示占位，终帧再完整解析渲染。
export function renderAssistantContent(content, sessionId, opts = {}) {
  const extras = getAppExtras();
  if (caps().visual && typeof extras.renderAssistantContent === 'function') {
    return extras.renderAssistantContent(content, sessionId, opts);
  }
  const frag = document.createDocumentFragment();
  const tmp = document.createElement('div');
  tmp.innerHTML = renderMarkdown(content, sessionId, opts);
  while (tmp.firstChild) frag.appendChild(tmp.firstChild);
  return frag;
}

export function decorateMermaid(root) {
  if (!root || !caps().visual) return;
  const extras = getAppExtras();
  if (typeof extras.decorateMermaid === 'function') extras.decorateMermaid(root);
}

// ---------- Mermaid Lightbox（全屏查看器：滚轮缩放 + 拖拽平移 + 适配重置） ----------
// 单例 DOM：点击 .mermaid-figure 弹出（main.js 事件委托调用 openLightbox），
// clone SVG 大图查看；关闭清空内容释放内存；ESC / 点空白 / ✕ 三种方式关闭。
let _lb = null;

function ensureLightbox() {
  if (_lb) return _lb;
  const el = document.createElement('div');
  el.className = 'mermaid-lightbox';
  el.setAttribute('role', 'dialog');
  el.setAttribute('aria-label', t('lightbox.close'));
  el.innerHTML =
    '<div class="lb-toolbar">' +
    `<button class="lb-btn" data-act="zoomout" type="button" title="${t('lightbox.zoomOut')}">−</button>` +
    `<button class="lb-btn" data-act="zoomin" type="button" title="${t('lightbox.zoomIn')}">＋</button>` +
    `<button class="lb-btn" data-act="reset" type="button" title="${t('lightbox.reset')}">1:1</button>` +
    `<button class="lb-btn" data-act="close" type="button" title="${t('lightbox.close')}">✕</button>` +
    '</div><div class="lb-stage"><div class="lb-holder"></div></div>';
  document.body.appendChild(el);
  const stage = el.querySelector('.lb-stage');
  const holder = el.querySelector('.lb-holder');
  const st = { el, stage, holder, scale: 1, tx: 0, ty: 0, drag: null };
  _lb = st;
  let stageMoved = false; // pointer 拖动标记：区分"拖拽"与"点击空白关闭"

  const apply = () => {
    holder.style.transform = `translate(${st.tx}px, ${st.ty}px) scale(${st.scale})`;
  };
  st.apply = apply; // 暴露给图片版查看器重置 transform（单例复用，残留会把位图顶出居中位）
  const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, v));

  // 以 stage 内 (px,py) 为中心缩放，保持指针下的内容点不动（origin=center 数学）：
  // 内容点 c=(d-t)/s，新 s2 下 t2=d-c*s2
  const zoomAt = (px, py, factor) => {
    const dx = px - stage.clientWidth / 2, dy = py - stage.clientHeight / 2;
    const s2 = clamp(st.scale * factor, 0.2, 8);
    st.tx = dx - (dx - st.tx) / st.scale * s2;
    st.ty = dy - (dy - st.ty) / st.scale * s2;
    st.scale = s2;
    apply();
  };
  st.zoomAt = zoomAt;

  // 重置：整图适配 stage（留边距），tx/ty 归零由 flex 居中完成
  st.fit = () => {
    const svg = holder.querySelector('svg');
    const vb = svg && svg.viewBox && svg.viewBox.baseVal;
    const vw = (vb && vb.width) || 800, vh = (vb && vb.height) || 600;
    if (svg) {
      svg.style.width = vw + 'px';
      svg.style.height = vh + 'px';
    }
    st.scale = Math.min(1, (stage.clientWidth - 24) / vw, (stage.clientHeight - 24) / vh);
    st.tx = 0; st.ty = 0;
    apply();
  };

  stage.addEventListener('wheel', (e) => {
    e.preventDefault();
    const rect = stage.getBoundingClientRect();
    zoomAt(e.clientX - rect.left, e.clientY - rect.top, e.deltaY < 0 ? 1.15 : 1 / 1.15);
  }, { passive: false });

  stage.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return;
    st.drag = { x: e.clientX, y: e.clientY, tx: st.tx, ty: st.ty };
    stageMoved = false;
    stage.classList.add('dragging');
    try { stage.setPointerCapture(e.pointerId); } catch { /* 旧内核忽略 */ }
  });
  stage.addEventListener('pointermove', (e) => {
    if (!st.drag) return;
    const ddx = e.clientX - st.drag.x, ddy = e.clientY - st.drag.y;
    if (Math.abs(ddx) + Math.abs(ddy) > 4) stageMoved = true;
    st.tx = st.drag.tx + ddx;
    st.ty = st.drag.ty + ddy;
    apply();
  });
  const endDrag = () => { st.drag = null; stage.classList.remove('dragging'); };
  stage.addEventListener('pointerup', endDrag);
  stage.addEventListener('pointercancel', endDrag);
  stage.addEventListener('click', () => { if (!stageMoved) closeLightbox(); stageMoved = false; });

  el.addEventListener('click', (e) => {
    const act = e.target.closest('.lb-btn')?.dataset.act;
    if (!act) return;
    if (act === 'zoomin') zoomAt(stage.clientWidth / 2, stage.clientHeight / 2, 1.3);
    else if (act === 'zoomout') zoomAt(stage.clientWidth / 2, stage.clientHeight / 2, 1 / 1.3);
    else if (act === 'reset') st.fit();
    else if (act === 'close') closeLightbox();
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && el.classList.contains('open')) closeLightbox();
  });
  return st;
}

// 打开查看器：clone 目标 SVG（去掉 mermaid 内联 max-width/width 限制，尺寸交给 fit）
export function openLightbox(svgEl) {
  const st = ensureLightbox();
  const clone = svgEl.cloneNode(true);
  clone.removeAttribute('style');
  clone.removeAttribute('width');
  clone.removeAttribute('height');
  st.holder.innerHTML = '';
  st.holder.appendChild(clone);
  st.el.classList.add('open');
  st.fit();
}

// 无原图缩略图的一次性点击提示：挂在容器 data-tip 上，2s 自动清除
const tipTimers = new WeakMap();
function showThumbTip(el, text) {
  el.dataset.tip = text;
  el.classList.add('tip-once');
  clearTimeout(tipTimers.get(el));
  tipTimers.set(el, setTimeout(() => {
    delete el.dataset.tip;
    el.classList.remove('tip-once');
  }, 2000));
}

// 位图查看器：复用 lightbox 单例容器。打开前必须重置 transform，防止上次 SVG 缩放/平移残留把位图顶出居中位。
export function openImageLightbox(dataUrl) {
  const st = ensureLightbox();
  st.scale = 1; st.tx = 0; st.ty = 0;
  st.apply();
  const img = document.createElement('img');
  img.className = 'lightbox-img';
  img.src = dataUrl;
  img.alt = '';
  st.holder.innerHTML = '';
  st.holder.appendChild(img);
  st.el.classList.add('open');
}

function closeLightbox() {
  if (!_lb) return;
  _lb.el.classList.remove('open');
  _lb.holder.innerHTML = '';
  _lb.drag = null;
}

// ---------- DOM ----------
export const $ = (id) => document.getElementById(id);
export const els = {
  messages: $('messages'),
  scrollBottomBtn: $('scrollBottomBtn'),
  dock: $('dock'),
  emptyTip: $('emptyTip'),
  questionInput: $('questionInput'),
  askBtn: $('askBtn'),
  newSession: $('newSession'),
  toggleHistory: $('toggleHistory'),
  historyDrawer: $('historyDrawer'),
  closeHistory: $('closeHistory'),
  historyList: $('historyList'),
  reconnectBar: $('reconnectBar'),
  reconnectMsg: $('reconnectMsg'),
  reconnectBtn: $('reconnectBtn'),
  desktopGuide: $('desktopGuide'),
  dgDownload: $('dgDownload'),
  dgRecheck: $('dgRecheck'),
  attachments: $('attachments'),
  imageBtn: $('imageBtn'),
  imageFile: $('imageFile')
};

// ---------- Rendering ----------
// 划词标签(cip)显示长度:超过 N 字截断并加省略号
export const CHIP_LEN = 5;
export function chipText(text) {
  const s = String(text || '');
  return s.length > CHIP_LEN ? s.slice(0, CHIP_LEN) + '…' : s;
}

// 构造一个划词标签节点（data-qid 关联 session.quotes 中的完整数据）
// readonly=true 用于气泡内只读展示：不渲染 × 删除钮（那里没有删除交互，显示会误导）
export function createChipEl(q, readonly = false) {
  const chip = document.createElement('span');
  chip.className = 'quote-chip';
  chip.setAttribute('contenteditable', 'false');
  chip.dataset.qid = String(q.id);
  const txt = document.createElement('span');
  txt.className = 'chip-text';
  txt.textContent = chipText(q.text);
  txt.title = q.text;
  if (readonly) {
    chip.append(txt);
  } else {
    const x = document.createElement('span');
    x.className = 'chip-x';
    x.textContent = '×';
    x.setAttribute('role', 'button');
    x.setAttribute('title', t('ui.removeChip'));
    chip.append(txt, x);
  }
  return chip;
}

// ---------- 输入框序列化与草稿 ----------
// 构造内联图片引用节点（contenteditable=false，序列化为 [[absorb-image:id]]）
export function createImageRefEl(id, alt, sourceUrl) {
  const ref = document.createElement('span');
  ref.className = 'composer-image-ref';
  ref.setAttribute('contenteditable', 'false');
  ref.dataset.imageId = String(id);
  if (sourceUrl) ref.dataset.sourceUrl = String(sourceUrl);
  ref.title = alt || t('ui.imageRefLabel');
  const label = document.createElement('span');
  label.className = 'ref-text';
  label.textContent = alt || t('ui.imageRefLabel');
  const x = document.createElement('span');
  x.className = 'ref-x';
  x.textContent = '×';
  x.setAttribute('role', 'button');
  x.setAttribute('aria-label', t('ui.imageRemove'));
  ref.append(label, x);
  return ref;
}

// 输入框内容序列化：文字原样，quote-chip 按出现顺序 → [[n]] 占位（refs 存 qid 顺序表），
// composer-image-ref → [[absorb-image:id]] 占位（imageRefs 存资产 ID 顺序表）。
// 提交（conversation.extractComposer）与草稿持久化共用，保证两处语义一致
export function serializeComposer() {
  const el = els.questionInput;
  const refs = [];
  const imageRefs = [];
  let text = '';
  const walk = (nodes) => {
    for (const node of nodes) {
      if (node.nodeType === Node.TEXT_NODE) {
        text += node.textContent;
      } else if (node.nodeType === Node.ELEMENT_NODE) {
        if (node.classList && node.classList.contains('quote-chip')) {
          refs.push(node.dataset.qid);
          text += `[[${refs.length}]]`;
        } else if (node.classList && node.classList.contains('composer-image-ref')) {
          // 图片引用整块产出标记，内部 label 文字不进序列化文本
          imageRefs.push(node.dataset.imageId);
          text += `[[absorb-image:${node.dataset.imageId}]]`;
        } else {
          walk(node.childNodes);
        }
      }
    }
  };
  walk(el.childNodes);
  return { text, refs, imageRefs };
}

// 输入框变化后同步草稿（防抖落 storage）
export function syncDraft() {
  saveDraftSoon(JSON.stringify(serializeComposer()));
}

// 草稿回填：[[n]] 还原划词 chip；[[absorb-image:id]] 因原图仅存内存，降级为提示文本防裸标记进 LLM
export function restoreDraft(raw) {
  const el = els.questionInput;
  const quotes = currentSession()?.quotes || [];
  const byId = new Map(quotes.map((q) => [String(q.id), q]));
  el.textContent = '';
  for (const tok of String(raw.text).split(/(\[\[\d+\]\]|\[\[absorb-image:[^\]]+\]\])/)) {
    if (!tok) continue;
    let m = tok.match(/^\[\[(\d+)\]\]$/);
    if (m) {
      const qid = raw.refs[Number(m[1]) - 1];
      const q = qid != null && byId.get(String(qid));
      if (q) el.appendChild(createChipEl(q));
    } else if (tok.startsWith('[[absorb-image:')) {
      el.appendChild(document.createTextNode(t('ui.imageRefLost')));
    } else {
      el.appendChild(document.createTextNode(tok));
    }
  }
  updatePlaceholder();
  updateAskBtn();
  syncDraft();
}

// 在可编辑光标位置（或末尾）插入新标签，将光标固定到标签右侧以便继续打字
export function appendNewQuoteChip(q) {
  const chip = createChipEl(q);
  const sel = window.getSelection();
  const inputEl = els.questionInput;
  inputEl.focus(); // 确保焦点在输入框，否则 addRange 到未聚焦文档时光标不会落地

  // 判定插入位置：光标未聚焦/不在输入框内/在末尾 → 追加到内容末尾；否则插入光标处
  const atEnd = !sel || !sel.rangeCount || !inputEl.contains(sel.anchorNode) || isCaretAtEnd(inputEl);
  if (atEnd) {
    inputEl.appendChild(chip);
  } else {
    const range = sel.getRangeAt(0);
    range.deleteContents();
    range.insertNode(chip);
  }

  // 统一把光标放到 chip 正右侧
  const caret = document.createRange();
  caret.setStartAfter(chip);
  caret.collapse(true);
  const s = window.getSelection();
  s.removeAllRanges();
  s.addRange(caret);
  updatePlaceholder();
  updateAskBtn();
  syncDraft();
}

// 判断光标是否位于 input 末尾（或无选区）：是则视为追加场景
function isCaretAtEnd(el) {
  const sel = window.getSelection();
  if (!sel || !sel.rangeCount) return true;
  const range = sel.getRangeAt(0);
  if (!el.contains(range.commonAncestorContainer)) return true;
  const endRange = document.createRange();
  endRange.selectNodeContents(el);
  endRange.collapse(false); // 折叠到内容末尾
  // range 的 END 已到达输入框内容末尾 → 光标在末尾
  return range.compareBoundaryPoints(Range.END_TO_END, endRange) >= 0;
}

// 把光标移到 input 末尾（用于追加/清空之后聚焦继续输入）
export function placeCaretAtEnd(el) {
  const sel = window.getSelection();
  const range = document.createRange();
  range.selectNodeContents(el);
  range.collapse(false);
  sel.removeAllRanges();
  sel.addRange(range);
  el.focus();
}

// 全量重建输入框标签（切换会话/初始化时用，会清空已输入文本）
export function renderComposerChips() {
  const s = currentSession();
  const quotes = s?.quotes || [];
  const el = els.questionInput;
  el.textContent = '';
  for (const q of quotes) el.appendChild(createChipEl(q));
  updatePlaceholder();
  updateAskBtn();
  syncDraft(); // 重建态（含清空）同步进草稿，提交/新建等清空场景无需再手动清
}

// 根据输入框是否有内容（文本或标签）切换占位符与按钮可用态
export function updatePlaceholder() {
  const el = els.questionInput;
  const hasContent = el.textContent.trim().length > 0 || el.querySelector('.quote-chip');
  el.classList.toggle('has-content', hasContent);
}

function sourceLabel(url) {
  try {
    const u = new URL(url);
    return u.hostname;
  } catch {
    return url ? t('ui.webSource') : '';
  }
}

export function renderMessages() {
  const s = currentSession();
  const list = s?.messages || [];
  if (list.length === 0) {
    els.emptyTip.style.display = '';
    [...els.messages.querySelectorAll('.msg')].forEach((n) => n.remove());
    return;
  }
  els.emptyTip.style.display = 'none';
  // 简单全量重渲染
  [...els.messages.querySelectorAll('.msg')].forEach((n) => n.remove());
  for (let i = 0; i < list.length; i++) {
    const m = list[i];
    const node = buildMsgNode(m.role, m.content, false, m.context, m.reasoning, m.stopped, m.images, m.steps, m.processDurationMs);
    // 历史重建时为已完成回答（有 requestId 且未停止）挂知识保存入口
    if (m.role === 'assistant' && m.requestId && !m.stopped && i > 0 && list[i - 1].role === 'user' && caps().knowledge) {
      const extras = getAppExtras();
      if (typeof extras.attachKnowledgeToAssistant === 'function') {
        extras.attachKnowledgeToAssistant(node, s, list[i - 1], m, null);
      }
    }
    els.messages.appendChild(node);
  }
  scrollToBottom();
}

export function formatProcessSec(ms) {
  if (!ms || ms <= 0) return '';
  const sec = ms / 1000;
  return sec < 10 ? sec.toFixed(1) : String(Math.round(sec));
}

export function formatProcessSummary(steps, durationMs) {
  const toolCount = (steps || []).filter((st) => st.type === 'tool').length;
  const sec = formatProcessSec(durationMs);
  if (toolCount > 0) {
    return sec
      ? t('process.stepsDone', { count: toolCount, sec })
      : t('process.stepsDoneNoSec', { count: toolCount });
  }
  return sec ? t('process.thinkingDoneSec', { sec }) : t('process.thinkingDone');
}

export function createProcessStepEl(step) {
  const row = document.createElement('div');
  if (step.type === 'tool') {
    row.className = 'process-step step-tool status-' + (step.status || 'ok');
    const icon = document.createElement('span');
    icon.className = 'step-icon';
    icon.setAttribute('aria-hidden', 'true');
    icon.textContent = step.status === 'running'
      ? ''
      : (step.status === 'error' ? '!' : (step.status === 'interrupted' ? '×' : '✓'));
    const label = document.createElement('span');
    label.className = 'step-label';
    label.textContent = step.label || '';
    const dur = document.createElement('span');
    dur.className = 'step-dur';
    if (step.status !== 'running' && step.durationMs > 0) {
      dur.textContent = formatProcessSec(step.durationMs) + 's';
    } else if (step.status === 'interrupted') {
      dur.textContent = t('process.stepInterrupted');
    }
    row.appendChild(icon);
    row.appendChild(label);
    row.appendChild(dur);
    return { row, icon, label, dur };
  }
  row.className = 'process-step step-reasoning';
  const head = document.createElement('div');
  head.className = 'step-reasoning-head';
  const dot = document.createElement('span');
  dot.className = 'step-dot';
  dot.setAttribute('aria-hidden', 'true');
  const title = document.createElement('span');
  title.textContent = t('process.stepThinking');
  head.appendChild(dot);
  head.appendChild(title);
  const body = document.createElement('div');
  body.className = 'reasoning-body';
  body.textContent = step.text || '';
  row.appendChild(head);
  row.appendChild(body);
  return { row, body };
}

// 渲染历史持久化消息的过程折叠块：兼容新 steps[] 时间线与旧 reasoning 字符串
export function buildProcessDetails(steps, processDurationMs, legacyReasoning) {
  const list = Array.isArray(steps) && steps.length > 0 ? steps : null;
  if (!list && !legacyReasoning) return null;
  const details = document.createElement('details');
  details.className = 'reasoning';
  details.open = false;
  const summary = document.createElement('summary');
  const summaryText = document.createElement('span');
  summaryText.className = 'reasoning-summary-text';
  summary.appendChild(summaryText);
  details.appendChild(summary);

  if (!list) {
    summaryText.textContent = t('process.thinkingDone');
    const body = document.createElement('div');
    body.className = 'reasoning-body';
    body.textContent = legacyReasoning;
    details.appendChild(body);
    return details;
  }

  summaryText.textContent = formatProcessSummary(list, processDurationMs);
  const hasTimeline = list.some((st) => st.type === 'tool') || list.length > 1;
  if (!hasTimeline) {
    const body = document.createElement('div');
    body.className = 'reasoning-body';
    body.textContent = list[0].text || '';
    details.appendChild(body);
    return details;
  }

  details.classList.add('has-timeline');
  const timeline = document.createElement('div');
  timeline.className = 'process-timeline';
  for (const step of list) {
    timeline.appendChild(createProcessStepEl(step).row);
  }
  details.appendChild(timeline);
  return details;
}

// 助手消息原始 Markdown 正文映射（供左下角一键复制，避免把全文塞入 DOM 属性或混入思考/关联卡）
const _msgCopyTexts = new WeakMap();

export function getMsgCopyText(msgNode) {
  if (!msgNode) return '';
  return _msgCopyTexts.get(msgNode) || '';
}

// 在助手消息正文下方挂载轻量操作栏（复制全文）；插在 .bubble 之后、.assoc-card 之前
export function attachMsgActions(msgNode, rawContent) {
  const text = String(rawContent || '').trim();
  if (!msgNode || !text) return;
  _msgCopyTexts.set(msgNode, text);
  if (msgNode.querySelector('.msg-actions')) return;
  const bar = document.createElement('div');
  bar.className = 'msg-actions';
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'msg-copy';
  btn.title = t('copy.copyMsg');
  btn.setAttribute('aria-label', t('copy.copyMsg'));
  btn.innerHTML = ICON_COPY;
  bar.appendChild(btn);
  const bubble = msgNode.querySelector('.bubble');
  if (bubble && bubble.nextSibling) {
    msgNode.insertBefore(bar, bubble.nextSibling);
  } else {
    msgNode.appendChild(bar);
  }
}

export function buildMsgNode(role, content, streaming = false, context = null, reasoning = null, stopped = false, images = null, steps = null, processDurationMs = 0) {
  const wrap = document.createElement('div');
  wrap.className = `msg ${role}${streaming ? ' streaming' : ''}`;

  const roleEl = document.createElement('div');
  roleEl.className = 'role';
  roleEl.textContent = role === 'user' ? t('ui.me') : 'Absorb';

  const bubble = document.createElement('div');
  bubble.className = 'bubble';
  bubble.innerHTML = '';
  // 用户消息是纯文本：不走 markdown（避免 #、*、` 被误解释为格式，也无 p 默认边距虚高），
  // textContent 赋值天然转义 < >，换行由 .msg.user .bubble 的 pre-wrap 保留
  if (role === 'user') {
    // 原图 full 仅存内存供当轮放大，重开面板后仅保留 192px 缩略；正文含内联标记时在原位还原，不重复渲染缩略行
    const thumbs = (images || []).filter((im) => im && im.thumb);
    const hasImageMarkers = /\[\[absorb-image:[^\]]+\]\]/.test(String(content));
    if (thumbs.length && !hasImageMarkers) {
      const row = document.createElement('div');
      row.className = 'msg-thumbs';
      for (const im of thumbs) {
        const img = document.createElement('img');
        img.className = 'msg-thumb';
        img.src = im.thumb;
        img.alt = '';
        if (im.full) {
          img.addEventListener('click', () => openImageLightbox(im.full));
          // img 为替换元素无法容纳子节点，外包容器作为图工具栏锚点
          const holder = document.createElement('span');
          holder.className = 'fig-wrap';
          holder.appendChild(img);
          if (caps().imageAttach) {
            const extras = getAppExtras();
            if (typeof extras.attachFigToolbar === 'function') {
              extras.attachFigToolbar(holder, { kind: 'bitmap', dataUrl: im.full });
            }
          }
          row.appendChild(holder);
        } else {
          img.classList.add('no-full');
          img.title = t('lightbox.originalNotKept');
          // 提示挂容器而非 img：替换元素不渲染 ::after 伪元素
          img.addEventListener('click', () => showThumbTip(row, t('lightbox.originalNotKept')));
          row.appendChild(img);
        }
      }
      bubble.appendChild(row);
    } else if (images && images.length) {
      const imgTag = document.createElement('span');
      imgTag.className = 'image-tag';
      imgTag.title = images.length > 1 ? `图片 ×${images.length}` : '图片';
      imgTag.innerHTML = ICON_IMAGE;
      bubble.appendChild(imgTag);
    }
    // 将正文中的 [[n]] 与 [[absorb-image:id]] 占位符在原位还原为只读 chip / 行内缩略
    const quotes = (context && Array.isArray(context.quotes)) ? context.quotes : [];
    const imgByid = new Map((images || []).map((im) => [String(im.id), im]));
    const re = /(\[\[(\d+)\]\])|(\[\[absorb-image:([^\]]+)\]\])/g;
    let last = 0, m;
    while ((m = re.exec(content)) !== null) {
      if (m.index > last) bubble.appendChild(document.createTextNode(content.slice(last, m.index)));
      if (m[1]) {
        const q = quotes[Number(m[2]) - 1];
        if (q) {
          bubble.appendChild(createChipEl(q, true));
        } else {
          bubble.appendChild(document.createTextNode(m[0])); // 快照缺失兜底：原样显示占位符
        }
      } else {
        const im = imgByid.get(String(m[4]));
        if (im && im.thumb) {
          const img = document.createElement('img');
          img.className = 'msg-thumb msg-thumb-inline';
          img.src = im.thumb;
          img.alt = im.alt || '';
          if (im.full) {
            img.addEventListener('click', () => openImageLightbox(im.full));
          } else {
            img.classList.add('no-full');
            img.title = im.alt || t('lightbox.originalNotKept');
            img.addEventListener('click', () => showThumbTip(bubble, t('lightbox.originalNotKept')));
          }
          bubble.appendChild(img);
        } else {
          // 快照缺失时降级为纯文本占位，避免裸标记留存
          bubble.appendChild(document.createTextNode('[图片]'));
        }
      }
      last = m.index + m[0].length;
    }
    if (last < content.length) bubble.appendChild(document.createTextNode(content.slice(last)));
  } else {
    // 助手正文：切分可视化块渲染（历史重建即终帧；流式态由 conversation.js 传 final:false）
    bubble.appendChild(renderAssistantContent(content, currentSession()?.sessionId, { final: !streaming }));
  }
  if (streaming) {
    const caret = document.createElement('span');
    caret.className = 'stream-caret';
    bubble.appendChild(caret);
  } else {
    // 最终渲染（历史重建/停止重建）才渲染 mermaid 图；流式期间保持代码块
    decorateMermaid(bubble);
  }

  wrap.appendChild(roleEl);
  // 思考与查阅过程折叠块:仅历史重建时渲染(流式时由 conversation.js 动态构造,避免重复)
  // 默认折叠;优先渲染新 steps[] 时间线,老数据无 steps 时无缝兼容旧 reasoning 字段
  if (role === 'assistant' && !streaming) {
    const procEl = buildProcessDetails(steps, processDurationMs, reasoning);
    if (procEl) wrap.appendChild(procEl);
  }
  // 主动停止后保留的半截回答尾部追加"已停止"标记(非气泡正文,灰色小字独立行)
  if (role === 'assistant' && !streaming && stopped) {
    const mark = document.createElement('span');
    mark.className = 'stop-mark';
    mark.textContent = t('buttons.stopped');
    bubble.appendChild(mark);
  }
  wrap.appendChild(bubble);
  if (role === 'assistant' && !streaming && String(content || '').trim()) {
    attachMsgActions(wrap, content);
  }
  return wrap;
}

export function scrollToBottom() {
  els.messages.scrollTop = els.messages.scrollHeight;
  updateScrollBottomBtn();
}

// 是否粘在底部附近（用于智能跟随：用户滚上看历史时不强制拉回）
const SNAP_THRESHOLD = 80;
export function isNearBottom() {
  const el = els.messages;
  return el.scrollHeight - el.scrollTop - el.clientHeight < SNAP_THRESHOLD;
}

// 远离底部时展示居中悬浮「回到底部」圆钮（容错无该按钮的宿主，如 WPS）
export function updateScrollBottomBtn() {
  const btn = els.scrollBottomBtn;
  if (!btn || !els.messages) return;
  const dist = els.messages.scrollHeight - els.messages.scrollTop - els.messages.clientHeight;
  btn.hidden = dist < 120;
}

// 提问按钮双态:空闲=向上箭头 SVG(同形于参考设计,粗描边+currentColor 随状态适配);流式中=停止方块(红,可点触发 abort)
// 实心红避免蓝→描边闪烁突变;停止后 catch 分支统一清理,此处只管按钮外观。
// 图标内嵌于 innerHTML,故文案只能走 title/aria-label（data-i18n 的 textContent 替换会清掉图标）
const ASK_ICON = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m5 12 7-7 7 7"/><path d="M12 19V5"/></svg>';
const STOP_ICON = '<svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="6.5" y="6.5" width="11" height="11" rx="2"/></svg>';

export function updateAskBtn() {
  if (getStreaming()) {
    els.askBtn.innerHTML = STOP_ICON;
    els.askBtn.title = t('buttons.stop');
    els.askBtn.setAttribute('aria-label', t('buttons.stop'));
    els.askBtn.classList.add('danger');
    els.askBtn.disabled = false;
    return;
  }
  els.askBtn.innerHTML = ASK_ICON;
  els.askBtn.title = t('buttons.ask');
  els.askBtn.setAttribute('aria-label', t('buttons.ask'));
  els.askBtn.classList.remove('danger');
  // contenteditable 有文本、有划词标签、或附了图片，即视为可提问
  const el = els.questionInput;
  const hasText = (el.textContent && el.textContent.trim().length > 0) || !!el.querySelector('.quote-chip');
  els.askBtn.disabled = !(hasText || composerAssets.length > 0);
}

// ---------- History 渲染 ----------
export function renderHistoryList() {
  els.historyList.innerHTML = '';
  // 本地会话 ∪ 远端索引 stub（sessionId 去重，本地优先），按更新时间归并排序
  const history = historyExtras();
  const remoteStubs = history && typeof history.remoteOnlyStubs === 'function' ? history.remoteOnlyStubs() : [];
  const merged = [...state.sessions, ...remoteStubs.map((r) => ({ ...r, remote: true }))]
    .sort((a, b) => (b.updatedAt || 0) - (a.updatedAt || 0));
  if (merged.length === 0) {
    const li = document.createElement('li');
    li.className = 'history-empty';
    li.textContent = t('empty.historyEmpty');
    els.historyList.appendChild(li);
    return;
  }
  for (const s of merged) {
    const li = document.createElement('li');
    if (s.id === state.currentSessionId) li.classList.add('active');

    const title = document.createElement('div');
    title.className = 'h-title';
    title.textContent = s.remote ? (s.title || t('empty.sessionEmpty')) : historyTitle(s);

    const meta = document.createElement('div');
    meta.className = 'h-meta';
    meta.textContent = `${s.remote ? s.msgCount : s.messages.length} 条消息 · ${formatTime(s.updatedAt || s.createdAt)}`;

    li.appendChild(title);
    li.appendChild(meta);
    li.addEventListener('click', async () => {
      if (getStreaming()) return;
      if (s.remote) {
        // 远端懒加载：详情拉取注入本地缓存后按本地会话打开；失败 toast 保持列表态
        li.classList.add('loading');
        const history = historyExtras();
        const loaded = history && typeof history.loadRemoteSession === 'function'
          ? await history.loadRemoteSession(s.sessionId)
          : null;
        li.classList.remove('loading');
        if (getStreaming()) return; // 异步拉取期间若已开始新流式问答，不得冲毁流式 DOM
        if (!loaded) {
          showToast({ text: t('ui.remoteLoadFailed'), variant: 'warn' });
          return;
        }
        state.currentSessionId = loaded.id;
      } else {
        state.currentSessionId = s.id;
      }
      // 切换即落盘：面板重开时 loadState 依据此指针恢复"上次会话"，不落盘会恢复到更早的会话
      saveState();
      renderComposerChips();
      renderMessages();
      renderHistoryList();
    });
    els.historyList.appendChild(li);
  }
}

function historyTitle(s) {
  // 历史列表展示用：剥掉 [[n]] 引用占位符，只显示提问描述
  // （消息 content 本身仍保留占位符供后端关联与气泡还原，此处仅影响标题展示）
  const firstUser = s.messages.find((m) => m.role === 'user');
  if (firstUser) {
    const plain = firstUser.content.replace(/\[\[\d+\]\]/g, '').trim();
    if (plain) return plain.slice(0, 24);
  }
  // 首条消息只有引用 chip 没文字（纯划词提问）时，回退到第一条划词文本
  if (Array.isArray(s.quotes) && s.quotes.length) return s.quotes[0].text.slice(0, 24);
  return t('empty.sessionEmpty');
}

function formatTime(ts) {
  const d = new Date(ts);
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// ---------- Toast ----------
let toastTimer = null;
export function showToast({ text, variant = 'info', persist = false, actions = [] }) {
  const el = $('toast');
  el.className = 'toast' + (variant === 'warn' ? ' variant-warn' : '');
  el.innerHTML = '';
  el.appendChild(document.createTextNode(text));
  if (actions.length) {
    const actionsEl = document.createElement('div');
    actionsEl.className = 'toast-actions';
    for (const a of actions) {
      const btn = document.createElement('button');
      btn.className = 'toast-btn' + (a.primary ? ' primary' : '');
      btn.textContent = a.label;
      btn.addEventListener('click', a.onClick);
      actionsEl.appendChild(btn);
    }
    el.appendChild(actionsEl);
  }
  el.hidden = false;
  if (toastTimer) { clearTimeout(toastTimer); toastTimer = null; }
  if (!persist) {
    toastTimer = setTimeout(hideToast, 4000);
  }
}

export function hideToast() {
  const el = $('toast');
  if (el) el.hidden = true;
  if (toastTimer) { clearTimeout(toastTimer); toastTimer = null; }
}
