// Absorb 阅读助手 - 对话流程层
// 职责：提问提交、流式回答编排（思考块/token/断流重试）、划词积压处理、轮数软提示
import {
  state, getStreaming, setStreaming, saveState,
  currentSession, newSession, consumePendingQuotes, composerAssets, clearComposerAssets,
  hasVisionModel, markImageUnsupported
} from './state.js';
import { callAgent, callAgentAnswer, cancelRun, classifyNetError, requestCancel } from './net.js';
import { t } from './i18n.js';
import { getHost } from './host/index.js';
import { getAppExtras } from './extras.js';
import { evaluateSessionForDocument } from './session-owner.js';
import {
  els, buildMsgNode, createProcessStepEl, formatProcessSec, formatProcessSummary,
  renderMarkdown, renderAssistantContent, decorateMermaid, renderComposerChips, appendNewQuoteChip, chipText, updatePlaceholder,
  renderMessages, renderHistoryList, serializeComposer, syncDraft,
  scrollToBottom, isNearBottom, updateScrollBottomBtn, updateAskBtn, attachMsgActions, showToast, hideToast
} from './render.js';






let _submitLockOwner = null;
let _submitSeq = 0;
let _activeRequest = null;
let _requestSeq = 0;
const _cancelPendingSessions = new Map();
const CANCEL_SESSION_WAIT_MS = 1500;

function beginSubmission() {
  if (_submitLockOwner !== null || getStreaming()) return null;
  const token = ++_submitSeq;
  _submitLockOwner = token;
  return token;
}

function endSubmission(token) {
  if (token === undefined || _submitLockOwner !== token) return;
  _submitLockOwner = null;
}

export function isSubmitting() {
  return _submitLockOwner !== null || getStreaming();
}

export function isSessionCancelPending(sessionId) {
  return !!sessionId && _cancelPendingSessions.has(sessionId);
}

async function readDocumentIdentity(host) {
  try {
    if (host && host.document && typeof host.document.getIdentity === 'function') {
      return await host.document.getIdentity();
    }
  } catch {
    return null;
  }
  return null;
}

function uploadMirrorIfEnabled(s) {
  if (!getHost().capabilities.historySync) return;
  const extras = getAppExtras();
  if (typeof extras.uploadMirror === 'function') extras.uploadMirror(s);
}

function pickSessionForIdentity(identity) {
  const current = currentSession();
  const verdict = evaluateSessionForDocument(current, identity);
  const blockedByCancel = !!(current && verdict.reuse && current.sessionId
    && _cancelPendingSessions.has(current.sessionId));
  if (current && verdict.reuse && !blockedByCancel) {
    if (verdict.binding) current.documentBinding = verdict.binding;
    return { session: current, replaced: false };
  }
  const s = newSession();
  if (verdict.binding) s.documentBinding = verdict.binding;
  return { session: s, replaced: !!current };
}

function abortRequest(req) {
  if (!req || !req.abort) return;
  try {
    req.abort.abort();
  } catch {
    // 已中止时忽略
  }
}

function startTrackedCancel(req, reason) {
  if (!req || !req.sessionId) return null;
  if (req.cancelPromise) return req.cancelPromise;
  const sessionId = req.sessionId;
  req.cancelStatus = 'pending';
  const promise = requestCancel(sessionId)
    .then((res) => {
      const confirmed = !!(res && res.status === 'confirmed');
      req.cancelStatus = confirmed ? 'confirmed' : 'unconfirmed';
      if (!confirmed && reason === 'stop') {
        showToast({ text: t('wps.cancelUnconfirmed'), variant: 'warn' });
      }
      return res || { status: 'unconfirmed' };
    })
    .catch(() => {
      req.cancelStatus = 'unconfirmed';
      if (reason === 'stop') {
        showToast({ text: t('wps.cancelUnconfirmed'), variant: 'warn' });
      }
      return { status: 'unconfirmed' };
    })
    .finally(() => {
      if (_cancelPendingSessions.get(sessionId) === promise) {
        _cancelPendingSessions.delete(sessionId);
      }
    });
  _cancelPendingSessions.set(sessionId, promise);
  req.cancelPromise = promise;
  return promise;
}

function triggerTrackedCancel(req, reason) {
  if (!req || req.cancelDone) return;
  req.cancelDone = true;
  if (req.cancelWaitTimer) {
    clearTimeout(req.cancelWaitTimer);
    req.cancelWaitTimer = null;
  }
  startTrackedCancel(req, reason);
  abortRequest(req);
}

function scheduleTrackedCancel(req, reason) {
  if (!req || req.cancelDone) return;
  if (req.sessionId) {
    triggerTrackedCancel(req, reason);
    return;
  }
  if (req.cancelWaitTimer) return;
  req.cancelWaitTimer = setTimeout(() => {
    req.cancelWaitTimer = null;
    if (req.sessionId) {
      triggerTrackedCancel(req, reason);
      return;
    }
    if (!req.cancelDone) {
      req.cancelDone = true;
      req.cancelStatus = 'unconfirmed';
      if (reason === 'stop') {
        showToast({ text: t('wps.cancelUnconfirmed'), variant: 'warn' });
      }
    }
    abortRequest(req);
  }, CANCEL_SESSION_WAIT_MS);
}

// 流式渲染节流间隔：每 token 全量重渲 markdown 是 O(n²)，合帧后渲染频率与 token 速率解耦
const STREAM_RENDER_INTERVAL_MS = 80;

// ask_user 连环链上限：一条用户消息触发的 pending 轮数（澄清提示词预算 2 轮 +
// 确认类单题余量），达上限不再弹卡，防模型无限追问
const MAX_PENDING_CHAIN = 4;

// 划词消费与 UI 落框互斥单元：submitQuestion 开头等待 _consumeInFlight 清空，
// 防止消费链 saveState 窗口内提交导致输入框 chip 与 session.quotes 竞态错位。
let _consumeInFlight = null;

export function consumeAndRenderChips() {
  const run = async () => {
    const fresh = await consumePendingQuotes();
    if (fresh && fresh.length) {
      fresh.forEach((q) => appendNewQuoteChip(q));
      const caps = getHost().capabilities;
      if (caps.pageImages || caps.webChips) {
        const extras = getAppExtras();
        if (typeof extras.onQuotesConsumed === 'function') extras.onQuotesConsumed(fresh);
      }
      renderMessages();
      renderHistoryList();
      updatePlaceholder();
    }
    return fresh;
  };
  const prev = _consumeInFlight || Promise.resolve();
  const p = prev.then(run, run); // 已有消费在跑：排队其后，不丢本次触发
  _consumeInFlight = p;
  p.finally(() => { if (_consumeInFlight === p) _consumeInFlight = null; });
  return p;
}

