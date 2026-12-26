import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import fs from 'node:fs'
import path from 'node:path'

vi.stubGlobal('marked', { setOptions: vi.fn(), use: vi.fn(), parse: () => '' })

function loadSidepanelBody() {
  const file = path.resolve(process.cwd(), '../extension/sidepanel/sidepanel.html')
  const html = fs.readFileSync(file, 'utf8')
  const m = html.match(/<body[^>]*>([\s\S]*?)<\/body>/i)
  return m ? m[1] : ''
}

function makeFakeHost(overrides: Record<string, any> = {}) {
  const data: Record<string, any> = {}
  const handlers: Record<string, any> = {}
  const host = {
    kind: 'wps',
    capabilities: {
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
      cancelIsolation: false,
      ...(overrides.capabilities || {}),
    },
    storage: {
      get: vi.fn(async (keys: any) => {
        const list = typeof keys === 'string' ? [keys] : Array.isArray(keys) ? keys : []
        const out: Record<string, any> = {}
        for (const k of list) if (k in data) out[k] = data[k]
        return out
      }),
      set: vi.fn(async (items: Record<string, any>) => { Object.assign(data, items) }),
      remove: vi.fn(async (keys: any) => {
        const list = typeof keys === 'string' ? [keys] : Array.isArray(keys) ? keys : []
        for (const k of list) delete data[k]
      }),
    },
    bridge: {
      query: vi.fn(async () => ({ port: 0, token: '', hostStatus: 'unknown' })),
      probeHealth: vi.fn(async () => false),
      baseUrl: (port: number) => `http://127.0.0.1:${port}`,
    },
    document: {
      getActivePage: vi.fn(async () => null),
      toPagePayload: (page: any) => ({ url: page.url, title: page.title }),
      getIdentity: vi.fn(async () => (overrides.identity ?? null)),
    },
    events: {
      onQuotesAvailable: vi.fn((cb: () => void) => { handlers.quotes = cb; return () => {} }),
      onAction: vi.fn((cb: (e: any) => void) => { handlers.action = cb; return () => {} }),
      onDocumentSwitch: vi.fn((cb: (from: any, to: any) => void) => { handlers.documentSwitch = cb; return () => {} }),
      notifyAsked: vi.fn(),
    },
    ui: {
      language: () => 'zh-CN',
      openExternal: vi.fn(),
      onPersistError: vi.fn(),
    },
    ...overrides.host,
  }
  return { host, data, handlers }
}

beforeEach(() => {
  vi.resetModules()
  document.body.innerHTML = loadSidepanelBody()
})

afterEach(() => {
  document.body.innerHTML = ''
})

describe('共享入口接入 Host Contract', () => {
  it('在浏览器专属能力关闭时完成初始化并只依赖宿主接口', async () => {
    const { host, data } = makeFakeHost()
    const { setHost } = await import('../../../extension/sidepanel/js/host/index.js')
    setHost(host)
    const { initApp } = await import('../../../extension/sidepanel/js/app.js')
    await initApp()

    expect(document.body.dataset.panelReady).toBe('1')
    expect(host.events.onQuotesAvailable).toHaveBeenCalledTimes(1)
    expect(host.events.onAction).toHaveBeenCalledTimes(1)
    expect(host.events.onDocumentSwitch).toHaveBeenCalledTimes(1)
    expect(host.bridge.query).toHaveBeenCalled()
    expect(document.getElementById('imageBtn')!.style.display).toBe('none')
    expect(host.document.getActivePage).not.toHaveBeenCalled()
    expect(data['pendingQuotes']).toBeUndefined()
  })

  it('文档切换清理已持久化草稿与旧实例引用，保留新实例已入队引用', async () => {
    const { host, data, handlers } = makeFakeHost()
    const { setHost } = await import('../../../extension/sidepanel/js/host/index.js')
    setHost(host)
    const { initApp } = await import('../../../extension/sidepanel/js/app.js')
    await initApp()

    data.pendingQuotes = [
      { id: 1, url: 'wps://document/A-1', text: 'old' },
      { id: 2, url: 'wps://document/B-1', text: 'new' },
    ]
    data['absorb-draft'] = '{"text":"old draft"}'
    handlers.documentSwitch('A-1', 'B-1')

    await vi.waitFor(() => {
      expect(data.pendingQuotes).toEqual([{ id: 2, url: 'wps://document/B-1', text: 'new' }])
    })
    expect(data['absorb-draft']).toBeUndefined()
    await new Promise((r) => setTimeout(r, 320))
    expect(data['absorb-draft']).toBeUndefined()
  })
})
