import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import fs from 'node:fs'
import path from 'node:path'
import { bindingFromIdentity } from '../../../extension/sidepanel/js/session-owner.js'

vi.mock('../../../extension/sidepanel/js/net.js', () => ({
  fetchCapabilities: vi.fn(async () => null),
  callAgent: vi.fn(),
  callAgentAnswer: vi.fn(),
  cancelRun: vi.fn(),
  classifyNetError: vi.fn(() => '网络错误'),
  requestCancel: vi.fn(async () => ({ ok: true, status: 'confirmed', canceled: true })),
  getBridgePort: vi.fn(async () => 0),
  resolveBridgeCreds: vi.fn(async () => null),
  authHeaders: vi.fn(() => ({})),
  fetchWithRetry: vi.fn(),
}))

type AnyObj = Record<string, any>

const identityA = { instanceId: 'A-1', fileKey: 'file-a', url: 'wps://document/A-1', title: 'A.docx' }
const identityB = { instanceId: 'B-1', fileKey: 'file-b', url: 'wps://document/B-1', title: 'B.docx' }

function loadSidepanelBody() {
  const file = path.resolve(process.cwd(), '../extension/sidepanel/sidepanel.html')
  const html = fs.readFileSync(file, 'utf8')
  const m = html.match(/<body[^>]*>([\s\S]*?)<\/body>/i)
  return m ? m[1] : ''
}

function makeHost(identity: AnyObj | null, page: AnyObj | null = null) {
  const data: Record<string, any> = {}
  const host = {
    kind: 'wps',
    capabilities: {
      screenshots: false, imageAttach: false, pageImages: false, docCard: false,
      webChips: false, desktopGuide: false, knowledge: false, visual: false,
      clipboardHtml: false, documentSwitch: true, historySync: false, cancelIsolation: true,
    },
    storage: {
      get: vi.fn(async (keys: any) => {
        const list = typeof keys === 'string' ? [keys] : Array.isArray(keys) ? keys : []
        const out: Record<string, any> = {}
        for (const k of list) if (k in data) out[k] = data[k]
        return out
      }),
      set: vi.fn(async (items: Record<string, any>) => { Object.assign(data, items) }),
      remove: vi.fn(async () => {}),
    },
    bridge: {
      query: vi.fn(async () => ({ port: 0, token: '', hostStatus: 'unknown' })),
      probeHealth: vi.fn(async () => false),
      baseUrl: (port: number) => `http://127.0.0.1:${port}`,
    },
    document: {
      getActivePage: vi.fn(async (intent?: any) => (intent && intent.kind === 'full' ? page : null)),
      toPagePayload: (p: any) => ({ url: p.url, title: p.title }),
      getIdentity: vi.fn(async () => identity),
    },
    events: {
      onQuotesAvailable: vi.fn(() => () => {}),
      onAction: vi.fn(() => () => {}),
      onDocumentSwitch: vi.fn(() => () => {}),
      notifyAsked: vi.fn(),
    },
    ui: { language: () => 'zh-CN', openExternal: vi.fn(), onPersistError: vi.fn() },
  }
  return { host, data }
}

async function setup(identity: AnyObj | null, page: AnyObj | null = null) {
  document.body.innerHTML = loadSidepanelBody()
  vi.stubGlobal('marked', { setOptions: vi.fn(), use: vi.fn(), parse: (s: string) => `<p>${s}</p>` })
  vi.stubGlobal('DOMPurify', { sanitize: (s: string) => s })
  const { host } = makeHost(identity, page)
  const hostMod = await import('../../../extension/sidepanel/js/host/index.js')
  hostMod.setHost(host as any)
  const net = await import('../../../extension/sidepanel/js/net.js') as AnyObj
  const stateMod = await import('../../../extension/sidepanel/js/state.js') as AnyObj
  const render = await import('../../../extension/sidepanel/js/render.js') as AnyObj
  const conv = await import('../../../extension/sidepanel/js/conversation.js') as AnyObj
  net.callAgent.mockReset()
  net.requestCancel.mockReset()
  net.requestCancel.mockResolvedValue({ ok: true, status: 'confirmed', canceled: true })
  return { host, net, stateMod, render, conv }
}

