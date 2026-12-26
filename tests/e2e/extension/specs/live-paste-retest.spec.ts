// 在线真实网页粘贴复测：bravenewgeek stream-processing 文章（曾暴露"<a> 包 img"
// Bug 1 的原始页面，图片全为链接包裹/无 alt/懒加载形态）。真实浏览器选区复制
// （真实 text/html 剪贴板序列化，非手工构造）→ 统一粘贴入口 → 远程图原位内联
// 引用 → 提交 payload。断言软口径：无链接包装残留、chips 与剪贴板 HTML 的
// http(s) 图片数一致、正文文本落框。默认跳过（依赖外网在线站点）：
//   $env:ABSORB_E2E_LIVE='1'; npx playwright test specs/live-paste-retest.spec.ts
import { test, expect, MOCK_PORT, closeTestPages, type Page } from '../fixtures/extension.fixture';

const LIVE_URL = process.env.ABSORB_E2E_LIVE_URL
  || 'https://bravenewgeek.com/stream-processing-and-probabilistic-methods/';
// 正文首段词（软口径 needle：证明文本保留；站内容变化时该词可能漂移）
const TEXT_NEEDLE = 'Samza, Storm, and Spark Streaming';

type AnyChrome = { chrome: any };

test.describe('在线真实网页粘贴复测', () => {
  test.skip(!process.env.ABSORB_E2E_LIVE, '设 ABSORB_E2E_LIVE=1 才跑（依赖外网与在线站点，不进常规套件）');
  test.setTimeout(180_000);

  let sidepanel: Page;

  test.beforeEach(async ({ context, serviceWorker }) => {
    // 选区复制 → 剪贴板回读需要剪贴板权限（Playwright chromium 授权）
    await context.grantPermissions(['clipboard-read', 'clipboard-write']);
    await serviceWorker.evaluate(async () => {
      await (globalThis as AnyChrome).chrome.storage.local.clear();
    });
    sidepanel = await context.newPage();
    sidepanel.on('console', (m) => {
      const t = m.text();
      if (t.includes('[dbg]') || t.includes('入库失败')) console.log('[panel]', t.slice(0, 260));
    });
    await sidepanel.goto(`chrome-extension://${new URL(serviceWorker.url()).host}/sidepanel/sidepanel.html`);
    await expect(sidepanel.locator('#questionInput')).toBeVisible();
  });

  test.afterEach(async ({ context }) => {
    await fetch(`http://127.0.0.1:${MOCK_PORT}/__ask-script`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(null),
    });
    await closeTestPages(context);
  });

  test('真实选区复制 → 粘贴：远程图原位内联引用，无链接包装残留', async ({ context }) => {
    // 在线页面不做请求拦截（真实站点依赖其静态资源渲染）
    const article = await context.newPage();
    await article.goto(LIVE_URL, { waitUntil: 'load', timeout: 60_000 });

    // 选正文容器（article.post = 文章主体，不含评论区）→ execCommand('copy')
    // 真实序列化（与用户 Ctrl+C 同产物），回读剪贴板 text/html 并统计 http(s) 图数
    const copied = await article.evaluate(async () => {
      const el = document.querySelector('article.post');
      if (!el) return null;
      const range = document.createRange();
      range.selectNodeContents(el);
      const sel = window.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);
      if (!document.execCommand('copy')) return null;
      const items = await navigator.clipboard.read();
      for (const item of items) {
        if (item.types.includes('text/html')) {
          const blob = await item.getType('text/html');
          const html = await blob.text();
          const doc = new DOMParser().parseFromString(html, 'text/html');
          const srcs = [...doc.querySelectorAll('img')]
            .map((im) => im.getAttribute('src') || '')
            .filter((src) => /^https?:\/\//i.test(src));
          return { html, remoteImgCount: new Set(srcs).size };
        }
      }
      return null;
    });
    expect(copied, '剪贴板应含 text/html').not.toBeNull();
    const remoteImgCount = copied!.remoteImgCount;
    expect(remoteImgCount, '该页应含远程正文图').toBeGreaterThan(0);

    // 粘贴进面板：与用户 Ctrl+V 完全相同的 ClipboardEvent 链路
    await sidepanel.evaluate((html) => {
      const input = document.querySelector('#questionInput')!;
      input.focus();
      const dt = new DataTransfer();
      dt.setData('text/html', html);
      input.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
    }, copied!.html);

    // 远程图全部原位内联引用：引用节点同步插入，但下载+压缩+入库是异步的——
    // 轮询真实入库数（测试钩子）等全部图落定后再提交，否则提交抢跑丢图片附件
    await expect(sidepanel.locator('.composer-image-ref')).toHaveCount(remoteImgCount, { timeout: 30_000 });
    await expect.poll(async () =>
      sidepanel.evaluate(() => (window as any).__absorbAssetCount?.() ?? -1), { timeout: 60_000 }).toBe(remoteImgCount);
    // Bug 1 回归断言（精确口径）：正常文字链接 "[文本](url)" 是 F2 的正确产物，
    // 残留特征只有两种——图片位的空链接包装 "[]("，以及图片标记被链接包裹的 "]]("
    const text = await sidepanel.evaluate(() => (document.querySelector('#questionInput') as HTMLElement).textContent);
    expect(text, '不得残留图片位空链接包装').not.toContain('[](');
    expect(text, '图片标记不得被链接包裹').not.toMatch(/\]\]\(/);
    expect(text, '正文文本应落框').toContain(TEXT_NEEDLE);

    // 提交：question 含有序标记且无残留，images 与 chips 同数
    await article.bringToFront();
    await sidepanel.evaluate((q) => {
      const input = document.querySelector('#questionInput') as HTMLElement;
      input.appendChild(document.createTextNode(q));
      input.dispatchEvent(new InputEvent('input', { bubbles: true }));
      (document.querySelector('#askBtn') as HTMLButtonElement).click();
    }, '解释这篇里的布隆过滤器插图');
    await expect(sidepanel.locator('.msg.assistant')).toBeVisible({ timeout: 20_000 });
    let dump = '';
    try {
      await expect.poll(async () => {
        const resp = await fetch(`http://127.0.0.1:${MOCK_PORT}/__last-ask`);
        const body = await resp.json().catch(() => null);
        const ask = body && typeof body.lastAsk !== 'undefined' ? body.lastAsk : body;
        if (!ask) { dump = 'no lastAsk'; return false; }
        const q = String(ask.question ?? '');
        const imgs = Array.isArray(ask.images) ? ask.images : [];
        dump = JSON.stringify({
          qLen: q.length,
          markers: (q.match(/\[\[absorb-image:/g) || []).length,
          imgs: imgs.length,
          sources: imgs.map((m: any) => m.source).join(','),
          badEmpty: q.includes('[]('),
          badWrap: /\]\]\(/.test(q),
          qHead: q.slice(0, 200),
        });
        return imgs.length === remoteImgCount
          && (q.match(/\[\[absorb-image:/g) || []).length === remoteImgCount
          && !q.includes('[](')
          && !/\]\]\(/.test(q)
          && imgs.every((m: any) => m.source === 'clipboard');
      }, { timeout: 45_000 }).toBe(true);
    } catch {
      let history = '';
      try {
        const resp = await fetch(`http://127.0.0.1:${MOCK_PORT}/__ask-history`);
        history = JSON.stringify((await resp.json()).history);
      } catch { history = '(history unavailable)'; }
      const panelLogs = await sidepanel.evaluate(() => 'console-see-log').catch(() => '-');
      throw new Error(`payload dump: ${dump} | askHistory: ${history} | ${panelLogs}`);
    }
  });
});
