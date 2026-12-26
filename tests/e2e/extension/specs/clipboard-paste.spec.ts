// F1-F5 剪贴板图文管线 e2e：统一粘贴入口（clipboard/index.js）的真实 paste 事件链路。
// 单测覆盖纯函数分支；此处验证 jsdom 无法覆盖的 execCommand/Range/canvas 压缩与
// 面板提交全链路（serializeComposer 标记 → /api/ask payload）。
import { test, expect, FIXTURE_BASE, MOCK_PORT, closeTestPages } from '../fixtures/extension.fixture';

const IMG_URL = `${FIXTURE_BASE}/paste-img.png`;
const PANEL_PATH = '/sidepanel/sidepanel.html';

type AnyChrome = { chrome: any };

// 在提问框派发真实 ClipboardEvent（含 text/html）：扩展的 document capture 监听
// 经冒泡捕获，走与用户粘贴完全相同的处理分支
async function paste(page: import('@playwright/test').Page, html: string, plain = '') {
  await page.evaluate(([h, t]) => {
    const input = document.querySelector('#questionInput')!;
    input.focus();
    const dt = new DataTransfer();
    if (h) dt.setData('text/html', h);
    if (t) dt.setData('text/plain', t);
    input.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
  }, [html, plain]);
}

async function pollLastAsk(check: (ask: any) => boolean) {
  let dump = '';
  try {
    await expect.poll(async () => {
      const resp = await fetch(`http://127.0.0.1:${MOCK_PORT}/__last-ask`);
      const body = await resp.json().catch(() => null);
      // /__last-ask 形如 { lastAsk: {...} }，断言源取内层
      const ask = body && typeof body.lastAsk !== 'undefined' ? body.lastAsk : body;
      dump = JSON.stringify(body);
      return ask && check(ask) ? 'ok' : 'pending';
    }, { timeout: 10_000 }).toBe('ok');
  } catch (e) {
    throw new Error(`lastAsk dump: ${dump}`);
  }
}

test.describe('剪贴板图文粘贴', () => {
  let sidepanel: import('@playwright/test').Page;

  test.beforeEach(async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as AnyChrome).chrome.storage.local.clear();
    });
    sidepanel = await context.newPage();
    await sidepanel.goto(`chrome-extension://${new URL(serviceWorker.url()).host}${PANEL_PATH}`);
    await expect(sidepanel.locator('#questionInput')).toBeVisible();
  });

  test.afterEach(async ({ context }) => {
    await fetch(`http://127.0.0.1:${MOCK_PORT}/__ask-script`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(null),
    });
    await closeTestPages(context);
  });

  test('富文本粘贴：标题/列表/表格结构保留进提问框', async () => {
    await paste(sidepanel,
      '<h2>标题甲</h2><p>段落<strong>粗体</strong>文字</p><ul><li>甲项</li><li>乙项</li></ul>' +
      '<table><tr><th>名</th><th>值</th></tr><tr><td>a</td><td>1</td></tr></table>');
    const text = await sidepanel.evaluate(() => (document.querySelector('#questionInput') as HTMLElement).textContent);
    expect(text).toContain('# 标题甲');
    expect(text).toContain('**粗体**');
    expect(text).toContain('- 甲项');
    expect(text).toContain('|名|值|');
    // 无图片参与：不应产生内联引用节点
    expect(await sidepanel.locator('.composer-image-ref').count()).toBe(0);
  });

  test('网页选区粘贴（图片是远程 URL 无 File）：原图位内联引用 + 不进附件栏 + 悬浮打开链接', async ({ context }) => {
    // img 包在 <a> 链接里（网页文章典型结构）：链接包装不得在正文残留 "[" "]（url)"
    await paste(sidepanel,
      `<p>流程说明之前</p><a href="${IMG_URL}"><img src="${IMG_URL}" alt="流程图"></a><p>之后说明</p>`);
    // 内联引用节点出现在正文原位置（ChatGPT 同款交互）
    await expect(sidepanel.locator('.composer-image-ref')).toHaveCount(1, { timeout: 20_000 });
    await expect(sidepanel.locator('.composer-image-ref .ref-text')).toHaveText('流程图');
    // 文字提及与链接包装残留均不应存在（落位成功就干净落位）
    const text = await sidepanel.evaluate(() => (document.querySelector('#questionInput') as HTMLElement).textContent);
    expect(text).toContain('流程说明之前');
    expect(text).toContain('之后说明');
    expect(text).not.toContain('[图片：');
    expect(text).not.toContain('](');
    // 混排资产 inline 化：不进附件区重复展示（F5b）
    await expect(sidepanel.locator('.image-chip')).toHaveCount(0);
    // 悬浮操作条：hover 展示"打开链接"（fixed 单例挂 body），点击新开来源标签页
    await sidepanel.locator('.composer-image-ref').hover();
    await expect(sidepanel.locator('.ref-toolbar .ref-open')).toBeVisible();
    await sidepanel.locator('.ref-toolbar .ref-open').click();
    await expect.poll(async () => context.pages().some((p) => p.url() === IMG_URL) ? 'ok' : 'pending', { timeout: 5000 }).toBe('ok');
    // 提交全链路：serializeComposer 标记进 question 文本，图片随 images 发送
    await sidepanel.evaluate(() => (document.querySelector('#askBtn') as HTMLButtonElement).click());
    await expect(sidepanel.locator('.msg.assistant')).toBeVisible();
    await pollLastAsk((ask) => {
      const q = String(ask?.question ?? '');
      return /流程说明之前\s*\[\[absorb-image:img-[^\]]+\]\]\s*之后说明/.test(q)
        && Array.isArray(ask.images) && ask.images.length === 1;
    });
  });

  test('data: 内嵌图粘贴：解码落附件，base64 不进文本', async ({ }) => {
    const tiny = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==';
    await paste(sidepanel, `<p>内嵌图前</p><img src="${tiny}" alt="内嵌图">`);
    // 有文字混排：内联引用落位，不进附件栏
    await expect(sidepanel.locator('.composer-image-ref')).toHaveCount(1, { timeout: 20_000 });
    await expect(sidepanel.locator('.image-chip')).toHaveCount(0);
    const text = await sidepanel.evaluate(() => (document.querySelector('#questionInput') as HTMLElement).textContent);
    expect(text).not.toContain('base64');
  });

  test('纯图粘贴（无文字）：只进附件栏，不在正文落引用', async ({ }) => {
    await paste(sidepanel, `<img src="${IMG_URL}">`);
    await expect(sidepanel.locator('.composer-image-ref')).toHaveCount(0);
    await expect(sidepanel.locator('.image-chip')).toHaveCount(1, { timeout: 20_000 });
  });

  test('相对路径图（无 base）诚实降级：文字提及，不伪造引用', async ({ }) => {
    await paste(sidepanel, '<p>只有相对图</p><img src="/img/rel.png" alt="相对图">');
    await expect(sidepanel.locator('.composer-image-ref')).toHaveCount(0);
    await expect(sidepanel.locator('.image-chip')).toHaveCount(0);
    // 降级判定要等 mock 服务器对相对路径的 404 往返，轮询等待文案落位
    await expect
      .poll(
        () => sidepanel.evaluate(() => (document.querySelector('#questionInput') as HTMLElement).textContent),
        { timeout: 10_000 },
      )
      .toContain('[图片：相对图]');
  });
});
