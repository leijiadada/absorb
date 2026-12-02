# Instructions

- Following Playwright test failed.
- Explain why, be concise, respect Playwright best practices.
- Provide a snippet of code with the fix, if possible.

# Test info

- Name: extension\specs\chat-flow.spec.ts >> SSE 问答 >> 流式问答全链路：用户气泡 → token 流渲染 → 结束态 → 会话持久化
- Location: extension\specs\chat-flow.spec.ts:52:3

# Error details

```
Error: page.goto: net::ERR_CONNECTION_REFUSED at http://127.0.0.1:8899/index.html
Call log:
  - navigating to "http://127.0.0.1:8899/index.html", waiting until "load"

```

# Test source

```ts
  1   | // 扩展 E2E fixture：每个 worker（spec 文件）启动一个带扩展的独立 Chromium profile，
  2   | // 关闭即销毁临时目录。mock 桥端口经 storage.session 注入（background.js 测试钩子 A）。
  3   | import {
  4   |   test as base,
  5   |   chromium,
  6   |   type BrowserContext,
  7   |   type Worker,
  8   | } from '@playwright/test';
  9   | import path from 'node:path';
  10  | import os from 'node:os';
  11  | import fs from 'node:fs/promises';
  12  | import { fileURLToPath } from 'node:url';
  13  | 
  14  | const here = path.dirname(fileURLToPath(import.meta.url));
  15  | 
  16  | /** 扩展源码目录（纯静态 JS，无构建步骤，直接加载） */
  17  | export const EXTENSION_PATH = path.resolve(here, '..', '..', '..', 'extension');
  18  | /** mock 桥端口（见 fixtures/servers.mjs），与 SW 测试钩子 testBridgePort 对应 */
  19  | export const MOCK_PORT = 8877;
  20  | export const MOCK_BASE = `http://127.0.0.1:${MOCK_PORT}`;
  21  | /** fixture 网页服务地址 */
  22  | export const FIXTURE_BASE = 'http://127.0.0.1:8899';
  23  | /** 哨兵页：常驻保底页面，防止 afterEach 清页后窗口归零 */
  24  | export const SENTINEL_URL = `${FIXTURE_BASE}/index.html`;
  25  | 
  26  | // 有头模式：清空全部页面会关掉最后一个窗口，Chrome 随即终止扩展 SW（浏览器进程
  27  | // 因 Playwright 禁用 DestroyProfileOnBrowserClose 而存活，下个用例再唤醒——表现为
  28  | // fixture 装配偶发 target closed）。无头无窗口不受影响。哨兵页让窗口永不为空。
  29  | export async function closeTestPages(context: BrowserContext) {
  30  |   for (const p of context.pages()) {
  31  |     if (p.url() === SENTINEL_URL) continue;
  32  |     await p.close().catch(() => {});
  33  |   }
  34  | }
  35  | 
  36  | type Fixtures = {
  37  |   /** worker 级共享 context：同 spec 文件内用例共用一个 profile */
  38  |   extensionContext: BrowserContext;
  39  |   /** 兼容 Playwright 惯用名的别名 */
  40  |   context: BrowserContext;
  41  |   /** 扩展 MV3 Service Worker */
  42  |   serviceWorker: Worker;
  43  |   /** 扩展 ID（manifest 含 key，固定可预测） */
  44  |   extensionId: string;
  45  | };
  46  | 
  47  | export const test = base.extend<Fixtures>({
  48  |   extensionContext: [
  49  |     async ({}, use) => {
  50  |       const userDataDir = await fs.mkdtemp(path.join(os.tmpdir(), 'absorb-e2e-'));
  51  |       const context = await chromium.launchPersistentContext(userDataDir, {
  52  |         channel: 'chromium',
  53  |         // 默认无头（新版 headless 支持扩展加载）；本地调试可设 ABSORB_E2E_HEADED=1
  54  |         headless: !process.env.ABSORB_E2E_HEADED,
  55  |         // 慢速演示：ABSORB_E2E_SLOWMO=毫秒，给每条 CDP 命令加延迟（配合 HEADED 观测用）
  56  |         slowMo: Number(process.env.ABSORB_E2E_SLOWMO) || 0,
  57  |         // 固定中文 locale：与生产 default_locale 一致，UI 文案断言不随环境语言漂移
  58  |         locale: 'zh-CN',
  59  |         args: [
  60  |           `--disable-extensions-except=${EXTENSION_PATH}`,
  61  |           `--load-extension=${EXTENSION_PATH}`,
  62  |         ],
  63  |       });
  64  |       // 哨兵页：任何时刻至少保留一个页面，窗口不归零（见 closeTestPages 注释）
  65  |       const sentinel = await context.newPage();
> 66  |       await sentinel.goto(SENTINEL_URL);
      |                      ^ Error: page.goto: net::ERR_CONNECTION_REFUSED at http://127.0.0.1:8899/index.html
  67  |       try {
  68  |         await use(context);
  69  |       } finally {
  70  |         await context.close();
  71  |         await fs.rm(userDataDir, { recursive: true, force: true }).catch(() => {});
  72  |       }
  73  |     },
  74  |     { scope: 'worker', timeout: 0 },
  75  |   ],
  76  | 
  77  |   context: async ({ extensionContext }, use) => use(extensionContext),
  78  | 
  79  |   serviceWorker: async ({ context }, use) => {
  80  |     // MV3 SW 会被 Chrome 回收后自动重启（有头模式关全部页面时更易触发；
  81  |     // 无头从不回收所以不复现）。serviceWorkers() 可能短暂残留已终止的旧实例，
  82  |     // 盲取 [0] 会拿到死目标——从最新往回探活，取第一个活着的
  83  |     const pick = async () => {
  84  |       const list = context.serviceWorkers();
  85  |       for (let i = list.length - 1; i >= 0; i--) {
  86  |         try {
  87  |           await list[i].evaluate(() => 1);
  88  |           return list[i];
  89  |         } catch { /* 已终止，继续找 */ }
  90  |       }
  91  |       return null;
  92  |     };
  93  |     let worker = await pick();
  94  |     if (!worker) worker = await context.waitForEvent('serviceworker');
  95  |     // 测试钩子 A：注入 mock 桥端口 + 宿主安装状态，get-bridge-port 将直返二者。
  96  |     // testHostStatus 缺省 installed（测试环境宿主视作在册）；未安装引导用例自行覆盖
  97  |     await worker.evaluate(
  98  |       (port) => (globalThis as { chrome: { storage: { session: { set: (o: object) => Promise<void> } } } })
  99  |         .chrome.storage.session.set({ testBridgePort: port, testHostStatus: 'installed' }),
  100 |       MOCK_PORT,
  101 |     );
  102 |     await use(worker);
  103 |   },
  104 | 
  105 |   extensionId: async ({ serviceWorker }, use) => {
  106 |     await use(new URL(serviceWorker.url()).host);
  107 |   },
  108 | });
  109 | 
  110 | export const expect = base.expect;
  111 | 
```