// mermaid 图类型扩展回归：mindmap/gantt/pie 三类。历史缺陷：mindmap 属异步图类型，
// vendor 的 mermaid.render 对其同步抛错，异常穿透 decorateMermaid 循环导致同消息
// 后续块（gantt/pie）静默降级为代码块；现走 renderAsync + 单块隔离。gantt 布局宽
// 锁定 1280（useWidth），窄面板等比缩小而非重排（重排会让日期轴刻度重叠不可读）。
import { test, expect, MOCK_PORT, closeTestPages, type BrowserContext, type Worker } from '../fixtures/extension.fixture';

const MOCK_BASE = `http://127.0.0.1:${MOCK_PORT}`;
// 问题文本跨 spec 必须唯一（pollLastAsk 按 includes 匹配）
const QUESTION = 'mermaid 类型扩展回归：导图甘特饼图（唯一问题文本）';

// 三块同消息（mindmap 在前，复现原缺陷的触发顺序）
const REPLY = [
  '### 1. 思维导图',
  '```mermaid',
  'mindmap',
  '  root((统一处置体系))',
  '    基础架构',
  '      数据结构设计',
  '      API 标准化',
  '```',
  '',
  '### 2. 甘特图',
  '```mermaid',
  'gantt',
  '    dateFormat  YYYY-MM-DD',
  '    title       项目实施计划',
  '',
  '    section 准备阶段',
  '    需求冻结与分析       :done,    des1, 2026-01-01, 3d',
  '    技术方案评审         :done,    des2, 2026-01-01, 2d',
  '',
  '    section 实施阶段',
  '    本体层搭建           :active,  des3, after des2, 5d',
  '```',
  '',
  '### 3. 饼图',
  '```mermaid',
  'pie',
  '    title 资源消耗分布',
  '    "业务计算" : 45',
  '    "网络IO" : 30',
  '```',
  '',
  '完成。',
].join('\n');

async function openSidepanel(context: BrowserContext, serviceWorker: Worker, viewport?: { width: number; height: number }) {
  const page = await context.newPage();
  if (viewport) await page.setViewportSize(viewport);
  await page.goto(`chrome-extension://${new URL(serviceWorker.url()).host}/sidepanel/sidepanel.html`);
  await expect(page.locator('#questionInput')).toBeVisible();
  // init 是异步的：以就绪标记为屏障，防 init 晚到清空已输入文本
  await expect(page.locator('body')).toHaveAttribute('data-panel-ready', '1', { timeout: 15_000 });
  return page;
}

test.describe('mermaid 类型扩展', () => {
  test.beforeEach(async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: any }).chrome.storage.local.clear();
    });
    const resp = await fetch(`${MOCK_BASE}/__ask-script`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify([
        { type: 'session', sessionId: 'mock-session-mmd-types' },
        { type: 'token', content: REPLY },
        { done: true, requestId: 'mock-req-mmd-types' },
      ]),
    });
    expect(resp.ok).toBe(true);
  });

  test.afterEach(async ({ context }) => {
    await fetch(`${MOCK_BASE}/__ask-script`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(null),
    });
    await closeTestPages(context);
  });

  test('mindmap 在前不阻断后续块：三块全部渲染为图（降级隔离 + renderAsync）', async ({ context, serviceWorker }) => {
    const page = await openSidepanel(context, serviceWorker);
    await page.locator('#questionInput').fill(QUESTION);
    await page.locator('#askBtn').click();

    // vendor 懒加载 + 3 张图渲染：放宽到 30s（与 fig-toolbar 同口径）
    const figs = page.locator('.mermaid-figure');
    await expect(figs).toHaveCount(3, { timeout: 30_000 });

    // 每个图卡片都挂了三键工具栏（只挂渲染成功的块），且没有残留的 mermaid 代码块
    await expect(page.locator('.msg.assistant .bubble .code-block')).toHaveCount(0);
    await expect(figs.nth(0).locator('.fig-btn')).toHaveCount(3);
  });

  test('窄面板 gantt：布局宽锁定 1280，viewBox 不随容器重排', async ({ context, serviceWorker }) => {
    const page = await openSidepanel(context, serviceWorker, { width: 460, height: 800 });
    await page.locator('#questionInput').fill(QUESTION);
    await page.locator('#askBtn').click();

    const figs = page.locator('.mermaid-figure');
    await expect(figs).toHaveCount(3, { timeout: 30_000 });

    // gantt 是第二个块；useWidth 生效时 viewBox 恒为 1280 宽（原缺陷下被重算为 460 宽）。
    // .first() 跳过工具栏三键的图标 svg（figure 内共 4 个 svg，mermaid 图是第一个）
    const vb = await figs.nth(1).locator('svg').first().getAttribute('viewBox');
    expect(vb).toMatch(/^0 0 1280 /);
  });

  test('timeline 时间点含冒号：解析失败经冒号兜底改写后仍渲染出图', async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: any }).chrome.storage.local.clear();
    });
    const resp = await fetch(`${MOCK_BASE}/__ask-script`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify([
        { type: 'session', sessionId: 'mock-session-tl-colon' },
        { type: 'token', content: [
          '时间线如下：',
          '```mermaid',
          'timeline',
          '    title 版本控制日志',
          '    16:38 : leijia 发起 Refactor',
          '    16:43 : Push Commit v2',
          '```',
          '完成。',
        ].join('\n') },
        { done: true, requestId: 'mock-req-tl-colon' },
      ]),
    });
    expect(resp.ok).toBe(true);

    const page = await openSidepanel(context, serviceWorker);
    await page.locator('#questionInput').fill(QUESTION);
    await page.locator('#askBtn').click();

    // period 段冒号换全角后重试成功；mermaid 会在文本节点间插空格，比对前先归一化
    const fig = page.locator('.mermaid-figure');
    await expect(fig).toHaveCount(1, { timeout: 30_000 });
    const label = (await fig.locator('svg').first().textContent()).replace(/\s+/g, '');
    expect(label).toContain('发起Refactor');
    expect(label).toContain('PushCommitv2');
  });

  test('mindmap 节点嵌套半角括号：解析失败经括号兜底改写后仍渲染出图', async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: any }).chrome.storage.local.clear();
    });
    const resp = await fetch(`${MOCK_BASE}/__ask-script`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify([
        { type: 'session', sessionId: 'mock-session-mmd-parens' },
        { type: 'token', content: [
          '排查清单如下：',
          '```mermaid',
          'mindmap',
          '  root((Go 性能问题))',
          '    Step 4: 根因定位',
          '      算法复杂度 (O(n^2)?)',
          '      锁争用 (Mutex Contention)',
          '```',
          '完成。',
        ].join('\n') },
        { done: true, requestId: 'mock-req-mmd-parens' },
      ]),
    });
    expect(resp.ok).toBe(true);

    const page = await openSidepanel(context, serviceWorker);
    await page.locator('#questionInput').fill(QUESTION);
    await page.locator('#askBtn').click();

    // 兜底改写把文字行半角括号换全角后重试成功；root 行定界符原样保留
    const fig = page.locator('.mermaid-figure');
    await expect(fig).toHaveCount(1, { timeout: 30_000 });
    const label = await fig.locator('svg').first().textContent();
    expect(label).toContain('根因定位');
    expect(label).toContain('算法复杂度');
  });
});
