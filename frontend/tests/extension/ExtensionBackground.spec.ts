import { describe, expect, it, vi, beforeEach } from 'vitest'
import { storageStub } from './fixtures/chrome-stub'

// background 模块顶层即执行 connectNative/alarms 注册，需先装 chrome 桩再动态导入入口
function stubChrome() {
  // 每次 connectNative 产出独立端口对象（ports[0] 为 SW 顶层连接），供守卫用例区分现役/旧管道
  const ports: PortStub[] = []
  const makePort = (): PortStub => ({
    postMessage: vi.fn(),
    onMessage: { addListener: vi.fn(), removeListener: vi.fn() },
    onDisconnect: { addListener: vi.fn(), removeListener: vi.fn() },
  })
  const chrome = {
    runtime: {
      id: 'test-extension',
      getURL: (path: string) => `chrome-extension://test-extension/${path}`,
      connectNative: vi.fn(() => {
        const p = makePort()
        ports.push(p)
        return p
      }),
      onMessage: { addListener: vi.fn() },
      onInstalled: { addListener: vi.fn() },
    },
    alarms: { create: vi.fn(), onAlarm: { addListener: vi.fn() } },
    contextMenus: { create: vi.fn(), removeAll: vi.fn(), onClicked: { addListener: vi.fn() } },
    sidePanel: { setPanelBehavior: vi.fn(() => Promise.resolve()) },
    i18n: { getMessage: vi.fn() },
    windows: { WINDOW_ID_CURRENT: -2 },
    // E2E 测试钩子依赖：session.get 默认返回空（未预写 override，走 Native 管道原路径）
    storage: { session: { get: vi.fn(async () => ({})) } },
  }
  return { chrome, ports, get port() { return ports[0] } }
}

interface PortStub {
  postMessage: ReturnType<typeof vi.fn>
  onMessage: { addListener: ReturnType<typeof vi.fn>; removeListener: ReturnType<typeof vi.fn> }
  onDisconnect: { addListener: ReturnType<typeof vi.fn>; removeListener: ReturnType<typeof vi.fn> }
}

async function loadBackground() {
  const ctx = stubChrome()
  vi.stubGlobal('chrome', ctx.chrome)
  await import('../../../extension/background/background.js')
  return ctx
}

// 端口钩子链路含 storage.session 查询，多一层微任务；setTimeout(0) 完整刷空
function flushMicrotasks() {
  return new Promise((r) => setTimeout(r, 0))
}

beforeEach(async () => {
  vi.resetModules()
  vi.unstubAllGlobals()
  const { setHost } = await import('../../../extension/sidepanel/js/host/index.js')
  const { createExtensionHost } = await import('../../../extension/sidepanel/js/host/extension-host.js')
  setHost(createExtensionHost())
})

describe('Native probe 应答', () => {
  it('收到 probe 回 probe-ack（宿主据此重报 connect）', async () => {
    const { port } = await loadBackground()
    const probeListener = port.onMessage.addListener.mock.calls.at(-1)![0] as (m: unknown) => void
    probeListener({ type: 'probe' })
    expect(port.postMessage).toHaveBeenCalledWith({ type: 'probe-ack' })
  })

  it('非 probe 消息（pong/bridge）不触发应答', async () => {
    const { port } = await loadBackground()
    const probeListener = port.onMessage.addListener.mock.calls.at(-1)![0] as (m: unknown) => void
    probeListener({ type: 'pong' })
    probeListener({ type: 'bridge', port: 8901 })
    probeListener(null)
    expect(port.postMessage).not.toHaveBeenCalled()
  })
})

