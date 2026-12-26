import { parseClipboardEvent } from './parser.js';
import { resolveImageFiles, matchPasteImages, planImagePlacement } from './image-resolver.js';
import { htmlToContent } from './html-to-content.js';
import { insertPlainText, insertNodesAtCaret } from './inserter.js';
import { els, createImageRefEl, showToast, updateAskBtn } from '../render.js';
import { t } from '../i18n.js';
import { hasVisionModel } from '../state.js';
import { addPastedImages, genAssetId } from '../image.js';

// 图位哨兵：第二遍转换时替换图位的私有区字符 token（编码 plan 下标），随后按其
// 拆分文本、原位替换为内联引用节点（私有区字符不会出现在正常剪贴板内容里）
const SENT_SPLIT = /(\uE000\d+\uE001)/;

// 统一粘贴入口：面板内所有 paste 行为只经这一个 document capture 监听。
// 优先级（8.md §2.2）：图片文件参与图文配对 > text/html（白名单转 Markdown）> text/plain。
let _clipboardBound = false;

export function initClipboard() {
  if (_clipboardBound) return;
  _clipboardBound = true;
  document.addEventListener('paste', (e) => {
    const data = parseClipboardEvent(e);
    const files = resolveImageFiles(data.files);
    // 第一遍收集 HTML 图引用：网页选区复制（无 File、图片是 URL 引用）也要走图文管线
    let imgRefs = [];
    if (data.html) {
      htmlToContent(data.html, { imgCollector: (info) => imgRefs.push(info) });
    }
    const match = matchPasteImages(imgRefs, files);
    // 未配对的 http(s) 引用可远程下载落位；data: 位直接解码
    const remoteCount = match.paired
      ? 0
      : imgRefs.filter((r) => /^https?:\/\//.test(r.url)).length;
    if (files.length > 0 || match.dataUris.length > 0 || remoteCount > 0) {
      // 视觉软闸（F8 前端层）：非视觉模型时粘贴图片入口禁用 + 提示（与图片按钮同口径）
      if (!hasVisionModel()) {
        e.preventDefault();
        e.stopPropagation();
        showToast({ text: t('ui.imageDisabledTip'), variant: 'warn' });
        return;
      }
      // preventDefault/stopPropagation 必须同步调用：异步后再拦，浏览器默认粘贴已发生
      e.preventDefault();
      e.stopPropagation();
      handleImagePaste(data, files, imgRefs, match);
      return;
    }
    if (!els.questionInput.contains(e.target)) return;
    const text = resolveText(data);
    if (text) {
      e.preventDefault();
      insertPlainText(text);
    }
  });
}

// 纯文本路径：HTML 优先（结构保留），转换产物为空或无 HTML 时回退 text/plain
function resolveText(data) {
  const htmlContent = data.html ? htmlToContent(data.html) : null;
  return htmlContent || data.text;
}

// 图文粘贴：可落位的图（data:/配对 File/远程 http(s)）以哨兵 token 嵌入文本，
// 插入时原位替换为 .composer-image-ref 节点；相对路径无 base 的图位维持文字
// 提及降级；配对失败的 File 只入附件区并明示提示，不假装已还原位置
async function handleImagePaste(data, files, imgRefs, match) {
  // 资产全量入库：data: 直接解码 + File + 未配对远程图（下载），id 先于插入预分配
  const remotePlan = match.paired
    ? []
    : imgRefs
        .filter((r) => !/^data:image\//.test(r.url) && /^https?:\/\//.test(r.url))
        .map((r) => ({ id: genAssetId(), url: r.url, alt: r.alt }));
  const plan = [
    ...match.dataUris.map((r) => ({ id: genAssetId(), dataUrl: r.url, alt: r.alt })),
    ...files.map((f) => ({ id: genAssetId(), file: f })),
    ...remotePlan,
  ];
  const { sentinelByIdx, placedIdx } = planImagePlacement(imgRefs, match, plan);
  const nodes = [];
  if (data.html) {
    const text = htmlToContent(data.html, {
      imgPlaceholder: (info, idx) => (sentinelByIdx.has(idx) ? sentinelByIdx.get(idx) : null),
    }) || data.text || '';
    for (const tok of text.split(SENT_SPLIT)) {
      const m = tok.match(/^\uE000(\d+)\uE001$/);
      if (m) {
        const p = plan[Number(m[1])];
        nodes.push(createImageRefEl(p.id, p.alt, p.url || null));
      } else if (tok) {
        nodes.push(document.createTextNode(tok));
      }
    }
  } else if (data.text) {
    nodes.push(document.createTextNode(data.text));
  }
  // 混排（正文有文字且图已落位）：资产 inline 化，不进附件区重复展示；
  // 纯图（无文字）或未落位的 File 走附件栏展示
  const hasText = nodes.some((n) => n.nodeType === 3 && n.textContent.trim());
  plan.forEach((p, i) => { p.inline = hasText && placedIdx.has(i); });
  if (hasText) insertNodesAtCaret(nodes, els.questionInput);
  await addPastedImages(plan);
  if (match.degraded) {
    showToast({ text: t('ui.pasteImageDegraded'), variant: 'warn' });
  }
  updateAskBtn();
}
