// 剪贴板事件解析：从 paste 事件提取纯文本、HTML 与文件列表。
// files 遍历 DataTransferItemList 取 File（复制的截图与网页图片都走这条通道）；
// text/html 原样保留不解析，是否消费由 index 分类决定。
export function parseClipboardEvent(e) {
  const data = e.clipboardData;
  if (!data) return { text: '', html: '', files: [] };
  const files = [];
  for (const it of data.items || []) {
    if (it.kind === 'file') {
      const f = it.getAsFile();
      if (f) files.push(f);
    }
  }
  return {
    text: data.getData('text/plain') || '',
    html: data.getData('text/html') || '',
    files,
  };
}