describe('get-port 应答过滤', () => {
  it('拒绝普通网页 content script 与其他扩展查询桥端口', async () => {
    const { chrome, port } = await loadBackground()
    const listener = chrome.runtime.onMessage.addListener.mock.calls[0][0]
    const respond = vi.fn()
    for (const sender of [
      {},
      { id: chrome.runtime.id, url: 'https://example.com/' },
      { id: 'foreign-extension', url: chrome.runtime.getURL('sidepanel/sidepanel.html') },
    ]) {
      expect(listener({ type: 'get-bridge-port' }, sender, respond)).toBeUndefined()
    }
    await flushMicrotasks()
    expect(respond).not.toHaveBeenCalled()
    expect(port.postMessage).not.toHaveBeenCalledWith({ type: 'get-port' })
  })

  it('只认 type=bridge 的应答，probe-ack 等消息不误判', async () => {
    const { port, chrome } = await loadBackground()
    const runtimeListener = chrome.runtime.onMessage.addListener.mock.calls[0][0] as (
      msg: unknown,
      sender: unknown,
      respond: (r: unknown) => void,
    ) => boolean
    const respond = vi.fn()
    expect(runtimeListener({ type: 'get-bridge-port' }, {
      id: chrome.runtime.id,
      url: chrome.runtime.getURL('sidepanel/sidepanel.html'),
    }, respond)).toBe(true)
    // 端口钩子先查 storage.session（异步），需先刷空微任务，get-port 应答 listener 才注册
    await flushMicrotasks()

    const tempListener = port.onMessage.addListener.mock.calls.at(-1)![0] as (m: unknown) => void
    tempListener({ type: 'probe-ack' }) // 非应答消息：不 resolve
    await flushMicrotasks()
    expect(respond).not.toHaveBeenCalled()

    tempListener({ type: 'bridge', port: 8901 })
    await flushMicrotasks()
    // 响应含 hostStatus（未安装引导判定源）与 token（桥鉴权字段）：stub 的 connectNative 成功 → installed
    expect(respond).toHaveBeenCalledWith({ port: 8901, token: '', hostStatus: 'installed' })
    expect(port.postMessage).toHaveBeenCalledWith({ type: 'get-port' })
  })

  it('connectNative 失败按错误分类 hostStatus：宿主不存在=not-installed', async () => {
    const ctx = stubChrome()
    const { NativeBridge } = await import('../../../extension/background/native-connection.js')
    // 真机实测（2026-11）两种"宿主不存在"文案均须命中：
    // Edge/Chromium 现行文案
    ctx.chrome.runtime.connectNative = vi.fn(() => {
      throw new Error('Specified native messaging host not found.')
    })
    vi.stubGlobal('chrome', ctx.chrome)
    const b = new NativeBridge()
    b.connect()
    expect(b.hostStatus).toBe('not-installed')
    expect(b.connected).toBe(false)

    // Chrome 系历史文案
    ctx.chrome.runtime.connectNative = vi.fn(() => {
      throw new Error('No such native application com.absorb.desktop')
    })
    const b1 = new NativeBridge()
    b1.connect()
    expect(b1.hostStatus).toBe('not-installed')

    // 其他错误无法定性 → unknown（宁漏报不误报）
    ctx.chrome.runtime.connectNative = vi.fn(() => {
      throw new Error('Access to the specified native messaging host is forbidden')
    })
    const b2 = new NativeBridge()
    b2.connect()
    expect(b2.hostStatus).toBe('unknown')
  })

  it('connectNative 成功 → hostStatus=installed', async () => {
    const { chrome } = await loadBackground()
    expect(chrome.runtime.connectNative).toHaveBeenCalledTimes(1)
    const { NativeBridge } = await import('../../../extension/background/native-connection.js')
    const b = new NativeBridge()
    b.connect()
    expect(b.hostStatus).toBe('installed')
  })
})

// storage.local 桩：set 可编程失败（模拟配额溢出），get 从 backing Map 读取。
// 语义由共享 fixture（fixtures/chrome-stub.ts）提供，此处只包一层保持调用点形状。
// 不传 setImpl 时 set 默认写回 backing（正常路径用例依赖）。
// 模块级定义：存储降级 / quote-queue / 划词消费多组用例共用。
function stubStorage(setImpl?: (obj: Record<string, unknown>) => Promise<void>) {
  const { backing, set, local } = storageStub(setImpl)
  return { backing, set, chromeStub: { storage: { local } } }
}

