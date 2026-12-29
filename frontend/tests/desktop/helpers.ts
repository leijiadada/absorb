// 组件测试共用工具：通过 setWailsAdapterForTest 注入 Wails v3 桩实现 + 挂载用 router。
import { createRouter, createMemoryHistory, type Router } from 'vue-router'
import { flushPromises } from '@vue/test-utils'
import { setWailsAdapterForTest, type WailsAdapter } from '../../src/lib/wails'
import type {
  Status,
  Settings,
  ModelConfigView,
  TokenUsageStats,
  KnowledgeItem,
  KnowledgeSource,
} from '../../src/lib/api'

export function makeStatus(overrides: Partial<Status> = {}): Status {
  return {
    serviceRunning: true,
    uptime: '2m3s',
    extConnected: false,
    extLastSeen: 0,
    extState: 'never',
    modelName: 'glm-4.6',
    keyConfigured: true,
    proxyUrl: '',
    memoryEnabled: true,
    version: '0.1.0',
    ...overrides,
  }
}

export function makeSettings(overrides: Partial<Settings> = {}): Settings {
  return {
    memoryEnabled: false,
    proxyUrl: 'http://127.0.0.1:7897',
    systemProxy: '127.0.0.1:7897',
    proxyOverride: 'localhost;127.*;<local>',
    configPath: 'C:\\data\\config.yaml',
    dataRoot: 'C:\\data',
    version: '0.1.0',
    ...overrides,
  }
}

export function makeModelConfig(overrides: Partial<ModelConfigView> = {}): ModelConfigView {
  return {
    id: 'mc1',
    provider: 'bigmodel',
    displayName: '',
    modelId: 'glm-4.6',
    baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
    fullUrl: false,
    hasKey: true,
    keyMasked: '…abcd',
    maxTokens: null,
    thinking: 1,
    toolRounds: null,
    imageSupport: true,
    isDefault: true,
    createdAt: '2026-10-05 10:00',
    updatedAt: '2026-10-05 10:00',
    ...overrides,
  }
}

export function makeKnowledgeItem(overrides: Partial<KnowledgeItem> = {}): KnowledgeItem {
  return {
    id: 'k1',
    title: 'pprof 采样陷阱与剖面选择',
    aiSummary: 'mutex 剖面测锁争用等待时间而非 CPU 时间。',
    userUnderstanding: '',
    status: 'active',
    recallCount: 2,
    compareCount: 1,
    sourceCount: 2,
    createdAt: '2026-12-20T10:00:00Z',
    updatedAt: '2026-12-20T12:00:00Z',
    ...overrides,
  }
}

export function makeKnowledgeSource(overrides: Partial<KnowledgeSource> = {}): KnowledgeSource {
  return {
    id: 'src1',
    itemId: 'k1',
    sourceType: 'quote',
    sourceTitle: 'Farmer 博客《Go 性能分析工具》',
    sourceUrl: 'https://example.com/pprof',
    quoteText: 'mutex profile 测的是锁争用等待时间',
    createdAt: '2026-12-20T10:00:00Z',
    ...overrides,
  }
}

type Handlers = Record<string, (...args: any[]) => any>

// mockBackend 用给定处理器替换 Wails v3 运行时绑定调用，未指定的方法返回默认值。
export function mockBackend(h: Handlers = {}, rt: Partial<WailsAdapter> = {}) {
  const status = makeStatus()
  const models: ModelConfigView[] = [makeModelConfig()]
  const base: Handlers = {
    HideToTray: () => Promise.resolve(),
    GetStatus: () => Promise.resolve(status),
    GetSettings: () => Promise.resolve(makeSettings()),
    SaveSettings: () => Promise.resolve(),
    ListModelConfigs: () => Promise.resolve(models),
    AddModelConfig: () => Promise.resolve(),
    UpdateModelConfig: () => Promise.resolve(),
    DeleteModelConfig: () => Promise.resolve(),
    SetDefaultModel: () => Promise.resolve(),
    TestModelConnection: () => Promise.resolve({ ok: true, latencyMs: 320, error: '' }),
    ExportExtension: () => Promise.resolve({ ok: true, path: 'C:\\ext\\absorb-extension' }),
    OpenExtensionsPage: () => Promise.resolve({ ok: true }),
    GetUpdateStatus: () =>
      Promise.resolve({ current: '0.1.0', available: false, mandatory: false } as any),
    CheckUpdate: () =>
      Promise.resolve({ current: '0.1.0', available: false, mandatory: false } as any),
    ApplyUpdate: () => Promise.resolve(),
    ListKnowledge: () => Promise.resolve([]),
    GetKnowledge: (id: string) =>
      Promise.resolve({ item: makeKnowledgeItem({ id }), sources: [makeKnowledgeSource({ itemId: id })] }),
    UpdateKnowledge: (input: { id: string; title: string; userUnderstanding: string }) =>
      Promise.resolve(
        makeKnowledgeItem({ id: input.id, title: input.title, userUnderstanding: input.userUnderstanding }),
      ),
    SetKnowledgeStatus: () => Promise.resolve(),
    DeleteKnowledge: () => Promise.resolve(),
    OpenExternalURL: () => Promise.resolve(),
    GetOCRStatus: () => Promise.resolve({ state: 'not_installed', installed: false }),
    GetOCRDownloadInfo: () => Promise.resolve({ version: '', sizeBytes: 0 }),
    InstallOCR: () => Promise.resolve({ state: 'downloading', installed: false, percent: 0 }),
    ImportOCRZip: () => Promise.resolve({ state: 'not_installed', installed: false }),
    CancelOCRInstall: () => Promise.resolve({ state: 'not_installed', installed: false }),
    UninstallOCR: () => Promise.resolve({ state: 'not_installed', installed: false }),
  }
  const merged: Handlers = { ...base, ...h }
  setWailsAdapterForTest({
    call: <T = any>(method: string, ...args: any[]): Promise<T> => {
      const fn = merged[method]
      if (!fn) return Promise.reject(new Error(`unmocked Wails method: ${method}`))
      return Promise.resolve(fn(...args)) as Promise<T>
    },
    onEvent: () => () => {},
    minimiseWindow: () => {},
    toggleMaximiseWindow: () => {},
    openBrowserURL: () => {},
    ...rt,
  })
  return { status, models }
}

// testTokenStats 合法的 Token 统计载荷（Token 卡渲染与自动刷新测试用）。
export function testTokenStats(): TokenUsageStats {
  return {
    today: { calls: 3, totalTokens: 12100, promptTokens: 10000, completionTokens: 2100, cachedTokens: 4000 },
    total: { calls: 30, totalTokens: 1234567, promptTokens: 1000000, completionTokens: 234567, cachedTokens: 100000 },
    byKind: { chat: { calls: 20, totalTokens: 1000000, promptTokens: 800000, completionTokens: 200000, cachedTokens: 90000 } },
    cacheHitRate: 0.4,
  }
}

// testRouter 提供 memory history 路由（App.vue / StatusView.vue 含 router-link）。
export function testRouter(): Router {
  return createRouter({
    history: createMemoryHistory(),
    routes: [
      // 对齐 src/router.ts 的 '/' → /status 重定向，消除挂载时的路由匹配警告
      { path: '/', redirect: '/status' },
      { path: '/status', component: { template: '<div />' } },
      { path: '/knowledge', component: { template: '<div />' } },
      { path: '/models', component: { template: '<div />' } },
      { path: '/settings', component: { template: '<div />' } },
    ],
  })
}

export async function settle() {
  await flushPromises()
}
