import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
const creds = vi.hoisted(() => vi.fn())
vi.mock('../../../extension/sidepanel/js/net.js', () => ({
  resolveBridgeCreds: creds,
  authHeaders: (token: string, extra = {}) => ({ ...extra, Authorization: `Bearer ${token}` }),
}))
import { getOCRStatus, submitDocumentOCR, getActiveDocumentOCR, streamDocumentOCR } from '../../../extension/sidepanel/js/extension-api.js'

beforeEach(() => {
  vi.resetAllMocks()
  creds.mockResolvedValue({ base: 'http://127.0.0.1:1234', token: 'test-token' })
})
afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers() })

function streamReader(read: ReturnType<typeof vi.fn>) {
  const reader = { read, cancel: vi.fn().mockResolvedValue(undefined), releaseLock: vi.fn() }
  return { reader, response: { ok: true, body: { getReader: () => reader } } }
}
const done = { phase: 'done', donePages: 20, percent: 100, result: { documentId: 'uuid' } }

describe('OCR 请求阶段与进度流恢复', () => {
  it.each([
    ['status', () => getOCRStatus(), '检查 OCR 组件状态失败'],
    ['submit', () => submitDocumentOCR('https://example.com/book.pdf', '', '1-20'), '提交 OCR 识别任务失败'],
  ])('%s 网络失败显示明确中文阶段', async (stage, call, text) => {
    const fetchMock = vi.fn().mockRejectedValue(new TypeError('network error'))
    vi.stubGlobal('fetch', fetchMock)
    await expect((call as () => Promise<any>)()).rejects.toMatchObject({ ocrStage: stage, message: expect.stringContaining(text) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('提交响应体读取失败不自动重发任务', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, json: () => Promise.reject(new TypeError('network error')) })
    vi.stubGlobal('fetch', fetchMock)
    await expect(submitDocumentOCR('https://example.com/book.pdf', '', '1-20')).rejects.toMatchObject({ ocrStage: 'submit_response', message: expect.stringContaining('任务可能已经创建') })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('收到 done 后立即结束，不受随后 network error 影响', async () => {
    const read = vi.fn().mockResolvedValueOnce({ done: false, value: new TextEncoder().encode(`data: ${JSON.stringify(done)}\n\n`) }).mockRejectedValue(new TypeError('network error'))
    const { reader, response } = streamReader(read)
    const fetchMock = vi.fn().mockResolvedValue(response)
    vi.stubGlobal('fetch', fetchMock)
    await expect(streamDocumentOCR('job-1')).resolves.toEqual(done)
    expect(read).toHaveBeenCalledTimes(1)
    expect(reader.cancel).toHaveBeenCalledTimes(1)
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('进度流连接失败后查询同一任务，持续更新并恢复完成结果', async () => {
    vi.useFakeTimers()
    const fetchMock = vi.fn()
      .mockRejectedValueOnce(new TypeError('network error'))
      .mockResolvedValueOnce({ ok: true, json: async () => ({ phase: 'ocr', donePages: 5, percent: 25 }) })
      .mockResolvedValueOnce({ ok: true, json: async () => done })
    vi.stubGlobal('fetch', fetchMock)
    const notify = vi.fn()
    const pending = streamDocumentOCR('job-1', notify)
    await vi.advanceTimersByTimeAsync(500)
    await expect(pending).resolves.toEqual(done)
    expect(notify.mock.calls.map(c => c[0].percent)).toEqual([25, 100])
    expect(fetchMock.mock.calls.every(c => !c[1]?.method || c[1].method === 'GET')).toBe(true)
    expect(fetchMock.mock.calls[1][0]).toBe('http://127.0.0.1:1234/api/page/prepare/jobs/job-1')
  })

  it('读取流中断且恢复失败时保留具体阶段', async () => {
    vi.useFakeTimers()
    const { response } = streamReader(vi.fn().mockRejectedValue(new TypeError('network error')))
    const fetchMock = vi.fn().mockResolvedValueOnce(response).mockRejectedValue(new TypeError('network error'))
    vi.stubGlobal('fetch', fetchMock)
    const pending = expect(streamDocumentOCR('job-1')).rejects.toMatchObject({
      ocrStage: 'progress_read', message: expect.stringContaining('读取 OCR 进度流中断；恢复 OCR 任务进度失败'),
    })
    await vi.advanceTimersByTimeAsync(1000)
    await pending
    expect(fetchMock).toHaveBeenCalledTimes(4)
  })

  it('连接流和恢复均失败时提示连接阶段，而非提交失败', async () => {
    vi.useFakeTimers()
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('network error')))
    const assertion = expect(streamDocumentOCR('job-1')).rejects.toMatchObject({
      ocrStage: 'progress_connect', message: expect.stringContaining('任务已提交，连接 OCR 进度流失败'),
    })
    await vi.advanceTimersByTimeAsync(1000)
    await assertion
  })

  it('取消时保持 AbortError，不启动状态恢复', async () => {
    const controller = new AbortController()
    controller.abort()
    const fetchMock = vi.fn().mockRejectedValue(new DOMException('Aborted', 'AbortError'))
    vi.stubGlobal('fetch', fetchMock)
    await expect(streamDocumentOCR('job-1', undefined, controller.signal)).rejects.toMatchObject({ name: 'AbortError' })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('按 URL 查询活跃任务：活跃返回 job，无活跃或异常静默返回 null', async () => {
    const activeJob = { jobId: 'job-bg', phase: 'continuing', background: true }
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({ ok: true, json: async () => ({ active: true, job: activeJob }) })
      .mockResolvedValueOnce({ ok: true, json: async () => ({ active: false }) })
      .mockRejectedValueOnce(new TypeError('offline'))
    vi.stubGlobal('fetch', fetchMock)
    await expect(getActiveDocumentOCR('https://example.com/a.pdf')).resolves.toEqual(activeJob)
    await expect(getActiveDocumentOCR('https://example.com/a.pdf')).resolves.toBeNull()
    await expect(getActiveDocumentOCR('https://example.com/a.pdf')).resolves.toBeNull()
  })
})
