// net.js 网络层测试：fetchWithRetry 重试分类/退避/外部中止、classifyNetError 文案映射、
// callAgent SSE 流解析（token/reasoning/session/done/断流/错误事件）与 payload 构造。
// net.js 为 ESM，静态导入即可；其依赖 i18n.js 在无 chrome 环境回退 zh-CN → 断言用中文文案。
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { bridgeRuntimeStub, healthBridgeResponse, withHealthFetch } from './fixtures/chrome-stub'
import { fetchWithRetry, classifyNetError, callAgent, getBridgePort } from '../../../extension/sidepanel/js/net.js'
import { setHost } from '../../../extension/sidepanel/js/host/index.js'
import { createExtensionHost } from '../../../extension/sidepanel/js/host/extension-host.js'

setHost(createExtensionHost())

function abortError() {
  return new DOMException('The operation was aborted', 'AbortError')
}

beforeEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('fetchWithRetry — 重试分类', () => {
  it('连接类错误（TypeError）重试至多 attempts 次后抛出，退避间隔生效', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn(() => Promise.reject(new TypeError('Failed to fetch')))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    const p = fetchWithRetry('http://x/api', {}, { attempts: 3, delays: [1000, 2000] })
    const assertion = expect(p).rejects.toThrow(TypeError)
    await vi.advanceTimersByTimeAsync(0) // 第 1 次尝试（创建即发起）
    expect(fetchMock).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1000) // 1s 退避后第 2 次
    expect(fetchMock).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(2000) // 2s 退避后第 3 次
    await assertion
    expect(fetchMock).toHaveBeenCalledTimes(3) // 不超过 attempts
  })

  it('连接超时（AbortError）属于可重试错误：超时后重试，第二次成功', async () => {
    vi.useFakeTimers()
    const fetchMock = vi
      .fn()
      .mockImplementationOnce((_url: string, opts: RequestInit) =>
        // 挂起不返回，模拟 connectTimeoutMs 到点 abort 后 reject
        new Promise((_resolve, reject) => {
          opts.signal!.addEventListener('abort', () => reject(abortError()))
        }))
      .mockImplementationOnce(() => Promise.resolve({ ok: true, status: 200 }))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    const p = fetchWithRetry('http://x/api', {}, { attempts: 3, delays: [1000, 2000], connectTimeoutMs: 5000 })
    const assertion = expect(p).resolves.toMatchObject({ ok: true })
    await vi.advanceTimersByTimeAsync(5000) // 连接超时触发，第 1 次 reject
    await vi.advanceTimersByTimeAsync(1000) // 退避后第 2 次成功
    await assertion
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('非连接类错误（HTTP 逻辑错误）不重试，直接抛出', async () => {
    const fetchMock = vi.fn(() => Promise.reject(new Error('boom')))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))
    await expect(fetchWithRetry('http://x/api', {}, { attempts: 3 })).rejects.toThrow('boom')
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('外部主动中止后不再重试（区分"停止"与"真错误"）', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn(() => Promise.reject(new TypeError('Failed to fetch')))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))
    const ext = new AbortController()

    const p = fetchWithRetry('http://x/api', {}, { attempts: 3, delays: [1000], externalSignal: ext.signal })
    const assertion = expect(p).rejects.toThrow()
    await vi.advanceTimersByTimeAsync(0) // 第 1 次失败 → 排入 1s 退避
    ext.abort() // 用户点"停止"
    await vi.advanceTimersByTimeAsync(1000) // 第 2 次失败 → 侦测到外部中止，不再重试
    await assertion
    expect(fetchMock).toHaveBeenCalledTimes(2) // 未耗尽 attempts
  })

  it('HTTP 状态码错误不在此层重试：原样返回响应交调用方分类', async () => {
    const resp = { ok: false, status: 500 }
    const fetchMock = vi.fn(() => Promise.resolve(resp))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))
    await expect(fetchWithRetry('http://x/api', {})).resolves.toBe(resp)
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})

