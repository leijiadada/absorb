// 剪贴板 HTML → Markdown 文本片段转换（白名单重建，非原地消毒）。
// DOMParser 解析后只按白名单重建成字符串，脚本/iframe/内联事件天然被丢弃；
// 产物经 execCommand insertText 以纯文本落框，不存在 HTML 注入路径。
// 本模块零依赖，便于单测直连。

// 结构级丢弃：这些元素连同子树整体不出现在产物里
const SKIP_TAGS = new Set([
  'script', 'style', 'iframe', 'object', 'embed', 'form', 'input',
  'button', 'select', 'textarea', 'svg', 'canvas', 'audio', 'video',
  'noscript', 'template', 'meta', 'link', 'title', 'head',
]);

const HEADING_TAGS = { H1: 1, H2: 2, H3: 3, H4: 4, H5: 5, H6: 6 };

// 块级容器：内部可能再含 p/ul/table 等块级子节点，需按子块展开而非当段落
const BLOCK_CONTAINERS = new Set([
  'section', 'article', 'main', 'header', 'footer', 'aside', 'nav',
  'figure', 'figcaption', 'details', 'summary', 'center', 'font', 'span',
]);

// 只放行安全协议；javascript:/vbscript: 等一律视为无效链接（只保留文字）
function safeUrl(raw, base) {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (/^(https?|mailto):/i.test(trimmed)) return trimmed;
  if (trimmed.startsWith('data:image/')) return trimmed;
  // 相对路径：仅当剪贴板 HTML 自带 <base> 能确定来源时才转绝对，
  // 无法确定来源时不擅自拼接成看似有效的链接（8.md §2.3）
  if (!base) return null;
  try {
    const u = new URL(trimmed, base);
    return (u.protocol === 'http:' || u.protocol === 'https:') ? u.href : null;
  } catch (_) {
    return null;
  }
}

// 行内节点序列化：strong/em/a/code/img/br 之外一律递归取文字。
// ctx 为粘贴管线钩子（imgRef 处消费）：collector 收集图引用，placeholder 覆盖默认产物
function inline(node, base, ctx) {
  if (node.nodeType === 3) return node.textContent.replace(/\s+/g, ' ');
  if (node.nodeType !== 1) return '';
  const tag = node.nodeName;
  if (SKIP_TAGS.has(tag.toLowerCase())) return '';
  if (tag === 'BR') return '\n';
  if (tag === 'STRONG' || tag === 'B') {
    const t = inlineChildren(node, base, ctx).trim();
    return t ? `**${t}**` : '';
  }
  if (tag === 'EM' || tag === 'I') {
    const t = inlineChildren(node, base, ctx).trim();
    return t ? `*${t}*` : '';
  }
  if (tag === 'CODE') {
    const t = node.textContent;
    return t ? `\`${t}\`` : '';
  }
  if (tag === 'A') {
    // 链接内含图片（网页文章的典型结构 <a href="原图"><img></a>）：图片本身已按
    // img 规则处理（哨兵落位或 Markdown 图），不再套 [内容](url) 包装——否则哨兵
    // 落位后正文残留 "[" "]（url)" 文本（e2e 实测）
    if (node.querySelector('img')) return inlineChildren(node, base, ctx);
    const t = inlineChildren(node, base, ctx).trim();
    const url = safeUrl(node.getAttribute('href'), base);
    if (!url) return t;
    return t ? `[${t}](${url})` : url;
  }
  if (tag === 'IMG') return imgRef(node, base, ctx);
  return inlineChildren(node, base, ctx);
}

function inlineChildren(node, base, ctx) {
  let s = '';
  for (const c of node.childNodes) s += inline(c, base, ctx);
  return s;
}

// 图片文字提及：无可用 URL 或图已作为附件发送时用，避免 base64 落框或 URL/附件双份
export function imageMention(alt) {
  return alt ? `[图片：${alt}]` : '[图片]';
}

// img 引用片段：src→data-src→data-original 依次取址；
// 相对路径无法定来源时降级为文字提及，不伪造链接。
// ctx.collector：每遇到一个 img（按文档顺序）先上报引用，供粘贴管线做图文配对；
// ctx.placeholder(info, idx)：返回非 null 字符串时替代默认产物（配对成功/直接解码的图位）。
function imgRef(node, base, ctx) {
  const raw = node.getAttribute('src')
    || node.getAttribute('data-src')
    || node.getAttribute('data-original')
    || '';
  const info = { url: raw, alt: (node.getAttribute('alt') || '').trim() };
  if (ctx) {
    if (ctx.collector) ctx.collector(info);
    if (ctx.placeholder) {
      const ph = ctx.placeholder(info, ctx.imgIdx++);
      if (ph != null) return ph;
    } else {
      ctx.imgIdx++;
    }
  }
  const url = safeUrl(raw, base);
  if (!url) return imageMention(info.alt);
  return `![${info.alt}](${url})`;
}

function isBlockChild(el) {
  const tag = el.nodeName.toLowerCase();
  return /^(p|div|h[1-6]|ul|ol|table|pre|blockquote|img|dl)$/.test(tag);
}

