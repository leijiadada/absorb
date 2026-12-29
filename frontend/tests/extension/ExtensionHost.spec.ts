import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { createExtensionHost } from '../../../extension/sidepanel/js/host/extension-host.js'
import { assertHostContract } from '../../../extension/sidepanel/js/host/index.js'
import { bridgeRuntimeStub, healthBridgeResponse, storageStub } from './fixtures/chrome-stub'

beforeEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('createExtensionHost — 契约与能力', () => {
  it('满足 Host Contract，扩展能力全开且文档切换由宿主事件处理', () => {
    const host = createExtensionHost()
    expect(assertHostContract(host)).toBe(host)
    expect(host.kind).toBe('extension')
    expect(host.capabilities).toMatchObject({
      screenshots: true,
      imageAttach: true,
      pageImages: true,
      docCard: true,
      webChips: true,
      desktopGuide: true,
      knowledge: true,
      visual: true,
      clipboardHtml: true,
      documentSwitch: false,
      historySync: true,
    })
  })

  it('toPagePayload 原样返回 page，保持现有扩展请求形态', () => {
    const host = createExtensionHost()
    const page = { url: 'http://p', title: 'T', pageMd: '正文', contentStatus: 'full' }
    expect(host.document.toPagePayload(page)).toBe(page)
  })
})

describe('Extension Host bridge 与 storage', () => {
  it('桥查询沿用 get-bridge-port 消息并执行 /health 特征校验', async () => {
    vi.stubGlobal('chrome', bridgeRuntimeStub(7788, 'tok'))
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(healthBridgeResponse())))
    const host = createExtensionHost()
    await expect(host.bridge.query()).resolves.toEqual({ port: 7788, token: 'tok', hostStatus: 'unknown' })
    await expect(host.bridge.probeHealth(7788)).resolves.toBe(true)
    expect(host.bridge.baseUrl(7788)).toBe('http://localhost:7788')
  })

  it('storage 直接委托 chrome.storage.local', async () => {
    const { local, backing } = storageStub()
    vi.stubGlobal('chrome', { storage: { local } })
    const host = createExtensionHost()
    await host.storage.set({ 'absorb-draft': 'x' })
    expect(backing.get('absorb-draft')).toBe('x')
    await expect(host.storage.get('absorb-draft')).resolves.toEqual({ 'absorb-draft': 'x' })
  })
})

describe('Extension Host 划词订阅', () => {
  it('仅响应 local 区且 pendingQuotes 有 newValue 的变化并支持退订', () => {
    let listener: AnyObj = null
    const addListener = vi.fn((fn: AnyObj) => { listener = fn })
    const removeListener = vi.fn()
    vi.stubGlobal('chrome', {
      storage: { onChanged: { addListener, removeListener } }
    })
    const host = createExtensionHost()
    const cb = vi.fn()
    const unsub = host.events.onQuotesAvailable(cb)
    expect(addListener).toHaveBeenCalledTimes(1)
    listener({ pendingQuotes: { newValue: [] } }, 'sync')
    expect(cb).not.toHaveBeenCalled()
    listener({ pendingQuotes: { newValue: [] } }, 'local')
    expect(cb).toHaveBeenCalledTimes(1)
    listener({ pendingQuotes: { oldValue: [] } }, 'local')
    expect(cb).toHaveBeenCalledTimes(1)
    unsub()
    expect(removeListener).toHaveBeenCalledWith(listener)
  })
})

type AnyObj = Record<string, any>