describe('classifyNetError — 错误文案映射', () => {
  beforeEach(() => {
    // e.message 分支会 console.error 技术细节，测试输出静默
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })

  it('AbortError → 连接超时文案', () => {
    expect(classifyNetError(abortError())).toContain('连接超时')
  })

  it('TypeError → 服务未启动文案', () => {
    expect(classifyNetError(new TypeError('Failed to fetch'))).toContain('助手服务未启动')
  })

  it('已本地化的 Error.message 原样透传', () => {
    expect(classifyNetError(new Error('后端预检提示'))).toBe('后端预检提示')
  })

  it('无信息错误兜底通用文案', () => {
    expect(classifyNetError({})).toContain('发生未知错误')
  })
})

describe('getBridgePort — 桥端口发现', () => {
  it('sendMessage 失败时返回 0（桌面端未就绪语义）', async () => {
    vi.stubGlobal('chrome', {
      runtime: { sendMessage: vi.fn(() => Promise.reject(new Error('no SW'))) },
    })
    await expect(getBridgePort()).resolves.toBe(0)
  })

  it('应答缺 port 字段时返回 0', async () => {
    vi.stubGlobal('chrome', {
      runtime: { sendMessage: vi.fn(() => Promise.resolve({})) },
    })
    await expect(getBridgePort()).resolves.toBe(0)
  })

  it('端口存在但 /health 不可达时返回 0（陈旧端口）', async () => {
    vi.stubGlobal('chrome', bridgeRuntimeStub(7788))
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('Failed to fetch'))))
    await expect(getBridgePort()).resolves.toBe(0)
  })

  it('端口存在且 /health 返回 Absorb 特征时返回端口', async () => {
    vi.stubGlobal('chrome', bridgeRuntimeStub(7788))
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(healthBridgeResponse())))
    await expect(getBridgePort()).resolves.toBe(7788)
  })

  it('端口存在但 /health 服务特征不匹配时返回 0', async () => {
    vi.stubGlobal('chrome', bridgeRuntimeStub(7788))
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve({
      ok: true,
      status: 200,
      json: async () => ({ ok: true }),
    })))
    await expect(getBridgePort()).resolves.toBe(0)
  })
})

// ---------- callAgent ----------

function stubChromePort(port: number) {
  vi.stubGlobal('chrome', bridgeRuntimeStub(port))
}

// SSE 响应桩：chunks 逐段经 body.getReader() 产出
function sseResponse(chunks: string[]) {
  const encoder = new TextEncoder()
  let i = 0
  return {
    ok: true,
    status: 200,
    body: {
      getReader: () => ({
        read: async () =>
          i < chunks.length
            ? { done: false, value: encoder.encode(chunks[i++]) }
            : { done: true, value: undefined },
      }),
    },
  }
}

describe('callAgent — 桥端口与 HTTP 前置', () => {
  it('端口未知（0）时直接按桌面端未就绪抛出，不发请求', async () => {
    stubChromePort(0)
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))
    await expect(callAgent('问题', [], '', vi.fn(), vi.fn())).rejects.toThrow('桌面端未就绪')
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('端口存在但健康探测失败时按桌面端未就绪抛出，不发 /api/ask', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.reject(new TypeError('Failed to fetch')))
    vi.stubGlobal('fetch', fetchMock)
    await expect(callAgent('问题', [], '', vi.fn(), vi.fn())).rejects.toThrow('桌面端未就绪')
    expect(fetchMock).toHaveBeenCalledTimes(1) // 仅健康探测
    expect(fetchMock.mock.calls[0][0]).toContain('/health')
  })

  it('HTTP 500 不重试，抛服务端错误文案', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.resolve({ ok: false, status: 500 }))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))
    await expect(callAgent('问题', [], '', vi.fn(), vi.fn())).rejects.toThrow('助手服务出错了')
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})

