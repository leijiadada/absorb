// Absorb 阅读助手 - 页面正文配图随问发送（W9）
// 职责：从页面快照按 W2 评分过滤内容配图，下载压缩为请求级附件资产。
// 资产不进 composerAssets、不触碰提交前 UI，随当轮 /api/ask 的 payload.images
// 发送（未引用图由后端按数组顺序追加尾部，<page_images> 元数据块声明编号）。
import { COMPRESS_PRESET, compressImage, genAssetId } from './image.js';

// 内容图门槛（与 pageconvert scoreImage 评分表对齐）：figure/figcaption/alt/
// 大图的组合才可达 5 分；裸 alt 小图（2-3 分）与命中装饰词的图标（负分）出局
export const PAGE_IMAGE_MIN_SCORE = 5;
// 单次提问最多附带的页面配图数（后端硬限 9 张，含手动附件，需留余量）
export const PAGE_IMAGE_MAX_COUNT = 4;
const DOWNLOAD_TIMEOUT_MS = 10000;
const DOWNLOAD_MAX_BYTES = 8 * 1024 * 1024;
const ALLOWED_MIME = new Set(['image/png', 'image/jpeg', 'image/webp']);

// 评分过滤：达标图按文档顺序截取前 limit 张（limit = 4 - 手动附件数，下限 0）。
// 手动附件在前、页面图在后合并；<page_images> 编号由后端按附件数组顺序统一
// 重排，此处顺序即文档出现顺序。同 src 去重防页面内重复引用重复下载。
export function selectPageImages(pageImages, manualCount = 0) {
  if (!Array.isArray(pageImages)) return [];
  const limit = Math.max(0, PAGE_IMAGE_MAX_COUNT - manualCount);
  if (!limit) return [];
  const seen = new Set();
  const picked = [];
  for (const img of pageImages) {
    if (picked.length >= limit) break;
    const src = String((img && img.src) || '');
    // 截断 src（超长补 …）下载必 404，与非 http(s) 一并出局
    if (!img || img.score < PAGE_IMAGE_MIN_SCORE || !/^https?:\/\//i.test(src) || src.endsWith('…')) continue;
    if (seen.has(src)) continue;
    seen.add(src);
    picked.push(img);
  }
  return picked;
}

// blob → dataURL
function blobToDataUrl(blob) {
  return new Promise((resolve, reject) => {
    const fr = new FileReader();
    fr.onload = () => resolve(fr.result);
    fr.onerror = reject;
    fr.readAsDataURL(blob);
  });
}

// 防盗链两段式：先带页面凭据（同站图直链普遍可用），失败再匿名拉一次。
// 仅连接类失败（网络错/超时/403）换段重试；体积超限直接放弃（换凭据不会变小）。
async function fetchPageImage(src) {
  for (const credentials of ['include', 'omit']) {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), DOWNLOAD_TIMEOUT_MS);
    try {
      const resp = await fetch(src, { credentials, signal: ctrl.signal });
      if (!resp.ok) continue;
      const blob = await resp.blob();
      if (blob.size > DOWNLOAD_MAX_BYTES) return null;
      return blob;
    } catch (e) { /* 超时/网络错误：换凭据段重试 */ }
    finally { clearTimeout(timer); }
  }
  return null;
}

// MIME 白名单校验：blob.type 缺失（部分服务器不回 Content-Type）时按 src
// 扩展名推断，仍不合法则放弃——与后端 validateImage 白名单保持一致
function sniffMime(blob, src) {
  if (blob.type && ALLOWED_MIME.has(blob.type)) return blob.type;
  const m = /\.(png|jpe?g|webp)(\?|#|$)/i.exec(src);
  if (!m) return '';
  const ext = m[1].toLowerCase();
  return ext === 'jpg' ? 'image/jpeg' : 'image/' + ext;
}

// 单图下载：blob → dataURL → 压缩（COMPRESS_PRESET.page 档，原格式编码）→
// 192px 缩略（方案 D 同款，供历史气泡预览）。任一步失败返回 null，调用方静默跳过。
async function downloadPageImage(img) {
  const blob = await fetchPageImage(img.src);
  if (!blob) return null;
  const mime = sniffMime(blob, img.src);
  if (!mime) return null;
  let raw;
  try {
    raw = await blobToDataUrl(blob);
  } catch (e) {
    return null;
  }
  const { maxW, quality } = COMPRESS_PRESET.page;
  let compressed;
  let thumb;
  try {
    compressed = await compressImage(raw, maxW, quality, mime);
    thumb = (await compressImage(raw, 192, 0.7)).dataUrl;
  } catch (e) {
    return null;
  }
  return {
    id: genAssetId(),
    source: 'page',
    dataUrl: compressed.dataUrl,
    mime: compressed.mime,
    w: compressed.w,
    h: compressed.h,
    alt: img.alt || '',
    sourceUrl: img.src,
    thumb
  };
}

// 并行下载整批：单个失败不影响其余（allSettled），全部失败返回空数组走原链路
export async function downloadPageImages(selected) {
  const results = await Promise.allSettled((selected || []).map(downloadPageImage));
  return results
    .filter((r) => r.status === 'fulfilled' && r.value)
    .map((r) => r.value);
}