describe('存储降级（配额防护）', () => {
  it('appendPendingQuote 入队失败时剥离 pageMd 降级重试，保住划词文本', async () => {
    const calls: Record<string, unknown>[] = []
    let failFirst = true
    const { chromeStub } = stubStorage(async (obj) => {
      calls.push(obj)
      if (failFirst) { failFirst = false; throw new Error('QUOTA_BYTES exceeded') }
    })
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '术语解释', pageMd: '超大页面的结构化文本', contentStatus: 'full' })
    expect(calls.length).toBe(2)
    const list = calls[1].pendingQuotes as Array<{ text: string; pageMd: string; contentStatus: string }>
    expect(list[0].text).toBe('术语解释')
    expect(list[0].pageMd).toBe('')
    expect(list[0].contentStatus).toBe('full') // 降级只剥 pageMd，其余字段保全
  })

  it('appendPendingQuote 正常路径整包入队（含 pageMd）', async () => {
    const { chromeStub, backing } = stubStorage()
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '术语', pageMd: '页面文本', contentStatus: 'full' })
    const list = backing.get('pendingQuotes') as Array<{ pageMd: string; contentStatus: string }>
    expect(list).toHaveLength(1)
    expect(list[0].pageMd).toBe('页面文本')
    expect(list[0].contentStatus).toBe('full') // grab.js 产出的完整度上报不得在入队层丢失
  })

  it('appendPendingQuote 同文未消费划词跳过入队', async () => {
    const { chromeStub, backing } = stubStorage(async () => {})
    backing.set('pendingQuotes', [{ id: 500, text: '同文', url: 'http://a', pageMd: 'x' }])
    backing.set('pendingCursor', 100)
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '同文', url: 'http://a', pageMd: 'y' })
    expect(backing.get('pendingQuotes') as unknown[]).toHaveLength(1)
  })

  it('saveState 配额失败时剥离 pageMd 重试且不抛出', async () => {
    const calls: Record<string, unknown>[] = []
    let failFirst = true
    const { chromeStub } = stubStorage(async (obj) => {
      calls.push(obj)
      if (failFirst) { failFirst = false; throw new Error('QUOTA_BYTES exceeded') }
    })
    vi.stubGlobal('chrome', chromeStub)
    const { saveState, state } = await import('../../../extension/sidepanel/js/state.js')
    state.sessions.push({ id: 's1', sessionId: '', quotes: [{ id: 1, text: 't', pageMd: '<big>' }], messages: [], createdAt: 1, updatedAt: 1 })
    await expect(saveState()).resolves.toBeUndefined()
    expect(calls.length).toBe(2)
    const slim = calls[1]['absorb-state'] as { sessions: Array<{ quotes: Array<{ pageMd: string }> }> }
    expect(slim.sessions[0].quotes[0].pageMd).toBe('')
  })

  it('saveState 两次失败也不抛出（主流程不被炸断）', async () => {
    const { chromeStub } = stubStorage(async () => { throw new Error('QUOTA_BYTES exceeded') })
    vi.stubGlobal('chrome', chromeStub)
    const { saveState } = await import('../../../extension/sidepanel/js/state.js')
    await expect(saveState()).resolves.toBeUndefined()
  })
})

