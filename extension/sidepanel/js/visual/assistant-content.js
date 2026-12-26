// 扩展专属：可视化解释块渲染与 Mermaid 图表渲染。
import { buildVisualContent } from './blocks.js';
import { renderVisualBlock } from './renderer.js';
import { attachFigToolbar } from '../figToolbar.js';
import { reportVisualErrors } from '../extension-api.js';
import { renderMarkdown } from '../render.js';
import { t } from '../i18n.js';

function elNode(tag, cls) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  return node;
}

export function renderAssistantContentWithVisual(content, sessionId, opts = {}) {
  const final = opts.final === true;
  const visualErrors = [];
  const mdToHtml = (text) => renderMarkdown(text, sessionId, opts);
  const nodes = buildVisualContent(
    content,
    final,
    { el: elNode, mdToHtml, text: t },
    (seg, toHtml, errors) => renderVisualBlock(seg, toHtml, errors),
    visualErrors
  );
  const frag = document.createDocumentFragment();
  for (const node of nodes) frag.appendChild(node);
  for (const fig of frag.querySelectorAll('.av-diagram')) {
    const svg = fig.querySelector('svg');
    if (svg) attachFigToolbar(fig, { kind: 'svg', svg });
  }
  if (final && visualErrors.length) {
    console.debug('[Absorb visual] 可视化解析告警:', visualErrors);
    reportVisualErrors(visualErrors);
  }
  return frag;
}

let _mermaidLoading = null;
let _mermaidSeq = 0;

function loadMermaid() {
  if (window.mermaid) return Promise.resolve();
  if (!_mermaidLoading) {
    _mermaidLoading = new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = 'vendor/mermaid.min.js';
      s.onload = () => {
        try {
          window.mermaid.initialize({
            startOnLoad: false, securityLevel: 'strict', theme: 'default',
            gantt: { useWidth: 1280 },
          });
          resolve();
        } catch (e) { reject(e); }
      };
      s.onerror = () => { _mermaidLoading = null; reject(new Error('mermaid 加载失败')); };
      document.head.appendChild(s);
    });
  }
  return _mermaidLoading;
}

function relaxMindmapParens(src) {
  return src.split('\n').map((line) => {
    const indent = line.match(/^\s*/)[0].length;
    const body = line.slice(indent);
    if (!body || '([{)]}'.includes(body[0]) || body.startsWith('root') || body.startsWith('::')) return line;
    if (!body.includes('(') && !body.includes(')')) return line;
    return line.slice(0, indent) + body.replace(/\(/g, '（').replace(/\)/g, '）');
  }).join('\n');
}

function relaxTimelineColons(src) {
  return src.split('\n').map((line) => {
    const sep = line.search(/\s: /);
    if (sep < 0) return line;
    return line.slice(0, sep).replace(/:/g, '：') + line.slice(sep);
  }).join('\n');
}

const MERMAID_RELAX = {
  mindmap: relaxMindmapParens,
  timeline: relaxTimelineColons,
};

async function renderMermaidSvg(id, src) {
  const render = typeof window.mermaid.renderAsync === 'function'
    ? window.mermaid.renderAsync : window.mermaid.render;
  const res = await render(id, src);
  const svg = typeof res === 'string' ? res
    : (res && typeof res.svg === 'string') ? res.svg
    : (res && res.innerHTML) ? res.innerHTML : null;
  if (!svg) throw new Error('render 返回不含 SVG');
  return svg;
}

async function renderMermaidBlock(pre) {
  const code = pre.querySelector('code');
  const src = code ? code.textContent : '';
  if (!src.trim()) return;
  const id = `mmd-${Date.now()}-${_mermaidSeq++}`;
  try {
    let svg;
    try {
      svg = await renderMermaidSvg(id, src);
    } catch {
      document.getElementById(id)?.remove();
      document.getElementById('d' + id)?.remove();
      const type = src.trim().split(/\s/)[0];
      const relax = MERMAID_RELAX[type];
      const relaxed = relax ? relax(src) : null;
      if (!relaxed || relaxed === src) throw new Error('不可兜底');
      svg = await renderMermaidSvg(id, relaxed);
    }
    pre.dataset.mermaidDone = '1';
    const fig = document.createElement('div');
    fig.className = 'mermaid-figure';
    fig.innerHTML = svg;
    attachFigToolbar(fig, { kind: 'svg', svg: fig.querySelector('svg') });
    pre.replaceWith(fig);
  } catch {
    document.getElementById(id)?.remove();
    document.getElementById('d' + id)?.remove();
    pre.dataset.mermaidDone = '1';
  }
}

export function decorateMermaidWithVisual(root) {
  if (!root) return;
  const blocks = [...root.querySelectorAll('.code-block')].filter((pre) => {
    if (pre.dataset.mermaidDone) return false;
    const lang = pre.querySelector('.code-lang');
    return lang && lang.textContent.trim().toLowerCase() === 'mermaid';
  });
  if (blocks.length === 0) return;
  loadMermaid().then(() => {
    for (const pre of blocks) renderMermaidBlock(pre);
  }).catch(() => {
    // 脚本加载失败保持代码块原样
  });
}