describe('callAgent — SSE 流解析', () => {
  it('token/reasoning/session 事件分发回调，done 收尾 broken=false', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() =>
      Promise.resolve(sseResponse([
        'data: {"type":"reasoning","content":"想"}\n\n',
        'data: {"type":"token","content":"答"}\n\ndata: {"type":"session","sessionId":"s9"}\n\n',
        'data: {"done":true}\n\n',
      ])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    const onToken = vi.fn()
    const onReasoning = vi.fn()
    const onSession = vi.fn()
    const r = await callAgent('问题', [], '', onToken, onReasoning, undefined, onSession)
    // done 返回值含 requestId（保存知识回传）与 associations（关联卡片，无命中为 null）；
    // ask_user 时 done 另含 pending/askUser（挂起提问，普通轮恒为 false/null）
    expect(r).toEqual({ sessionId: 's9', requestId: '', associations: null, pending: false, askUser: null, broken: false })
    expect(onReasoning).toHaveBeenCalledWith('想')
    expect(onToken).toHaveBeenCalledWith('答')
    expect(onSession).toHaveBeenCalledWith('s9')
  })

  it('associations 事件（done 前下发）被捕获并随 done 返回', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve(sseResponse([
        'data: {"type":"token","content":"答"}\n\n',
        'data: {"type":"associations","requestId":"r7","kind":"summary","candidates":[{"itemId":"k1"}]}\n\n',
        'data: {"done":true,"requestId":"r7"}\n\n',
      ])))))
    const r = await callAgent('问题', [], '', vi.fn(), vi.fn())
    expect(r).toEqual({
      sessionId: '',
      requestId: 'r7',
      associations: { kind: 'summary', candidates: [{ itemId: 'k1' }] },
      pending: false,
      askUser: null,
      broken: false,
    })
  })

  it('ask_user 卡片帧被捕获（含 kind/questions），done 携带 pending:true（官方 HITL 挂起）', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve(sseResponse([
        'data: {"type":"ask_user","ticketId":"t1","kind":"clarify","requestId":"r8","questions":[{"id":"q1","question":"你想了解哪种？","options":["B+ 树","LSM 树"]}]}\n\n',
        'data: {"done":true,"requestId":"r8","pending":true}\n\n',
      ])))))
    const r = await callAgent('问题', [], '', vi.fn(), vi.fn())
    expect(r).toEqual({
      sessionId: '',
      requestId: 'r8',
      associations: null,
      pending: true,
      askUser: {
        ticketId: 't1',
        kind: 'clarify',
        questions: [{ id: 'q1', question: '你想了解哪种？', options: ['B+ 树', 'LSM 树'] }],
      },
      broken: false,
    })
  })

  it('流结束未收到 done → broken=true（断流信号）', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() => Promise.resolve(sseResponse(['data: {"type":"token","content":"半"}\n\n'])))))
    const r = await callAgent('问题', [], '', vi.fn(), vi.fn())
    expect(r).toEqual({ sessionId: '', broken: true })
  })

  it('error 事件带稳定错误码 → 走本地化码表', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve(sseResponse(['data: {"type":"error","code":"model.auth_invalid"}\n\n'])))))
    await expect(callAgent('问题', [], '', vi.fn(), vi.fn())).rejects.toThrow('API 密钥无效或未授权')
  })

  it('error 事件无码 → 回退 evt.message（后端自带中文提示）', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve(sseResponse(['data: {"type":"error","message":"预检：模型未配置"}\n\n'])))))
    await expect(callAgent('问题', [], '', vi.fn(), vi.fn())).rejects.toThrow('预检：模型未配置')
  })

  it('非法 JSON 的 data 行被跳过不中断流', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve(sseResponse([
        'data: {broken json}\n\n',
        'data: {"type":"token","content":"答"}\n\n',
        'data: {"done":true}\n\n',
      ])))))
    const onToken = vi.fn()
    const r = await callAgent('问题', [], '', onToken, vi.fn())
    expect(r.broken).toBe(false)
    expect(onToken).toHaveBeenCalledTimes(1)
  })
})