// ---------- Ask flow ----------
export async function submitQuestion() {
  console.log('[Absorb] submitQuestion 触发, isStreaming =', getStreaming());
  const token = beginSubmission();
  if (!token) return { ok: false, reason: 'busy' };
  try {
  // 提交互斥：等待进行中的划词消费链（含 chip 落框）结束再 extract。
  // while 防等待期间又有新消费入链；等待通常仅为一次 storage IPC（几十 ms）
  while (_consumeInFlight) {
    await _consumeInFlight;
  }
  const { text, refs } = serializeComposer();
  // 图片资产（内存态，不进输入框序列化）：本轮回传，提交后清空
  const images = composerAssets.slice();
  // 无任何内容（无文本、无标签、无图片）→ 忽略。
  // 注意：不可因 text 为空就直接 return——只附图片（未输入文字）也必须能提交
  // 空内容判定剥离两类占位符：[[n]] 划词引用与 [[absorb-image:id]] 图片引用
  // （图片引用是否有效由 images 数组定，文本为空但仅附图片也必须能提交）
  const bodyText = String(text || '').replace(/\[\[\d+\]\]/g, '').replace(/\[\[absorb-image:[^\]]*\]\]/g, '').trim();
  if (!bodyText && refs.length === 0 && images.length === 0) {
    console.log('[Absorb] submitQuestion: 内容为空，跳过');
    return { ok: false, reason: 'empty' };
  }
  getHost().events.notifyAsked?.(); // 提问已成立：隐藏当前页建议 chips，换页后按新页重新出现
  // 仅附图片、未输入文字时，补一条默认指令，避免把空问题发给模型
  const DEFAULT_IMAGE_PROMPT = '请解读图片内容';
  const questionText = (!bodyText && refs.length === 0 && images.length > 0) ? DEFAULT_IMAGE_PROMPT : text;
  // 由 session.quotes 按标签输入顺序选出本次引用的完整数据（附 seq）
  const sCur = currentSession();
  const byId = new Map(((sCur && sCur.quotes) || []).map((q) => [String(q.id), q]));
  const refQuotes = [];
  for (let i = 0; i < refs.length; i++) {
    const q = byId.get(String(refs[i]));
    if (q) refQuotes.push({ seq: i + 1, ...q });
  }
  // 发送用：保留内部占位符 [[seq]]，供后端关联编号
  const sendQ = questionText;
  // 展示用：同样保留占位符——气泡渲染时由 buildMsgNode 按消息快照把 [[n]] 行内还原为只读标签
  // （与提问框视觉一致）。此处若先替换成文字，渲染层就再也拿不到标签位置了
  const displayQ = questionText;
  const compareItemId = (els.questionInput.dataset && els.questionInput.dataset.compareItemId || '').trim();
  if (els.questionInput.dataset) delete els.questionInput.dataset.compareItemId;
  els.questionInput.textContent = '';
  syncDraft(); // 提交后输入框已清，草稿同步清空
  updateAskBtn();
  // 清空图片附件（已拷贝进 images 随请求发送，不持久化）
  clearComposerAssets();
  if (getHost().capabilities.imageAttach) {
    const extras = getAppExtras();
    if (typeof extras.renderAttachments === 'function') extras.renderAttachments();
  }
  updateAskBtn();
  // 按当前文档归属选择会话；无法匹配时新建会话并绑定当前文档
  const host = getHost();
  const identity = await readDocumentIdentity(host);
  const picked = pickSessionForIdentity(identity);
  const s = picked.session;
  // 提交时经宿主采集当前页/文档上下文
  const page = await host.document.getActivePage();
  // 页面正文配图随问发送：手动已带图时不叠加，避免稀释用户挑选的附件；下载失败静默降级
  let sendImages = images;
  if (!images.length && host.capabilities.pageImages && hasVisionModel() && page && Array.isArray(page.images) && page.images.length) {
    const extras = getAppExtras();
    const autoAssets = typeof extras.collectPageImages === 'function'
      ? await extras.collectPageImages(page, images.length)
      : [];
    if (Array.isArray(autoAssets) && autoAssets.length) {
      sendImages = images.concat(autoAssets);
      showToast({ text: t('ui.pageImagesAttached', { n: autoAssets.length }) });
    }
  }
  await runConversationOn(s, displayQ, sendQ, refQuotes, page, sendImages, { compareItemId });
  return { ok: true };
  } finally {
    endSubmission(token);
  }
}

export function startFullDocument(instanceId) {
  const token = beginSubmission();
  if (!token) {
    return Promise.resolve({ ok: false, reason: 'busy' });
  }
  return (async () => {
    let handedOff = false;
    try {
      while (_consumeInFlight) {
        await _consumeInFlight;
      }
      const host = getHost();
      if (!instanceId) return { ok: false, reason: 'no-document' };
      let page = null;
      try {
        page = await host.document.getActivePage({ kind: 'full', instanceId });
      } catch {
        page = null;
      }
      if (!page || !page.pageMd) return { ok: false, reason: 'no-document' };
      const identity = await readDocumentIdentity(host);
      if (identity?.instanceId !== instanceId) return { ok: false, reason: 'no-document' };
      const picked = pickSessionForIdentity(identity);
      const question = t('wps.understandFullPrompt');
      const done = runConversationOn(picked.session, question, question, [], page, [], { preserveComposer: true })
        .catch((e) => {
          console.error('[Absorb] 全文提交失败:', e);
        })
        .finally(() => {
          endSubmission(token);
        });
      handedOff = true;
      return { ok: true, done };
    } finally {
      if (!handedOff) endSubmission(token);
    }
  })();
}

export async function submitFullDocument(instanceId) {
  const res = await startFullDocument(instanceId);
  if (res && res.done) await res.done;
  return { ok: !!(res && res.ok), reason: res && res.reason };
}

