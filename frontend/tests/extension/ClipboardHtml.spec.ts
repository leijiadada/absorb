import { describe, it, expect } from 'vitest'
// html-to-content.js 零依赖（不引 render/state），静态导入即可；jsdom 提供 DOMParser
import { htmlToContent } from '../../../extension/sidepanel/js/clipboard/html-to-content.js'

describe('htmlToContent — 白名单转换（F2）', () => {
  it('标题层级映射 h1-h3', () => {
    const html = '<h1>总纲</h1><h2>第一章</h2><h3>小节</h3>'
    expect(htmlToContent(html)).toBe('# 总纲\n## 第一章\n### 小节')
  })

  it('段落与换行：p 分段、br 折行、含块级子节点的 div 逐块展开', () => {
    expect(htmlToContent('<p>甲</p><p>乙</p>')).toBe('甲\n乙')
    expect(htmlToContent('<p>第一行<br>第二行</p>')).toBe('第一行\n第二行')
    expect(htmlToContent('<div><p>块一</p><p>块二</p></div>')).toBe('块一\n块二')
  })

  it('行内样式：strong/b 粗体、em/i 斜体、code 反引号', () => {
    expect(htmlToContent('<p><b>粗</b>与<strong>强</strong></p>')).toBe('**粗**与**强**')
    expect(htmlToContent('<p><em>斜</em>与<i>倾</i></p>')).toBe('*斜*与*倾*')
    expect(htmlToContent('<p><code>foo()</code></p>')).toBe('`foo()`')
  })

  it('链接：Markdown 链接保留 URL；无 href 文字保留', () => {
    expect(htmlToContent('<a href="https://a.com/x">文档</a>')).toBe('[文档](https://a.com/x)')
    expect(htmlToContent('<a>裸文字</a>')).toBe('裸文字')
  })

  it('javascript: 协议丢弃 URL 只留文字（恶意链接不落框）', () => {
    expect(htmlToContent('<a href="javascript:alert(1)">点我</a>')).toBe('点我')
  })

  it('列表：ul 圆点、ol 序号、嵌套缩进', () => {
    expect(htmlToContent('<ul><li>甲</li><li>乙</li></ul>')).toBe('- 甲\n- 乙')
    expect(htmlToContent('<ol><li>一</li><li>二</li></ol>')).toBe('1. 一\n2. 二')
    const nested = '<ul><li>外<ul><li>内</li></ul></li></ul>'
    expect(htmlToContent(nested)).toBe('- 外\n  - 内')
  })

  it('代码块：pre/code 围栏化并提取 language 类名，内部空白不折叠', () => {
    const html = '<pre><code class="language-js">let a =  1;\n  if (a) {\n    return;\n  }</code></pre>'
    const out = htmlToContent(html)!
    expect(out).toContain('```js')
    expect(out).toContain('  if (a) {')
    expect(out).toContain('let a =  1;')
  })

  it('引用块逐行加 > 前缀', () => {
    expect(htmlToContent('<blockquote><p>行一</p><p>行二</p></blockquote>')).toBe('> 行一\n> 行二')
  })

  it('表格转 Markdown：首行表头 + 分隔行，单元格内竖线转义', () => {
    const html = '<table><tr><th>名</th><th>值</th></tr><tr><td>a|b</td><td>2</td></tr></table>'
    expect(htmlToContent(html)).toBe('|名|值|\n|---|---|\n|a\\|b|2|')
  })

  it('图片：http src 输出 Markdown 图；懒加载取 data-src', () => {
    expect(htmlToContent('<img src="https://a.com/x.png" alt="架构">')).toBe('![架构](https://a.com/x.png)')
    expect(htmlToContent('<img src="" data-src="https://a.com/lazy.png" alt="懒加载">'))
      .toBe('![懒加载](https://a.com/lazy.png)')
  })

  it('相对路径无 base：不拼链接，降级为图片文字提及', () => {
    expect(htmlToContent('<img src="/img/a.png" alt="流程图">')).toBe('[图片：流程图]')
    expect(htmlToContent('<a href="/doc/1">文档</a>')).toBe('文档')
  })

  it('剪贴板 HTML 自带 <base>：相对 URL 转绝对', () => {
    const html = '<base href="https://a.com/dir/"><img src="b.png" alt="图">'
    expect(htmlToContent(html)).toBe('![图](https://a.com/dir/b.png)')
  })

  it('结构级丢弃：script/style/iframe 子树整体不出现', () => {
    const html = '<p>正文</p><script>alert("x")</script><style>.x{}</style><iframe src="https://e.com"></iframe>'
    const out = htmlToContent(html)!
    expect(out).toBe('正文')
    expect(out).not.toContain('alert')
    expect(out).not.toContain('.x{}')
  })

  it('内联事件属性不残留（重建节点天然丢弃属性）', () => {
    expect(htmlToContent('<p onclick="evil()">安全文字</p>')).toBe('安全文字')
    expect(htmlToContent('<img src="https://a.com/x.png" onerror="evil()">')).toBe('![](https://a.com/x.png)')
  })

  it('无白名单内容或空输入返回 null（调用方回退 text/plain）', () => {
    expect(htmlToContent('')).toBeNull()
    expect(htmlToContent('<script>x</script>')).toBeNull()
    expect(htmlToContent('   ')).toBeNull()
  })
})
