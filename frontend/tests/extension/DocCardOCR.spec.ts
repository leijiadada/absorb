import { beforeEach, afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'

const api = vi.hoisted(() => ({
  prepareDocument: vi.fn(), getOCRStatus: vi.fn(), startOCRInstall: vi.fn(),
  cancelOCRInstall: vi.fn(), submitDocumentOCR: vi.fn(), getActiveDocumentOCR: vi.fn(),
  cancelDocumentOCR: vi.fn(), streamDocumentOCR: vi.fn(),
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
  api.getActiveDocumentOCR.mockResolvedValue(null)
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
  button('开始识别').click()
  await flushPromises()
}

function done(pages = '1-20', status = 'partial') {
  const snapshot = { phase: 'done', result: { documentId: 'document-uuid', status, charCount: 12000, totalPages: 329, recognizedPages: pages, suggestions: ['网络协议是什么？', '分层有什么作用？'] } }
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
    button('继续识别剩余页').click()
    expect(document.querySelector<HTMLInputElement>('.db-ocr-input')!.value).toBe('21-40')
  })

  it('优先段完成后立即解锁提问并展示后台补扫进度条与暂停控制', async () => {
    await start()
    notify({
      phase: 'continuing',
      background: true,
      donePages: 20,
      totalTargetPages: 329,
      totalRecognizedPages: 20,
      percent: 6,
      etaSec: 120,
      result: { documentId: 'doc-bg-uuid', status: 'partial', charCount: 12000, totalPages: 329, recognizedPages: '1-20', suggestions: ['网络协议是什么？', '分层有什么作用？'] },
    })
    await flushPromises()
    expect(await doccard.readyDocumentId(url)).toBe('doc-bg-uuid')
    expect(document.body.textContent).toContain('后台补扫中 · 已完成 20/329 页')
    button('网络协议是什么？→').click()
    expect(ask).toHaveBeenCalledWith('网络协议是什么？')

    // 点暂停：取消后台任务但保留已识别文档与文档 ID
    api.cancelDocumentOCR.mockResolvedValueOnce({
      phase: 'canceled',
      result: { documentId: 'doc-bg-uuid', status: 'partial', charCount: 15000, totalPages: 329, recognizedPages: '1-25' },
    })
    button('暂停').click()
    await flushPromises()
    expect(api.cancelDocumentOCR).toHaveBeenCalledWith('job-1')
    expect(await doccard.readyDocumentId(url)).toBe('doc-bg-uuid')
    expect(document.body.textContent).toContain('已暂停后台识别')
    expect(document.body.textContent).toContain('1-25')
    expect(button('继续识别剩余页')).toBeTruthy()
  })

  it('后台补扫中支持同文档插队优先识别指定页', async () => {
    await start()
    notify({
      phase: 'continuing',
      background: true,
      donePages: 20,
      totalTargetPages: 329,
      totalRecognizedPages: 20,
      percent: 6,
      result: { documentId: 'doc-bg-uuid', status: 'partial', charCount: 12000, totalPages: 329, recognizedPages: '1-20' },
    })
    await flushPromises()
    button('优先识别其他页').click()
    const input = document.querySelector<HTMLInputElement>('.db-ocr-input')!
    input.value = '80-95'
    input.dispatchEvent(new Event('input'))
    api.submitDocumentOCR.mockResolvedValueOnce({ jobId: 'job-2' })
    button('优先识别').click()
    await flushPromises()
    expect(api.submitDocumentOCR).toHaveBeenLastCalledWith(url, 'TCP/IP', '80-95')
  })

  it('后台补扫进度推送原地刷新不重置滚动条与输入焦点，检查点重绘也恢复滚动位置', async () => {
    await start()
    notify({
      phase: 'continuing',
      background: true,
      donePages: 20,
      totalTargetPages: 329,
      totalRecognizedPages: 20,
      percent: 6,
      etaSec: 120,
      result: { documentId: 'doc-bg-uuid', status: 'partial', charCount: 12000, totalPages: 329, recognizedPages: '1-20' },
    })
    await flushPromises()

    button('优先识别其他页').click()
    const panelBefore = document.querySelector<HTMLElement>('.db-panel')!
    const inputBefore = document.querySelector<HTMLInputElement>('.db-ocr-input')!
    panelBefore.scrollTop = 180
    inputBefore.focus()
    inputBefore.value = '80-'
    inputBefore.setSelectionRange(3, 3)
    inputBefore.dispatchEvent(new Event('input'))

    // 1. 普通逐页进度推送（result 未变）：原地更新，不销毁 DOM，滚动与焦点纹丝不动
    notify({
      phase: 'continuing',
      background: true,
      donePages: 25,
      totalTargetPages: 329,
      totalRecognizedPages: 25,
      percent: 8,
      etaSec: 100,
      result: { documentId: 'doc-bg-uuid', status: 'partial', charCount: 12000, totalPages: 329, recognizedPages: '1-20' },
    })
    expect(document.querySelector('.db-panel')).toBe(panelBefore)
    expect(panelBefore.scrollTop).toBe(180)
    expect(document.activeElement).toBe(inputBefore)
    expect(document.querySelector('.db-bg-text')!.textContent).toContain('25/329')
    expect(document.querySelector('.db-badge')!.textContent).toContain('25/329')

    // 2. 检查点推送新 recognizedPages 触发全量重绘：scrollTop 与输入框焦点均被恢复
    notify({
      phase: 'continuing',
      background: true,
      donePages: 44,
      totalTargetPages: 329,
      totalRecognizedPages: 44,
      percent: 13,
      etaSec: 80,
      result: { documentId: 'doc-bg-uuid', status: 'partial', charCount: 25000, totalPages: 329, recognizedPages: '1-44' },
    })
    const panelAfter = document.querySelector<HTMLElement>('.db-panel')!
    const inputAfter = document.querySelector<HTMLInputElement>('.db-ocr-input')!
    expect(panelAfter.scrollTop).toBe(180)
    expect(document.activeElement).toBe(inputAfter)
    expect(inputAfter.value).toBe('80-')
    expect(document.body.textContent).toContain('1-44')

    // 3. 全本完成后（status='ready'），此前展开的选页框应自动收起消失，不展示「重新读取」，已识别页简写为「全部 N 页」
    done('1-329', 'ready')
    await flushPromises()
    expect(document.querySelector('.db-ocr-input')).toBeNull()
    expect(document.body.textContent).not.toContain('开始识别')
    expect(document.body.textContent).not.toContain('重新读取')
    expect(document.body.textContent).toContain('全部 329 页')
    expect(document.body.textContent).not.toContain('第 1-329 页')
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
    button('继续识别剩余页').click()
    expect(document.querySelector<HTMLInputElement>('.db-ocr-input')!.value).toBe(expected)
  })

  it('取消增量识别后保留已有就绪文档和问答标识', async () => {
    await start()
    done()
    await flushPromises()
    button('继续识别剩余页').click()
    await start()
    button('取消').click()
    await flushPromises()
    expect(await doccard.readyDocumentId(url)).toBe('document-uuid')
    expect(document.body.textContent).toContain('1-20')
    expect(button('继续识别剩余页')).toBeTruthy()
  })

  it('提交失败显示阶段并恢复选页入口', async () => {
    api.submitDocumentOCR.mockRejectedValue(new Error('提交 OCR 识别任务失败：无法连接桌面端'))
    await start()
    expect(document.body.textContent).toContain('提交 OCR 识别任务失败')
    expect(document.querySelector('.db-progress')).toBeNull()
    expect(button('开始识别')).toBeTruthy()
  })

  it('增量识别进度流失败后保留已有文档并显示错误', async () => {
    await start()
    done()
    await flushPromises()
    api.streamDocumentOCR.mockRejectedValue(new Error('任务已提交，读取 OCR 进度流中断；恢复 OCR 任务进度失败'))
    button('继续识别剩余页').click()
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
