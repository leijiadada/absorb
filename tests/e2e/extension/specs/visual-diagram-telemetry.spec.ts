// 可视化告警观测链路 e2e：终帧解析 errors 经 /api/telemetry/visual 上报到桥。
// 与布局体检分文件——fixture 约定每个 spec 文件独立 Chromium profile（worker 级），
// 7+ 个重渲染用例挤同一 profile 会出现尾部用例面板初始化劣化（askBtn 长期 disabled）。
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

test.describe('可视化告警观测链路', () => {
  let sidepanel: Page;

  test.beforeEach(async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: { storage: { local: { clear: () => Promise<void> } } } }).chrome.storage.local.clear();
    });
    await setAskScript(null);
    sidepanel = await context.newPage();
    await sidepanel.goto(`chrome-extension://${new URL(serviceWorker.url()).host}/sidepanel/sidepanel.html`);
    await expect(sidepanel.locator('#questionInput')).toBeVisible();
    // init 屏障：panelReady 之前 fill 会被 init 的 restoreDraft/chips 清空
    await sidepanel.waitForFunction(() => document.body.dataset.panelReady === '1');
  });

  test.afterEach(async ({ context }) => {
    await setAskScript(null);
    await closeTestPages(context);
  });

  test('解析告警经 /api/telemetry/visual 上报到桥', async () => {
    // fixtures[0]（vd-01-run1）终帧解析带告警（容器未闭合自愈类）——若上游
    // fixture 换成零告警样本，本用例会红，属预期信号而非误报
    await setAskScript([
      { type: 'session', sessionId: 'mock-vd-telemetry' },
      { type: 'token', content: fixtures[0].answer },
      { done: true, requestId: 'vd-telemetry' },
    ]);
    await sidepanel.locator('#questionInput').fill('按材料图示化讲解');
    await sidepanel.locator('#askBtn').click();
    await expect(sidepanel.locator('.msg.assistant .absorb-visual').first()).toBeVisible();

    await expect.poll(async () => {
      const resp = await fetch(`${MOCK_BASE}/__last-visual`);
      const data = await resp.json();
      return data.lastVisualEvents ? (data.lastVisualEvents.events || []).length : 0;
    }, { timeout: 5000 }).toBeGreaterThan(0);
    const data = await (await fetch(`${MOCK_BASE}/__last-visual`)).json();
    for (const ev of data.lastVisualEvents.events) {
      expect(ev.component, 'component 必为字符串').toEqual(expect.any(String));
      expect(typeof ev.message, 'message 必为字符串').toBe('string');
      expect(ev.message.length, 'message 截到 300 内').toBeLessThanOrEqual(300);
    }
  });
});
