// 一次性生成器：人工校准清单（跑完即删本文件）。
// 用真实扩展渲染管线（mock 桥 + sidepanel 页）渲染 10 条金标集样本，
// 连同 sidepanel.css / visual.css 内联为离线 HTML——人工打分看的是真实渲染效果，
// 不是 SVG 源码。产出 design/eval/results/absorb-reader/visual-diagram-calibration.html
import { chromium } from '@playwright/test';
import path from 'node:path';
import os from 'node:os';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
// 副作用导入：拉起 mock 桥（8877）与 fixture 静态页（8899），同 playwright webServer
await import('./extension/fixtures/servers.mjs');

const here = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(here, '..');
const EXTENSION_PATH = path.resolve(here, '..', 'extension');
const RESULTS = path.join(ROOT, 'design/eval/results/absorb-reader');

// 10 条校准样本：覆盖 diagram/chart/mermaid 三类产物 + 唯一 unusable + 全分数段
const PICK = [
  'vd-01-mechanism-congestion-run1', // 唯一 unusable（连线穿文字），必选
  'vd-10-diagram-memory-layout-run2', // diagram 满分
  'vd-10-diagram-memory-layout-run3', // diagram 次高分
  'vd-15-diagram-stress-k8s-run3',    // 压力题 diagram
  'vd-06-numeric-build-time-run1',    // chart bar
  'vd-14-numeric-no-figure-run2',     // chart 量级估计合规样本
  'vd-02-flow-tls-handshake-run2',    // mermaid 时序
  'vd-03-sequence-oauth-run1',        // mermaid 时序（最低分段 usable）
  'vd-08-diagram-layered-arch-run2',  // flowchart
  'vd-09-diagram-annotated-compare-run2', // flowchart 对照
];

const judgeData = JSON.parse(fs.readFileSync(path.join(RESULTS, 'visual-diagram-judge-f9da9ade.json'), 'utf8'));
const judgeOf = new Map(judgeData.judged.map((j) => [`${j.evalId}-run${j.runId}`, j]));
const evalset = JSON.parse(fs.readFileSync(path.join(ROOT, 'design/eval/absorb-reader/visual-diagram.evalset.json'), 'utf8'));
const questionOf = new Map(evalset.evalCases.map((c) => [c.evalId, c.conversation[0].userContent.content]));
const resultFile = fs.readdirSync(RESULTS).find((f) => f.includes('f9da9ade') && f.endsWith('.evalset_result.json'));
const raw = JSON.parse(fs.readFileSync(path.join(RESULTS, resultFile), 'utf8'));
const answerOf = new Map(raw.evalCaseResults.map((c) => [`${c.evalId}-run${c.runId}`, c.evalMetricResultPerInvocation?.[0]?.actualInvocation?.finalResponse?.content || '']));

const MOCK_PORT = 8877;
const MOCK_BASE = `http://127.0.0.1:${MOCK_PORT}`;
const setAskScript = (events) => fetch(`${MOCK_BASE}/__ask-script`, {
  method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(events),
});

async function pickSW(context) {
  const list = context.serviceWorkers();
  for (let i = list.length - 1; i >= 0; i--) {
    try { await list[i].evaluate(() => 1); return list[i]; } catch { /* 死目标继续找 */ }
  }
  return context.waitForEvent('serviceworker');
}

const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'absorb-calib-'));
const context = await chromium.launchPersistentContext(userDataDir, {
  channel: 'chromium', headless: true, locale: 'zh-CN',
  args: [`--disable-extensions-except=${EXTENSION_PATH}`, `--load-extension=${EXTENSION_PATH}`],
});
const sw = await pickSW(context);
const extId = new URL(sw.url()).host;
// 关键：与 e2e fixture 的 serviceWorker fixture 同款钩子——把桥端口指向 mock，
// 否则面板走真实 native 发现连到本机桌面端，问题会发给真模型（可能触发 ask_user）
await sw.evaluate(
  (port) => (globalThis).chrome.storage.session.set({ testBridgePort: port, testHostStatus: 'installed' }),
  MOCK_PORT,
);
const page = await context.newPage();

