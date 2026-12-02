import { describe, it, expect, beforeAll } from 'vitest'
import { readFileSync, existsSync } from 'node:fs'
import { resolve } from 'node:path'

// diagram 组件 SVG 消毒的安全对抗测试：用扩展实际打包的 vendor/purify.min.js
// （生产同源产物，非 npm 替身）+ jsdom 环境验证 renderer.js 的 sanitizeDiagramSvg。
// node --test 的桩只覆盖结构与降级路径，真实消毒行为只能在这里证明。
let sanitizeDiagramSvg: (s: string) => string

beforeAll(async () => {
  // vite-node 下 import.meta.url 非 file 协议，fs 读取按 cwd 候选定位
  // （vitest root=frontend → ../extension；从仓库根直跑 → extension）
  const candidates = ['../extension/sidepanel/vendor/purify.min.js', 'extension/sidepanel/vendor/purify.min.js']
  const purifyPath = candidates.map((p) => resolve(process.cwd(), p)).find((p) => existsSync(p))
  if (!purifyPath) throw new Error('vendor/purify.min.js 未找到：cwd=' + process.cwd())
  // UMD 在间接 eval 的全局作用域里执行：jsdom 环境下 window 可见，DOMPurify 落到全局
  ;(0, eval)(readFileSync(purifyPath, 'utf8'))
  ;({ sanitizeDiagramSvg } = await import('../../../extension/sidepanel/js/visual/renderer.js'))
})

const svg = (inner: string) => `<svg viewBox="0 0 900 560" xmlns="http://www.w3.org/2000/svg">${inner}</svg>`

describe('sanitizeDiagramSvg — 恶意输入全部剥除', () => {
  it('script 元素剥除', () => {
    const out = sanitizeDiagramSvg(svg('<script>alert(1)</script><rect x="0" y="0" width="10" height="10"/>'))
    expect(out).not.toContain('script')
    expect(out).not.toContain('alert')
    expect(out).toContain('<rect')
  })

  it('事件属性（onload/onmouseover/onerror）剥除', () => {
    const out = sanitizeDiagramSvg(svg('<rect onload="alert(1)" onmouseover="alert(2)" onclick="x()" fill="red"/><g onerror="alert(3)"><circle r="4"/></g>'))
    expect(out).not.toMatch(/on(load|mouseover|click|error)=/i)
    expect(out).toContain('<rect')
    expect(out).toContain('<circle')
  })

  it('foreignObject 夹带 HTML 剥除', () => {
    const out = sanitizeDiagramSvg(svg('<foreignObject><body><img src=x onerror="alert(1)"></body></foreignObject><rect width="5" height="5"/>'))
    expect(out).not.toContain('foreignObject')
    expect(out).not.toContain('img')
    expect(out).not.toContain('onerror')
  })

  it('image 元素（外链与 data: URI）整体剥除', () => {
    const out = sanitizeDiagramSvg(svg('<image href="https://evil.example/t.png"/><image href="data:image/png;base64,iVBOR"/><rect width="5" height="5"/>'))
    expect(out).not.toContain('<image')
    expect(out).not.toContain('evil.example')
    expect(out).not.toContain('data:image')
  })

  it('iframe/embed/object 剥除', () => {
    const out = sanitizeDiagramSvg(svg('<iframe src="https://evil.example"></iframe><embed src="x.swf"/><object data="x"></object><rect width="5" height="5"/>'))
    expect(out).not.toMatch(/<(iframe|embed|object)/)
  })

  it('javascript: 与 vbscript: URI 剥除', () => {
    const out = sanitizeDiagramSvg(svg('<a href="javascript:alert(1)"><rect width="5" height="5"/></a><rect style="fill: url(javascript:alert(2))"/>'))
    expect(out).not.toMatch(/javascript:/i)
    expect(out).not.toMatch(/vbscript:/i)
  })

  it('非片段外链 href / xlink:href 剥除（含 use 引用外部资源）', () => {
    const out = sanitizeDiagramSvg(svg(
      '<a href="https://evil.example">x</a>' +
      '<use href="https://evil.example/c.svg#x"/>' +
      '<use xlink:href="https://evil.example/d.svg#y"/>',
    ))
    expect(out).not.toContain('evil.example')
  })

  it('内嵌 style 元素整体剥除（class 契约守卫：模型 CSS 不得覆盖统一色板）', () => {
    const out = sanitizeDiagramSvg(svg('<style>rect{fill:#ff0000}</style><rect class="c-neutral" width="10" height="10"/>'))
    expect(out).not.toContain('<style')
    expect(out).not.toContain('ff0000')
    expect(out).toContain('c-neutral')
  })

  it('class 属性保留（角色语义由面板 CSS 注入，class 不属于危险面）', () => {
    const out = sanitizeDiagramSvg(svg('<rect class="c-brand" width="10" height="10"/><text class="t">x</text>'))
    expect(out).toContain('class="c-brand"')
    expect(out).toContain('class="t"')
  })

  it('外部样式 url() 与 CSS 注入剥除', () => {
    const out = sanitizeDiagramSvg(svg('<rect style="background-image: url(https://evil.example/x.png); behavior: url(evil.htc)"/>'))
    expect(out).not.toContain('evil.example')
    expect(out).not.toMatch(/behavior\s*:\s*url/i)
  })
})

describe('sanitizeDiagramSvg — 良性输入完整保留', () => {
  const benign = svg(
    '<defs>' +
      '<marker id="arrow" orient="auto" markerWidth="8" markerHeight="8" refX="6" refY="4"><path d="M0 0L8 4L0 8z" fill="var(--av-diagram-edge)"/></marker>' +
      '<filter id="soft"><feGaussianBlur stdDeviation="1"/></filter>' +
    '</defs>' +
    '<rect x="40" y="40" width="160" height="56" rx="8" fill="var(--av-diagram-node)" stroke="var(--av-diagram-node-stroke)"/>' +
    '<text x="60" y="72" font-size="13" fill="var(--av-diagram-text)">客户端</text>' +
    '<path d="M200 68 H 320" stroke="var(--av-diagram-edge)" fill="none" marker-end="url(#arrow)"/>' +
    '<use href="#arrow"/>',
  )

  it('结构骨架：viewBox / path / text / marker / filter 完整保留', () => {
    const out = sanitizeDiagramSvg(benign)
    expect(out).toContain('viewBox="0 0 900 560"')
    expect(out).toContain('<marker id="arrow"')
    expect(out).toContain('feGaussianBlur')
    expect(out).toContain('<text')
    expect(out).toContain('marker-end="url(#arrow)"')
  })

  it('主题 token：fill/stroke 里的 var(--av-diagram-*) 原样保留', () => {
    const out = sanitizeDiagramSvg(benign)
    expect(out).toContain('fill="var(--av-diagram-node)"')
    expect(out).toContain('stroke="var(--av-diagram-node-stroke)"')
    expect(out).toContain('fill="var(--av-diagram-edge)"')
    expect(out).toContain('fill="var(--av-diagram-text)"')
  })

  it('片段引用放行：use href="#id" 保留', () => {
    const out = sanitizeDiagramSvg(benign)
    expect(out).toContain('<use href="#arrow">')
  })

  it('中文文本与 tspan 保留', () => {
    const out = sanitizeDiagramSvg(svg('<text x="10" y="20">三次握手<tspan x="10" dy="18">SYN</tspan></text>'))
    expect(out).toContain('三次握手')
    expect(out).toContain('<tspan')
  })
})
