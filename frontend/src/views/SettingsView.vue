<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { ChevronDown, Download, ExternalLink, FolderArchive, RefreshCw, Trash2 } from 'lucide-vue-next'
import {
  getSettings,
  saveSettings,
  getOCRStatus,
  getOCRDownloadInfo,
  installOCR,
  importOCRZip,
  cancelOCRInstall,
  uninstallOCR,
  type Settings,
  type OCRStatus,
} from '../lib/api'
import { sanitizeError } from '../lib/messages'
import { useUpdate } from '../lib/update'

const form = ref<Settings>({
  memoryEnabled: true,
  proxyUrl: '',
  systemProxy: '',
  proxyOverride: '',
  configPath: '',
  dataRoot: '',
  version: '',
})

// 代理模式为前端派生态：proxyUrl 非空即手动、空即跟随系统，不落盘独立字段
const proxyMode = ref<'system' | 'manual'>('system')

const loading = ref(true)
const saving = ref(false)
const saved = ref(false)
const memorySaving = ref(false)
const memoryErr = ref('')
// 记忆开关单独保存，不能把代理输入框里还没点保存的草稿一起写进去
const savedProxyUrl = ref('')

const { view, checking, applying, progress, error, statusMessage, check, apply, initUpdate, openExternal } =
  useUpdate()

// 本地离线 OCR 组件状态（按需下载/导入离线包/卸载）
const ocr = ref<OCRStatus>({ state: 'not_installed', installed: false })
const ocrBusy = ref(false)
const ocrErr = ref('')
const ocrDownloadBytes = ref(0)
const ocrDownloadText = computed(() => {
  const bytes = ocrDownloadBytes.value
  return Number.isFinite(bytes) && bytes > 0
    ? `按需下载 ${(bytes / (1024 * 1024)).toFixed(2)} MB，支持走上方网络代理`
    : '按需下载，支持走上方网络代理'
})
let ocrPollTimer: number | null = null

const ocrDiskText = computed(() => {
  const bytes = ocr.value.diskBytes || 0
  if (bytes <= 0) return ''
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
})

const ocrActive = computed(
  () => ocr.value.state === 'downloading' || ocr.value.state === 'installing',
)

function stopOcrPoll() {
  if (ocrPollTimer !== null) {
    window.clearInterval(ocrPollTimer)
    ocrPollTimer = null
  }
}

function startOcrPoll() {
  if (ocrPollTimer !== null) return
  ocrPollTimer = window.setInterval(async () => {
    try {
      const st = await getOCRStatus()
      ocr.value = st
      if (st.state !== 'downloading' && st.state !== 'installing') {
        stopOcrPoll()
        if (st.state === 'error' && st.error) {
          ocrErr.value = st.error
        }
      }
    } catch {
      stopOcrPoll()
    }
  }, 500)
}

function fetchOcrDownloadInfo() {
  // 与状态查询独立，清单网络请求不会阻塞组件状态和离线导入入口。
  void getOCRDownloadInfo().then(info => {
    ocrDownloadBytes.value = info.sizeBytes
  }).catch(() => { ocrDownloadBytes.value = 0 })
}

async function refreshOcr() {
  try {
    const st = await getOCRStatus()
    ocr.value = st
    if (st.state === 'downloading' || st.state === 'installing') {
      startOcrPoll()
    }
    if (!st.installed) {
      fetchOcrDownloadInfo()
    }
  } catch {
    // 非 Wails 环境或旧版后端静默忽略
  }
}

async function onInstallOcr() {
  if (ocrBusy.value || ocrActive.value) return
  ocrBusy.value = true
  ocrErr.value = ''
  try {
    ocr.value = await installOCR()
    if (ocr.value.state === 'downloading' || ocr.value.state === 'installing') {
      startOcrPoll()
    }
  } catch (e) {
    ocrErr.value = sanitizeError(e)
  } finally {
    ocrBusy.value = false
  }
}

async function onImportOcrZip() {
  if (ocrBusy.value || ocrActive.value) return
  ocrBusy.value = true
  ocrErr.value = ''
  try {
    ocr.value = await importOCRZip()
  } catch (e) {
    ocrErr.value = sanitizeError(e)
  } finally {
    ocrBusy.value = false
  }
}