describe('callAgent — payload 构造', () => {
  it('单条引用：[[1]] 占位替换为材料摘要锚点，context 携带单元素 quoteTexts', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.resolve(sseResponse(['data: {"done":true}\n\n'])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    await callAgent('这句话什么意思？[[1]]', [{ seq: 1, text: '一二三四五六七八九十一二三四五六七八九十（超长文本）', url: 'http://a', contentStatus: 'full' }], 's1', vi.fn(), vi.fn())
    const body = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(body.question).not.toContain('[[1]]')
    expect(body.question).toContain('…') // 摘要截断符
    expect(body.question).toBe('这句话什么意思？一二三四五六七八九十一二…') // 锚点=前12字摘要（单引用语义）
    expect(body.sessionId).toBe('s1')
    expect(body.context.text).toBe('一二三四五六七八九十一二三四五六七八九十（超长文本）')
    expect(body.context.contentStatus).toBe('full')
    expect(body.context.quoteTexts).toEqual(['一二三四五六七八九十一二三四五六七八九十（超长文本）'])
  })

  it('多条引用：question 无材料拼接，材料以 quoteTexts 数组随 context 上送', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.resolve(sseResponse(['data: {"done":true}\n\n'])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    await callAgent('对比 [[1]] 和 [[2]]', [
      { seq: 1, text: '第一条', url: 'http://a', pageMd: '页面A', contentStatus: 'full' },
      { seq: 2, text: '第二条', url: 'http://a', contentStatus: 'full' },
    ], '', vi.fn(), vi.fn())
    const body = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(body.question).toBe('对比 【引用1】 和 【引用2】') // 锚点保留：无材料拼接段
    expect(body.question).not.toContain('第一条')
    expect(body.context.quoteTexts).toEqual(['第一条', '第二条']) // 序号与 [[n]] 编号一致
    expect(body.context.text).toBe('第一条') // context 主源仍取第一条
    expect(body.context.contentStatus).toBe('full') // contentStatus 随第一条上送（quote-queue 入队透传）
  })

  it('无划词但采集到当前页 → 构造纯页面 context 并附 page', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.resolve(sseResponse(['data: {"done":true}\n\n'])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    const page = { url: 'http://p', title: 'T', pageMd: '页面正文', contentStatus: 'full' }
    await callAgent('总结这一页', [], '', vi.fn(), vi.fn(), undefined, undefined, page)
    const body = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(body.context).toEqual({ text: '', paragraph: '', pageContext: '', url: 'http://p', pageMd: '页面正文', contentStatus: 'full' })
    expect(body.page).toEqual(page)
  })

  // F8：payload images 增 id/source/alt——后端 G2 按 [[absorb-image:id]] 关联产出有序 ContentParts
  it('图片 payload 携带 id/source/alt 与尺寸，占位符原样保留', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.resolve(sseResponse(['data: {"done":true}\n\n'])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    const images = [{ id: 'img-1', source: 'clipboard', alt: '架构图', dataUrl: 'data:image/jpeg;base64,X', mime: 'image/jpeg', w: 100, h: 50 }]
    await callAgent('看[[absorb-image:img-1]]这张图', [], 's2', vi.fn(), vi.fn(), undefined, undefined, null, images)
    const body = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(body.images).toEqual([images[0]]) // 全字段透传：id/source/alt/dataUrl/mime/w/h
    expect(body.question).toContain('[[absorb-image:img-1]]') // 图片占位符不做替换（替换仅针对划词 [[n]]）
  })

  // W9：source=page 的附件派生 context.pageImages 元数据，后端据此渲染 <page_images> 块
  it('source=page 附件派生 context.pageImages；手动附件与无 context 场景不产生', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.resolve(sseResponse(['data: {"done":true}\n\n'])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))

    const images = [
      { id: 'img-manual', source: 'clipboard', alt: '粘贴图', dataUrl: 'data:image/jpeg;base64,X', mime: 'image/jpeg', w: 10, h: 10 },
      { id: 'page-img-1', source: 'page', alt: '架构图', dataUrl: 'data:image/png;base64,Y', mime: 'image/png', w: 20, h: 20 },
    ]
    const page = { url: 'http://p', title: 'T', pageMd: '页面正文', contentStatus: 'full' }
    await callAgent('总结这一页', [], '', vi.fn(), vi.fn(), undefined, undefined, page, images)
    const body = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(body.context.pageImages).toEqual([{ id: 'page-img-1', alt: '架构图', order: 1 }]) // 手动附件不进元数据，order=附件数组下标

    await callAgent('问文字', [], '', vi.fn(), vi.fn(), undefined, undefined, page, [images[0]])
    const body2 = JSON.parse(fetchMock.mock.calls[1][1].body)
    expect(body2.context.pageImages).toBeUndefined() // 全手动附件：无元数据

    await callAgent('裸问题', [], '', vi.fn(), vi.fn())
    expect(JSON.parse(fetchMock.mock.calls[2][1].body).context).toBeNull() // 无 context 不凭空构造
  })
})

