import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { createWpsHost } from '../../../integrations/wps/js/host/wps-host.js'
import { assertHostContract } from '../../../extension/sidepanel/js/host/index.js'

type AnyObj = Record<string, any>

describe('WPS 桌面 PDF 读取', () => {
  function loadReader(doc: AnyObj) {
    const readSource = (file: string) => readFileSync(
      resolve(process.cwd(), '../integrations/wps/js', file), 'utf8'
    )
    const makeReader = new Function('window', `${readSource('util.js')}\n${readSource('document/reader.js')}\nreturn AbsorbDocReader;`)
    return makeReader({ Application: { ActiveDocument: doc } })
  }

  it('从 PDF 文档对象读取原生选区和文字层', () => {
    const doc = {
      Name: 'demo.pdf', FullName: 'D:/demo.pdf', PageText: vi.fn(), PageCount: 2,
      Selection: { Text: () => '高亮文字' }, DocumentTextCount: 4, DocumentText: '文档正文',
    }
    expect(loadReader(doc).buildContextPayload('full')).toMatchObject({
      documentType: 'pdf', selectedText: '高亮文字', start: null, end: null, pageMd: '文档正文',
    })
  })

  it('纯扫描件不把 DocumentText 的残余内容当作正文', () => {
    const doc = {
      Name: 'scan.pdf', FullName: 'D:/scan.pdf', PageText: vi.fn(), PageCount: 2,
      Selection: { Text: () => '' }, DocumentTextCount: 265,
      get DocumentText() {
        this.DocumentTextCount = 0
        return '残余内容'
      },
    }
    const reader = loadReader(doc)
    expect(reader.hasPdfText(doc)).toBe(false)
    doc.DocumentTextCount = 265
    expect(reader.buildContextPayload('full')).toMatchObject({ selectedText: '', pageMd: '' })
  })
})

function installFakeGlobals(overrides: AnyObj = {}) {
  const state: AnyObj = {
    doc: { Name: 'demo.docx', FullName: 'D:/demo.docx' },
    instanceId: 'doc-1',
    fileKey: 'file-1',
    payload: {
      url: 'wps://document/doc-1',
      documentName: 'demo.docx',
      documentId: 'doc-1',
      pageMd: '正文内容',
      fullTextTruncated: false,
    },
    switchKey: 'doc-1',
    version: 1,
    queue: [] as AnyObj[],
  }

  const reader = {
    buildDocIdHint: vi.fn((doc: AnyObj) => (doc === state.doc ? state.instanceId : 'other')),
    getDocumentIdentity: vi.fn((doc: AnyObj) => (doc === state.doc ? {
      instanceId: state.instanceId,
      fileKey: state.fileKey,
      url: 'wps://document/' + state.instanceId,
      title: doc.Name || '',
    } : null)),
    buildContextPayload: vi.fn((mode: string) => {
      if (overrides.onBuildContextPayload) overrides.onBuildContextPayload(state)
      return Object.assign({}, state.payload, { mode })
    }),
  }

  const contextBridge = {
    version: vi.fn(() => state.version),
    listEvents: vi.fn(() => state.queue.slice()),
    ackEvent: vi.fn((id: string) => {
      const idx = state.queue.findIndex((e) => e && e.id === id)
      if (idx < 0) return { ok: false }
      state.queue.splice(idx, 1)
      state.version++
      return { ok: true }
    }),
  }

  const discovery = {
    resolve: vi.fn(async () => ({ ok: true, port: 7788, source: 'bridge.port' })),
    probeHealth: vi.fn(async () => ({ ok: true })),
    baseUrl: (port: number) => `http://127.0.0.1:${port}`,
  }

  const auth = { currentToken: vi.fn(() => 'token-1') }

  const lifecycle = {
    currentDocKey: vi.fn(() => state.switchKey),
  }

  const open = vi.fn()
  const prevOpen = window.open
  Object.defineProperty(window, 'open', { value: open, configurable: true, writable: true })

  Object.assign(window as AnyObj, {
    Application: { ActiveDocument: state.doc },
    AbsorbDocReader: reader,
    AbsorbContextBridge: contextBridge,
    AbsorbPortDiscovery: discovery,
    AbsorbBridgeAuth: auth,
    AbsorbLifecycle: lifecycle,
    ...overrides.globals,
  })

  return { state, reader, contextBridge, discovery, auth, lifecycle, open, prevOpen }
}