describe('重连竞态守卫', () => {
  it('alarm 抢先补连后 5s timer 不再建连，旧管道断开不触发重连', async () => {
    vi.useFakeTimers()
    try {
      const { chrome, ports } = await loadBackground()
      expect(chrome.runtime.connectNative).toHaveBeenCalledTimes(1) // SW 顶层连接

      const alarmListener = chrome.alarms.onAlarm.addListener.mock.calls[0][0] as (a: { name: string }) => void
      // 现役管道（ports[0]）断开 → 调度 5s 重连
      const disc0 = ports[0].onDisconnect.addListener.mock.calls[0][0] as () => void
      disc0()
      // 5s 内 alarm 抢先补连成功
      vi.advanceTimersByTime(1000)
      alarmListener({ name: 'absorb-heartbeat' })
      expect(chrome.runtime.connectNative).toHaveBeenCalledTimes(2)
      // 已被 connectNativeHost 入口清理的 5s timer 到点不再建连
      vi.advanceTimersByTime(10000)
      expect(chrome.runtime.connectNative).toHaveBeenCalledTimes(2)

      // 现役管道（ports[1]）在位时，旧管道（ports[0]）残留断开事件是空操作
      disc0()
      vi.advanceTimersByTime(60000)
      expect(chrome.runtime.connectNative).toHaveBeenCalledTimes(2)

      // 现役管道断开仍正常调度重连
      const disc1 = ports[1].onDisconnect.addListener.mock.calls[0][0] as () => void
      disc1()
      vi.advanceTimersByTime(5000)
      expect(chrome.runtime.connectNative).toHaveBeenCalledTimes(3)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('quote-queue 容量与 id', () => {
  it('超过 30 条上限时裁掉最旧的（保尾部最新划词）', async () => {
    const { chromeStub, backing } = stubStorage()
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    for (let i = 0; i < 35; i++) await appendPendingQuote({ text: '词' + i, url: 'http://a' })
    const list = backing.get('pendingQuotes') as Array<{ text: string }>
    expect(list).toHaveLength(30)
    expect(list[0].text).toBe('词5') // 最旧 5 条被裁
    expect(list[29].text).toBe('词34')
  })

  it('同毫秒连续入队 id 仍严格单调递增', async () => {
    const { chromeStub, backing } = stubStorage()
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    for (let i = 0; i < 3; i++) await appendPendingQuote({ text: '词' + i, url: 'http://a' })
    const list = backing.get('pendingQuotes') as Array<{ id: number }>
    expect(list).toHaveLength(3)
    expect(list[0].id).toBeLessThan(list[1].id)
    expect(list[1].id).toBeLessThan(list[2].id)
  })

  it('已被消费（id ≤ 游标）的同文划词放行重新入队（删除标签后可再次引用）', async () => {
    const { chromeStub, backing } = stubStorage(async () => {})
    backing.set('pendingQuotes', [{ id: 50, text: '同文', url: 'http://a', pageMd: '' }])
    backing.set('pendingCursor', 100)
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '同文', url: 'http://a', pageMd: 'y' })
    const list = backing.get('pendingQuotes') as Array<{ id: number }>
    expect(list).toHaveLength(2)
    expect(list[1].id).toBeGreaterThan(100) // 新条目 id 必须大于游标才能被再次消费
  })

  it('同 URL 未消费条目已带 pageMd 时，新条目置空引用（批量划词不重复存整页文本）', async () => {
    const { chromeStub, backing } = stubStorage()
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '第一段', url: 'http://a', pageMd: '整页文本' })
    await appendPendingQuote({ text: '第二段', url: 'http://a', pageMd: '整页文本' })
    const list = backing.get('pendingQuotes') as Array<{ pageMd: string }>
    expect(list).toHaveLength(2)
    expect(list[0].pageMd).toBe('整页文本') // 未消费窗口内同页首条带全量副本
    expect(list[1].pageMd).toBe('') // 后续条目置空，消费时回填
  })

  it('已消费窗口的同 URL 划词重新入队仍带全量 pageMd（新批次首条有料）', async () => {
    const { chromeStub, backing } = stubStorage()
    backing.set('pendingQuotes', [{ id: 50, text: '旧词', url: 'http://a', pageMd: '整页文本' }])
    backing.set('pendingCursor', 100)
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '新词', url: 'http://a', pageMd: '整页文本' })
    const list = backing.get('pendingQuotes') as Array<{ id: number; pageMd: string }>
    expect(list[1].pageMd).toBe('整页文本') // 游标已推进：不与已消费条目去重
  })

  it('不同 URL 不互相去重 pageMd', async () => {
    const { chromeStub, backing } = stubStorage()
    vi.stubGlobal('chrome', chromeStub)
    const { appendPendingQuote } = await import('../../../extension/background/quote-queue.js')
    await appendPendingQuote({ text: '甲页划词', url: 'http://a', pageMd: '页面A' })
    await appendPendingQuote({ text: '乙页划词', url: 'http://b', pageMd: '页面B' })
    const list = backing.get('pendingQuotes') as Array<{ pageMd: string }>
    expect(list[0].pageMd).toBe('页面A')
    expect(list[1].pageMd).toBe('页面B')
  })
})