// 把问题推进会话并触发流式回答
// 微信引用语义:提交时快照引用的多个标签到该条 user 消息,随后清空 s.quotes;
// 追问上下文由 Go 端 RecentReferenceMaterial 从 SQLite 兜底重申,不依赖前端 context
async function runConversationOn(s, displayQ, sendQ, refQuotes, page, images, opts) {
  const preserveComposer = !!(opts && opts.preserveComposer);
  const compareItemId = (opts && opts.compareItemId) ? String(opts.compareItemId).trim() : '';
  // 引用摘要快照（剥离 pageMd 防 storage 膨胀），供历史渲染与知识保存组装来源
  const ctxDisplay = refQuotes.map((q) => ({ text: q.text, url: q.url || '' }));
  // 存尺寸 + 192px 持久化缩略 + 内存态原图 full（saveState 剥离 full 不落 storage）
  const msgImages = (Array.isArray(images) && images.length)
    ? images.map((m) => ({ id: m.id, alt: m.alt, source: m.source, w: m.w, h: m.h, thumb: m.thumb, full: m.dataUrl }))
    : undefined;
  s.messages.push({
    role: 'user', content: displayQ, ts: Date.now(),
    context: {
      quotes: ctxDisplay,
      // 页面定位供知识保存来源回链；pageMd 不落 storage
      page: page && page.url ? { url: page.url, title: page.title || '' } : undefined
    },
    images: msgImages
  });
  s.updatedAt = Date.now();
  if (!preserveComposer) {
    s.quotes = [];
    renderComposerChips();
  }
  renderMessages();
  await saveState();
  const outcome = await streamAssistantReply(s, displayQ, sendQ, refQuotes, page, images, compareItemId);
  if (outcome && outcome.invalidated) return { invalidated: true };
  s.updatedAt = Date.now();
  await saveState();
  // 桌面端镜像上传（成功/停止/断流各路径都收敛到这里）：全量幂等覆盖，失败静默自愈
  uploadMirrorIfEnabled(s);
  return { invalidated: false };
}

