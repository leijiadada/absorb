// 真实扩展进程 → 桌面桥 → 已安装 RapidOCR。仅读取测试副本，不打开 file:// 浏览器页面。
import { test, expect } from '../fixtures/extension.fixture';
import fs from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const projectRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../../..');

test.use({ trace: 'off' });
// 运行前设置 ABSORB_OCR_LIVE=1 和 ABSORB_OCR_PDF（本机扫描 PDF 路径）。
test.skip(process.platform !== 'win32' || !process.env.ABSORB_OCR_LIVE || !process.env.ABSORB_OCR_PDF,
  'Windows 上显式启用真实 OCR 测试并提供扫描 PDF');

test('真实扩展 OCR 状态、提交和进度流', async ({ context, serviceWorker, extensionId }) => {
  test.setTimeout(180_000);
  const source = process.env.ABSORB_OCR_PDF!;
  const pdf = path.join(projectRoot, 'tmp/ocr-extension-live.pdf');
  await fs.mkdir(path.dirname(pdf), { recursive: true });
  await fs.copyFile(source, pdf);
  try {
    const root = path.join(process.env.APPDATA!, 'absorb-agent');
    const port = Number((await fs.readFile(path.join(root, 'bridge.port'), 'utf8')).trim());
    const token = (await fs.readFile(path.join(root, 'bridge.token'), 'utf8')).trim();
    if (process.env.ABSORB_OCR_NATIVE_BRIDGE) {
      await serviceWorker.evaluate(async () => {
        await (globalThis as any).chrome.storage.session.remove(['testBridgePort', 'testBridgeToken', 'testHostStatus']);
      });
    } else {
      await serviceWorker.evaluate(async ({ port, token }) => {
        await (globalThis as any).chrome.storage.session.set({ testBridgePort: port, testBridgeToken: token, testHostStatus: 'installed' });
      }, { port, token });
    }
    const page = await context.newPage();
    page.on('requestfailed', req => console.log('requestfailed', new URL(req.url()).pathname, req.failure()?.errorText));
    await page.goto(`chrome-extension://${extensionId}/sidepanel/sidepanel.html`);
    if (process.env.ABSORB_OCR_BREAK_SSE) {
      await page.route('**/api/page/prepare/jobs/*/events', route => route.abort('failed'));
    }
    const result = await page.evaluate(async (url) => {
      const api = await import('/sidepanel/js/extension-api.js');
      const report: any = { stage: 'status', events: [] };
      try {
        report.status = await api.getOCRStatus();
        report.prepare = await api.prepareDocument(url, '真实扩展 OCR 验证');
        report.stage = 'submit';
        report.job = await api.submitDocumentOCR(url, '真实扩展 OCR 验证', '1-20');
        report.stage = 'stream';
        let cancel: Promise<any> | undefined;
        report.canceled = await api.streamDocumentOCR(report.job.jobId, (s: any) => {
          report.events.push(s);
          if (s.donePages >= 3 && !cancel) cancel = api.cancelDocumentOCR(report.job.jobId);
        });
        if (cancel) await cancel;
        report.resume = await api.submitDocumentOCR(url, '真实扩展 OCR 验证', '1-20');
        report.final = await api.streamDocumentOCR(report.resume.jobId, (s: any) => report.events.push(s));
        report.more = await api.submitDocumentOCR(url, '真实扩展 OCR 验证', '18-22');
        report.incremental = await api.streamDocumentOCR(report.more.jobId, (s: any) => report.events.push(s));
        report.stage = 'ask';
        const { callAgent } = await import('/sidepanel/js/net.js');
        report.answer = '';
        report.ask = await callAgent('根据已识别文档，用三点概括目前可以确认的内容，不要补充未识别内容。', [], '',
          (token: string) => { report.answer += token; }, () => {}, undefined, undefined,
          { url, title: '真实扩展 OCR 验证', documentId: report.incremental.result.documentId });
        report.stage = 'done';
      } catch (e) {
        report.error = { name: (e as Error).name, message: (e as Error).message };
      }
      return report;
    }, pathToFileURL(pdf).href);
    console.log(JSON.stringify({ stage: result.stage, error: result.error, events: result.events.length, final: result.final?.phase }));
    result.source = source;
    await fs.writeFile(path.join(projectRoot, 'tmp/ocr-extension-live.json'), JSON.stringify(result, null, 2));
    expect(result.error).toBeUndefined();
    expect(result.stage).toBe('done');
    expect(result.final.phase).toBe('done');
    expect(result.final.result.charCount).toBeGreaterThan(1000);
    expect(result.prepare.status).toBe('no_text');
    expect(result.canceled.phase).toBe('canceled');
    expect(result.final.cachedPages).toBeGreaterThanOrEqual(3);
    expect(result.incremental.cachedPages).toBe(3);
    expect(result.incremental.result.recognizedPages).toBe('1-22');
    expect(result.answer.length).toBeGreaterThan(100);
    expect(result.ask.broken).not.toBe(true);
    expect(result.events.length).toBeGreaterThan(0);
  } finally {
    await fs.rm(pdf, { force: true }).catch(() => {});
  }
});
