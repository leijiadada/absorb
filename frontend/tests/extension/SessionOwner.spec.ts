import { describe, it, expect } from 'vitest'
import { bindingFromIdentity, evaluateSessionForDocument } from '../../../extension/sidepanel/js/session-owner.js'

const identityA = { instanceId: 'A-1', fileKey: 'file-a', url: 'wps://document/A-1', title: 'A.docx' }
const identityA2 = { instanceId: 'A-2', fileKey: 'file-a', url: 'wps://document/A-2', title: 'A.docx' }
const identityB = { instanceId: 'B-1', fileKey: 'file-b', url: 'wps://document/B-1', title: 'B.docx' }

describe('会话文档归属匹配', () => {
  it('同一实例直接复用并更新绑定', () => {
    const session = { id: 's1', sessionId: 'srv-a', documentBinding: bindingFromIdentity(identityA), messages: [{}] }
    const verdict = evaluateSessionForDocument(session, identityA)
    expect(verdict.reuse).toBe(true)
    expect(verdict.reason).toBe('same-instance')
  })

  it('已保存文件重开后可按稳定文件键复用', () => {
    const session = { id: 's1', sessionId: 'srv-a', documentBinding: bindingFromIdentity(identityA), messages: [{}] }
    const verdict = evaluateSessionForDocument(session, identityA2)
    expect(verdict.reuse).toBe(true)
    expect(verdict.reason).toBe('same-file')
    expect(verdict.binding?.instanceId).toBe('A-2')
  })

  it('不同文档、无归属旧记录不允许复用', () => {
    const bound = { id: 's1', sessionId: 'srv-a', documentBinding: bindingFromIdentity(identityA), messages: [{}] }
    expect(evaluateSessionForDocument(bound, identityB)).toMatchObject({ reuse: false, reason: 'other-document' })
    const legacy = { id: 's2', sessionId: 'srv-old', messages: [{}] }
    expect(evaluateSessionForDocument(legacy, identityB)).toMatchObject({ reuse: false, reason: 'unowned-session' })
    const legacyQuotes = { id: 's3', sessionId: '', quotes: [{ id: 1 }] }
    expect(evaluateSessionForDocument(legacyQuotes, identityB)).toMatchObject({ reuse: false, reason: 'unowned-session' })
  })

  it('空会话可绑定当前文档；无文档身份时扩展会话保持原样复用', () => {
    const fresh = { id: 's4', sessionId: '', messages: [], quotes: [] }
    expect(evaluateSessionForDocument(fresh, identityB)).toMatchObject({
      reuse: true,
      reason: 'fresh-session',
      binding: bindingFromIdentity(identityB),
    })
    expect(evaluateSessionForDocument(fresh, null)).toMatchObject({ reuse: true, binding: null })
    const bound = { id: 's5', sessionId: 'srv-a', documentBinding: bindingFromIdentity(identityA), messages: [{}] }
    expect(evaluateSessionForDocument(bound, null)).toMatchObject({ reuse: false, reason: 'missing-document' })
  })
})