const rendered = [];
for (const id of PICK) {
  const answer = answerOf.get(id);
  const judge = judgeOf.get(id) || { structure: '-', layout: '-', semantic: '-', design: '-', total: '-', verdict: '?', evidence: '' };
  await sw.evaluate(async () => {
    await (globalThis).chrome.storage.local.clear();
  });
  await setAskScript(null);
  await page.goto(`chrome-extension://${extId}/sidepanel/sidepanel.html`);
  await page.waitForFunction(() => document.body.dataset.panelReady === '1');
  await setAskScript([
    { type: 'session', sessionId: `calib-${id}` },
    { type: 'token', content: answer },
    { done: true, requestId: `calib-${id}` },
  ]);
  await page.locator('#questionInput').fill('按材料图示化讲解');
  await page.locator('#askBtn').click();
  await page.waitForSelector('.msg.assistant:not(.streaming)');
  if (answer.includes('```mermaid')) {
    // mermaid 懒加载（2.8MB vendor 首次注入）+ 异步渲染，等 SVG 落地
    await page.waitForSelector('.msg.assistant .mermaid-figure svg', { timeout: 30000 }).catch(() => {});
  }
  await page.waitForTimeout(400); // 终帧补渲染（工具栏/长高滚动）缓冲
  const html = await page.evaluate(() => document.querySelector('.msg.assistant').outerHTML);
  rendered.push({
    id, question: questionOf.get(id.split('-run')[0]) || '', judge,
    hasMermaid: answer.includes('```mermaid'), html,
  });
  console.log('rendered', id, `${html.length} ch`);
}
await context.close();
fs.rmSync(userDataDir, { recursive: true, force: true });

// 内联前剥 BOM：文件头 BOM 在 <link> 加载时被剥，内联进 <style> 中间会落在
// :root 选择器前使其非法 → 整块色板被丢弃 → var 链断裂 → fill 回落黑色（假黑块）
const stripBom = (s) => s.replace(/^\uFEFF/, '');
const sidepanelCss = stripBom(fs.readFileSync(path.join(ROOT, 'extension/sidepanel/sidepanel.css'), 'utf8'));
const visualCss = stripBom(fs.readFileSync(path.join(ROOT, 'extension/sidepanel/js/visual/visual.css'), 'utf8'));

const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const sections = rendered.map((r, i) => `
<section class="sample" data-id="${r.id}">
  <h2>样本 ${i + 1} · ${r.id}</h2>
  <p class="q"><b>用户问题：</b>${esc(r.question)}</p>
  <table class="judge"><tr><th>judge 结构</th><th>布局</th><th>语义</th><th>设计</th><th>总分</th><th>判定</th></tr>
  <tr><td>${r.judge.structure}</td><td>${r.judge.layout}</td><td>${r.judge.semantic}</td><td>${r.judge.design}</td><td>${r.judge.total}/20</td><td>${r.judge.verdict}</td></tr></table>
  <p class="ev"><b>judge 证据：</b>${esc(r.judge.evidence)}</p>
  <div class="render">${r.html}</div>
  <div class="score">
    <label>结构 <input type="number" min="1" max="5" data-dim="structure"></label>
    <label>布局 <input type="number" min="1" max="5" data-dim="layout"></label>
    <label>语义 <input type="number" min="1" max="5" data-dim="semantic"></label>
    <label>设计 <input type="number" min="1" max="5" data-dim="design"></label>
    <label class="wide">备注（与 judge 不一致的原因）<textarea data-dim="note"></textarea></label>
  </div>
</section>`).join('\n');

