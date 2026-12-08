// page-images.js（W9）测试：评分过滤（阈值/顺序/cap/手动互斥/去重）与下载管线
// （凭据降级、MIME 白名单、部分失败静默）。compressImage 依赖 canvas 绘制，
// jsdom 无真实实现 → 全局 stub Image/canvas 后走完整管线断言资产形状。
import { describe, it, expect, vi, beforeAll, afterEach } from 'vitest'

// render.js 顶层初始化依赖 sidepanel.html 注入的全局 marked，jsdom 无此全局
// → 动态 import 前 stub（同 Image.spec 惯例）
vi.stubGlobal('marked', { setOptions: vi.fn(), use: vi.fn(), parse: () => '' })

// compressImage 经 new Image() 等加载完成：jsdom 不触发 load，用 FakeImage 异步回放
class FakeImage {
  onload: (() => void) | null = null
  onerror: (() => void) | null = null
  naturalWidth = 800
  naturalHeight = 400
  set src(_v: string) {
    setTimeout(() => this.onload?.(), 0)
  }
}
vi.stubGlobal('Image', FakeImage)
// canvas 2d 上下文与编码：jsdom 未实现，桩成可辨识的 dataURL（mime 透传可断言原格式编码）
const toDataURLMock = vi.fn((mime: string) => `data:${mime};base64,stub`)
vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ drawImage: vi.fn() } as unknown as CanvasRenderingContext2D)
vi.spyOn(HTMLCanvasElement.prototype, 'toDataURL').mockImplementation(toDataURLMock as unknown as typeof HTMLCanvasElement.prototype.toDataURL)

let selectPageImages: (...args: unknown[]) => unknown[]
let downloadPageImages: (selected: unknown[]) => Promise<unknown[]>
let PAGE_IMAGE_MIN_SCORE: number
let PAGE_IMAGE_MAX_COUNT: number
beforeAll(async () => {
  const mod = await import('../../../extension/sidepanel/js/page-images.js')
  selectPageImages = mod.selectPageImages
  downloadPageImages = mod.downloadPageImages
  PAGE_IMAGE_MIN_SCORE = mod.PAGE_IMAGE_MIN_SCORE
  PAGE_IMAGE_MAX_COUNT = mod.PAGE_IMAGE_MAX_COUNT
})

afterEach(() => {
  toDataURLMock.mockClear()
})

// 页面快照图片条目工厂（pageconvert.js emitImage 产出的字段形状）
function img(overrides: Record<string, unknown>) {
  return {
    id: 'page-img-1', order: 1,
    src: 'https://a.test/figure.png', alt: '', width: 0, height: 0,
    figure: false, figcaption: false, betweenParagraphs: false,
    score: 0, ...overrides,
  }
}

describe('selectPageImages — 评分过滤', () => {
  it('常量与评分表对齐：门槛 5、上限 4', () => {
    expect(PAGE_IMAGE_MIN_SCORE).toBe(5)
    expect(PAGE_IMAGE_MAX_COUNT).toBe(4)
  })

  it('低于门槛出局：裸 alt 小图（2-3 分）与装饰图（负分）不入选', () => {
    const pageImages = [
      img({ id: 'a', alt: 'small', score: 3 }),
      img({ id: 'b', src: 'https://a.test/logo.png', alt: 'logo', score: -4 }),
      img({ id: 'c', score: 0 }),
    ]
    expect(selectPageImages(pageImages, 0)).toEqual([])
  })

  it('达标图保持文档顺序，超 cap 截取前 4 张', () => {
    const pageImages = [1, 2, 3, 4, 5, 6].map((n) => img({ id: `p${n}`, order: n, src: `https://a.test/f${n}.png`, score: 6 }))
    const picked = selectPageImages(pageImages, 0) as ReturnType<typeof img>[]
    expect(picked.map((p) => p.id)).toEqual(['p1', 'p2', 'p3', 'p4'])
  })

  it('手动附件占用 cap：manualCount=3 只带 1 张，manualCount=4 全部让位', () => {
    const pageImages = [1, 2, 3].map((n) => img({ id: `p${n}`, order: n, score: 6 }))
    expect((selectPageImages(pageImages, 3) as ReturnType<typeof img>[]).map((p) => p.id)).toEqual(['p1'])
    expect(selectPageImages(pageImages, 4)).toEqual([])
  })

  it('非 http(s) src 与截断 src（超长补 …）出局', () => {
    const pageImages = [
      img({ id: 'a', src: 'data:image/png;base64,X', score: 8 }),
      img({ id: 'b', src: '/relative.png', score: 8 }),
      img({ id: 'c', src: 'https://a.test/very-long-' + 'x'.repeat(600) + '…', score: 8 }),
      img({ id: 'd', src: 'https://a.test/ok.png', score: 8 }),
    ]
    expect((selectPageImages(pageImages, 0) as ReturnType<typeof img>[]).map((p) => p.id)).toEqual(['d'])
  })

  it('同 src 去重：页面内重复引用只取首张', () => {
    const pageImages = [
      img({ id: 'a', src: 'https://a.test/same.png', score: 6 }),
      img({ id: 'b', src: 'https://a.test/same.png', score: 6 }),
    ]
    expect((selectPageImages(pageImages, 0) as ReturnType<typeof img>[]).map((p) => p.id)).toEqual(['a'])
  })

  it('非数组入参返回空（快照无 images 字段的旧形态）', () => {
    expect(selectPageImages(undefined, 0)).toEqual([])
  })
})

