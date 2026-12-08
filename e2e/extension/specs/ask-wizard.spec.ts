// ask_user 逐题向导卡片：挂起（ask_user 事件 + done pending）→ 单题呈现 →
// 前进/回退 → 末题统一提交 → /api/ask/answer 续答进新气泡。覆盖：必答禁用、
// 多选拼接、非必答跳过占位、回退保留答案、连环追问、等待期取消不上送。
// SSE 协议以 net.js 解析器为准；续答剧本经 /__answer-script 按调用次序消费。
import { test, expect, MOCK_PORT, closeTestPages, type Page, type BrowserContext, type Worker } from '../fixtures/extension.fixture';

const MOCK_BASE = `http://127.0.0.1:${MOCK_PORT}`;

// 向 mock 桥写入挂起轮 SSE 脚本（node 侧 fetch）
async function setAskScript(events: unknown[] | null) {
  const resp = await fetch(`${MOCK_BASE}/__ask-script`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(events),
  });
  expect(resp.ok).toBe(true);
}

// 向 mock 桥写入续答剧本队列：每个元素是 /api/ask/answer 一次调用的事件序列
async function setAnswerScript(scripts: unknown[][] | null) {
  const resp = await fetch(`${MOCK_BASE}/__answer-script`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(scripts === null ? null : { scripts }),
  });
  expect(resp.ok).toBe(true);
}

async function openSidepanel(context: BrowserContext, serviceWorker: Worker) {
  const page = await context.newPage();
  await page.goto(`chrome-extension://${new URL(serviceWorker.url()).host}/sidepanel/sidepanel.html`);
  await expect(page.locator('#questionInput')).toBeVisible();
  // init 是异步的：以就绪标记为屏障，避免 fill 与初始化竞态
  await expect(page.locator('body')).toHaveAttribute('data-panel-ready', '1', { timeout: 15_000 });
  return page;
}

// 输入问题并点击发送
async function ask(page: Page, question: string) {
  await page.locator('#questionInput').fill(question);
  const askBtn = page.locator('#askBtn');
  await expect(askBtn).toBeEnabled();
  await askBtn.click();
}

// 挂起轮脚本：三题覆盖三种交互形状与两种选项形态
// （q1 对象形态带副标题 / q2 纯字符串数组多选必答 / q3 非必答文本）
const QUESTIONS = [
  {
    id: 'q1', question: '希望如何处理这篇内容？', required: true,
    options: [
      { label: 'A. 快速总结', description: '提取核心观点，快速了解内容' },
      { label: 'B. 深入讲解', description: '梳理逻辑、论点、证据和结论' },
    ],
  },
  { id: 'q2', question: '需要包含哪些要素？（可多选）', required: true, multi: true, options: ['要点', '例子', '出处'] },
  { id: 'q3', question: '还有其他补充要求吗？', required: false },
];
const ASK_SCRIPT = [
  { type: 'session', sessionId: 'mock-session-ask' },
  { type: 'ask_user', ticketId: 'ticket-wiz-1', kind: 'clarify', questions: QUESTIONS },
  { done: true, pending: true, requestId: '' },
];

