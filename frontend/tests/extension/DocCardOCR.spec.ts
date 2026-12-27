import { beforeEach, afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'

const api = vi.hoisted(() => ({
  prepareDocument: vi.fn(), getOCRStatus: vi.fn(), startOCRInstall: vi.fn(),
  cancelOCRInstall: vi.fn(), submitDocumentOCR: vi.fn(), cancelDocumentOCR: vi.fn(),
  streamDocumentOCR: vi.fn(),
}))
vi.mock('../../../extension/sidepanel/js/extension-api.js', () => api)

const url = 'https://example.com/tcpip.pdf'
let notify: (snapshot: any) => void
let finish: (snapshot: any) => void
let doccard: typeof import('../../../extension/sidepanel/js/doccard.js')
let ask: ReturnType<typeof vi.fn>

function button(text: string) {
  const b = [...document.querySelectorAll<HTMLButtonElement>('#docCard button')].find(b => b.textContent === text)
  expect(b, text).toBeTruthy()
  return b!
}

beforeEach(async () => {
  vi.resetModules()
  vi.resetAllMocks()
  document.body.innerHTML = '<div id="docCard"></div>'
  vi.stubGlobal('chrome', {
    storage: { local: { get: vi.fn().mockResolvedValue({}), set: vi.fn().mockResolvedValue(undefined) } },
    tabs: { query: vi.fn().mockResolvedValue([{ url, title: 'TCP/IP' }]), onActivated: { addListener: vi.fn() }, onUpdated: { addListener: vi.fn() } },
    i18n: { getUILanguage: () => 'zh-CN' },
  })
  api.prepareDocument.mockResolvedValue({ status: 'no_text', totalPages: 329, ocrInstalled: true })
  api.getOCRStatus.mockResolvedValue({ installed: true })
  api.submitDocumentOCR.mockResolvedValue({ jobId: 'job-1' })
  api.cancelDocumentOCR.mockResolvedValue({ phase: 'canceled' })
  api.streamDocumentOCR.mockImplementation((_id, onEvent, signal) => new Promise((resolve, reject) => {
    notify = onEvent
    finish = resolve
    signal.addEventListener('abort', () => reject(new DOMException('canceled', 'AbortError')))
  }))
  doccard = await import('../../../extension/sidepanel/js/doccard.js')
  ask = vi.fn()
  await doccard.initDocCard({ ask })
  button('读取文档').click()
  await flushPromises()
})

afterEach(() => { vi.unstubAllGlobals() })

async function start() {
  button('识别所选页').click()
  await flushPromises()
}

function done(pages = '1-20') {
  const snapshot = { phase: 'done', result: { documentId: 'document-uuid', status: 'partial', charCount: 12000, totalPages: 329, recognizedPages: pages, suggestions: ['网络协议是什么？', '分层有什么作用？'] } }
  notify(snapshot)
  finish(snapshot)
}

describe('扫描件 OCR 文档卡交互', () => {
  it('1–20 页实时进度、完成后的文档 ID、建议问答和增量范围', async () => {
    expect(document.querySelector<HTMLInputElement>('.db-ocr-input')!.value).toBe('1-20')
    document.querySelector('.db-ocr-input')!.dispatchEvent(new Event('input'))
    await start()
    expect(api.submitDocumentOCR).toHaveBeenCalledWith(url, 'TCP/IP', '1-20')
    notify({ phase: 'ocr', donePages: 5, totalTargetPages: 20, percent: 25, etaSec: 15 })
    expect(document.querySelector('.db-progress-bar')!.getAttribute('style')).toContain('scaleX(0.25)')
    expect(document.body.textContent).toContain('5/20')
    done()
    await flushPromises()
    expect(await doccard.readyDocumentId(url)).toBe('document-uuid')
    button('网络协议是什么？→').click()
    expect(ask).toHaveBeenCalledWith('网络协议是什么？')
    button('识别更多页').click()
    expect(document.querySelector<HTMLInputElement>('.db-ocr-input')!.value).toBe('21-40')
  })

  it('取消后恢复选页入口，保留草稿并可重新启动', async () => {
    await start()
    notify({ phase: 'ocr', donePages: 3, totalTargetPages: 20, percent: 15 })
    button('取消').click()
    await flushPromises()
    expect(api.cancelDocumentOCR).toHaveBeenCalledWith('job-1')
    expect(document.body.textContent).toContain('已取消 OCR 识别')
    expect(document.querySelector('.db-progress')).toBeNull()
    await start()
    expect(api.submitDocumentOCR).toHaveBeenCalledTimes(2)
    done()
    await flushPromises()
  })

  it.each([['1-3,8-20', '4-7'], ['1-325', '326-329']])('增量范围跳过已识别页 %s', async (pages, expected) => {
    await start()
    done(pages)
    await flushPromises()
    button('识别更多页').click()
    expect(document.querySelector<HTMLInputElement>('.db-ocr-input')!.value).toBe(expected)
  })

  it('取消增量识别后保留已有就绪文档和问答标识', async () => {
    await start()
    done()
    await flushPromises()
    button('识别更多页').click()
    await start()
    button('取消').click()
    await flushPromises()
    expect(await doccard.readyDocumentId(url)).toBe('document-uuid')
    expect(document.body.textContent).toContain('1-20')
    expect(button('识别更多页')).toBeTruthy()
  })

  it('提交失败显示阶段并恢复选页入口', async () => {
    api.submitDocumentOCR.mockRejectedValue(new Error('提交 OCR 识别任务失败：无法连接桌面端'))
    await start()
    expect(document.body.textContent).toContain('提交 OCR 识别任务失败')
    expect(document.querySelector('.db-progress')).toBeNull()
    expect(button('识别所选页')).toBeTruthy()
  })

  it('增量识别进度流失败后保留已有文档并显示错误', async () => {
    await start()
    done()
    await flushPromises()
    api.streamDocumentOCR.mockRejectedValue(new Error('任务已提交，读取 OCR 进度流中断；恢复 OCR 任务进度失败'))
    button('识别更多页').click()
    await start()
    expect(await doccard.readyDocumentId(url)).toBe('document-uuid')
    expect(document.body.textContent).toContain('读取 OCR 进度流中断')
  })

  it('取消请求失败时继续显示任务进度，允许重试取消', async () => {
    await start()
    api.cancelDocumentOCR.mockRejectedValueOnce(new Error('取消 OCR 任务失败：无法连接桌面端'))
    button('取消').click()
    await flushPromises()
    expect(document.body.textContent).toContain('取消 OCR 任务失败')
    expect(document.querySelector('.db-progress')).not.toBeNull()
    expect(button('取消').disabled).toBe(false)
    button('取消').click()
    await flushPromises()
    expect(document.body.textContent).toContain('已取消 OCR 识别')
  })
})
