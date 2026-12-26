import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { setHost } from '../../../extension/sidepanel/js/host/index.js'
import { requestCancel, cancelRun } from '../../../extension/sidepanel/js/net.js'

function makeHost() {
  return {
    kind: 'wps',
    capabilities: {
      screenshots: true, imageAttach: true, pageImages: true, docCard: true,
      webChips: true, desktopGuide: true, knowledge: true, visual: true,
      clipboardHtml: true, documentSwitch: false, historySync: true, cancelIsolation: true,
    },
    storage: { get: vi.fn(async () => ({})), set: vi.fn(async () => {}), remove: vi.fn(async () => {}) },
    bridge: {
      query: vi.fn(async () => ({ port: 7788, token: 'tok', hostStatus: 'installed' })),
      probeHealth: vi.fn(async () => true),
      baseUrl: (port: number) => `http://localhost:${port}`,
    },
    document: {
      getActivePage: vi.fn(async () => null),
      toPagePayload: (page: unknown) => page,
      getIdentity: vi.fn(async () => null),
    },
    events: { onQuotesAvailable: vi.fn(), onAction: vi.fn(), onDocumentSwitch: vi.fn() },
    ui: { language: () => 'zh-CN', openExternal: vi.fn() },
  }
}

beforeEach(() => {
  setHost(makeHost() as any)
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('requestCancel 取消确认与重试', () => {
  it('canceled:false 时重试，直到 canceled:true 返回 confirmed', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ canceled: false }), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ canceled: true }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    const res = await requestCancel('sess-1', { delays: [0, 0], timeoutMs: 100 })
    expect(res).toMatchObject({ ok: true, status: 'confirmed', canceled: true })
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(fetchMock.mock.calls[0][0]).toBe('http://localhost:7788/api/cancel')
  })

  it('多次 canceled:false 达到上限返回未确认；网络失败立即返回未确认', async () => {
    const fetchMock = vi.fn()
      .mockImplementation(async () => new Response(JSON.stringify({ canceled: false }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    const res = await requestCancel('sess-2', { delays: [0], timeoutMs: 100 })
    expect(res).toMatchObject({ ok: false, status: 'unconfirmed', canceled: false })
    expect(fetchMock).toHaveBeenCalledTimes(2)

    const failFetch = vi.fn().mockRejectedValue(new TypeError('Failed to fetch'))
    vi.stubGlobal('fetch', failFetch)
    const offline = await requestCancel('sess-3', { delays: [0, 0], timeoutMs: 100 })
    expect(offline).toMatchObject({ ok: false, status: 'unconfirmed', canceled: null })
    expect(failFetch).toHaveBeenCalledTimes(1)
  })

  it('cancelRun 保持单次 fire-and-forget 请求语义', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ canceled: false }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    cancelRun('sess-4')
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 10))
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})