// ---------- callAgentAnswer（ask_user 续答，官方 HITL） ----------

import { callAgentAnswer } from '../../../extension/sidepanel/js/net.js'

describe('callAgentAnswer — 续答流解析', () => {
  it('token 分发回调，done 返回 requestId（pending 恒 false），body 为批量 answers', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() =>
      Promise.resolve(sseResponse([
        'data: {"type":"token","content":"续"}\n\n',
        'data: {"done":true,"requestId":"r9"}\n\n',
      ])))
    vi.stubGlobal('fetch', withHealthFetch(fetchMock))
    const onToken = vi.fn()
    const answers = [{ questionId: 'q1', answer: 'LSM 树' }]
    const r = await callAgentAnswer('s1', 't1', answers, onToken, vi.fn())
    expect(r).toEqual({ requestId: 'r9', pending: false, askUser: null, broken: false })
    expect(onToken).toHaveBeenCalledWith('续')
    const body = JSON.parse(fetchMock.mock.calls[0][1].body)
    expect(body).toEqual({ sessionId: 's1', ticketId: 't1', answers })
  })

  it('续答流内 ask_user 帧（连环追问）与 done.pending 透传到返回值', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve(sseResponse([
        'data: {"type":"ask_user","ticketId":"t2","kind":"confirm","requestId":"r10","questions":[{"id":"q1","question":"确认发布？","options":["发布","取消"]}]}\n\n',
        'data: {"done":true,"requestId":"r10","pending":true}\n\n',
      ])))))
    const r = await callAgentAnswer('s1', 't1', [{ questionId: 'q1', answer: '发布' }], vi.fn(), vi.fn())
    expect(r).toEqual({
      requestId: 'r10',
      pending: true,
      askUser: {
        ticketId: 't2',
        kind: 'confirm',
        questions: [{ id: 'q1', question: '确认发布？', options: ['发布', '取消'] }],
      },
      broken: false,
    })
  })

  it('端口存在但健康探测失败时按桌面端未就绪抛出', async () => {
    stubChromePort(8901)
    const fetchMock = vi.fn(() => Promise.reject(new TypeError('Failed to fetch')))
    vi.stubGlobal('fetch', fetchMock)
    await expect(callAgentAnswer('s1', 't1', [{ questionId: 'q1', answer: '答案' }])).rejects.toThrow('桌面端未就绪')
    expect(fetchMock).toHaveBeenCalledTimes(1) // 仅健康探测
    expect(fetchMock.mock.calls[0][0]).toContain('/health')
  })

  it('4xx 校验错误取 message 抛出（非 SSE）', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() =>
      Promise.resolve({ ok: false, status: 400, json: async () => ({ code: 1, message: '会话不存在或已清理，无法继续回答' }) }))))
    await expect(callAgentAnswer('s1', 't1', [{ questionId: 'q1', answer: '答案' }])).rejects.toThrow('会话不存在或已清理')
  })

  it('流结束未收到 done → broken=true', async () => {
    stubChromePort(8901)
    vi.stubGlobal('fetch', withHealthFetch(vi.fn(() => Promise.resolve(sseResponse(['data: {"type":"token","content":"半"}\n\n'])))))
    const r = await callAgentAnswer('s1', 't1', [{ questionId: 'q1', answer: '答案' }], vi.fn(), vi.fn())
    expect(r).toEqual({ requestId: '', pending: false, askUser: null, broken: true })
  })
})
