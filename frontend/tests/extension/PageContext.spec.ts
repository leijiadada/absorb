import { describe, expect, it, vi, beforeEach } from 'vitest'

// page-context 依赖 chrome.tabs/scripting 注入采集，先装 chrome 桩再动态导入
function stubChrome(grabResult: unknown, opts: { throwOnExecute?: boolean } = {}) {
  let executeCount = 0
  const chrome = {
    tabs: {
      query: vi.fn(async () => [{ id: 7, url: 'https://a.com/x', title: 'A 页' }]),
    },
    scripting: {
      executeScript: opts.throwOnExecute
        ? vi.fn(async () => { throw new Error('cannot access contents of the page') })
        : vi.fn(async () => [{ result: grabResult }]),
    },
  }
  return { chrome, get executeCount() { return executeCount } }
}

async function loadPageContext(grabResult: unknown, opts: { throwOnExecute?: boolean } = {}) {
  const ctx = stubChrome(grabResult, opts)
  vi.stubGlobal('chrome', ctx.chrome)
  const mod = await import('../../../extension/sidepanel/js/page-context.js')
  return { ctx, mod }
}

const GRAB = {
  url: 'https://a.com/x',
  pageMd: '# 标题\n\n正文',
  contentStatus: 'full',
  images: [{ id: 'img-1', order: 1, src: 'https://a.com/1.png', alt: '架构图' }],
}

const tab = () => ({ id: 7, url: 'https://a.com/x', title: 'A 页' })

beforeEach(() => {
  vi.resetModules()
  vi.unstubAllGlobals()
  vi.useFakeTimers()
})

describe('页面快照共享缓存', () => {
  it('同 tab 同 URL 多次采集只注入一次，images 随快照透传', async () => {
    const { ctx, mod } = await loadPageContext(GRAB)
    const p1 = await mod.captureActivePage(tab())
    const p2 = await mod.captureActivePage(tab())
    const p3 = await mod.captureActivePage(tab())
    expect(ctx.chrome.scripting.executeScript).toHaveBeenCalledTimes(1)
    expect(p1.pageMd).toBe('# 标题\n\n正文')
    expect(p2).toBe(p1)
    expect(p3.images).toEqual(GRAB.images)
    expect(mod.getCachedPageSnapshot(7, 'https://a.com/x')).toBe(p1)
  })

  it('URL 变化（导航换页）缓存失效，重新注入采集', async () => {
    const { ctx, mod } = await loadPageContext(GRAB)
    await mod.captureActivePage(tab())
    const nav = { id: 7, url: 'https://a.com/y', title: 'A 页' }
    const p2 = await mod.captureActivePage(nav)
    expect(ctx.chrome.scripting.executeScript).toHaveBeenCalledTimes(2)
    expect(p2.url).toBe('https://a.com/y')
    expect(mod.getCachedPageSnapshot(7, 'https://a.com/y')).toBe(p2)
    expect(mod.getCachedPageSnapshot(7, 'https://a.com/x')).toBeNull()
  })

  it('超过 30s TTL 缓存失效重新采集，TTL 内持续命中', async () => {
    const { ctx, mod } = await loadPageContext(GRAB)
    await mod.captureActivePage(tab())
    vi.advanceTimersByTime(20 * 1000)
    await mod.captureActivePage(tab())
    expect(ctx.chrome.scripting.executeScript).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(11 * 1000) // 距首次采集 31s，过期
    await mod.captureActivePage(tab())
    expect(ctx.chrome.scripting.executeScript).toHaveBeenCalledTimes(2)
  })

  it('refreshPageSnapshot 用新划词覆盖同页 pageMd 并续期', async () => {
    const { ctx, mod } = await loadPageContext(GRAB)
    await mod.captureActivePage(tab())
    mod.refreshPageSnapshot({ url: 'https://a.com/x', pageMd: '# 新版正文', contentStatus: 'partial' })
    const p = await mod.captureActivePage(tab())
    expect(ctx.chrome.scripting.executeScript).toHaveBeenCalledTimes(1)
    expect(p.pageMd).toBe('# 新版正文')
    expect(p.contentStatus).toBe('partial')
    // 覆盖时续期：距首采 20s 后仍命中（否则 30s 边界早过）
    vi.advanceTimersByTime(20 * 1000)
    expect(mod.getCachedPageSnapshot(7, 'https://a.com/x')).toBe(p)
  })

  it('refreshPageSnapshot 对异页划词与空 pageMd 不动缓存', async () => {
    const { mod } = await loadPageContext(GRAB)
    const first = await mod.captureActivePage(tab())
    mod.refreshPageSnapshot({ url: 'https://b.com/z', pageMd: '别页' })
    mod.refreshPageSnapshot({ url: 'https://a.com/x', pageMd: '' })
    mod.refreshPageSnapshot(null)
    expect(mod.getCachedPageSnapshot(7, 'https://a.com/x')).toBe(first)
    expect(first.pageMd).toBe(GRAB.pageMd)
  })

  it('注入失败向上抛错且不落缓存，下次采集重新注入', async () => {
    const { ctx, mod } = await loadPageContext(GRAB, { throwOnExecute: true })
    await expect(mod.captureActivePage(tab())).rejects.toThrow('cannot access')
    expect(mod.getCachedPageSnapshot(7, 'https://a.com/x')).toBeNull()
    await expect(mod.captureActivePage(tab())).rejects.toThrow('cannot access')
    expect(ctx.chrome.scripting.executeScript).toHaveBeenCalledTimes(2)
  })
})
