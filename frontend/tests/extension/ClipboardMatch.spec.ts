import { describe, it, expect } from 'vitest'
// image-resolver 与 htmlToContent 图文配对钩子均为纯函数（无 chrome 依赖），jsdom 直测
import { resolveImageFiles, matchPasteImages, planImagePlacement } from '../../../extension/sidepanel/js/clipboard/image-resolver.js'
import { htmlToContent, imageMention } from '../../../extension/sidepanel/js/clipboard/html-to-content.js'

const file = (name: string) => ({ type: 'image/png', name } as unknown as File)
const collect = (html: string) => {
  const refs: Array<{ url: string; alt: string }> = []
  htmlToContent(html, { imgCollector: (info) => refs.push(info) })
  return refs
}
// plan 形状与 index.js 组装口径一致：data 位 → File 位 → 远程位
const buildPlan = (refs: Array<{ url: string; alt: string }>, files: File[], match: ReturnType<typeof matchPasteImages>) => {
  const remote = match.paired
    ? []
    : refs.filter((r) => !/^data:image\//.test(r.url) && /^https?:\/\//.test(r.url))
        .map((r) => ({ id: `id-${r.url.slice(-6)}`, alt: r.alt }))
  return [
    ...match.dataUris.map((r) => ({ id: `d-${r.alt}`, dataUrl: r.url, alt: r.alt })),
    ...files.map((f, i) => ({ id: `f-${i}`, file: f })),
    ...remote,
  ]
}

describe('matchPasteImages — 图文配对（F3）', () => {
  it('data:image 引用直接解码，不占 File 配额', () => {
    const refs = collect('<p>图一</p><img src="data:image/png;base64,AAA" alt="架构"><p>图二</p><img src="https://a.com/b.png" alt="流程">')
    const m = matchPasteImages(refs, [file('a.png')])
    expect(m.dataUris).toHaveLength(1)
    expect(m.dataUris[0].alt).toBe('架构')
  })

  it('非 data 图与 File 数量一致才按序配对（含 1:1）', () => {
    const refs = collect('<img src="https://a.com/1.png"><img src="/rel/2.png" alt="二">')
    const ok = matchPasteImages(refs, [file('1.png'), file('2.png')])
    expect(ok.paired).toBe(true)
    expect(ok.degraded).toBe(false)
    const bad = matchPasteImages(refs, [file('1.png')])
    expect(bad.paired).toBe(false)
    expect(bad.degraded).toBe(true)
  })

  it('纯文本+图片（无 HTML）→ 降级：图片放末尾', () => {
    const m = matchPasteImages([], [file('a.png')])
    expect(m.paired).toBe(false)
    expect(m.degraded).toBe(true)
    expect(m.dataUris).toHaveLength(0)
  })

  it('无图无引用：既不配对也不降级', () => {
    const m = matchPasteImages([], [])
    expect(m.paired).toBe(false)
    expect(m.degraded).toBe(false)
  })
})

describe('planImagePlacement — 图位哨兵选位（F3/F5）', () => {
  it('data: 位与配对 File 位均获哨兵，序号对应 plan 下标', () => {
    const refs = collect('<img src="data:image/png;base64,AAA" alt="甲"><img src="https://a.com/1.png" alt="乙"><img src="https://a.com/2.png">')
    const files = [file('1.png'), file('2.png')]
    const m = matchPasteImages(refs, files)
    const plan = buildPlan(refs, files, m)
    const { sentinelByIdx } = planImagePlacement(refs, m, plan)
    expect([...sentinelByIdx.keys()].sort((a, b) => a - b)).toEqual([0, 1, 2])
    // data 位 → plan[0]；配对 File 按序 → plan[1]、plan[2]
    expect(sentinelByIdx.get(0)).toBe('\uE0000\uE001')
    expect(sentinelByIdx.get(1)).toBe('\uE0001\uE001')
    expect(sentinelByIdx.get(2)).toBe('\uE0002\uE001')
    expect(plan[0].id).toBe('d-甲')
  })

  it('未配对（降级）时 File 位不占位，远程 http(s) 位远程下载落位', () => {
    const refs = collect('<img src="https://a.com/1.png" alt="远图"><img src="data:image/png;base64,AAA" alt="甲">')
    const files = [file('a.png'), file('b.png')]
    const m = matchPasteImages(refs, files)
    const plan = buildPlan(refs, files, m)
    expect(plan).toHaveLength(4) // 1 data + 2 File + 1 远程
    const { sentinelByIdx } = planImagePlacement(refs, m, plan)
    // 远程位 idx0 → plan[3]（data 1 + File 2 之后）；data 位 idx1 → plan[0]
    expect(sentinelByIdx.get(0)).toBe('\uE0003\uE001')
    expect(sentinelByIdx.get(1)).toBe('\uE0000\uE001')
    expect(sentinelByIdx.size).toBe(2)
  })

  it('相对路径无 base：不占位（维持默认文字提及降级）', () => {
    const refs = collect('<img src="/img/a.png" alt="流程图">')
    const m = matchPasteImages(refs, [])
    const plan = buildPlan(refs, [], m)
    const { sentinelByIdx } = planImagePlacement(refs, m, plan)
    expect(sentinelByIdx.size).toBe(0)
    expect(plan).toHaveLength(0)
  })
})

describe('htmlToContent — 配对占位接线（第二遍）', () => {
  it('链接包裹的图片（<a href><img></a>）：不套 [内容](url) 包装，哨兵独立落位', () => {
    const html = '<p>前</p><a href="https://a.com/big.png"><img src="https://a.com/thumb.png" alt="截图"></a><p>后</p>'
    const refs = collect(html)
    const m = matchPasteImages(refs, [])
    const plan = buildPlan(refs, [], m)
    const { sentinelByIdx } = planImagePlacement(refs, m, plan)
    const out = htmlToContent(html, { imgPlaceholder: (info, idx) => (sentinelByIdx.has(idx) ? sentinelByIdx.get(idx)! : null) })
    expect(out).toBe('前\n\uE0000\uE001\n后')
    expect(out).not.toContain('](')
  })

  it('链接包裹的图片未占位时：默认 Markdown 图也不被链接二次包装', () => {
    const html = '<a href="https://a.com/big.png"><img src="https://a.com/thumb.png" alt="图"></a>'
    const out = htmlToContent(html)!
    expect(out).toBe('![图](https://a.com/thumb.png)')
  })

  it('哨兵替换只影响指定图位，其余图维持默认 Markdown 产物', () => {
    const html = '<p>见下图</p><img src="https://a.com/x.png" alt="截图"><p>说明</p>'
    const refs = collect(html)
    const m = matchPasteImages(refs, [file('x.png')])
    const plan = buildPlan(refs, [file('x.png')], m)
    const { sentinelByIdx } = planImagePlacement(refs, m, plan)
    const out = htmlToContent(html, { imgPlaceholder: (info, idx) => (sentinelByIdx.has(idx) ? sentinelByIdx.get(idx)! : null) })
    expect(out).toBe(`见下图\n${'\uE0000\uE001'}\n说明`)
  })

  it('data: 图不把 base64 落进文本（哨兵占位）', () => {
    const html = '<p>前</p><img src="data:image/png;base64,AAAA" alt="内嵌">'
    const refs = collect(html)
    const m = matchPasteImages(refs, [])
    const plan = buildPlan(refs, [], m)
    const { sentinelByIdx } = planImagePlacement(refs, m, plan)
    const out = htmlToContent(html, { imgPlaceholder: (info, idx) => (sentinelByIdx.has(idx) ? sentinelByIdx.get(idx)! : null) })
    expect(out).toBe('前\n\uE0000\uE001')
  })

  it('imageMention：有 alt 带 alt，无 alt 通用占位', () => {
    expect(imageMention('架构图')).toBe('[图片：架构图]')
    expect(imageMention('')).toBe('[图片]')
  })
})

describe('resolveImageFiles — 全量筛选', () => {
  it('只保留 image/* 文件且保持顺序', () => {
    const files = [file('a.png'), { type: 'application/pdf', name: 'x.pdf' }, file('b.png')] as unknown as File[]
    const out = resolveImageFiles(files)
    expect(out).toHaveLength(2)
    expect(out[0].name).toBe('a.png')
    expect(out[1].name).toBe('b.png')
  })
})