describe('划词消费（游标推进 + 串行尾链）', () => {
  it('流式中跳过消费，游标不推进', async () => {
    const { chromeStub, backing } = stubStorage()
    backing.set('pendingQuotes', [{ id: 10, text: '甲', url: '', pageMd: '' }])
    vi.stubGlobal('chrome', chromeStub)
    const { consumePendingQuotes, setStreaming } = await import('../../../extension/sidepanel/js/state.js')
    setStreaming(true)
    await expect(consumePendingQuotes()).resolves.toBe(false)
    expect(backing.has('pendingCursor')).toBe(false) // 游标未推进
  })

  it('消费按 id 升序并入当前会话，游标推进到最大 id', async () => {
    const { chromeStub, backing } = stubStorage()
    backing.set('pendingQuotes', [
      { id: 100, text: '甲', url: '', pageMd: '' },
      { id: 50, text: '乙', url: '', pageMd: '' }, // 乱序入队
    ])
    vi.stubGlobal('chrome', chromeStub)
    const { consumePendingQuotes } = await import('../../../extension/sidepanel/js/state.js')
    const fresh = await consumePendingQuotes()
    expect((fresh as Array<{ id: number }>).map((q) => q.id)).toEqual([50, 100])
    expect(backing.get('pendingCursor')).toBe(100)
    const st = backing.get('absorb-state') as { sessions: Array<{ quotes: Array<{ id: number }> }> }
    expect(st.sessions[0].quotes.map((q) => q.id)).toEqual([50, 100])
  })

  it('并发入口经串行尾链去重，不重复消费同一划词', async () => {
    const { chromeStub, backing } = stubStorage()
    backing.set('pendingQuotes', [
      { id: 10, text: '甲', url: '', pageMd: '' },
      { id: 20, text: '乙', url: '', pageMd: '' },
    ])
    vi.stubGlobal('chrome', chromeStub)
    const { consumePendingQuotes } = await import('../../../extension/sidepanel/js/state.js')
    const p1 = consumePendingQuotes()
    const p2 = consumePendingQuotes() // 与 p1 并发：若不串行化会读到同一游标重复消费
    const [r1, r2] = await Promise.all([p1, p2])
    expect((r1 as Array<{ id: number }>).map((q) => q.id)).toEqual([10, 20])
    expect(r2).toBeNull() // 第二次调用读到已推进的游标 → 无增量
    const st = backing.get('absorb-state') as { sessions: Array<{ quotes: unknown[] }> }
    expect(st.sessions[0].quotes).toHaveLength(2) // 无重复 chip
  })

  it('批内同 URL pageMd 回填：入队置空条目消费时补齐整页文本', async () => {
    const { chromeStub, backing } = stubStorage()
    // 形状同 quote-queue 去重后的存储：同页首条带 pageMd，后续条目置空
    backing.set('pendingQuotes', [
      { id: 10, text: '甲', url: 'http://a', pageMd: '整页文本' },
      { id: 20, text: '乙', url: 'http://a', pageMd: '' },
      { id: 30, text: '丙', url: 'http://b', pageMd: '' }, // 异页且无来源：保持为空
    ])
    vi.stubGlobal('chrome', chromeStub)
    const { consumePendingQuotes } = await import('../../../extension/sidepanel/js/state.js')
    const fresh = (await consumePendingQuotes()) as Array<{ id: number; pageMd: string }>
    expect(fresh.find((q) => q.id === 10)!.pageMd).toBe('整页文本')
    expect(fresh.find((q) => q.id === 20)!.pageMd).toBe('整页文本') // 从批内先到者回填
    expect(fresh.find((q) => q.id === 30)!.pageMd).toBe('') // 异页无来源，宁缺勿错
    const st = backing.get('absorb-state') as { sessions: Array<{ quotes: Array<{ pageMd: string }> }> }
    expect(st.sessions[0].quotes.find((q) => q.pageMd === '整页文本')).toBeTruthy()
  })

  it('会话已有同页引用时，跨批消费从已有引用回填新批置空条目', async () => {
    const { chromeStub, backing } = stubStorage()
    backing.set('pendingQuotes', [{ id: 20, text: '乙', url: 'http://a', pageMd: '' }])
    vi.stubGlobal('chrome', chromeStub)
    const { consumePendingQuotes, state } = await import('../../../extension/sidepanel/js/state.js')
    // 预置会话：上一批消费的同页引用带 pageMd（标签未提交未清空）
    state.sessions = [{ id: 's1', sessionId: '', title: '', quotes: [{ id: 10, text: '甲', url: 'http://a', pageMd: '整页文本' }], messages: [], createdAt: 1, updatedAt: 1 }]
    state.currentSessionId = 's1'
    const fresh = (await consumePendingQuotes()) as Array<{ pageMd: string }>
    expect(fresh[0].pageMd).toBe('整页文本') // 从会话已有引用回填
  })
})
