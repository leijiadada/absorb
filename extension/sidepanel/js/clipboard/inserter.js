// 纯文本插入：execCommand 强制按纯文本落进 contenteditable。
// 剪贴板里的 URL 常带富文本格式（text/html 是 <a href>标题</a>），默认粘贴会
// 插入链接元素——显示标题文字、URL 藏在 href 里，序列化后丢失导致 agent 拿不到链接。
export function insertPlainText(text) {
  document.execCommand('insertText', false, text);
}

// 节点序列插入光标处（F5）：文字与内联图片引用混排时无法用 insertText，
// 以 Range 一次性插入 DocumentFragment——逐个 insertNode 会每次落在 range 起点
// 导致节点逆序；插入后光标定位到最后一个节点之后，便于继续输入。
// 光标不在输入框内（粘贴由全局入口触发）时退化为末尾追加。
export function insertNodesAtCaret(nodes, inputEl) {
  if (!nodes.length) return;
  inputEl.focus();
  const sel = window.getSelection();
  let range;
  if (sel && sel.rangeCount > 0 && inputEl.contains(sel.anchorNode)) {
    range = sel.getRangeAt(0);
  } else {
    range = document.createRange();
    range.selectNodeContents(inputEl);
    range.collapse(false);
  }
  range.deleteContents();
  const frag = document.createDocumentFragment();
  for (const n of nodes) frag.appendChild(n);
  range.insertNode(frag);
  const after = document.createRange();
  after.setStartAfter(nodes[nodes.length - 1]);
  after.collapse(true);
  sel.removeAllRanges();
  sel.addRange(after);
}