let savedOpen: typeof window.open | null = null

beforeEach(() => {
  window.localStorage.clear()
  savedOpen = window.open
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  window.localStorage.clear()
  if (savedOpen) window.open = savedOpen
  const w = window as AnyObj
  delete w.Application
  delete w.AbsorbDocReader
  delete w.AbsorbContextBridge
  delete w.AbsorbPortDiscovery
  delete w.AbsorbBridgeAuth
  delete w.AbsorbLifecycle
})

describe('createWpsHost — 契约与能力开关', () => {
  it('满足 Host Contract 且关闭首版浏览器专属能力', () => {
    installFakeGlobals()
    const host = createWpsHost({ window })
    expect(assertHostContract(host)).toBe(host)
    expect(host.kind).toBe('wps')
    expect(host.capabilities).toMatchObject({
      screenshots: false,
      imageAttach: false,
      pageImages: false,
      docCard: false,
      webChips: false,
      desktopGuide: false,
      knowledge: false,
      visual: false,
      clipboardHtml: false,
      documentSwitch: true,
      historySync: false,
      cancelIsolation: true,
    })
  })
})

describe('WPS Host storage', () => {
  it('支持字符串/数组/对象默认值读取与独立前缀存储', async () => {
    installFakeGlobals()
    const host = createWpsHost({ window, storagePrefix: 'absorb-wps.' })
    await host.storage.set({ 'absorb-state': { sessions: [] }, 'absorb-draft': '{"text":"hi"}' })
    expect(window.localStorage.getItem('absorb-wps.absorb-state')).toBe('{"sessions":[]}')
    expect(window.localStorage.getItem('absorb-state')).toBeNull()

    await expect(host.storage.get('absorb-state')).resolves.toEqual({ 'absorb-state': { sessions: [] } })
    await expect(host.storage.get(['absorb-draft', 'missing'])).resolves.toEqual({ 'absorb-draft': '{"text":"hi"}' })
    await expect(host.storage.get({ 'absorb-draft': 'fallback', missing: 1 })).resolves.toEqual({
      'absorb-draft': '{"text":"hi"}',
      missing: 1,
    })

    await host.storage.remove(['absorb-draft', 'absorb-state'])
    await expect(host.storage.get(['absorb-draft', 'absorb-state'])).resolves.toEqual({})
  })

  it('写入配额失败向上抛出错误', async () => {
    installFakeGlobals()
    const host = createWpsHost({ window })
    const spy = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('QuotaExceededError')
    })
    await expect(host.storage.set({ 'absorb-state': {} })).rejects.toThrow('WPS 本地存储写入失败')
    spy.mockRestore()
  })
})

describe('WPS Host bridge', () => {
  it('resolve 成功且取得 token 才返回凭证', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window })
    await expect(host.bridge.query()).resolves.toEqual({ port: 7788, token: 'token-1', hostStatus: 'installed' })
    await expect(host.bridge.probeHealth(7788)).resolves.toBe(true)
    expect(host.bridge.baseUrl(7788)).toBe('http://127.0.0.1:7788')
    expect(env.discovery.resolve).toHaveBeenCalledTimes(1)
  })

  it('端口不可用、验活失败或缺少 token 时返回未就绪', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window })

    env.discovery.resolve.mockResolvedValueOnce({ ok: false, error: 'no port' })
    await expect(host.bridge.query()).resolves.toEqual({ port: 0, token: '', hostStatus: 'unknown' })

    env.auth.currentToken.mockReturnValueOnce('')
    await expect(host.bridge.query()).resolves.toEqual({ port: 0, token: '', hostStatus: 'unknown' })

    env.discovery.probeHealth.mockResolvedValueOnce({ ok: false })
    await expect(host.bridge.probeHealth(7788)).resolves.toBe(false)
  })
})