async function onCancelOcr() {
  stopOcrPoll()
  try {
    ocr.value = await cancelOCRInstall()
  } catch (e) {
    ocrErr.value = sanitizeError(e)
  }
}

async function onUninstallOcr() {
  if (ocrBusy.value || ocrActive.value) return
  ocrBusy.value = true
  ocrErr.value = ''
  try {
    ocr.value = await uninstallOCR()
    if (!ocr.value.installed) {
      fetchOcrDownloadInfo()
    }
  } catch (e) {
    ocrErr.value = sanitizeError(e)
  } finally {
    ocrBusy.value = false
  }
}

// 例外地址以分号分隔：摘要行只显示项数，点击展开完整列表
const overrideList = computed(
  () => form.value.proxyOverride.split(';').map((s) => s.trim()).filter(Boolean),
)
const showOverride = ref(false)

// 版本号截去括号里的构建时间，与底栏口径一致
const versionText = computed(() =>
  (view.value.current || form.value.version || '—').split(' (')[0],
)

onMounted(async () => {
  try {
    form.value = await getSettings()
    savedProxyUrl.value = form.value.proxyUrl
    proxyMode.value = form.value.proxyUrl ? 'manual' : 'system'
  } finally {
    loading.value = false
  }
  initUpdate() // 订阅事件 + 拉取最近检查结论（幂等）
  refreshOcr()
})

onUnmounted(() => {
  stopOcrPoll()
})

async function save() {
  if (saving.value) return
  saving.value = true
  try {
    const proxyUrl = proxyMode.value === 'manual' ? form.value.proxyUrl : ''
    await saveSettings({ ...form.value, proxyUrl })
    savedProxyUrl.value = proxyUrl
    form.value.proxyUrl = proxyUrl
    saved.value = true
    window.setTimeout(() => (saved.value = false), 4000)
  } finally {
    saving.value = false
  }
}

async function toggleMemory() {
  if (memorySaving.value || loading.value) return
  const next = !form.value.memoryEnabled
  form.value.memoryEnabled = next
  memorySaving.value = true
  memoryErr.value = ''
  try {
    await saveSettings({ ...form.value, memoryEnabled: next, proxyUrl: savedProxyUrl.value })
  } catch (e) {
    form.value.memoryEnabled = !next
    memoryErr.value = sanitizeError(e)
  } finally {
    memorySaving.value = false
  }
}
</script>