function paragraph(node, base, ctx) {
  const t = inline(node, base, ctx).trim();
  return t || null;
}

function emitBlock(node, out, base, ctx) {
  if (node.nodeType === 3) {
    const t = node.textContent.replace(/\s+/g, ' ').trim();
    if (t) out.push(t);
    return;
  }
  if (node.nodeType !== 1) return;
  const tag = node.nodeName.toLowerCase();
  if (SKIP_TAGS.has(tag)) return;

  if (HEADING_TAGS[node.nodeName]) {
    const t = inlineChildren(node, base, ctx).trim();
    if (t) out.push(`${'#'.repeat(HEADING_TAGS[node.nodeName])} ${t}`);
    return;
  }
  if (tag === 'p' || (tag === 'div' && ![...node.children].some(isBlockChild))) {
    out.push(paragraph(node, base, ctx));
    return;
  }
  if (tag === 'ul' || tag === 'ol') {
    emitList(node, out, 0, tag === 'ol', base, ctx);
    return;
  }
  if (tag === 'pre') {
    const codeEl = node.querySelector('code');
    let lang = '';
    const cls = (codeEl || node).getAttribute('class') || '';
    const m = cls.match(/(?:language|lang)-([\w-]+)/);
    if (m) lang = m[1];
    out.push('```' + lang + '\n' + node.textContent.replace(/\s+$/, '') + '\n```');
    return;
  }
  if (tag === 'blockquote') {
    const inner = [];
    for (const c of node.childNodes) emitBlock(c, inner, base, ctx);
    const body = inner.filter(Boolean).join('\n');
    if (body) out.push(body.split('\n').map((l) => `> ${l}`).join('\n'));
    return;
  }
  if (tag === 'table') {
    out.push(tableMd(node, base, ctx));
    return;
  }
  if (tag === 'img') {
    out.push(imgRef(node, base, ctx) || null);
    return;
  }
  // 其余容器（span/section/div 包块等）：内部是块级结构就逐块展开，否则当段落
  if ([...node.children].some(isBlockChild)) {
    for (const c of node.childNodes) emitBlock(c, out, base, ctx);
    return;
  }
  out.push(paragraph(node, base, ctx));
}

function emitList(list, out, depth, ordered, base, ctx) {
  let i = 1;
  for (const li of list.children) {
    if (li.nodeName.toLowerCase() !== 'li') continue;
    // li 的直属文字/行内内容作条目文本；嵌套 ul/ol 缩进递归
    const nested = [...li.children].filter((c) => ['UL', 'OL'].includes(c.nodeName));
    const cloneTexts = [];
    let head = '';
    for (const c of li.childNodes) {
      if (c.nodeType === 1 && ['UL', 'OL'].includes(c.nodeName)) continue;
      head += c.nodeType === 3 ? c.textContent : inline(c, base, ctx);
    }
    const prefix = ordered ? `${i}. ` : '- ';
    const indent = '  '.repeat(depth);
    head = head.replace(/\s+/g, ' ').trim();
    cloneTexts.push(indent + prefix + head);
    for (const sub of nested) emitList(sub, cloneTexts, depth + 1, sub.nodeName === 'OL', base, ctx);
    out.push(cloneTexts.join('\n'));
    i++;
  }
}

function tableMd(table, base, ctx) {
  const rows = [...table.querySelectorAll('tr')];
  if (rows.length === 0) return null;
  const cell = (td) => inline(td, base, ctx).replace(/\s+/g, ' ').trim().replace(/\|/g, '\\|') || ' ';
  const mkRow = (tr) => '|' + [...tr.children]
    .filter((c) => ['TD', 'TH'].includes(c.nodeName))
    .map(cell)
    .join('|') + '|';
  const first = rows[0];
  const nCols = [...first.children].filter((c) => ['TD', 'TH'].includes(c.nodeName)).length;
  if (nCols === 0) return null;
  const lines = [mkRow(first), '|' + Array(nCols).fill('---').join('|') + '|'];
  for (const tr of rows.slice(1)) lines.push(mkRow(tr));
  return lines.join('\n');
}

// 入口：html 解析失败或无有效内容时返回 null（调用方回退 text/plain）。
// baseUrl 来自剪贴板 HTML 自带的 <base> 标签；没有则相对 URL 不解析。
export function htmlToContent(html, opts = {}) {
  if (!html) return null;
  const doc = new DOMParser().parseFromString(html, 'text/html');
  let base = opts.baseUrl || null;
  const baseEl = doc.querySelector('base[href]');
  if (!base && baseEl) base = safeUrl(baseEl.getAttribute('href'), null);
  // 粘贴管线钩子：collector 按遍历顺序上报 img 引用，placeholder 按 imgIdx 覆盖图位产物
  const ctx = { collector: opts.imgCollector || null, placeholder: opts.imgPlaceholder || null, imgIdx: 0 };
  const out = [];
  for (const node of doc.body.childNodes) emitBlock(node, out, base, ctx);
  const text = out.filter((s) => s !== null && s !== '').join('\n').trim();
  return text || null;
}
