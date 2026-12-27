import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import SettingsView from '../../src/views/SettingsView.vue'
import { makeSettings, mockBackend, testRouter, settle } from './helpers'
import { useUpdate } from '../../src/lib/update'

type Handlers = Record<string, (...args: any[]) => any>

function mountSettings(h: Handlers = {}) {
  mockBackend(h)
  const router = testRouter()
  return mount(SettingsView, { global: { plugins: [router] } })
}

beforeEach(() => {
  vi.clearAllMocks()
  // 升级状态是模块级单例，跨用例共享——每个用例前复位，避免相互污染
  const u = useUpdate()
  u.view.value = { current: '', available: false, mandatory: false }
  u.dismissed.value = false
  u.applying.value = false
  u.progress.value = null
  u.error.value = null
  u.checking.value = false
})

describe('更新卡片', () => {
  it('展示当前版本与检查按钮', async () => {
    const w = mountSettings()
    await settle()
    expect(w.text()).toContain('更新')
    expect(w.text()).toContain('当前版本')
    expect(w.text()).toContain('0.1.0') // GetUpdateStatus mock 返回
    expect(w.text()).toContain('检查更新')
    w.unmount()
  })

  it('点击检查更新发现新版本：展示详情 + 更新按钮 + 发布说明', async () => {
    const w = mountSettings({
      CheckUpdate: () =>
        Promise.resolve({
          current: '0.1.0',
          latest: '2.0.0',
          available: true,
          mandatory: false,
          notesUrl: 'https://example.com/notes',
        }),
    })
    await settle()
    await w.findAll('button').find((b) => b.text().includes('检查更新'))!.trigger('click')
    await settle()
    expect(w.text()).toContain('发现新版本 v2.0.0')
    expect(w.text()).toContain('下载并更新')
    expect(w.text()).toContain('查看发布说明')
    w.unmount()
  })

  it('必须更新版本：显示"必须更新"标记', async () => {
    const w = mountSettings({
      CheckUpdate: () =>
        Promise.resolve({
          current: '0.1.0',
          latest: '2.0.0',
          available: true,
          mandatory: true,
          notesUrl: '',
        }),
    })
    await settle()
    await w.findAll('button').find((b) => b.text().includes('检查更新'))!.trigger('click')
    await settle()
    expect(w.text()).toContain('必须更新')
    w.unmount()
  })

  it('点击下载并更新：调用后端 ApplyUpdate', async () => {
    const applyMock = vi.fn(() => Promise.resolve())
    const w = mountSettings({
      CheckUpdate: () =>
        Promise.resolve({ current: '0.1.0', latest: '2.0.0', available: true, mandatory: false, notesUrl: '' }),
      ApplyUpdate: applyMock,
    })
    await settle()
    await w.findAll('button').find((b) => b.text().includes('检查更新'))!.trigger('click')
    await settle()
    await w.findAll('button').find((b) => b.text().includes('下载并更新'))!.trigger('click')
    await settle()
    expect(applyMock).toHaveBeenCalledTimes(1)
    w.unmount()
  })

  it('检查失败：展示友好错误且不显示更新面板', async () => {
    const w = mountSettings({ CheckUpdate: () => Promise.reject(new Error('[net_fail] connection refused')) })
    await settle()
    await w.findAll('button').find((b) => b.text().includes('检查更新'))!.trigger('click')
    await settle()
    expect(w.text()).toContain('网络连接失败')
    expect(w.text()).not.toContain('发现新版本')
    expect(w.text()).not.toContain('connection refused')
    w.unmount()
  })
})

describe('记忆与代理', () => {
  it('长期记忆开关立即保存，不带上未保存的代理草稿', async () => {
    const save = vi.fn().mockResolvedValue(undefined)
    const w = mountSettings({
      GetSettings: () => Promise.resolve(makeSettings({ memoryEnabled: false, proxyUrl: '' })),
      SaveSettings: save,
    })
    await settle()
    await w.get('[role="switch"]').trigger('click')
    await settle()
    expect(save).toHaveBeenCalledTimes(1)
    expect(save.mock.calls[0][0].memoryEnabled).toBe(true)
    expect(save.mock.calls[0][0].proxyUrl).toBe('')
    w.unmount()
  })

  it('跟随系统时不显示手动地址，手动模式才显示', async () => {
    const w = mountSettings({
      GetSettings: () =>
        Promise.resolve(makeSettings({ proxyUrl: '', systemProxy: '127.0.0.1:7897' })),
    })
    await settle()
    expect(w.text()).toContain('系统代理 127.0.0.1:7897')
    expect(w.text()).toContain('只保存代理')
    expect(w.find('input[placeholder="例如 http://127.0.0.1:7897"]').exists()).toBe(false)
    await w.get('select').setValue('manual')
    expect(w.find('input[placeholder="例如 http://127.0.0.1:7897"]').exists()).toBe(true)
    expect(w.text()).not.toContain('系统代理 127.0.0.1:7897')
    w.unmount()
  })
})
