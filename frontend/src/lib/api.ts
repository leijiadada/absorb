// 桌面端 Go 绑定访问封装：经 Wails v3 @wailsio/runtime Call.ByName 调用 main.App 绑定方法。
// 字段名与 app.go 中各结构体的 json tag 一一对应。
import { callApp } from './wails'

export interface Status {
  serviceRunning: boolean
  uptime: string
  extConnected: boolean
  extLastSeen: number
  extState: 'connected' | 'disconnected' | 'browser-closed' | 'never'
  modelName: string
  keyConfigured: boolean
  proxyUrl: string
  memoryEnabled: boolean
  version: string
}

export interface ExportResult {
  ok: boolean
  path?: string
  error?: string
}

export interface Settings {
  memoryEnabled: boolean
  proxyUrl: string
  systemProxy: string
  proxyOverride: string
  configPath: string
  dataRoot: string
  version: string
}

export interface ModelConfigView {
  id: string
  provider: string
  displayName: string
  modelId: string
  baseUrl: string
  fullUrl: boolean
  hasKey: boolean
  keyMasked: string // 如 …abcd；无 Key 为空
  maxTokens: number | null
  thinking: number // 0=跟随模型默认 1=开启 2=关闭
  toolRounds: number | null // 工具调用轮数，null=框架默认
  imageSupport: boolean
  isDefault: boolean
  createdAt: string
  updatedAt: string
}

export interface ModelConfigInput {
  id?: string
  provider: string
  displayName?: string
  modelId: string
  baseUrl: string
  fullUrl?: boolean
  apiKey?: string // 编辑时留空 = 保留原 Key
  maxTokens?: number | null
  thinking?: number
  toolRounds?: number | null
  imageSupport?: boolean
}

export interface ModelTestResult {
  ok: boolean
  latencyMs: number
  code?: string // errs 稳定错误码（如 model.auth_invalid），按 MODEL_MESSAGES 映射中文
  error: string
}

export const hideToTray = (): Promise<void> => callApp<void>('HideToTray')
export const getStatus = (): Promise<Status> => callApp<Status>('GetStatus')
export const getSettings = (): Promise<Settings> => callApp<Settings>('GetSettings')
export const saveSettings = (s: Settings): Promise<void> => callApp<void>('SaveSettings', s)
export const listModelConfigs = (): Promise<ModelConfigView[]> => callApp<ModelConfigView[]>('ListModelConfigs')
export const addModelConfig = (m: ModelConfigInput): Promise<void> => callApp<void>('AddModelConfig', m)
export const updateModelConfig = (m: ModelConfigInput): Promise<void> => callApp<void>('UpdateModelConfig', m)
export const deleteModelConfig = (id: string): Promise<void> => callApp<void>('DeleteModelConfig', id)
export const setDefaultModel = (id: string): Promise<void> => callApp<void>('SetDefaultModel', id)
export const testModelConnection = (m: ModelConfigInput): Promise<ModelTestResult> =>
  callApp<ModelTestResult>('TestModelConnection', m)
export const exportExtension = (): Promise<ExportResult> => callApp<ExportResult>('ExportExtension')
export const openExtensionsPage = (): Promise<ExportResult> => callApp<ExportResult>('OpenExtensionsPage')

// ---------- Token 用量统计 ----------

// 一组 token 用量合计（今日/全期/按入口共用）
export interface TokenUsageTotals {
  calls: number
  totalTokens: number
  promptTokens: number
  completionTokens: number
  cachedTokens: number
}

export interface TokenUsageStats {
  today: TokenUsageTotals // 本地今日
  total: TokenUsageTotals // 全部累计
  byKind: Record<string, TokenUsageTotals> // 按入口全期分组（chat/draft/summary），不存在的无键
  cacheHitRate: number // 今日缓存命中率 cached/prompt（0-1）
}

export const getTokenStats = (): Promise<TokenUsageStats> => callApp<TokenUsageStats>('GetTokenStats')