test.describe('ask_user 逐题向导', () => {
  let sidepanel: Page;

  test.beforeEach(async ({ context, serviceWorker }) => {
    await serviceWorker.evaluate(async () => {
      await (globalThis as { chrome: any }).chrome.storage.local.clear();
    });
    await setAskScript(null);
    await setAnswerScript(null);
    sidepanel = await openSidepanel(context, serviceWorker);
  });

  test.afterEach(async ({ context }) => {
    await setAskScript(null);
    await setAnswerScript(null);
    await closeTestPages(context);
  });

  test('向导全链路：必答禁用 → 多选拼接 → 回退保留 → 跳过占位 → 提交续答', async () => {
    await setAskScript(ASK_SCRIPT);
    await setAnswerScript([
      [{ type: 'token', content: '已收到你的回答。' }, { done: true, requestId: 'mock-req-a1' }],
    ]);
    await ask(sidepanel, '把这篇内容做成学习材料');

    const card = sidepanel.locator('.ask-card-wizard');
    await expect(card).toBeVisible();
    await expect(card.locator('.ask-card-title')).toHaveText('Absorb 想确认一些信息');
    await expect(card.locator('.ask-card-modify-hint')).toHaveText('可随时返回修改');
    await expect(card.locator('.ask-progress-count')).toHaveText('1 / 3');
    await expect(card.locator('.ask-progress-seg')).toHaveCount(3);
    // 题干同时在气泡定格（多题编号列表经 markdown 渲染为 ol），刷新后气泡持久语义不变
    await expect(
      sidepanel.locator('.msg.assistant').filter({ hasText: '希望如何处理这篇内容？' }).first(),
    ).toBeVisible();
    await expect(
      sidepanel.locator('.msg.assistant').first().locator('ol li'),
    ).toHaveCount(3);

    // q1 必答单选：未答禁用前进，点选不自动跳题；对象形态选项渲染灰色副标题
    const next = card.locator('.ask-card-navbtn.primary');
    await expect(next).toBeDisabled();
    await expect(card.locator('.ask-card-required')).toHaveText('必答');
    await expect(
      card.locator('.ask-card-opt', { hasText: 'A. 快速总结' }).locator('.ask-card-opt-desc'),
    ).toHaveText('提取核心观点，快速了解内容');
    await card.locator('.ask-card-opt', { hasText: 'A. 快速总结' }).click();
    await expect(next).toBeEnabled();
    await next.click();

    // q2 必答多选：未选禁用前进；点两个选项（toggle 态）
    await expect(card.locator('.ask-card-label')).toHaveText('第 2 题');
    await expect(card.locator('.ask-progress-count')).toHaveText('2 / 3');
    await expect(next).toBeDisabled();
    await card.locator('.ask-card-opt', { hasText: '要点' }).click();
    await card.locator('.ask-card-opt', { hasText: '例子' }).click();
    await expect(next).toBeEnabled();

    // 回退保留：q1 已选态还原；再前进 q2 多选已选态还原
    await card.locator('.ask-card-navbtn:not(.primary)').click();
    await expect(card.locator('.ask-card-label')).toHaveText('第 1 题');
    await expect(card.locator('.ask-card-opt.active')).toHaveCount(1);
    await card.locator('.ask-card-navbtn.primary').click();
    await expect(card.locator('.ask-card-opt.active')).toHaveCount(2);
    await next.click();

    // q3 非必答文本：无必答徽标、可留空跳过，末题按钮切"提交回答"
    await expect(card.locator('.ask-card-label')).toHaveText('第 3 题');
    await expect(card.locator('.ask-progress-count')).toHaveText('3 / 3');
    await expect(card.locator('.ask-card-required')).toHaveCount(0);
    await expect(card.locator('.ask-card-skiphint')).toBeVisible();
    await expect(next).toBeEnabled();
    await expect(next).toHaveText('提交回答');
    await next.click();

    // 续答流进新气泡，卡片移除
    await expect(
      sidepanel.locator('.msg.assistant').filter({ hasText: '已收到你的回答。' }),
    ).toBeVisible();
    await expect(sidepanel.locator('.ask-card-wizard')).toHaveCount(0);

    // 上送断言：答案全覆盖、多选拼接、跳过占位（服务端全覆盖校验的前提）
    const { lastAnswer } = await sidepanel.evaluate(async (base) => {
      return await (await fetch(`${base}/__last-answer`)).json();
    }, MOCK_BASE);
    expect(lastAnswer.ticketId).toBe('ticket-wiz-1');
    expect(lastAnswer.answers).toEqual([
      { questionId: 'q1', answer: 'A. 快速总结' },
      { questionId: 'q2', answer: '要点、例子' },
      { questionId: 'q3', answer: '（未回答）' },
    ]);
  });

  test('连环追问：续答轮再次提问 → 单题卡片（无进度条）→ 二次提交', async () => {
    await setAskScript(ASK_SCRIPT);
    await setAnswerScript([
      // 第一轮续答以再次提问终止（连环）
      [
        { type: 'ask_user', ticketId: 'ticket-wiz-2', kind: 'clarify',
          questions: [{ id: 'q2a', question: '偏好哪种讲法？', options: ['对照讲解', '案例切入'] }] },
        { done: true, pending: true },
      ],
      // 第二轮续答正常收尾
      [{ type: 'token', content: '连环结束。' }, { done: true, requestId: 'mock-req-a2' }],
    ]);
    await ask(sidepanel, '连环场景');

    // 走完第一张卡（q1 单选 → q2 多选 → q3 跳过提交）
    const card = sidepanel.locator('.ask-card-wizard');
    await card.locator('.ask-card-opt', { hasText: 'A. 快速总结' }).click();
    await card.locator('.ask-card-navbtn.primary').click();
    await card.locator('.ask-card-opt', { hasText: '要点' }).click();
    await card.locator('.ask-card-navbtn.primary').click();
    await card.locator('.ask-card-navbtn.primary').click();

    // 连环卡：单题无进度条、无上一题，直接提交
    await expect(card).toBeVisible();
    await expect(card.locator('.ask-progress-bar')).toHaveCount(0);
    await expect(card.locator('.ask-card-label')).toHaveText('第 1 题');
    await expect(card.locator('.ask-card-qtext')).toHaveText('偏好哪种讲法？');
    await expect(card.locator('.ask-card-navbtn:not(.primary)')).toHaveCount(0);
    await expect(card.locator('.ask-card-navbtn.primary')).toHaveText('提交回答');
    await card.locator('.ask-card-opt', { hasText: '案例切入' }).click();
    await card.locator('.ask-card-navbtn.primary').click();

    // 二次续答收尾，链上两个气泡
    await expect(
      sidepanel.locator('.msg.assistant').filter({ hasText: '连环结束。' }),
    ).toBeVisible();
    await expect(sidepanel.locator('.ask-card-wizard')).toHaveCount(0);

    // 第二轮 ticket 与答案上送
    const { lastAnswer } = await sidepanel.evaluate(async (base) => {
      return await (await fetch(`${base}/__last-answer`)).json();
    }, MOCK_BASE);
    expect(lastAnswer.ticketId).toBe('ticket-wiz-2');
    expect(lastAnswer.answers).toEqual([{ questionId: 'q2a', answer: '案例切入' }]);
  });

  test('等待期取消：点停止 → 卡片移除不续答，部分答案不上送', async () => {
    await setAskScript(ASK_SCRIPT);
    await ask(sidepanel, '取消场景');

    const card = sidepanel.locator('.ask-card-wizard');
    await expect(card).toBeVisible();
    // 已答一题再取消：部分答案绝不提交
    await card.locator('.ask-card-opt', { hasText: 'A. 快速总结' }).click();
    await sidepanel.locator('#askBtn').click();

    await expect(sidepanel.locator('.stop-mark')).toHaveText('⏹ 已停止');
    await expect(card).toHaveCount(0);
    const { lastAnswer } = await sidepanel.evaluate(async (base) => {
      return await (await fetch(`${base}/__last-answer`)).json();
    }, MOCK_BASE);
    expect(lastAnswer).toBeNull();
  });
});
