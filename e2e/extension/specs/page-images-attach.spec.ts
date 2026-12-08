// W9：正文配图随问发送。内容图（figure+figcaption+alt，评分 ≥5）提问时自动下载
// 随 payload.images 发送；装饰图（logo 命中装饰词，负分）出局。
// 面板以普通标签页打开（同 scope-isolation）：提交走"文章页 bringToFront 置前 +
// 面板页 evaluate 里 click"，保证 getActivePage 拿到文章页。
import { test, expect, FIXTURE_BASE, MOCK_PORT, closeTestPages, type Page, type BrowserContext, type Worker } from '../fixtures/extension.fixture';

const URL_WITH_IMAGES = `${FIXTURE_BASE}/page-images.html`;
const URL_ICONS_ONLY = `${FIXTURE_BASE}/page-icons.html`;

// 等待活动 tab 切换生效（bringToFront 后有异步窗口，轮询确认）
async function expectActiveTab(serviceWorker: Worker, url: string) {
  await expect.poll(async () => {
    return serviceWorker.evaluate(async (u: string) => {
      const tabs = await (globalThis as { chrome: any }).chrome.tabs.query({ active: true, currentWindow: true });
      return tabs[0]?.url;
    }, url);
  }, { timeout: 5_000 }).toBe(url);
}

async function askInPanel(sidepanel: Page, question: string) {
  await sidepanel.locator('#questionInput').fill(question);
  await sidepanel.evaluate(() => (document.querySelector('#askBtn') as HTMLButtonElement).click());
  let payload: any;
  await expect.poll(async () => {
    payload = await sidepanel.evaluate(async (port: number) =>
      (await (await fetch(`http://127.0.0.1:${port}/__last-ask`)).json()).lastAsk, MOCK_PORT);
    return payload?.question === question;
  }, { timeout: 15_000 }).toBe(true);
  return payload;
}

test.describe('W9 页面配图随问发送', () => {
  let sidepanel: Page;

  test.beforeEach(async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: any }).chrome.storage.local.clear();
    });
    await fetch(`http://127.0.0.1:${MOCK_PORT}/__ask-script`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(null),
    });
    sidepanel = await context.newPage();
    await sidepanel.goto(`chrome-extension://${new URL(serviceWorker.url()).host}/sidepanel/sidepanel.html`);
    await expect(sidepanel.locator('#questionInput')).toBeVisible();
  });

  test.afterEach(async ({ context }) => {
    await closeTestPages(context);
  });

  test('内容图页提问：过评分线的内容图随请求发送，装饰图出局', async ({ context, serviceWorker }) => {
    const article = await context.newPage();
    await article.goto(URL_WITH_IMAGES);
    await article.bringToFront();
    await expectActiveTab(serviceWorker, URL_WITH_IMAGES);

    const payload = await askInPanel(sidepanel, '这一页讲了什么？');

    // 仅内容图入列：figure+figcaption+alt 评分 11，logo 负分出局
    expect(payload.images).toHaveLength(1);
    expect(payload.images[0].source).toBe('page');
    expect(payload.images[0].alt).toBe('流处理架构示意图');
    expect(String(payload.images[0].dataUrl)).toMatch(/^data:image\/png;base64,/);
    // <page_images> 元数据（G5 协议）：仅页面图，order 为附件数组下标
    expect(payload.context.pageImages).toEqual([
      { id: payload.images[0].id, alt: '流处理架构示意图', order: 0 },
    ]);
    // 自动图不嵌问题 marker（后端按未引用图追加尾部）
    expect(payload.question).not.toContain('[[absorb-image:');

    // 用户气泡展示缩略图（thumb 随 msgImages 渲染 .msg-thumbs 行）
    await expect(sidepanel.locator('.msg.user .msg-thumbs .msg-thumb')).toHaveCount(1);
  });

  test('纯图标页提问：无达标图不附带，payload 无 images 字段', async ({ context, serviceWorker }) => {
    const article = await context.newPage();
    await article.goto(URL_ICONS_ONLY);
    await article.bringToFront();
    await expectActiveTab(serviceWorker, URL_ICONS_ONLY);

    const payload = await askInPanel(sidepanel, '这一页讲了什么？');
    expect(payload.images).toBeUndefined();
    expect(payload.context.pageImages).toBeUndefined();
  });
});