// ---------- 升级 ----------

export interface UpdateView {
  current: string // 当前版本（含构建时间）
  latest?: string // feed 中的最新版本
  available: boolean // 有新版本可升级
  mandatory: boolean // 低于最低要求版本，必须升级
  notesUrl?: string // Release Notes 链接
  message?: string // 人类可读状态说明
}

// 最近一次检查结论（不触发网络），供展示与轮询。
export const getUpdateStatus = (): Promise<UpdateView> => callApp<UpdateView>('GetUpdateStatus')
// 手动检查更新（「检查更新」按钮）；已是最新时 err 为 nil，结论在 message。
export const checkUpdate = (): Promise<UpdateView> => callApp<UpdateView>('CheckUpdate')
// 下载并安装当前已发现的更新（需先 checkUpdate 或启动检查已发现新版本）。
export const applyUpdate = (): Promise<void> => callApp<void>('ApplyUpdate')

// ---------- 个人知识库 ----------

export interface KnowledgeItem {
  id: string
  title: string
  aiSummary: string
  userUnderstanding: string
  status: 'active' | 'archived'
  originSessionId?: string
  originEventId?: string
  recallCount?: number
  compareCount?: number
  sourceCount?: number
  lastRecalledAt?: string
  createdAt: string
  updatedAt: string
}

export interface KnowledgeSource {
  id: string
  itemId: string
  sourceType: 'quote' | 'conversation'
  sourceTitle: string
  sourceUrl: string
  quoteText: string
  sourceSessionId?: string
  sourceEventId?: string
  sourceDocumentId?: string
  createdAt: string
}

export interface KnowledgeDetail {
  item: KnowledgeItem
  sources: KnowledgeSource[]
}

export interface KnowledgeUpdateInput {
  id: string
  title: string
  userUnderstanding: string
}

export const listKnowledge = (status: '' | 'active' | 'archived' = ''): Promise<KnowledgeItem[]> =>
  callApp<KnowledgeItem[]>('ListKnowledge', status)
export const getKnowledge = (id: string): Promise<KnowledgeDetail> => callApp<KnowledgeDetail>('GetKnowledge', id)
export const updateKnowledge = (input: KnowledgeUpdateInput): Promise<KnowledgeItem> =>
  callApp<KnowledgeItem>('UpdateKnowledge', input)
export const setKnowledgeStatus = (id: string, status: 'active' | 'archived'): Promise<void> =>
  callApp<void>('SetKnowledgeStatus', id, status)
export const deleteKnowledge = (id: string): Promise<void> => callApp<void>('DeleteKnowledge', id)
export const openExternalURL = (rawUrl: string): Promise<void> => callApp<void>('OpenExternalURL', rawUrl)

// ---------- 本地离线 OCR 组件管理 ----------

export interface OCRStatus {
  state: 'not_installed' | 'downloading' | 'installing' | 'installed' | 'error'
  installed: boolean
  source?: 'env' | 'bundled' | 'managed'
  version?: string
  binPath?: string
  diskBytes?: number
  doneBytes?: number
  totalBytes?: number
  percent?: number
  error?: string
}

export const getOCRStatus = (): Promise<OCRStatus> => callApp<OCRStatus>('GetOCRStatus')
export const getOCRDownloadInfo = async (): Promise<{ version: string; sizeBytes: number }> =>
  callApp<{ version: string; sizeBytes: number }>('GetOCRDownloadInfo')
export const installOCR = (): Promise<OCRStatus> => callApp<OCRStatus>('InstallOCR')
export const importOCRZip = (): Promise<OCRStatus> => callApp<OCRStatus>('ImportOCRZip')
export const cancelOCRInstall = (): Promise<OCRStatus> => callApp<OCRStatus>('CancelOCRInstall')
export const uninstallOCR = (): Promise<OCRStatus> => callApp<OCRStatus>('UninstallOCR')