describe('WPS Host document', () => {
  it('无全文意图或实例不匹配时返回 null', async () => {
    installFakeGlobals()
    const host = createWpsHost({ window })
    await expect(host.document.getActivePage()).resolves.toBeNull()
    await expect(host.document.getActivePage({ kind: 'full', instanceId: 'doc-x' })).resolves.toBeNull()
  })

  it('文档身份包含实例与稳定文件键，无文档时为 null', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window })
    await expect(host.document.getIdentity()).resolves.toEqual({
      instanceId: 'doc-1',
      fileKey: 'file-1',
      url: 'wps://document/doc-1',
      title: 'demo.docx',
    })
    env.state.switchKey = ''
    env.state.doc = null
    window.Application = { ActiveDocument: null }
    await expect(host.document.getIdentity()).resolves.toBeNull()
  })

  it('全文意图校验实例并读取一次文档，page 载荷只保留 url 与标题', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window })
    const page = await host.document.getActivePage({ kind: 'full', instanceId: 'doc-1' })
    expect(page).toEqual({
      url: 'wps://document/doc-1',
      title: 'demo.docx',
      pageMd: '正文内容',
      contentStatus: 'full',
    })
    expect(env.reader.buildContextPayload).toHaveBeenCalledTimes(1)
    expect(host.document.toPagePayload(page)).toEqual({ url: 'wps://document/doc-1', title: 'demo.docx' })
  })

  it('正文超过可读上限标记 partial，超过缓存上限截断到 30000 码点', async () => {
    const env = installFakeGlobals()
    env.state.payload.pageMd = '字'.repeat(7000)
    const host = createWpsHost({ window })
    const page7000 = await host.document.getActivePage({ kind: 'full', instanceId: 'doc-1' })
    expect(page7000.pageMd.length).toBe(7000)
    expect(page7000.contentStatus).toBe('partial')

    env.state.payload.pageMd = '字'.repeat(31000)
    const page31000 = await host.document.getActivePage({ kind: 'full', instanceId: 'doc-1' })
    expect(Array.from(page31000.pageMd).length).toBe(30000)
    expect(page31000.contentStatus).toBe('partial')
  })

  it('读取前后文档实例变化时放弃结果', async () => {
    const env = installFakeGlobals({
      onBuildContextPayload: (state: AnyObj) => {
        state.doc = { Name: 'switched.docx', FullName: 'D:/switched.docx' }
        state.instanceId = 'doc-2'
      },
    })
    const host = createWpsHost({ window })
    await expect(host.document.getActivePage({ kind: 'full', instanceId: 'doc-1' })).resolves.toBeNull()
  })
})

