// Absorb 阅读助手 - 个人知识关联卡片
// 职责：回答下方低干扰关联卡片展示与比较式提问预填。
// 用户内容一律通过 textContent/value 注入，避免 XSS。

import { t } from './i18n.js';

const ICON_BOOK_SM = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 5c-1.9-1.4-4.3-2-8-2v15c3.7 0 6.1.6 8 2 1.9-1.4 4.3-2 8-2V3c-3.7 0-6.1.6-8 2z"/><path d="M12 5v15"/></svg>';

// 在回答消息节点下方渲染低干扰关联卡片（后端有命中时调用）
export function attachAssociations(msgNode, payload) {
  const cands = (payload && payload.candidates) || [];
  if (!cands.length) return;
  const card = document.createElement('div');
  card.className = 'assoc-card';
  const head = document.createElement('button');
  head.type = 'button';
  head.className = 'assoc-head';
  // 图标/箭头为静态常量，文案走 i18n，均可安全 innerHTML
  head.innerHTML = ICON_BOOK_SM + '<span class="assoc-head-label">'
    + t('knowledge.assocTitle', { n: cands.length }) + '</span><span class="assoc-caret">▾</span>';
  const body = document.createElement('div');
  body.className = 'assoc-body';
  for (const c of cands) {
    body.appendChild(buildAssocItem(c));
  }
  head.addEventListener('click', () => {
    const open = card.classList.toggle('open');
    head.querySelector('.assoc-caret').textContent = open ? '▴' : '▾';
  });
  card.appendChild(head);
  card.appendChild(body);
  msgNode.appendChild(card);
}

// buildAssocItem 单条候选：标题 + 观点归属行 + 来源证据 + 比较入口。
function buildAssocItem(c) {
  const item = document.createElement('div');
  item.className = 'assoc-item';
  const title = document.createElement('p');
  title.className = 'assoc-item-title';
  title.textContent = c.title || '';
  item.appendChild(title);
  // 观点归属：userUnderstanding 有值才说「你认为」，否则是「此前记录」
  const own = document.createElement('p');
  own.className = 'assoc-item-own';
  own.textContent = c.userUnderstanding
    ? t('knowledge.assocYouThink') + c.userUnderstanding
    : t('knowledge.assocYouSaved') + (c.aiSummary || '');
  item.appendChild(own);
  // 来源证据：quote 摘录优先，来源标题作链接文案；无证据不渲染该行
  const src = c.topSource;
  if (src && (src.quoteText || src.sourceTitle)) {
    const line = document.createElement('p');
    line.className = 'assoc-item-src';
    if (src.quoteText) {
      line.textContent = '“' + clipText(src.quoteText, 60) + '”';
    }
    if (src.sourceUrl) {
      const a = document.createElement('a');
      a.href = src.sourceUrl;
      a.target = '_blank';
      a.rel = 'noopener noreferrer';
      a.textContent = src.sourceTitle || t('knowledge.sourceOpen');
      line.appendChild(a);
    } else if (src.sourceTitle) {
      const span = document.createElement('span');
      span.textContent = src.sourceTitle;
      line.appendChild(span);
    }
    item.appendChild(line);
  }
  const actions = document.createElement('div');
  actions.className = 'assoc-item-actions';
  const cmp = document.createElement('button');
  cmp.type = 'button';
  cmp.className = 'assoc-compare';
  cmp.textContent = t('knowledge.assocCompare');
  cmp.addEventListener('click', () => prefillCompare(c.title || '', c.itemId || ''));
  actions.appendChild(cmp);
  item.appendChild(actions);
  return item;
}

// clipText 展示文本 rune 安全截断。
function clipText(s, n) {
  const r = Array.from(String(s || ''));
  return r.length > n ? r.slice(0, n).join('') + '…' : r.join('');
}

// 把比较式提问预填进输入框并聚焦末尾，同时挂上 compareItemId 供后端精准加载并去重关联卡片
function prefillCompare(title, itemId = '') {
  const el = document.getElementById('questionInput');
  if (!el) return;
  if (itemId) el.dataset.compareItemId = String(itemId);
  else delete el.dataset.compareItemId;
  el.textContent = t('knowledge.assocComparePrompt', { title });
  el.dispatchEvent(new Event('input', { bubbles: true }));
  el.focus();
  const sel = window.getSelection();
  const range = document.createRange();
  range.selectNodeContents(el);
  range.collapse(false);
  sel.removeAllRanges();
  sel.addRange(range);
}