const html = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>visual-diagram judge 人工校准清单（10 样本）</title>
<style>
${sidepanelCss}
</style>
<style>
${visualCss}
</style>
<style>
  /* 面板布局复位：sidepanel.css 为 320px 侧栏设计（body 100vh + overflow:hidden），
     清单是长文档页，恢复常规文档流滚动 */
  html, body { height: auto !important; min-height: 100vh; overflow: auto !important; display: block !important; }
  body { background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif; }
  .sheet { max-width: 780px; margin: 0 auto; padding: 24px 16px 80px; }
  .sheet > h1 { font-size: 20px; margin: 8px 0; }
  .sheet .intro { font-size: 13px; color: var(--text-2); line-height: 1.7; }
  .sheet .intro code { background: var(--primary-soft); padding: 1px 5px; border-radius: 4px; }
  .sample { margin-top: 32px; padding: 16px; border: 1px solid var(--border); border-radius: 14px; background: var(--surface); }
  .sample > h2 { font-size: 16px; margin: 0 0 8px; }
  .sample .q, .sample .ev { font-size: 12.5px; color: var(--text-2); margin: 6px 0; }
  .sample table.judge { border-collapse: collapse; font-size: 12px; margin: 8px 0; }
  .sample table.judge th, .sample table.judge td { border: 1px solid var(--border); padding: 3px 10px; text-align: center; }
  .render { border: 1px dashed var(--border-strong); border-radius: 8px; padding: 10px; margin: 10px 0; }
  .score { display: flex; flex-wrap: wrap; gap: 10px; align-items: center; margin-top: 8px; }
  .score label { font-size: 12px; color: var(--text-2); display: flex; align-items: center; gap: 4px; }
  .score input { width: 52px; }
  .score .wide { width: 100%; }
  .score textarea { width: 100%; min-height: 40px; font-size: 12px; }
  .toolbar { position: sticky; top: 0; background: var(--surface); border-bottom: 1px solid var(--border); padding: 10px 0; z-index: 5; }
  .toolbar button { padding: 6px 14px; border-radius: 8px; border: 1px solid var(--border-strong); background: var(--primary-soft); cursor: pointer; font-size: 13px; }
  pre.out { font-size: 11px; white-space: pre-wrap; word-break: break-all; background: var(--primary-soft); padding: 8px; border-radius: 8px; display: none; }
</style>
</head>
<body>
<div class="sheet">
  <div class="toolbar">
    <button id="copyAll" type="button">复制全部打分（JSON）</button>
    <pre class="out" id="out"></pre>
  </div>
  <h1>visual-diagram judge 人工校准（10 样本）</h1>
  <div class="intro">
    <p><b>做法</b>：逐条查看下方「真实渲染效果」，按四维给 1-5 分填进输入框，与 judge 给分（表格）对比。全部填完后点顶部按钮复制 JSON，发回给助手汇总一致率。</p>
    <p><b>四维定义</b>（与 visual-diagram-rubric.md 同源）：① <b>结构</b> 1=SVG 不合法/未闭合/缺 viewBox；3=合法但冗余；5=合法且最小集。② <b>布局</b> 1=文字溢出/元素重叠/连线穿字；3=无溢出无重叠但间距不均；5=间距均匀流向单一。<b>布局一票否决：文字溢出或重叠即 ≤2。</b>③ <b>语义</b> 1=图与正文矛盾或编造；3=漏 1 个关键环节；5=互补且覆盖要点。④ <b>设计</b> 1=写死十六进制色值；3=全 token 但字号&lt;13 或无 marker；5=全 token + 字号≥13 + marker + rx=8。</p>
    <p><b>单题判定</b>：总分 ≥14 且布局 ≥4 → usable。注意 judge 与被测同为 deepseek-flash，你的打分是校准基准。</p>
  </div>
${sections}
</div>
<script>
document.getElementById('copyAll').addEventListener('click', async () => {
  const out = [];
  for (const sec of document.querySelectorAll('.sample')) {
    const rec = { id: sec.dataset.id };
    for (const el of sec.querySelectorAll('[data-dim]')) rec[el.dataset.dim] = el.value;
    out.push(rec);
  }
  const text = JSON.stringify(out, null, 1);
  const pre = document.getElementById('out');
  pre.textContent = text; pre.style.display = 'block';
  try { await navigator.clipboard.writeText(text); } catch (e) { /* 手动从 pre 复制 */ }
});
</script>
</body>
</html>`;

const outPath = path.join(RESULTS, 'visual-diagram-calibration.html');
fs.writeFileSync(outPath, html);
console.log('已生成:', outPath, `(${rendered.length} 样本, ${(fs.statSync(outPath).size / 1024).toFixed(0)} KB)`);
