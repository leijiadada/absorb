// diagram 组件布局体检：把金标集第 2 轮采到的真实回答（fixtures/visual-diagrams.json）
// 经 mock 桥灌入真实侧边栏渲染管线（marked + DOMPurify 消毒 + visual 分段 + diagram
// 渲染 + 等比缩放），再在页内做 getBBox 级机器检测——把 rubric 的"布局一票否决"
// （文字溢出/元素重叠）从人工判断变成 CI 断言。
// 检测口径见 design/eval/absorb-reader/visual-diagram-rubric.md：
//   ① text bbox 出 viewBox（2px 容差）→ 违规；
//   ② text bbox 溢出其宿主节点框（含 text 中心的最小 rect，2px 容差）→ 违规；
//   ③ 同层 rect 兄弟相交面积 > 较小者 1% 且 > 16px²（嵌套容器豁免）→ 违规；
//   ④ 消毒残留（script/image/foreignObject/iframe）→ 违规；
//   ⑤ 图宽超出消息气泡（窄面板横向溢出）→ 违规。
import { test, expect, MOCK_PORT, closeTestPages, type Page } from '../fixtures/extension.fixture';
import { readFileSync } from 'node:fs';

interface DiagramFixture { id: string; evalId: string; runId: number; answer: string }
const fixtures: DiagramFixture[] = JSON.parse(
  readFileSync(new URL('../fixtures/visual-diagrams.json', import.meta.url), 'utf8'),
);

const MOCK_BASE = `http://127.0.0.1:${MOCK_PORT}`;

async function setAskScript(events: unknown[] | null) {
  const resp = await fetch(`${MOCK_BASE}/__ask-script`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(events),
  });
  expect(resp.ok).toBe(true);
}

// 页内体检：对每张 .av-diagram 输出违规清单（空数组 = 通过）。口径见文件头注释。
function layoutChecks(): Array<{ id: string; viewBox: string; issues: string[] }> {
  const figs = [...document.querySelectorAll('.msg.assistant .av-diagram')];
  return figs.map((fig, fi) => {
    const issues: string[] = [];
    const svg = fig.querySelector('svg');
    if (!svg) return { id: `fig${fi}:no-svg`, viewBox: '', issues: ['no-svg'] };
    const vb = svg.viewBox.baseVal;
    if (!vb || !vb.width || !vb.height) {
      issues.push('missing-viewBox');
      return { id: `fig${fi}`, viewBox: '', issues };
    }
    const vbBox = { x: vb.x, y: vb.y, w: vb.width, h: vb.height };
    const rects = [...svg.querySelectorAll('rect')]
      .map((r) => ({ node: r, b: r.getBBox() }))
      .filter((r) => r.b.width > 0 && r.b.height > 0);
    for (const t of [...svg.querySelectorAll('text, tspan')]) {
      const bb = t.getBBox();
      if (bb.width <= 0) continue;
      const label = (t.textContent || '').trim().slice(0, 12) || `xy${Math.round(bb.x)},${Math.round(bb.y)}`;
      // ① viewBox 边界
      if (bb.x < vbBox.x - 2 || bb.y < vbBox.y - 2 ||
          bb.x + bb.width > vbBox.x + vbBox.w + 2 || bb.y + bb.height > vbBox.y + vbBox.h + 2) {
        issues.push(`text-out-of-viewBox:"${label}"`);
      }
      // ② 宿主节点框：含 text 中心的最小 rect
      const cx = bb.x + bb.width / 2;
      const cy = bb.y + bb.height / 2;
      let host: DOMRect | null = null;
      let hostArea = Infinity;
      for (const r of rects) {
        if (cx >= r.b.x && cx <= r.b.x + r.b.width && cy >= r.b.y && cy <= r.b.y + r.b.height) {
          const a = r.b.width * r.b.height;
          if (a < hostArea) { hostArea = a; host = r.b; }
        }
      }
      if (host && (bb.x < host.x - 2 || bb.y < host.y - 2 ||
          bb.x + bb.width > host.x + host.width + 2 || bb.y + bb.height > host.y + host.height + 2)) {
        issues.push(`text-out-of-node:"${label}"`);
      }
    }
    // ③ 同层 rect 兄弟相交（嵌套容器豁免）
    for (let i = 0; i < rects.length; i++) {
      for (let j = i + 1; j < rects.length; j++) {
        const a = rects[i].b;
        const b = rects[j].b;
        const contains = (o: DOMRect, p: DOMRect) =>
          o.x <= p.x && o.y <= p.y && o.x + o.width >= p.x + p.width && o.y + o.height >= p.y + p.height;
        if (contains(a, b) || contains(b, a)) continue;
        const ix = Math.min(a.x + a.width, b.x + b.width) - Math.max(a.x, b.x);
        const iy = Math.min(a.y + a.height, b.y + b.height) - Math.max(a.y, b.y);
        if (ix <= 0 || iy <= 0) continue;
        const inter = ix * iy;
        const smaller = Math.min(a.width * a.height, b.width * b.height);
        if (inter > smaller * 0.01 && inter > 16) issues.push(`rect-overlap:${i}+${j}`);
      }
    }
    // ④ 消毒残留
    if (svg.querySelector('script, image, foreignObject, iframe, embed, object')) {
      issues.push('sanitizer-residue');
    }
    // ⑤ 窄面板横向溢出
    const figBox = fig.getBoundingClientRect();
    const msgBox = fig.closest('.msg.assistant')?.getBoundingClientRect();
    if (msgBox && figBox.right > msgBox.right + 1) issues.push('horizontal-overflow');
    return { id: `fig${fi}`, viewBox: `${vbBox.w}x${vbBox.h}`, issues };
  });
}