// 流式接收并渲染助手回复；收到 phase 事件时定格当前气泡并开启新气泡。
export async function streamAssistantReply(s, question, sendQ, ctxQuotes, page, images, compareItemId = '') {
  const userMsg = s.messages[s.messages.length - 1];
  els.emptyTip.style.display = 'none';

  const req = {
    id: ++_requestSeq,
    abort: new AbortController(),
    session: s,
    sessionId: s.sessionId || '',
    invalidated: false,
    stopRequested: false,
    cancelStatus: '',
    cancelPromise: null,
    cancelWaitTimer: null,
    cancelDone: false
  };
  _activeRequest = req;
  const requestMsgs = [];
  const visible = () => _activeRequest === req && !req.invalidated;
  const stopRequestedOrInvalid = () => req.invalidated || req.stopRequested;
  const cleanupRequestMessages = () => {
    for (const msg of requestMsgs) {
      const idx = s.messages.indexOf(msg);
      if (idx >= 0) s.messages.splice(idx, 1);
    }
    requestMsgs.length = 0;
  };

  setStreaming(true);
  updateAskBtn();

  let cur = null;
  let renderTimer = null;
  try {
  // 当前流式气泡的可变状态（phase 事件切换时整体重建）
  // 过程块（1A+2A+3A）：流式期默认展开（内部限高 ~220px 自动滚底），实时展示多轮思考与
  // 工具步骤；首个正文 token 到达时自动折叠为单行摘要，之后用户随时可点开回看。
  const createBubble = () => {
    const msg = { role: 'assistant', content: '', reasoning: '', steps: [], processDurationMs: 0, ts: Date.now() };
    s.messages.push(msg);
    requestMsgs.push(msg);
    const node = buildMsgNode('assistant', '', true);
    els.messages.appendChild(node);
    const bubble = node.querySelector('.bubble');
    const caret = bubble.querySelector('.stream-caret');

    const reasoningEl = document.createElement('details');
    reasoningEl.className = 'reasoning is-live';
    reasoningEl.open = true; // 1A：流式期默认展开，出正文时自动折叠
    const reasoningSummary = document.createElement('summary');
    const summaryText = document.createElement('span');
    summaryText.className = 'reasoning-summary-text';
    summaryText.textContent = t('process.thinking');
    reasoningSummary.appendChild(summaryText);
    const timelineEl = document.createElement('div');
    timelineEl.className = 'process-timeline';
    reasoningEl.appendChild(reasoningSummary);
    reasoningEl.appendChild(timelineEl);
    node.insertBefore(reasoningEl, bubble);

    const b = {
      msg, node, bubble, caret,
      reasoningEl, reasoningSummary, summaryText, timelineEl,
      startedAt: Date.now(),
      liveTimer: null,
      activeToolLabel: '',
      toolStepEls: new Map(), // tool id -> { step, row, icon, label, dur }
      lastReasoningBody: null,
      userClosed: false,
      settled: false,
    };

    reasoningEl.addEventListener('toggle', () => {
      if (!b.settled) b.userClosed = !b.reasoningEl.open;
    });

    const ensureMounted = () => {
      if (!b.reasoningEl.isConnected) {
        b.node.insertBefore(b.reasoningEl, b.bubble);
      }
    };

    const refreshLiveSummary = () => {
      if (b.settled) return;
      const elapsedSec = Math.floor((Date.now() - b.startedAt) / 1000);
      if (b.activeToolLabel) {
        b.summaryText.textContent = elapsedSec > 0
          ? `${b.activeToolLabel}… ${elapsedSec}s`
          : `${b.activeToolLabel}…`;
      } else {
        b.summaryText.textContent = elapsedSec > 0
          ? t('process.thinkingFor', { sec: elapsedSec })
          : t('process.thinking');
      }
    };

    const startLiveTimer = () => {
      if (b.liveTimer) return;
      b.liveTimer = setInterval(refreshLiveSummary, 500);
    };
    const stopLiveTimer = () => {
      if (b.liveTimer) {
        clearInterval(b.liveTimer);
        b.liveTimer = null;
      }
    };
    startLiveTimer();

    const syncTimelineClass = () => {
      const hasTimeline = b.msg.steps.some((st) => st.type === 'tool') || b.msg.steps.length > 1;
      b.reasoningEl.classList.toggle('has-timeline', hasTimeline);
    };

    b.resumeLive = () => {
      ensureMounted();
      b.settled = false;
      b.reasoningEl.classList.add('is-live');
      if (!b.userClosed) b.reasoningEl.open = true;
      startLiveTimer();
      refreshLiveSummary();
    };

    b.appendReasoning = (chunk) => {
      if (!chunk) return;
      const stick = isNearBottom();
      if (b.settled) b.resumeLive();
      else ensureMounted();
      b.msg.reasoning += chunk;
      const last = b.msg.steps[b.msg.steps.length - 1];
      if (last && last.type === 'reasoning' && b.lastReasoningBody) {
        last.text += chunk;
        b.lastReasoningBody.textContent += chunk;
      } else {
        const step = { type: 'reasoning', text: chunk };
        b.msg.steps.push(step);
        const created = createProcessStepEl(step);
        b.lastReasoningBody = created.body;
        b.timelineEl.appendChild(created.row);
        syncTimelineClass();
      }
      if (b.reasoningEl.open) {
        b.timelineEl.scrollTop = b.timelineEl.scrollHeight;
      }
      if (stick) scrollToBottom();
    };

    b.handleToolEvent = (evt) => {
      if (!evt) return;
      const stick = isNearBottom();
      if (evt.type === 'tool_start') {
        if (b.settled) b.resumeLive();
        else ensureMounted();
        b.lastReasoningBody = null; // 封口前一段思考，下一轮自动开新段
        const step = {
          type: 'tool',
          id: evt.id || '',
          label: evt.label || '',
          status: 'running',
        };
        b.msg.steps.push(step);
        const created = createProcessStepEl(step);
        b.timelineEl.appendChild(created.row);
        if (step.id) b.toolStepEls.set(step.id, { step, ...created });
        b.activeToolLabel = step.label;
        syncTimelineClass();
        refreshLiveSummary();
      } else if (evt.type === 'tool_end') {
        const entry = evt.id ? b.toolStepEls.get(evt.id) : null;
        if (entry) {
          entry.step.status = evt.status === 'error' ? 'error' : 'ok';
          entry.step.label = evt.label || entry.step.label;
          entry.step.durationMs = typeof evt.durationMs === 'number' ? evt.durationMs : 0;
          entry.row.className = 'process-step step-tool status-' + entry.step.status;
          entry.icon.textContent = entry.step.status === 'error' ? '!' : '✓';
          entry.label.textContent = entry.step.label;
          entry.dur.textContent = entry.step.durationMs > 0 ? formatProcessSec(entry.step.durationMs) + 's' : '';
          b.toolStepEls.delete(evt.id);
        }
        // 若仍有其他并行工具在跑，状态头切换到最后一个在跑工具；否则回到思考态
        const remaining = [...b.toolStepEls.values()];
        b.activeToolLabel = remaining.length > 0 ? remaining[remaining.length - 1].step.label : '';
        refreshLiveSummary();
      }
      if (b.reasoningEl.open) {
        b.timelineEl.scrollTop = b.timelineEl.scrollHeight;
      }
      if (stick) scrollToBottom();
    };

    b.settleProcess = (interrupted = false) => {
      stopLiveTimer();
      if (b.toolStepEls.size > 0) {
        for (const entry of b.toolStepEls.values()) {
          if (interrupted) {
            entry.step.status = 'interrupted';
            entry.row.className = 'process-step step-tool status-interrupted';
            entry.icon.textContent = '×';
            entry.dur.textContent = t('process.stepInterrupted');
          } else {
            // 正常收尾兜底：若某步未收到 tool_end，不得留下永久加载转圈
            entry.step.status = 'ok';
            entry.row.className = 'process-step step-tool status-ok';
            entry.icon.textContent = '✓';
            entry.step.label = entry.step.label.replace(/^正在/, '已');
            entry.label.textContent = entry.step.label;
          }
        }
        b.toolStepEls.clear();
      }
      b.activeToolLabel = '';
      const wasSettled = b.settled;
      if (!wasSettled) {
        b.msg.processDurationMs = Math.max(0, Date.now() - b.startedAt);
        b.settled = true;
      }
      b.reasoningEl.classList.remove('is-live');
      if (b.msg.steps.length === 0) {
        b.reasoningEl.remove();
        return;
      }
      syncTimelineClass();
      b.summaryText.textContent = formatProcessSummary(b.msg.steps, b.msg.processDurationMs);
      if (!wasSettled) {
        b.reasoningEl.open = false; // 仅在进入正文/收尾瞬间自动折叠，不干扰用户后续手动展开
      }
    };

    return b;
  };
  cur = createBubble();
  scrollToBottom();

  // 节流渲染：token 只累积进 content，80ms 合帧刷一次 DOM。流式帧跳过 hljs 高亮
  // （opts.highlight=false，最重开销），流结束终帧 renderStream(true) 补上。
  // 三条结束路径（成功/停止/错误）都清掉挂起帧或各自渲染，旧内容帧不会回写覆盖
  const renderStream = (final = false) => {
    if (req.invalidated) return;
    // 粘底判定必须在 DOM 变更前采样：本帧渲染会让消息区长高，事后再测会把
    // "内容一帧长高超阈值"误判成用户上滑，跟随自此断开（高速流式长文的实际路径）
    const stick = isNearBottom();
    clearTimeout(renderTimer);
    renderTimer = null;
    // 助手正文统一走 renderAssistantContent：可视化块流式期显示占位，终帧解析渲染
    cur.bubble.textContent = '';
    cur.bubble.appendChild(renderAssistantContent(cur.msg.content, s.sessionId, { highlight: final, final }));
    if (cur.caret) cur.bubble.appendChild(cur.caret);
    if (stick) scrollToBottom();
    else updateScrollBottomBtn();
  };
  const scheduleStreamRender = () => {
    if (renderTimer || req.invalidated) return;
    renderTimer = setTimeout(() => renderStream(), STREAM_RENDER_INTERVAL_MS);
  };
  // phase 边界：定格当前气泡（终帧渲染、去光标/streaming 态）并开启新气泡
  const switchPhase = () => {
    if (req.invalidated) return;
    const stick = isNearBottom();
    cur.settleProcess(false);
    renderStream(true);
    cur.node.classList.remove('streaming');
    if (cur.caret) cur.caret.remove();
    if (cur.msg.content && cur.msg.content.trim()) {
      attachMsgActions(cur.node, cur.msg.content);
    }
    cur = createBubble();
    if (stick) scrollToBottom();
    else updateScrollBottomBtn();
  };
  // 智能粘底:每个 token 渲染时实时判断滚动位置——
  // 输出中途上滑超 80px 即停止跟随,滚回底部自动恢复;强制 reflow 每 token 本就发生(读 scrollHeight),无新增开销

  let streamResult = null;
  try {
    streamResult = await callAgent(sendQ, ctxQuotes, s.sessionId, (token) => {
      if (stopRequestedOrInvalid()) return;
      if (!cur.settled) cur.settleProcess(false);
      cur.msg.content += token;
      scheduleStreamRender();
    }, (reasoningChunk) => {
      if (stopRequestedOrInvalid()) return;
      cur.appendReasoning(reasoningChunk);
    }, req.abort.signal, (sid) => {
      if (!sid) return;
      req.sessionId = sid;
      if (!req.invalidated) s.sessionId = sid;
      if (stopRequestedOrInvalid() && !req.cancelDone) {
        if (getHost().capabilities.cancelIsolation) {
          triggerTrackedCancel(req, req.invalidated ? 'switch' : 'stop');
        } else {
          req.cancelDone = true;
          cancelRun(sid);
        }
      }
    }, page, images, () => {
      if (stopRequestedOrInvalid()) return;
      // 中断恢复编排（resume.go）：恢复轮续答结束，开启新气泡渲染用户问题轮
      switchPhase();
    }, compareItemId, (toolEvt) => {
      if (stopRequestedOrInvalid()) return;
      cur.handleToolEvent(toolEvt);
    });
  } catch (err) {
    cur.settleProcess(true);
    if (req.invalidated) {
      cleanupRequestMessages();
      clearTimeout(renderTimer);
      renderTimer = null;
      return { invalidated: true };
    }
    if (req.abort.signal.aborted) {
      // 主动停止:保留半截 content+reasoning,气泡尾部追加"已停止"标记(与刷新后 buildMsgNode 一致)
      cur.msg.stopped = true;
      renderStream(true); // 终帧:半截内容(带高亮)完整上屏,"已停止"标记才有正确落点
      const mark = document.createElement('span');
      mark.className = 'stop-mark';
      mark.textContent = t('buttons.stopped');
      cur.bubble.appendChild(mark);
    } else {
      // 连接拒绝/超时(已重试 3 次)、HTTP 错误 → 统一中文提示
      cur.msg.content = '⚠️ ' + classifyNetError(err);
      cur.bubble.innerHTML = renderMarkdown(cur.msg.content, s.sessionId);
      // 模型实际拒收图片（1210）时即时关闭视觉软闸，下次重开面板按 /api/capabilities 校准
      if (err && err.code === 'model.image_unsupported') {
        markImageUnsupported();
        if (getHost().capabilities.imageAttach) {
          const extras = getAppExtras();
          if (typeof extras.setImageGate === 'function') extras.setImageGate(hasVisionModel());
        }
      }
      // 连接类失败或端口探测判定桌面端未就绪 → 显示重连条
      if (err instanceof TypeError || (err && err.name === 'AbortError') ||
          (err && err.code === 'desktop.not_ready')) {
        els.reconnectBar.classList.add('error');
        els.reconnectBar.hidden = false;
        els.reconnectMsg.textContent = t('errors.testConnFailed');
      }
      // 错误路径无 token 触发滚动，补滚底让错误气泡进入视野
      scrollToBottom();
    }
  }
  // 清掉挂起的节流帧:错误路径已直渲错误文案,旧内容帧不得回写覆盖
  clearTimeout(renderTimer);
  renderTimer = null;
  if (req.invalidated) {
    cur.settleProcess(true);
    cleanupRequestMessages();
    return { invalidated: true };
  }
  // 终帧:流结束时代码块语法已完整,补一次带高亮的最终渲染(停止/错误路径已在 catch 内渲染)
  // 终帧前采样跟随状态:随后的渲染/附加条目都会长高,事后再测 isNearBottom 恒为 false;
  // 只有全程跟随流式输出的用户才需要补滚底(中途上滑阅读的不劫持滚动位置)
  const follow = isNearBottom();
  if (streamResult) {
    cur.settleProcess(false);
    renderStream(true);
    s.sessionId = streamResult.sessionId || s.sessionId;
    if (streamResult.pending && streamResult.askUser) {
      // ask_user 挂起：渲染逐题回答卡片，回答经 /api/ask/answer 续答
      let ask = streamResult.askUser;
      let chain = 0;
      let cardStopped = false; // 卡片等待期用户主动停止（不续答，气泡标记已停止）
      while (ask) {
        if (req.invalidated) {
          cur.settleProcess(true);
          cleanupRequestMessages();
          clearTimeout(renderTimer);
          renderTimer = null;
          return { invalidated: true };
        }
        cur.settleProcess(false);
        cur.msg.content = formatPendingQuestions(ask);
        renderStream(true);
        cur.node.classList.remove('streaming');
        if (cur.caret) cur.caret.remove();
        const answers = await waitAskAnswers(cur, ask, req.abort.signal);
        if (req.invalidated) {
          cleanupRequestMessages();
          clearTimeout(renderTimer);
          renderTimer = null;
          return { invalidated: true };
        }
        if (answers === null) {
          cardStopped = true;
          break;
        }
        chain++;
        cur = createBubble();
        let contResult = null;
        try {
          contResult = await callAgentAnswer(s.sessionId, ask.ticketId, answers,
            (token) => {
              if (stopRequestedOrInvalid()) return;
              if (!cur.settled) cur.settleProcess(false);
              cur.msg.content += token;
              scheduleStreamRender();
            },
            (rc) => {
              if (stopRequestedOrInvalid()) return;
              cur.appendReasoning(rc);
            },
            req.abort.signal,
            (toolEvt) => {
              if (stopRequestedOrInvalid()) return;
              cur.handleToolEvent(toolEvt);
            });
          cur.settleProcess(false);
          renderStream(true);
        } catch (err) {
          clearTimeout(renderTimer);
          renderTimer = null;
          cur.settleProcess(true);
          if (req.invalidated) {
            cleanupRequestMessages();
            clearTimeout(renderTimer);
            renderTimer = null;
            return { invalidated: true };
          }
          if (req.abort.signal.aborted) {
            cur.msg.stopped = true;
            renderStream(true);
            const mark = document.createElement('span');
            mark.className = 'stop-mark';
            mark.textContent = t('buttons.stopped');
            cur.bubble.appendChild(mark);
          } else {
            cur.msg.content = '⚠️ ' + classifyNetError(err);
            cur.bubble.innerHTML = renderMarkdown(cur.msg.content, s.sessionId);
            if (err instanceof TypeError || (err && err.name === 'AbortError') ||
                (err && err.code === 'desktop.not_ready')) {
              els.reconnectBar.classList.add('error');
              els.reconnectBar.hidden = false;
              els.reconnectMsg.textContent = t('errors.testConnFailed');
            }
          }
          break;
        }
        if (req.invalidated) {
          cleanupRequestMessages();
          clearTimeout(renderTimer);
          renderTimer = null;
          return { invalidated: true };
        }
        decorateMermaid(cur.bubble);
        if (contResult.pending && contResult.askUser) {
          cur.settleProcess(false);
          if (chain >= MAX_PENDING_CHAIN) {
            // 连环达上限：不再弹卡，气泡追加提示并终止（防模型无限追问）
            cur.msg.content += (cur.msg.content ? '\n\n' : '') + t('ask.chainLimit');
            renderStream(true);
            break;
          }
          ask = contResult.askUser; // 该气泡保持空 content，下一轮循环定格为续问题干
          continue;
        }
        if (contResult && contResult.broken) {
          streamResult = { ...streamResult, broken: true };
          ask = null;
          break;
        }
        // 正常收尾：挂接知识保存入口
        if (contResult.requestId && userMsg && userMsg.role === 'user' && getHost().capabilities.knowledge) {
          cur.msg.requestId = contResult.requestId;
          const extras = getAppExtras();
          if (typeof extras.attachKnowledgeToAssistant === 'function') {
            extras.attachKnowledgeToAssistant(cur.node, s, userMsg, cur.msg, null);
          }
        }
        ask = null;
      }
      if (cardStopped) {
        cur.msg.stopped = true;
        const mark = document.createElement('span');
        mark.className = 'stop-mark';
        mark.textContent = t('buttons.stopped');
        cur.bubble.appendChild(mark);
      }
    } else if (streamResult.requestId && userMsg && userMsg.role === 'user') {
      // done 携带 requestId（断流无此字段，天然不挂），写入消息快照并挂知识保存入口
      cur.msg.requestId = streamResult.requestId;
      if (getHost().capabilities.knowledge) {
        const extras = getAppExtras();
        if (typeof extras.attachKnowledgeToAssistant === 'function') {
          extras.attachKnowledgeToAssistant(cur.node, s, userMsg, cur.msg, streamResult.associations);
        }
      }
    }
  }
  if (req.invalidated) {
    cur.settleProcess(true);
    cleanupRequestMessages();
    return { invalidated: true };
  }
  const wasActive = _activeRequest === req;
  if (wasActive) {
    _activeRequest = null;
    setStreaming(false);
    updateAskBtn();
  }
  cur.node.classList.remove('streaming');
  const c = cur.node.querySelector('.stream-caret');
  if (c) c.remove();
  if (cur.msg.content && cur.msg.content.trim()) {
    attachMsgActions(cur.node, cur.msg.content);
  }
  // 流式结束：mermaid 代码块此时语法已完整，替换为 SVG 图（失败降级保持代码块）
  decorateMermaid(cur.bubble);
  // 终帧长高后补滚底（关联卡片/知识条/mermaid 插在末次 token 滚动之后）
  if (follow) scrollToBottom();
  else updateScrollBottomBtn();

  // 断流恢复:流中断开(未收到 done)→ 半截回答尾部提供手动重试。
  // 不自动重发(防消息重复/重复计费);重试移除半截 assistant 后原样重发该问题
  if (streamResult && streamResult.broken) {
    const bar = document.createElement('div');
    bar.className = 'retry-bar';
    const label = document.createElement('span');
    label.textContent = t('errors.streamBroken');
    const btn = document.createElement('button');
    btn.textContent = t('buttons.retry');
    btn.addEventListener('click', () => {
      const token = beginSubmission();
      if (!token) return;
      btn.disabled = true; // 防连点重复发送
      // 移除半截 assistant 消息(数据 + DOM),user 消息保留
      // （两阶段恢复下断流只会断在最后一轮，cur 即末条 assistant）
      const i = s.messages.indexOf(cur.msg);
      if (i >= 0) s.messages.splice(i, 1);
      cur.node.remove();
      // 原样重发（保留原图与 compareItemId，不重复 push user 消息）；重试不经 runConversationOn，需手动补传镜像
      streamAssistantReply(s, question, sendQ, ctxQuotes, page, images, userMsg, compareItemId).then(async (outcome) => {
        if (outcome && outcome.invalidated) return;
        await saveState();
        uploadMirrorIfEnabled(s); // 重试路径不经 runConversationOn 收尾，镜像同步在此补挂
      }).catch((e) => {
        console.error('[Absorb] 重试失败:', e);
      }).finally(() => {
        endSubmission(token);
      });
    });
    bar.appendChild(label);
    bar.appendChild(btn);
    cur.bubble.appendChild(bar);
  }
  // 流式结束后处理积压的划词（面板已打开时再次右键）：新标签逐条追加进输入框
  setTimeout(() => {
    if (getStreaming()) return;
    consumeAndRenderChips();
  }, 50);
  // 软提示：达到 50 轮后非阻塞提醒用户新建会话
  maybeWarnRounds(s);
  return { invalidated: false };
  } finally {
    clearTimeout(renderTimer);
    renderTimer = null;
    if (cur) {
      if (!cur.settled) cur.settleProcess(true);
      if (cur.node) {
        cur.node.classList.remove('streaming');
        const c = cur.node.querySelector('.stream-caret');
        if (c) c.remove();
      }
    }
    if (_activeRequest === req) {
      _activeRequest = null;
      setStreaming(false);
      updateAskBtn();
    }
  }
}