function quickAgent(net: AnyObj, seen: string[], opts: AnyObj = {}) {
  net.callAgent.mockImplementation(async (q: string, quotes: any, sessionId: string, onToken: any, onReasoning: any, signal: any, onSession: any) => {
    seen.push(sessionId)
    onSession?.(opts.sid || 'srv-new')
    onToken?.('ok')
    return { requestId: 'req-1', broken: false, askUser: null, associations: null }
  })
}

beforeEach(() => {
  vi.resetModules()
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

describe('会话归属与提交互斥/取消隔离', () => {
  it('A 历史在 B 文档续问时新建会话，不复用 A 的 sessionId', async () => {
    const env = await setup(identityA)
    const sa = env.stateMod.newSession()
    sa.sessionId = 'srv-A'
    sa.documentBinding = bindingFromIdentity(identityA)
    sa.messages.push({ role: 'user', content: 'old', ts: 1 })
    env.host.document.getIdentity.mockResolvedValue(identityB)
    const seen: string[] = []
    quickAgent(env.net, seen)
    env.render.els.questionInput.textContent = 'hello B'
    await env.conv.submitQuestion()
    expect(seen).toEqual([''])
    expect(env.stateMod.currentSession().documentBinding).toMatchObject({ instanceId: 'B-1', fileKey: 'file-b' })
    expect(sa.sessionId).toBe('srv-A')
  })

  it('同文档续问复用 sessionId；无归属旧记录不复用旧 sessionId', async () => {
    const env = await setup(identityA)
    const sa = env.stateMod.newSession()
    sa.sessionId = 'srv-A'
    sa.documentBinding = bindingFromIdentity(identityA)
    sa.messages.push({ role: 'user', content: 'old', ts: 1 })
    const seen: string[] = []
    quickAgent(env.net, seen, { sid: 'srv-A' })
    env.render.els.questionInput.textContent = 'follow up'
    await env.conv.submitQuestion()
    expect(seen).toEqual(['srv-A'])

    const legacy = env.stateMod.newSession()
    legacy.sessionId = 'srv-legacy'
    legacy.messages.push({ role: 'user', content: 'old legacy', ts: 1 })
    seen.length = 0
    env.render.els.questionInput.textContent = 'hello'
    await env.conv.submitQuestion()
    expect(seen).toEqual([''])
  })

  it('取得正文后活动文档已切换时，不提交正文', async () => {
    const page = { url: 'wps://document/A-1', title: 'A.pdf', pageMd: 'A 正文', contentStatus: 'full' }
    const env = await setup(identityB, page)
    await expect(env.conv.startFullDocument('A-1')).resolves.toEqual({ ok: false, reason: 'no-document' })
    expect(env.net.callAgent).not.toHaveBeenCalled()
  })

  it('全文与普通发送共用提交占用：并发只允许一个请求，忙碌明确拒绝', async () => {
    const page = { url: 'wps://document/B-1', title: 'B.docx', pageMd: '正文', contentStatus: 'full' }
    const env = await setup(identityB, page)
    const seen: string[] = []
    let release: (() => void) | null = null
    env.net.callAgent.mockImplementation(async (q: string, quotes: any, sessionId: string, onToken: any, onReasoning: any, signal: any, onSession: any) => {
      seen.push(sessionId)
      onSession?.('srv-full')
      await new Promise<void>((resolve) => { release = resolve })
      onToken?.('ok')
      return { requestId: 'req-full', broken: false, askUser: null, associations: null }
    })
    const started = await env.conv.startFullDocument('B-1')
    expect(started.ok).toBe(true)
    const second = await env.conv.startFullDocument('B-1')
    expect(second).toMatchObject({ ok: false, reason: 'busy' })
    env.render.els.questionInput.textContent = 'another'
    await expect(env.conv.submitQuestion()).resolves.toEqual({ ok: false, reason: 'busy' })
    await vi.waitFor(() => expect(seen).toEqual(['']))
    release?.()
    await started.done
    expect(seen).toEqual([''])
  })

  it('切换文档使旧请求失效：隔离界面/落盘、补发取消，并允许新请求立即开始', async () => {
    const page = { url: 'wps://document/B-1', title: 'B.docx', pageMd: '正文', contentStatus: 'full' }
    const env = await setup(identityB, page)
    const seen: string[] = []
    let captured: AnyObj | null = null
    env.net.callAgent.mockImplementationOnce((q: string, quotes: any, sessionId: string, onToken: any, onReasoning: any, signal: any, onSession: any) => {
      seen.push(sessionId)
      return new Promise((resolve, reject) => {
        captured = { onSession, onToken, signal }
        signal.addEventListener('abort', () => {
          const err = new Error('aborted')
          err.name = 'AbortError'
          reject(err)
        })
      })
    })
    const started = await env.conv.startFullDocument('B-1')
    const oldSession = env.stateMod.currentSession()
    await vi.waitFor(() => expect(captured).toBeTruthy())
    env.conv.invalidateActiveRequestForDocumentSwitch()
    expect(env.stateMod.getStreaming()).toBe(false)

    captured!.onSession('srv-old')
    await vi.waitFor(() => expect(env.net.requestCancel).toHaveBeenCalledWith('srv-old'))
    expect(captured!.signal.aborted).toBe(true)

    quickAgent(env.net, seen, { sid: 'srv-new' })
    env.stateMod.state.currentSessionId = null
    env.render.els.questionInput.textContent = 'new doc question'
    await env.conv.submitQuestion()
    await started.done
    expect(seen).toEqual(['', ''])
    expect(oldSession.messages).toHaveLength(1)
    expect(oldSession.messages[0]).toMatchObject({ role: 'user' })
    expect(env.stateMod.currentSession().id).not.toBe(oldSession.id)
    expect(env.stateMod.currentSession().messages.some((m: AnyObj) => m.role === 'assistant')).toBe(true)
  })

  it('停止在首个 session 帧前不立即断连，拿到 ID 后补取消并中止；取消窗口内不复用旧 sessionId', async () => {
    const env = await setup(identityB)
    const seen: string[] = []
    let captured: AnyObj | null = null
    let cancelResolve: ((res: any) => void) | null = null
    env.net.callAgent.mockImplementation((q: string, quotes: any, sessionId: string, onToken: any, onReasoning: any, signal: any, onSession: any) => {
      seen.push(sessionId)
      return new Promise((resolve, reject) => {
        captured = { onSession, signal }
        signal.addEventListener('abort', () => {
          const err = new Error('aborted')
          err.name = 'AbortError'
          reject(err)
        })
      })
    })
    env.net.requestCancel.mockImplementation(() => new Promise((resolve) => { cancelResolve = resolve }))
    env.render.els.questionInput.textContent = 'first'
    const first = env.conv.submitQuestion()
    await vi.waitFor(() => expect(captured).toBeTruthy())
    env.conv.stopStreaming()
    expect(env.net.requestCancel).not.toHaveBeenCalled()
    expect(captured!.signal.aborted).toBe(false)

    captured!.onSession('srv-late')
    await vi.waitFor(() => expect(env.net.requestCancel).toHaveBeenCalledWith('srv-late'))
    expect(captured!.signal.aborted).toBe(true)
    await first
    expect(env.conv.isSessionCancelPending('srv-late')).toBe(true)

    quickAgent(env.net, seen, { sid: 'srv-second' })
    env.render.els.questionInput.textContent = 'second'
    await env.conv.submitQuestion()
    expect(seen.at(-1)).toBe('')
    cancelResolve?.({ ok: true, status: 'confirmed', canceled: true })
    await vi.waitFor(() => expect(env.conv.isSessionCancelPending('srv-late')).toBe(false))
  })
})