test.describe('diagram 布局体检（金标集真实输出）', () => {
  let sidepanel: Page;

  test.beforeEach(async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: { storage: { local: { clear: () => Promise<void> } } } }).chrome.storage.local.clear();
    });
    await setAskScript(null);
    sidepanel = await context.newPage();
    await sidepanel.goto(`chrome-extension://${new URL(serviceWorker.url()).host}/sidepanel/sidepanel.html`);
    await expect(sidepanel.locator('#questionInput')).toBeVisible();
    // init 屏障：panelReady 之前 fill 会被 init 的 restoreDraft/chips 清空（重渲染
    // 用例内存压力大时 init 变慢，竞态概率上升——vd-10-run3 首试超时的根因）
    await sidepanel.waitForFunction(() => document.body.dataset.panelReady === '1');
  });

  test.afterEach(async ({ context }) => {
    await setAskScript(null);
    await closeTestPages(context);
  });

  async function askAndRender(answer: string) {
    await setAskScript([
      { type: 'session', sessionId: `mock-vd-${Math.random().toString(36).slice(2, 8)}` },
      { type: 'token', content: answer },
      { done: true, requestId: `vd-${Math.random().toString(36).slice(2, 8)}` },
    ]);
    await sidepanel.locator('#questionInput').fill('按材料图示化讲解');
    await sidepanel.locator('#askBtn').click();
    await expect(sidepanel.locator('.msg.assistant')).toBeVisible();
    await expect(sidepanel.locator('.msg.assistant.streaming')).toHaveCount(0);
    // 终帧确定性信号：流式占位清零后才做布局断言，避免断在半渲染状态（vd-10 flake 根因）
    await expect(sidepanel.locator('.msg.assistant .absorb-visual-pending')).toHaveCount(0);
    await expect(sidepanel.locator('.msg.assistant .absorb-visual').first()).toBeVisible();
  }

  for (const fx of fixtures) {
    test(`${fx.id}: 溢出/重叠/消毒/缩放全检`, async () => {
      await askAndRender(fx.answer);
      const report = await sidepanel.evaluate(layoutChecks);
      expect(report.length, 'diagram 卡片数').toBeGreaterThan(0);
      for (const fig of report) {
        expect(fig.viewBox, `${fig.id} viewBox 必写`).toMatch(/^\d+(\.\d+)?x\d+(\.\d+)?$/);
        expect(fig.issues, `${fig.id} 布局违规`).toEqual([]);
      }
    });
  }

  test('图工具栏三键 + lightbox 打开（复用 mermaid 委托）', async () => {
    await askAndRender(fixtures[0].answer);
    const fig = sidepanel.locator('.msg.assistant .av-diagram').first();
    // 胶水层挂载的工具栏：复制 / 下载 PNG / 新窗口（data-fig-toolbar 挂在 fig 根上，
    // 链式 locator 的祖先匹配限定在子树内，这里直接数 .fig-btn）
    await expect(fig.locator('.fig-btn')).toHaveCount(3);
    // 点击图体（第一个 svg 是图形本体，后 3 个是工具栏图标）→ mermaid lightbox 打开；ESC 关闭
    await fig.locator('svg').first().click();
    const lightbox = sidepanel.locator('.mermaid-lightbox.open');
    await expect(lightbox).toBeVisible();
    await sidepanel.keyboard.press('Escape');
    await expect(lightbox).toHaveCount(0);
  });
});