// 用户主动停止:
// 1) abort 本地 fetch,停止继续读取/渲染,气泡标记"已停止";
// 2) 调 /api/cancel 显式中断后端 run —— 后端已 DetachedCancel,不会随连接关闭被取消,
//    必须显式取消,否则任务会继续跑完。
// 不在 stopStreaming 改 UI,停止后的 UI 由 streamAssistantReply 的 catch 分支统一处理。
export function stopStreaming() {
  const req = _activeRequest;
  if (!req || !getStreaming() || req.stopRequested || req.invalidated) return;
  req.stopRequested = true;
  if (!getHost().capabilities.cancelIsolation) {
    abortRequest(req);
    const sid = req.sessionId || (currentSession() && currentSession().sessionId);
    if (sid) {
      req.cancelDone = true;
      cancelRun(sid);
    }
    return;
  }
  scheduleTrackedCancel(req, 'stop');
}

export function invalidateActiveRequestForDocumentSwitch() {
  const req = _activeRequest;
  if (!getHost().capabilities.cancelIsolation) {
    if (getStreaming()) stopStreaming();
    return;
  }
  _submitLockOwner = null;
  if (!req) return;
  req.invalidated = true;
  _activeRequest = null;
  if (getStreaming()) setStreaming(false);
  updateAskBtn();
  scheduleTrackedCancel(req, 'switch');
}