<template>
  <div>
    <h1 class="mb-4 text-lg font-semibold">设置</h1>

    <div v-if="loading" class="text-sm text-muted">加载中…</div>

    <div v-else class="flex flex-col gap-4">
      <!-- 记忆：行式，控件右对齐 -->
      <div class="card flex items-center justify-between gap-4">
        <div>
          <div class="text-sm font-medium">长期记忆</div>
          <p class="mt-0.5 text-xs text-muted">记住你的背景与偏好。更改后立即生效。</p>
          <p v-if="memoryErr" class="mt-1 text-xs text-danger">{{ memoryErr }}</p>
        </div>
        <button
          type="button"
          role="switch"
          class="relative h-5 w-9 shrink-0 rounded-full transition-colors disabled:opacity-55"
          :class="form.memoryEnabled ? 'bg-primary' : 'bg-brd'"
          :aria-checked="form.memoryEnabled"
          :disabled="memorySaving"
          :title="form.memoryEnabled ? '关闭长期记忆' : '开启长期记忆'"
          @click="toggleMemory"
        >
          <span
            class="absolute top-0.5 size-4 rounded-full bg-white transition-transform"
            :class="form.memoryEnabled ? 'left-[18px]' : 'left-0.5'"
          />
        </button>
      </div>

      <!-- 网络代理：标题行右 select，状态折叠为摘要行，保存随卡 -->
      <div class="card">
        <div class="flex items-center justify-between gap-4">
          <div>
            <div class="text-sm font-medium">网络代理</div>
            <p class="mt-0.5 text-xs text-muted">
              {{ proxyMode === 'manual' ? '使用固定代理地址，保存后生效。' : '跟随系统时不再填写手动地址。' }}
            </p>
          </div>
          <!-- .input 是 width:100%（无 layer CSS，优先级高于 Tailwind w-32），定宽靠外层容器 -->
          <div class="w-32 shrink-0">
            <select v-model="proxyMode" class="input">
              <option value="system">跟随系统</option>
              <option value="manual">手动</option>
            </select>
          </div>
        </div>

        <!-- 跟随系统：一行摘要（状态点 + 地址 + 例外项数） -->
        <div
          v-if="proxyMode === 'system'"
          class="mt-4 flex items-center gap-2 border-t border-brd pt-3 text-xs"
        >
          <template v-if="form.systemProxy">
            <span class="size-1.5 shrink-0 rounded-full bg-success" />
            <span>系统代理 {{ form.systemProxy }}</span>
            <button
              v-if="overrideList.length"
              class="inline-flex items-center gap-1 rounded text-muted transition-colors hover:text-txt2"
              @click="showOverride = !showOverride"
            >
              · 例外地址 {{ overrideList.length }} 项
              <ChevronDown
                :size="12"
                class="transition-transform duration-150"
                :class="showOverride ? 'rotate-180' : ''"
              />
            </button>
          </template>
          <span v-else class="text-muted">未检测到系统代理，将直连</span>
        </div>

        <!-- 例外地址完整列表（点击摘要行展开） -->
        <div v-if="showOverride && overrideList.length" class="mt-2 rounded-lg border border-brd bg-brd/30 px-3 py-2.5">
          <div class="flex flex-wrap gap-1.5">
            <span
              v-for="item in overrideList"
              :key="item"
              class="rounded border border-brd bg-surface px-1.5 py-0.5 font-mono text-[11px] text-txt2"
            >{{ item }}</span>
          </div>
        </div>

        <!-- 手动：固定代理地址输入。不能用上面例外列表的 v-else，否则跟随系统时也会露出输入框 -->
        <div v-if="proxyMode === 'manual'" class="mt-4 border-t border-brd pt-3">
          <input v-model.trim="form.proxyUrl" class="input" placeholder="例如 http://127.0.0.1:7897" />
          <p class="mt-1 text-xs text-muted">填写固定代理地址；切回"跟随系统"并保存即清除。</p>
        </div>

        <!-- 保存收进作用对象（grouping：按钮贴近它影响的东西） -->
        <div class="mt-4 flex items-center justify-between gap-3">
          <span class="text-xs text-muted">只保存代理</span>
          <span class="flex items-center gap-3">
            <span v-if="saved" class="text-xs text-success">已保存，改动即时生效。</span>
            <button class="btn btn-primary" :disabled="saving" @click="save">
              {{ saving ? '保存中…' : '保存' }}
            </button>
          </span>
        </div>
      </div>

      <!-- 本地离线 OCR：扫描件 PDF 按需组件（不打进主安装包，支持离线导入与卸载） -->
      <div class="card">
        <div class="flex items-center justify-between gap-4">
          <div>
            <div class="text-sm font-medium">本地离线 OCR（扫描件 PDF）</div>
            <p class="mt-0.5 text-xs text-muted">
              用于离线识别图片型 / 扫描件 PDF 正文，不消耗模型 Token；复杂图表与公式仍建议用侧栏截图提问。
            </p>
          </div>
          <span
            class="shrink-0 rounded-full px-2 py-0.5 text-xs font-medium"
            :class="
              ocr.installed
                ? 'bg-success/15 text-success'
                : ocrActive
                  ? 'bg-primary-soft text-primary'
                  : 'bg-brd/70 text-txt2'
            "
          >
            {{
              ocr.installed
                ? '已安装'
                : ocr.state === 'installing'
                  ? '安装中'
                  : ocr.state === 'downloading'
                    ? `下载中 ${ocr.percent ?? 0}%`
                    : '未安装'
            }}
          </span>
        </div>

        <div v-if="ocrErr || (ocr.state === 'error' && ocr.error)" class="mt-2 text-xs text-danger">
          {{ ocrErr || ocr.error }}
        </div>

        <div v-if="ocrActive" class="mt-3">
          <div class="h-1.5 w-full overflow-hidden rounded bg-brd">
            <div
              class="progress-bar h-full bg-primary"
              :style="{ transform: `scaleX(${(ocr.percent || 0) / 100})` }"
            />
          </div>
          <div class="mt-2 flex items-center justify-between text-xs text-muted">
            <span>
              {{
                ocr.state === 'installing'
                  ? '正在校验 SHA-256 并解压安装…'
                  : `正在下载 RapidOCR 组件 ${ocr.percent ?? 0}%`
              }}
            </span>
            <button type="button" class="btn btn-ghost" @click="onCancelOcr">取消下载</button>
          </div>
        </div>

        <div
          v-else-if="ocr.installed"
          class="mt-4 flex items-center justify-between gap-3 border-t border-brd pt-3 text-xs"
        >
          <span class="text-muted">
            版本 {{ ocr.version || 'local' }}
            <template v-if="ocrDiskText"> · 占用 {{ ocrDiskText }}</template>
            <template v-if="ocr.source === 'env'">（环境变量覆盖）</template>
            <template v-else-if="ocr.source === 'bundled'">（随包内置）</template>
          </span>
          <button
            v-if="ocr.source === 'managed'"
            type="button"
            class="btn btn-ghost shrink-0 text-danger"
            :disabled="ocrBusy"
            @click="onUninstallOcr"
          >
            <Trash2 :size="13" class="mr-1" />
            卸载组件
          </button>
        </div>

        <div v-else class="mt-4 flex items-center justify-between gap-3 border-t border-brd pt-3">
          <span class="text-xs text-muted">{{ ocrDownloadText }}</span>
          <span class="flex items-center gap-2">
            <button type="button" class="btn btn-ghost" :disabled="ocrBusy" @click="onImportOcrZip">
              <FolderArchive :size="13" class="mr-1" />
              导入离线包
            </button>
            <button type="button" class="btn btn-primary" :disabled="ocrBusy" @click="onInstallOcr">
              <Download :size="13" class="mr-1" />
              下载组件
            </button>
          </span>
        </div>
      </div>

      <!-- 更新：标题行右检查更新，新版本改为内联通知条（去卡中卡） -->
      <div class="card">
        <div class="flex items-center justify-between gap-4">
          <div>
            <div class="text-sm font-medium">更新</div>
            <p class="mt-0.5 text-xs text-muted">当前版本 {{ versionText }}</p>
          </div>
          <button class="btn btn-ghost shrink-0" :disabled="checking" @click="check">
            <RefreshCw v-if="!checking" :size="14" class="mr-1" />
            {{ checking ? '检查中…' : '检查更新' }}
          </button>
        </div>

        <div v-if="error" class="mt-2 text-xs text-danger">
          {{ error.title }}<template v-if="error.detail">：{{ error.detail }}</template>
        </div>
        <div v-else-if="checking" class="mt-2 text-xs text-muted">正在检查更新…</div>
        <div
          v-else-if="statusMessage"
          class="mt-2 text-xs"
          :class="statusMessage.level === 'error' ? 'text-danger' : 'text-muted'"
        >
          {{ statusMessage.detail || statusMessage.title }}
        </div>

        <!-- 发现新版本：浅蓝通知条 = 文案 + 主按钮 -->
        <div
          v-if="view.available"
          class="mt-4 flex items-center justify-between gap-4 rounded-lg bg-primary-soft p-3"
        >
          <div class="min-w-0">
            <div class="flex items-center gap-2 text-sm font-medium">
              <span>发现新版本 v{{ view.latest }}</span>
              <span
                v-if="view.mandatory"
                class="rounded bg-danger/10 px-1.5 py-0.5 text-xs text-danger"
                >必须更新</span
              >
            </div>
            <button
              v-if="view.notesUrl"
              class="mt-0.5 inline-flex items-center gap-1 text-xs text-primary hover:underline"
              @click="openExternal(view.notesUrl)"
            >
              <ExternalLink :size="12" />查看发布说明
            </button>
          </div>
          <button class="btn btn-primary shrink-0" :disabled="applying" @click="apply">
            <Download :size="14" class="mr-1" />
            {{ applying ? '正在更新…' : '下载并更新' }}
          </button>
        </div>

        <div v-if="applying && progress !== null" class="mt-3">
          <div class="h-1.5 w-full overflow-hidden rounded bg-brd">
            <!-- scaleX 合成属性驱动，避免 width 动画每帧 layout（review 标准 7） -->
            <div
              class="progress-bar h-full bg-primary"
              :style="{ transform: `scaleX(${progress / 100})` }"
            />
          </div>
          <div class="mt-1 text-xs text-muted">下载中 {{ progress }}%</div>
        </div>
      </div>
    </div>
  </div>
</template>
