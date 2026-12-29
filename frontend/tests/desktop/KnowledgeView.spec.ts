import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import KnowledgeView from '../../src/views/KnowledgeView.vue'
import {
  makeKnowledgeItem,
  makeKnowledgeSource,
  mockBackend,
  settle,
  testRouter,
} from './helpers'

type Handlers = Record<string, (...args: any[]) => any>

function mountKnowledge(h: Handlers = {}) {
  mockBackend(h)
  const router = testRouter()
  return mount(KnowledgeView, { global: { plugins: [router] } })
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('KnowledgeView 知识库页面', () => {
  it('空状态展示自动沉淀说明且无新建按钮', async () => {
    const w = mountKnowledge({ ListKnowledge: () => Promise.resolve([]) })
    await settle()
    expect(w.text()).toContain('知识库还是空的')
    expect(w.text()).not.toContain('新建知识')
    w.unmount()
  })

  it('列表展示来源数与召回次数，详情只读展示核心提炼与原文证据', async () => {
    const k1 = makeKnowledgeItem({ id: 'k1', title: 'pprof 锁剖面', sourceCount: 2, recallCount: 3 })
    const k2 = makeKnowledgeItem({
      id: 'k2',
      title: 'Bloom Filter 假阳性',
      sourceCount: 1,
      recallCount: 0,
      updatedAt: '2026-12-19T10:00:00Z',
    })
    const openURL = vi.fn().mockResolvedValue(undefined)
    const w = mountKnowledge({
      ListKnowledge: () => Promise.resolve([k1, k2]),
      GetKnowledge: (id: string) =>
        Promise.resolve({
          item: id === 'k1' ? k1 : k2,
          sources: [
            makeKnowledgeSource({ id: 's1', itemId: id, sourceUrl: 'https://example.com/pprof' }),
            makeKnowledgeSource({
              id: 's2',
              itemId: id,
              sourceType: 'conversation',
              sourceTitle: '本地 PDF',
              sourceUrl: 'file:///C:/doc.pdf',
              quoteText: '',
            }),
          ],
        }),
      OpenExternalURL: openURL,
    })
    await settle()

    expect(w.text()).toContain('2 处来源')
    expect(w.text()).toContain('召回 3 次')
    expect(w.text()).toContain('核心提炼')
    expect(w.text()).toContain('补充我的看法')
    // 仅 http/https 来源渲染「原文」外链按钮
    const extBtns = w.findAll('button').filter((b) => b.text().includes('原文'))
    expect(extBtns).toHaveLength(1)
    await extBtns[0].trigger('click')
    expect(openURL).toHaveBeenCalledWith('https://example.com/pprof')
    w.unmount()
  })

  it('支持补充并保存我的看法（不修改只读核心提炼）', async () => {
    const k1 = makeKnowledgeItem({ id: 'k1', title: 'pprof 锁剖面', userUnderstanding: '' })
    const updateFn = vi.fn().mockResolvedValue({
      ...k1,
      userUnderstanding: '生产优先指标与短 trace',
    })
    const w = mountKnowledge({
      ListKnowledge: () => Promise.resolve([k1]),
      GetKnowledge: () => Promise.resolve({ item: k1, sources: [] }),
      UpdateKnowledge: updateFn,
    })
    await settle()

    const addBtn = w.findAll('button').find((b) => b.text().includes('补充我的看法'))!
    await addBtn.trigger('click')
    const textarea = w.find('textarea')
    await textarea.setValue('生产优先指标与短 trace')
    const saveBtn = w.findAll('button').find((b) => b.text() === '保存')!
    await saveBtn.trigger('click')
    await settle()

    expect(updateFn).toHaveBeenCalledWith({
      id: 'k1',
      title: 'pprof 锁剖面',
      userUnderstanding: '生产优先指标与短 trace',
    })
    expect(w.text()).toContain('生产优先指标与短 trace')
    w.unmount()
  })

  it('归档后展示撤销条并支持一键恢复；删除需二次确认', async () => {
    const list = [makeKnowledgeItem({ id: 'k1', title: 'Go 协程栈', status: 'active' })]
    const setStatus = vi.fn().mockImplementation((id: string, st: 'active' | 'archived') => {
      const target = list.find((x) => x.id === id)
      if (target) target.status = st
      return Promise.resolve()
    })
    const delFn = vi.fn().mockImplementation((id: string) => {
      const idx = list.findIndex((x) => x.id === id)
      if (idx >= 0) list.splice(idx, 1)
      return Promise.resolve()
    })
    const w = mountKnowledge({
      ListKnowledge: () => Promise.resolve(list.map((x) => ({ ...x }))),
      GetKnowledge: (id: string) => Promise.resolve({ item: { ...list.find((x) => x.id === id)! }, sources: [] }),
      SetKnowledgeStatus: setStatus,
      DeleteKnowledge: delFn,
    })
    await settle()

    // 归档
    const archiveBtn = w.findAll('button').find((b) => b.text().includes('归档') && !b.text().includes('已归档'))!
    await archiveBtn.trigger('click')
    await settle()
    expect(setStatus).toHaveBeenCalledWith('k1', 'archived')
    expect(w.text()).toContain('已归档，不再参与阅读召回')

    // 撤销恢复
    const undoBtn = w.findAll('button').find((b) => b.text() === '撤销')!
    await undoBtn.trigger('click')
    await settle()
    expect(setStatus).toHaveBeenCalledWith('k1', 'active')

    // 删除需二次确认
    const delTrigger = w.find('button[title="永久删除"]')
    await delTrigger.trigger('click')
    expect(w.text()).toContain('永久删除这条知识？')
    const confirmBtn = w.findAll('button').find((b) => b.text() === '永久删除')!
    await confirmBtn.trigger('click')
    await settle()
    expect(delFn).toHaveBeenCalledWith('k1')
    w.unmount()
  })

  it('支持关键词搜索与清空搜索', async () => {
    const k1 = makeKnowledgeItem({ id: 'k1', title: 'Go 协程栈扩容' })
    const k2 = makeKnowledgeItem({ id: 'k2', title: '信任工程四学科' })
    const w = mountKnowledge({
      ListKnowledge: () => Promise.resolve([k1, k2]),
      GetKnowledge: (id: string) => Promise.resolve({ item: id === 'k1' ? k1 : k2, sources: [] }),
    })
    await settle()

    const input = w.find('input[placeholder*="搜索"]')
    await input.setValue('信任工程')
    await settle()
    expect(w.findAll('aside li')).toHaveLength(1)
    expect(w.find('aside').text()).toContain('信任工程四学科')

    await input.setValue('不存在的关键词')
    await settle()
    expect(w.text()).toContain('未找到匹配的知识条目')
    w.unmount()
  })
})