// ---------- ask_user 回答卡片 ----------
// formatPendingQuestions 提问气泡的正文：单题直出题干，多题编号列表。
function formatPendingQuestions(ask) {
  const qs = (ask.questions || []).map((q) => String(q.question || '').trim()).filter(Boolean);
  if (qs.length <= 1) return qs.join('');
  return qs.map((q, i) => `${i + 1}. ${q}`).join('\n');
}

// navChevron 导航按钮的左右箭头图标（SVG）
function navChevron(dir) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  svg.classList.add('ask-card-nav-icon');
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', dir === 'left'
    ? 'M15.41 7.41 14 6l-6 6 6 6 1.41-1.41L10.83 12z'
    : 'M8.59 16.59 10 18l6-6-6-6-1.41 1.41L13.17 12z');
  svg.appendChild(p);
  return svg;
}

// 在 dock 渲染逐题向导卡片并返回全部答案（按 questionId 对齐）；
// 非必答题留空时以"（未回答）"占位以满足服务端全覆盖校验；abortSignal 中断时返回 null。
function waitAskAnswers(cur, askUser, abortSignal) {
  return new Promise((resolve) => {
    const questions = Array.isArray(askUser && askUser.questions) ? askUser.questions : [];
    if (questions.length === 0 || (abortSignal && abortSignal.aborted)) {
      resolve(null);
      return;
    }
    // 每题答案容器：单选/文本存字符串，多选存选项集合；回退重渲染据此回填
    const values = new Map();    // questionId -> 文本或单选值
    const multiSets = new Map(); // questionId -> Set(已选选项)
    const isMulti = (q) => !!q.multi;
    // required 缺省视为必答（模型显式 required=false 才可跳过）
    const isRequired = (q) => q.required !== false;
    const answerOf = (q) => isMulti(q)
      ? [...(multiSets.get(q.id) || [])].join('、')
      : String(values.get(q.id) || '');
    const answered = (q) => answerOf(q).trim() !== '';

    let step = 0;
    let settled = false;

    const card = document.createElement('div');
    card.className = 'ask-card ask-card-wizard';

    const finish = (result) => {
      if (settled) return;
      settled = true;
      if (abortSignal) abortSignal.removeEventListener('abort', onAbort);
      card.remove();
      resolve(result);
    };
    const onAbort = () => finish(null);
    if (abortSignal) {
      if (abortSignal.aborted) finish(null);
      else abortSignal.addEventListener('abort', onAbort);
    }

    // 头部标题与进度区一次构建；题目区随步进整块重渲染
    const head = document.createElement('div');
    head.className = 'ask-card-head';
    const title = document.createElement('div');
    title.className = 'ask-card-title';
    const titleIcon = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    titleIcon.setAttribute('viewBox', '0 0 24 24');
    titleIcon.setAttribute('aria-hidden', 'true');
    titleIcon.classList.add('ask-card-title-icon');
    const iconPath = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    // 问号气泡：圆形对话泡 + 问号笔画
    iconPath.setAttribute('d', 'M12 2C6.48 2 2 6.02 2 11c0 2.9 1.57 5.48 4 7.14V22l3.6-2.02c.78.13 1.58.2 2.4.2 5.52 0 10-4.02 10-9.18S17.52 2 12 2zm.2 14.1h-2.4v-2.2h2.4v2.2zm2.06-5.28-.98.62c-.6.38-.86.72-.86 1.36h-2.2c0-1.32.62-2.12 1.66-2.76l.94-.58c.5-.3.78-.7.78-1.2 0-.7-.6-1.26-1.6-1.26-1.06 0-1.66.6-1.72 1.6h-2.2c.06-2.26 1.7-3.6 3.98-3.6 2.28 0 3.9 1.4 3.9 3.3 0 1.28-.62 2.16-1.7 2.82z');
    titleIcon.appendChild(iconPath);
    title.appendChild(titleIcon);
    const titleText = document.createElement('span');
    titleText.textContent = askUser.kind === 'confirm' ? t('ask.confirmTitle') : t('ask.cardTitle');
    title.appendChild(titleText);
    const hint = document.createElement('div');
    hint.className = 'ask-card-modify-hint';
    hint.textContent = t('ask.modifyHint');
    head.appendChild(title);
    head.appendChild(hint);
    card.appendChild(head);

    let segs = [];
    let progressCount = null;
    if (questions.length > 1) {
      const prog = document.createElement('div');
      prog.className = 'ask-card-progress';
      const progHead = document.createElement('div');
      progHead.className = 'ask-progress-head';
      const progLabel = document.createElement('span');
      progLabel.textContent = t('ask.progressLabel');
      progressCount = document.createElement('span');
      progressCount.className = 'ask-progress-count';
      progHead.appendChild(progLabel);
      progHead.appendChild(progressCount);
      const bar = document.createElement('div');
      bar.className = 'ask-progress-bar';
      segs = questions.map(() => {
        const seg = document.createElement('span');
        seg.className = 'ask-progress-seg';
        bar.appendChild(seg);
        return seg;
      });
      prog.appendChild(progHead);
      prog.appendChild(bar);
      card.appendChild(prog);
    }

    function refreshNav(nextBtn, q) {
      // 必答题未答禁用前进；非必答留空可走，提交时占位
      nextBtn.disabled = settled || (isRequired(q) && !answered(q));
    }

    function advance(nextBtn) {
      if (settled || nextBtn.disabled) return;
      if (step < questions.length - 1) {
        step++;
        renderStep();
        return;
      }
      // 末题提交：非必答未答题以（未回答）占位，保证答案仍全覆盖
      settled = true;
      const answers = questions.map((q) => ({
        questionId: q.id,
        answer: answered(q) ? answerOf(q) : '（未回答）',
      }));
      if (abortSignal) abortSignal.removeEventListener('abort', onAbort);
      card.remove();
      resolve(answers);
    }

    function renderStep() {
      // 题目区/导航/脚注随步进重建（头部与进度条常驻）
      card.querySelectorAll('.ask-card-item, .ask-card-nav, .ask-card-foot')
        .forEach((el) => el.remove());
      const q = questions[step];
      const total = questions.length;
      const last = step === total - 1;

      segs.forEach((seg, i) => {
        seg.className = 'ask-progress-seg' + (i <= step ? ' done' : '');
      });
      if (progressCount) progressCount.textContent = `${step + 1} / ${total}`;

      const item = document.createElement('div');
      item.className = 'ask-card-item';

      const meta = document.createElement('div');
      meta.className = 'ask-card-meta';
      const label = document.createElement('span');
      label.className = 'ask-card-label';
      label.textContent = t('ask.questionN', { n: step + 1 });
      meta.appendChild(label);
      if (isRequired(q)) {
        const badge = document.createElement('span');
        badge.className = 'ask-card-required';
        badge.textContent = t('ask.requiredBadge');
        meta.appendChild(badge);
      }
      item.appendChild(meta);

      const qtext = document.createElement('div');
      qtext.className = 'ask-card-qtext';
      qtext.textContent = String(q.question || '').trim();
      item.appendChild(qtext);

      // 选项行：圆圈（单选）/方框（多选）指示器 + 标题 + 可选灰色副标题。
      // 选项数据兼容纯字符串与 {label, description} 对象两种形态；答案值统一取 label。
      (q.options || []).forEach((opt) => {
        const optText = typeof opt === 'string' ? opt : String((opt && opt.label) || '');
        if (!optText) return;
        const optDesc = typeof opt === 'string' ? '' : String((opt && opt.description) || '');
        const rowBtn = document.createElement('button');
        rowBtn.className = 'ask-card-opt' + (isMulti(q) ? ' multi' : '');
        const mark = document.createElement('span');
        mark.className = 'ask-card-opt-mark';
        rowBtn.appendChild(mark);
        const body = document.createElement('span');
        body.className = 'ask-card-opt-body';
        const optTitle = document.createElement('span');
        optTitle.className = 'ask-card-opt-label';
        optTitle.textContent = optText;
        body.appendChild(optTitle);
        if (optDesc) {
          const optSub = document.createElement('span');
          optSub.className = 'ask-card-opt-desc';
          optSub.textContent = optDesc;
          body.appendChild(optSub);
        }
        rowBtn.appendChild(body);
        // 回填已选态：单选查 values，多选查集合
        const selected = isMulti(q)
          ? (multiSets.get(q.id) || new Set()).has(optText)
          : values.get(q.id) === optText;
        if (selected) rowBtn.classList.add('active');
        rowBtn.addEventListener('click', () => {
          if (isMulti(q)) {
            const set = multiSets.get(q.id) || new Set();
            if (set.has(optText)) set.delete(optText); else set.add(optText);
            multiSets.set(q.id, set);
            rowBtn.classList.toggle('active', set.has(optText));
          } else {
            // 单选点选即定答案；不自动跳题，前进由用户点击
            values.set(q.id, optText);
            item.querySelectorAll('.ask-card-opt').forEach((b) => b.classList.remove('active'));
            rowBtn.classList.add('active');
          }
          refreshNav(nextBtn, q);
        });
        item.appendChild(rowBtn);
      });

      let input = null;
      if (!isMulti(q)) {
        // 单选与文本共用输入框（手输覆盖点选答案）；多选题答案只来自选项集合
        const row = document.createElement('div');
        row.className = 'ask-card-row';
        input = document.createElement('input');
        input.className = 'ask-card-input';
        input.placeholder = t('ask.placeholder');
        input.value = values.get(q.id) || '';
        input.addEventListener('input', () => {
          values.set(q.id, input.value);
          // 手输与点选互斥：输入时清除该题已选项高亮
          item.querySelectorAll('.ask-card-opt.active').forEach((b) => b.classList.remove('active'));
          refreshNav(nextBtn, q);
        });
        input.addEventListener('keydown', (e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            advance(nextBtn);
          }
        });
        row.appendChild(input);
        item.appendChild(row);
      }

      if (!isRequired(q)) {
        const skipHint = document.createElement('div');
        skipHint.className = 'ask-card-skiphint';
        skipHint.textContent = t('ask.skipHint');
        item.appendChild(skipHint);
      }
      card.appendChild(item);

      const nav = document.createElement('div');
      // 单题无上一题按钮，space-between 会把唯一子元素推到左侧——加 single 修饰
      // 类右对齐，使"提交回答"与多题末题的按钮位置一致
      nav.className = 'ask-card-nav' + (total === 1 ? ' single' : '');
      if (total > 1) {
        const prevBtn = document.createElement('button');
        prevBtn.className = 'ask-card-navbtn';
        prevBtn.appendChild(navChevron('left'));
        const prevText = document.createElement('span');
        prevText.textContent = t('ask.prev');
        prevBtn.appendChild(prevText);
        prevBtn.disabled = step === 0;
        prevBtn.addEventListener('click', () => {
          if (settled || step === 0) return;
          step--;
          renderStep();
        });
        nav.appendChild(prevBtn);
      }
      const nextBtn = document.createElement('button');
      nextBtn.className = 'ask-card-navbtn primary';
      const nextText = document.createElement('span');
      nextText.textContent = last ? t('ask.submitAnswer') : t('ask.next');
      nextBtn.appendChild(nextText);
      if (!last) nextBtn.appendChild(navChevron('right'));
      refreshNav(nextBtn, q);
      nextBtn.addEventListener('click', () => advance(nextBtn));
      nav.appendChild(nextBtn);
      card.appendChild(nav);

      if (input) input.focus();
    }

    renderStep();
    // 挂载到输入区上方 dock（与文档卡同区）：作答时紧邻输入框、常驻可见，
    // 不随消息流滚动。等待期流式未结束，历史/新对话入口被 getStreaming 拦截，
    // 不存在跨会话残留；防御性清理兜底（异常路径残留时先移除旧卡再挂载）
    els.dock.querySelectorAll('.ask-card').forEach((el) => el.remove());
    els.dock.appendChild(card);
  });
}

// ---------- 会话轮数软提示 ----------
// 一轮 = user + assistant 一对，约 messages.length / 2
// 50 轮软提示：非阻塞 toast，3 秒消失，不打断阅读节奏
const SESSION_WARN_ROUNDS = 50;

function getRounds(s) {
  if (!s || !s.messages) return 0;
  return Math.floor(s.messages.length / 2);
}

function maybeWarnRounds(s) {
  const n = getRounds(s);
  if (n < SESSION_WARN_ROUNDS) return;
  showToast({
    text: t('soft.roundsWarn', { rounds: n }),
    variant: 'info',
    persist: false,
    actions: [
      { label: t('buttons.newSession'), primary: true, onClick: () => {
        state.currentSessionId = null;
        renderHistoryList();
        renderComposerChips();
        renderMessages();
        hideToast();
      }},
      { label: t('buttons.continue'), onClick: () => hideToast() }
    ]
  });
}