describe('WPS Host 事件消费', () => {
  it('选区事件按实例校验后进入待消费引用队列并确认', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window, pollMs: 5 })
    env.state.queue.push({
      id: 'evt-1',
      seq: 1,
      action: 'explain_selection',
      instanceId: 'doc-1',
      url: 'wps://document/doc-1',
      selectedText: '被选中的句子',
    })
    env.state.version++

    const onQuote = vi.fn()
    const unsub = host.events.onQuotesAvailable(onQuote)
    await vi.waitFor(() => expect(onQuote).toHaveBeenCalledTimes(1))
    expect(env.state.queue).toHaveLength(0)

    const stored = JSON.parse(window.localStorage.getItem('absorb-wps.pendingQuotes') || '[]')
    expect(stored).toHaveLength(1)
    expect(stored[0]).toMatchObject({
      text: '被选中的句子',
      url: 'wps://document/doc-1',
      contentStatus: 'selected_only',
      pageMd: '',
    })
    unsub()
  })

  it('过期实例事件被丢弃并确认，不进入引用队列', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window, pollMs: 5 })
    env.state.queue.push({
      id: 'evt-stale',
      seq: 1,
      action: 'explain_selection',
      instanceId: 'doc-old',
      selectedText: '旧文档',
    })
    env.state.version++

    const onQuote = vi.fn()
    const unsub = host.events.onQuotesAvailable(onQuote)
    await vi.waitFor(() => expect(env.state.queue).toHaveLength(0))
    expect(onQuote).not.toHaveBeenCalled()
    expect(window.localStorage.getItem('absorb-wps.pendingQuotes')).toBeNull()
    unsub()
  })

  it('全文动作确认绑定订阅方结果：异步未决时不确认，拒绝/接受后确认且不重放', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window, pollMs: 5 })
    env.state.queue.push({
      id: 'evt-full-ack',
      seq: 1,
      action: 'understand_full',
      instanceId: 'doc-1',
    })
    env.state.version++

    let resolveResult: ((value: string) => void) | null = null
    const onAction = vi.fn(() => new Promise<string>((resolve) => { resolveResult = resolve }))
    const unsub = host.events.onAction(onAction)
    await vi.waitFor(() => expect(onAction).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 20))
    expect(env.state.queue).toHaveLength(1)

    resolveResult?.('rejected')
    await vi.waitFor(() => expect(env.state.queue).toHaveLength(0))
    await new Promise((r) => setTimeout(r, 20))
    expect(onAction).toHaveBeenCalledTimes(1)
    unsub()
  })

  it('全文动作订阅返回 retry 时保留事件，后续返回 accepted 再确认', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window, pollMs: 5 })
    env.state.queue.push({
      id: 'evt-full-retry',
      seq: 1,
      action: 'understand_full',
      instanceId: 'doc-1',
    })
    env.state.version++

    const onAction = vi.fn()
      .mockResolvedValueOnce('retry')
      .mockResolvedValueOnce('accepted')
    const unsub = host.events.onAction(onAction)
    await vi.waitFor(() => expect(onAction).toHaveBeenCalledTimes(2))
    expect(env.state.queue).toHaveLength(0)
    unsub()
  })

  it('全文事件交给动作订阅方后确认；无订阅时保留待重试', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window, pollMs: 5 })
    env.state.queue.push({
      id: 'evt-full',
      seq: 1,
      action: 'understand_full',
      instanceId: 'doc-1',
    })
    env.state.version++

    const onQuote = vi.fn()
    const unsubQuote = host.events.onQuotesAvailable(onQuote)
    await new Promise((r) => setTimeout(r, 30))
    expect(env.state.queue).toHaveLength(1)

    const onAction = vi.fn()
    const unsubAction = host.events.onAction(onAction)
    await vi.waitFor(() => expect(onAction).toHaveBeenCalledTimes(1))
    expect(onAction).toHaveBeenCalledWith({
      id: 'evt-full',
      action: 'understand_full',
      instanceId: 'doc-1',
    })
    expect(env.state.queue).toHaveLength(0)
    unsubQuote()
    unsubAction()
  })
})

describe('WPS Host 文档切换与 UI', () => {
  it('轮询文档实例变化并回调 from/to（关闭文档 to 为 null）', async () => {
    const env = installFakeGlobals()
    const host = createWpsHost({ window, pollMs: 5 })
    const seen: AnyObj[] = []
    const unsub = host.events.onDocumentSwitch((from, to) => seen.push({ from, to }))

    env.state.switchKey = 'doc-2'
    await vi.waitFor(() => expect(seen).toHaveLength(1))
    env.state.switchKey = ''
    await vi.waitFor(() => expect(seen).toHaveLength(2))
    expect(seen).toEqual([
      { from: 'doc-1', to: 'doc-2' },
      { from: 'doc-2', to: null },
    ])
    unsub()
  })

  it('语言、外链与持久化失败提示', () => {
    const env = installFakeGlobals()
    const onPersistError = vi.fn()
    const host = createWpsHost({ window, onPersistError })
    expect(host.ui.language()).toBe(window.navigator.language || 'zh-CN')
    host.ui.openExternal('https://example.test')
    expect(env.open).toHaveBeenCalledWith('https://example.test', '_blank')
    host.ui.onPersistError('保存失败')
    expect(onPersistError).toHaveBeenCalledWith('保存失败')
  })
})
