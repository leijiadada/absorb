// 粘贴图片筛选与图文配对（8.md §2.2 诚实降级原则）。
// 原则：无法可靠匹配时不随机配对——File 放文本末尾并由调用方明示提示；
// 但 HTML 图位本身位置已知，http(s) 引用可远程下载落位（ChatGPT 同款）。
// 全量筛出图片文件（F1 只取第一张，F3 起支持多图）
export function resolveImageFiles(files) {
  return files.filter((f) => f && f.type && f.type.startsWith('image/'));
}

// 图文匹配：
// - data:image 引用自带完整字节，直接解码为附件，不占 File 配额，图位内联引用
// - 其余 HTML 图与 File 数量一致（含 1:1）才按序配对
// - 数量不一致或无 HTML 顺序信息 → degraded=true，File 全量作附件放末尾
// imgRefs 由 htmlToContent 的 imgCollector 按 HTML 图出现顺序收集（同一次遍历口径）
export function matchPasteImages(imgRefs, files) {
  const dataUris = imgRefs.filter((r) => /^data:image\//.test(r.url));
  const candidates = imgRefs.filter((r) => !/^data:image\//.test(r.url));
  const paired = files.length > 0 && candidates.length === files.length;
  const degraded = files.length > 0 && !paired;
  return { dataUris, paired, degraded, fileCount: files.length };
}

// 选位计划：决定哪些 img 位需要内联引用哨兵、对应 plan 的哪个资产。
// - data: 位与（配对成功的）File 位 → 直接关联
// - 未配对的 http(s) 位 → 远程下载后内联引用（网页选区里的图也能落位）
// - 相对路径无 base → 不占位，维持默认降级文字提及
// 返回 sentinelByIdx（img 位序号 → \uE000<plan 下标>\uE001）与 placedIdx（已落位
// 的 plan 下标集合，供调用方标记 inline 资产——混排时不进附件区重复展示）
export function planImagePlacement(imgRefs, match, plan) {
  const filesStart = match.dataUris.length;
  let di = 0;
  let fi = 0;
  let remote = filesStart + match.fileCount;
  const sentinelByIdx = new Map();
  const placedIdx = new Set();
  imgRefs.forEach((r, idx) => {
    let pi = null;
    if (/^data:image\//.test(r.url)) pi = di++;
    else if (match.paired) pi = filesStart + fi++;
    else if (/^https?:\/\//.test(r.url)) pi = remote++;
    if (pi != null && plan[pi]) {
      sentinelByIdx.set(idx, `\uE000${pi}\uE001`);
      placedIdx.add(pi);
    }
  });
  return { sentinelByIdx, placedIdx };
}