describe('downloadPageImages — 下载管线', () => {
  function pngBlob() {
    return new Blob([new Uint8Array(64)], { type: 'image/png' })
  }
  function okFetch() {
    return vi.fn(() => Promise.resolve({ ok: true, blob: async () => pngBlob() }))
  }

  it('成功路径：资产形状对齐 ComposerAsset（source=page，原格式编码，含 thumb/sourceUrl）', async () => {
    vi.stubGlobal('fetch', okFetch())
    const assets = await downloadPageImages([img({ id: 'a', alt: '架构图' })])
    expect(assets).toHaveLength(1)
    const a = assets[0] as Record<string, unknown>
    expect(a.source).toBe('page')
    expect(a.alt).toBe('架构图')
    expect(a.sourceUrl).toBe('https://a.test/figure.png')
    expect(a.dataUrl).toBe('data:image/png;base64,stub') // 原格式（png）编码
    expect(a.mime).toBe('image/png')
    expect(a.w).toBe(800) // 800 < maxW 1280 不缩放
    expect(a.h).toBe(400)
    expect(a.thumb).toBe('data:image/jpeg;base64,stub') // 192px 缩略走默认 JPEG
    expect(String(a.id)).toMatch(/^img-/)
  })

  it('fetch 失败（含两段凭据均 403）→ 全部静默出局，返回空数组', async () => {
    const fetchMock = vi.fn(() => Promise.resolve({ ok: false, status: 403 }))
    vi.stubGlobal('fetch', fetchMock)
    expect(await downloadPageImages([img({})])).toEqual([])
    expect(fetchMock).toHaveBeenCalledTimes(2) // include → omit 两段
  })

  it('MIME 不在白名单且扩展名无法推断 → 跳过该图', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve({ ok: true, blob: async () => new Blob([new Uint8Array(8)], { type: 'image/gif' }) })))
    expect(await downloadPageImages([img({ src: 'https://a.test/anim' })])).toEqual([])
  })

  it('MIME 缺失时按 src 扩展名推断（jpg → image/jpeg）', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve({ ok: true, blob: async () => new Blob([new Uint8Array(8)], { type: '' }) })))
    const assets = await downloadPageImages([img({ src: 'https://a.test/photo.jpg' })])
    expect((assets[0] as Record<string, unknown>).mime).toBe('image/jpeg')
  })

  it('部分失败不牵连：单图挂掉只影响自身（allSettled）', async () => {
    const fetchMock = vi.fn((src: string) =>
      Promise.resolve(src.includes('bad') ? { ok: false, status: 404 } : { ok: true, blob: async () => pngBlob() }))
    vi.stubGlobal('fetch', fetchMock)
    const assets = await downloadPageImages([
      img({ id: 'bad', src: 'https://a.test/bad.png' }),
      img({ id: 'good', src: 'https://a.test/good.png' }),
    ])
    expect((assets as Record<string, unknown>[]).map((a) => a.sourceUrl)).toEqual(['https://a.test/good.png'])
  })

  it('同 src 去重后只发起一次下载', async () => {
    const fetchMock = okFetch()
    vi.stubGlobal('fetch', fetchMock)
    await downloadPageImages(selectPageImages([
      img({ id: 'a', src: 'https://a.test/same.png', score: 6 }),
      img({ id: 'b', src: 'https://a.test/same.png', score: 6 }),
    ], 0))
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})
