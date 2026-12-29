<script setup lang="ts">
import { computed, nextTick, onActivated, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  Archive,
  ArchiveRestore,
  BookOpen,
  Check,
  ExternalLink,
  Pencil,
  Plus,
  Search,
  Trash2,
  X,
} from 'lucide-vue-next'
import {
  deleteKnowledge,
  getKnowledge,
  listKnowledge,
  openExternalURL,
  setKnowledgeStatus,
  updateKnowledge,
  type KnowledgeDetail,
  type KnowledgeItem,
} from '../lib/api'
import { sanitizeError } from '../lib/messages'

type StatusTab = 'active' | 'archived'
type SortMode = 'updated' | 'recalled'

const items = ref<KnowledgeItem[]>([])
const loading = ref(true)
const loadErr = ref('')

const tab = ref<StatusTab>('active')
const search = ref('')
const sortMode = ref<SortMode>('updated')

const selectedId = ref<string>('')
const detail = ref<KnowledgeDetail | null>(null)
const detailLoading = ref(false)
const detailErr = ref('')

// 标题内联编辑态
const editingTitle = ref(false)
const titleDraft = ref('')
const titleInputRef = ref<HTMLInputElement | null>(null)

// 「我的看法」轻量编辑态（默认纯阅读，空时仅露轻按钮）
const editingView = ref(false)
const viewDraft = ref('')
const viewInputRef = ref<HTMLTextAreaElement | null>(null)

const saving = ref(false)
const actionErr = ref('')

// 轻量提示条（含归档一键撤销）
const toast = ref<{ message: string; undoId?: string; tone?: 'success' | 'info' } | null>(null)
let toastTimer: number | undefined

function showToast(message: string, opts?: { undoId?: string; tone?: 'success' | 'info'; ms?: number }) {
  window.clearTimeout(toastTimer)
  toast.value = { message, undoId: opts?.undoId, tone: opts?.tone ?? 'info' }
  toastTimer = window.setTimeout(() => {
    toast.value = null
  }, opts?.ms ?? (opts?.undoId ? 4500 : 2500))
}

// 永久删除二次确认
const deleteTarget = ref<KnowledgeItem | null>(null)
const deleting = ref(false)

// 脏状态离开保护
const pendingNav = ref<(() => void) | null>(null)

const isTitleDirty = computed(
  () => editingTitle.value && detail.value != null && titleDraft.value.trim() !== detail.value.item.title.trim(),
)
const isViewDirty = computed(
  () =>
    editingView.value &&
    detail.value != null &&
    viewDraft.value.trim() !== (detail.value.item.userUnderstanding || '').trim(),
)
const isDirty = computed(() => isTitleDirty.value || isViewDirty.value)

const activeCount = computed(() => items.value.filter((it) => it.status === 'active').length)
const archivedCount = computed(() => items.value.filter((it) => it.status === 'archived').length)

const visibleItems = computed(() => {
  const q = search.value.trim().toLowerCase()
  const filtered = items.value.filter((it) => {
    if (it.status !== tab.value) return false
    if (!q) return true
    return (
      it.title.toLowerCase().includes(q) ||
      (it.aiSummary || '').toLowerCase().includes(q) ||
      (it.userUnderstanding || '').toLowerCase().includes(q)
    )
  })
  return filtered.slice().sort((a, b) => {
    if (sortMode.value === 'recalled') {
      const diff = (b.recallCount || 0) - (a.recallCount || 0)
      if (diff !== 0) return diff
    }
    return parseTime(b.updatedAt) - parseTime(a.updatedAt)
  })
})

function parseTime(iso?: string): number {
  if (!iso) return 0
  const t = Date.parse(iso)
  return Number.isNaN(t) ? 0 : t
}

function relativeTime(iso?: string): string {
  const ts = parseTime(iso)
  if (!ts) return ''
  const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000))
  if (diffSec < 60) return '刚刚'
  const diffMin = Math.floor(diffSec / 60)
  if (diffMin < 60) return `${diffMin} 分钟前`
  const diffHour = Math.floor(diffMin / 60)
  if (diffHour < 24) return `${diffHour} 小时前`
  const diffDay = Math.floor(diffHour / 24)
  if (diffDay < 30) return `${diffDay} 天前`
  const d = new Date(ts)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

function formatDateTime(iso?: string): string {
  const ts = parseTime(iso)
  if (!ts) return ''
  const d = new Date(ts)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function isHttpUrl(raw?: string): boolean {
  if (!raw) return false
  return /^https?:\/\/.+/i.test(raw.trim())
}

function resetEdits() {
  editingTitle.value = false
  editingView.value = false
  actionErr.value = ''
}

function guardDirty(action: () => void) {
  if (isDirty.value) {
    pendingNav.value = action
    return
  }
  resetEdits()
  action()
}

function confirmDiscardNav() {
  const fn = pendingNav.value
  pendingNav.value = null
  resetEdits()
  fn?.()
}

let listReqSeq = 0

// 静默加载全量列表（一次拉取 active + archived，Tab 切换与计数零延迟）
async function loadList(opts?: { silent?: boolean; preferId?: string }) {
  const seq = ++listReqSeq
  if (!opts?.silent && items.value.length === 0) loading.value = true
  loadErr.value = ''
  try {
    const res = await listKnowledge('')
    if (seq !== listReqSeq) return
    items.value = Array.isArray(res) ? res : []
    const targetId = opts?.preferId ?? selectedId.value
    const inCurrentTab = visibleItems.value.some((it) => it.id === targetId)
    if (targetId && inCurrentTab) {
      if (!isDirty.value) {
        await loadDetail(targetId, { silent: opts?.silent })
      }
    } else if (visibleItems.value.length > 0) {
      if (!isDirty.value) {
        await selectItemDirect(visibleItems.value[0].id)
      }
    } else if (!isDirty.value) {
      selectedId.value = ''
      detail.value = null
    }
  } catch (e) {
    if (seq !== listReqSeq) return
    loadErr.value = sanitizeError(e)
  } finally {
    if (seq === listReqSeq) loading.value = false
  }
}

let detailReqSeq = 0

async function loadDetail(id: string, opts?: { silent?: boolean }) {
  if (!id) {
    detail.value = null
    return
  }
  const seq = ++detailReqSeq
  selectedId.value = id
  if (!opts?.silent && detail.value?.item.id !== id) {
    detailLoading.value = true
  }
  detailErr.value = ''
  try {
    const res = await getKnowledge(id)
    if (seq !== detailReqSeq) return
    detail.value = res
  } catch (e) {
    if (seq !== detailReqSeq) return
    detailErr.value = sanitizeError(e)
  } finally {
    if (seq === detailReqSeq) detailLoading.value = false
  }
}

async function selectItemDirect(id: string) {
  resetEdits()
  await loadDetail(id)
}

function onSelectItem(id: string) {
  if (id === selectedId.value) return
  guardDirty(() => {
    void selectItemDirect(id)
  })
}

function onSwitchTab(nextTab: StatusTab) {
  if (nextTab === tab.value) return
  guardDirty(() => {
    tab.value = nextTab
    const first = visibleItems.value[0]
    if (first) {
      void selectItemDirect(first.id)
    } else {
      selectedId.value = ''
      detail.value = null
    }
  })
}

async function startEditTitle() {
  if (!detail.value) return
  actionErr.value = ''
  titleDraft.value = detail.value.item.title
  editingTitle.value = true
  await nextTick()
  titleInputRef.value?.focus()
  titleInputRef.value?.select()
}

function cancelEditTitle() {
  editingTitle.value = false
  actionErr.value = ''
}

async function startEditView() {
  if (!detail.value) return
  actionErr.value = ''
  viewDraft.value = detail.value.item.userUnderstanding || ''
  editingView.value = true
  await nextTick()
  viewInputRef.value?.focus()
}

function cancelEditView() {
  editingView.value = false
  actionErr.value = ''
}

async function saveEdits() {
  if (!detail.value || saving.value || detailLoading.value) return
  const cur = detail.value.item
  const nextTitle = editingTitle.value ? titleDraft.value.trim() : cur.title.trim()
  const nextView = editingView.value ? viewDraft.value.trim() : (cur.userUnderstanding || '').trim()
  if (!nextTitle) {
    actionErr.value = '标题不能为空'
    return
  }
  saving.value = true
  actionErr.value = ''
  try {
    const updated = await updateKnowledge({
      id: cur.id,
      title: nextTitle,
      userUnderstanding: nextView,
    })
    const idx = items.value.findIndex((it) => it.id === updated.id)
    if (idx >= 0) items.value[idx] = updated
    if (selectedId.value === updated.id && detail.value) {
      detail.value = { ...detail.value, item: updated }
      editingTitle.value = false
      editingView.value = false
    }
    showToast('已保存', { tone: 'success' })
  } catch (e) {
    actionErr.value = sanitizeError(e)
  } finally {
    saving.value = false
  }
}

function onViewKeydown(e: KeyboardEvent) {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
    e.preventDefault()
    void saveEdits()
  } else if (e.key === 'Escape') {
    cancelEditView()
  }
}

function onTitleKeydown(e: KeyboardEvent) {
  if (e.key === 'Enter') {
    e.preventDefault()
    void saveEdits()
  } else if (e.key === 'Escape') {
    cancelEditTitle()
  }
}

async function archiveCurrent() {
  if (!detail.value || saving.value || detailLoading.value) return
  const target = detail.value.item
  saving.value = true
  actionErr.value = ''
  try {
    await setKnowledgeStatus(target.id, 'archived')
    resetEdits()
    await loadList({ silent: true })
    showToast('已归档，不再参与阅读召回', { undoId: target.id })
  } catch (e) {
    actionErr.value = sanitizeError(e)
  } finally {
    saving.value = false
  }
}

async function restoreItem(id: string) {
  if (saving.value) return
  saving.value = true
  actionErr.value = ''
  try {
    await setKnowledgeStatus(id, 'active')
    toast.value = null
    resetEdits()
    await loadList({ silent: true, preferId: tab.value === 'active' ? id : undefined })
    showToast('已恢复到在册', { tone: 'success' })
  } catch (e) {
    actionErr.value = sanitizeError(e)
  } finally {
    saving.value = false
  }
}

function requestDeleteCurrent() {
  if (!detail.value || detailLoading.value || saving.value) return
  deleteTarget.value = detail.value.item
}

async function confirmDelete() {
  const target = deleteTarget.value
  if (!target || deleting.value) return
  deleting.value = true
  actionErr.value = ''
  try {
    await deleteKnowledge(target.id)
    deleteTarget.value = null
    resetEdits()
    await loadList({ silent: true })
    showToast('已永久删除')
  } catch (e) {
    actionErr.value = sanitizeError(e)
  } finally {
    deleting.value = false
  }
}

async function archiveFromDeleteModal() {
  const target = deleteTarget.value
  if (!target) return
  deleteTarget.value = null
  if (detail.value?.item.id === target.id) {
    await archiveCurrent()
  }
}

async function openSourceUrl(rawUrl: string) {
  try {
    await openExternalURL(rawUrl)
  } catch (e) {
    actionErr.value = sanitizeError(e)
  }
}

let unsubEvent: (() => void) | undefined

// 搜索/排序改变可见列表时，同步右侧选中项（不打断正在编辑的草稿）
watch(visibleItems, (list) => {
  if (isDirty.value) return
  if (list.length === 0) {
    selectedId.value = ''
    detail.value = null
    return
  }
  if (!list.some((it) => it.id === selectedId.value)) {
    void selectItemDirect(list[0].id)
  }
})

onMounted(() => {
  void loadList()
  const rt = (window as any).runtime
  if (rt?.EventsOn) {
    const off = rt.EventsOn('knowledge:changed', () => {
      void loadList({ silent: true })
    })
    if (typeof off === 'function') unsubEvent = off
  }
})

onActivated(() => {
  void loadList({ silent: true })
})

onBeforeUnmount(() => {
  window.clearTimeout(toastTimer)
  unsubEvent?.()
})
</script>

<template>
  <div class="flex min-h-0 flex-1 flex-col">
    <!-- 顶行：标题 + 在册/已归档轻量分段切换 -->
    <div class="mb-3 flex shrink-0 items-center justify-between gap-4">
      <div class="flex items-baseline gap-2.5">
        <h1 class="text-lg font-semibold text-txt">知识库</h1>
        <span class="text-xs text-muted">阅读后自动沉淀的高价值认知，按需速查</span>
      </div>

      <div class="inline-flex rounded-lg border border-brd bg-sidebar p-0.5 text-xs">
        <button
          type="button"
          class="rounded-md px-3 py-1 transition-colors"
          :class="
            tab === 'active'
              ? 'bg-surface font-medium text-txt shadow-[0_1px_2px_rgba(16,24,40,0.06)]'
              : 'text-txt2 hover:text-txt'
          "
          @click="onSwitchTab('active')"
        >
          在册 <span class="ml-0.5 text-muted">{{ activeCount }}</span>
        </button>
        <button
          type="button"
          class="rounded-md px-3 py-1 transition-colors"
          :class="
            tab === 'archived'
              ? 'bg-surface font-medium text-txt shadow-[0_1px_2px_rgba(16,24,40,0.06)]'
              : 'text-txt2 hover:text-txt'
          "
          @click="onSwitchTab('archived')"
        >
          已归档 <span class="ml-0.5 text-muted">{{ archivedCount }}</span>
        </button>
      </div>
    </div>

    <!-- 搜索 + 排序工具条 -->
    <div class="mb-3 flex shrink-0 items-center gap-3">
      <div class="relative flex-1">
        <Search :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted" />
        <input
          v-model="search"
          class="input"
          style="padding-left: 34px; padding-right: 30px"
          placeholder="搜索标题、核心提炼或我的看法…"
        />
        <button
          v-if="search"
          type="button"
          class="icon-btn absolute top-1/2 right-1.5 -translate-y-1/2"
          title="清空搜索"
          @click="search = ''"
        >
          <X :size="14" />
        </button>
      </div>
      <div class="w-32 shrink-0">
        <select v-model="sortMode" class="input" aria-label="排序方式">
          <option value="updated">最近更新</option>
          <option value="recalled">最常召回</option>
        </select>
      </div>
    </div>

    <!-- 轻量反馈提示条（含归档一键撤销） -->
    <Transition name="banner">
      <div
        v-if="toast"
        class="mb-3 flex shrink-0 items-center justify-between gap-3 rounded-lg border px-3.5 py-2 text-xs"
        :class="
          toast.tone === 'success'
            ? 'border-success/25 bg-success/10 text-txt'
            : 'border-brd bg-primarysoft/60 text-txt'
        "
      >
        <span class="flex items-center gap-1.5">
          <Check v-if="toast.tone === 'success'" :size="14" class="text-success" />
          {{ toast.message }}
        </span>
        <div class="flex items-center gap-2">
          <button
            v-if="toast.undoId"
            type="button"
            class="font-medium text-primary hover:underline"
            @click="restoreItem(toast.undoId)"
          >
            撤销
          </button>
          <button type="button" class="text-muted hover:text-txt" @click="toast = null">
            <X :size="14" />
          </button>
        </div>
      </div>
    </Transition>

    <!-- 加载/错误态 -->
    <div v-if="loading" class="py-10 text-center text-sm text-muted">加载中…</div>
    <div v-else-if="loadErr" class="card text-sm text-danger">
      读取知识库失败：{{ loadErr }}
      <button type="button" class="btn btn-ghost ml-3 py-1 text-xs" @click="loadList()">重试</button>
    </div>

    <!-- 全局空状态（对应 Tab 无任何条目且无搜索词） -->
    <div
      v-else-if="items.filter((i) => i.status === tab).length === 0 && !search.trim()"
      class="card flex flex-1 flex-col items-center justify-center py-16 text-center"
    >
      <div class="mb-3 flex h-11 w-11 items-center justify-center rounded-full bg-primarysoft text-primary">
        <BookOpen :size="20" />
      </div>
      <div class="text-sm font-medium text-txt">
        {{ tab === 'active' ? '知识库还是空的' : '暂无已归档的知识' }}
      </div>
      <p class="mt-1.5 max-w-md text-xs leading-relaxed text-muted">
        {{
          tab === 'active'
            ? '在浏览器阅读网页或 PDF 并与侧栏深入讨论后，系统会在单页静默后自动提炼高价值认知沉淀到这里。'
            : '不再希望参与阅读召回的条目可以归档到这里，随时可恢复。'
        }}
      </p>
    </div>

    <!-- 主从双栏容器 -->
    <div
      v-else
      class="flex min-h-0 flex-1 overflow-hidden rounded-xl border border-brd bg-surface shadow-[0_1px_2px_rgba(16,24,40,0.04)]"
    >
      <!-- 左栏：条目列表 -->
      <aside class="flex w-[270px] shrink-0 flex-col border-r border-brd bg-sidebar/60 lg:w-[320px]">
        <div v-if="visibleItems.length === 0" class="flex flex-1 flex-col items-center justify-center px-4 text-center">
          <p class="text-xs text-muted">未找到匹配的知识条目</p>
          <button type="button" class="btn btn-ghost mt-3 py-1 text-xs" @click="search = ''">清空搜索</button>
        </div>

        <ul v-else class="min-h-0 flex-1 space-y-1 overflow-y-auto p-2">
          <li v-for="it in visibleItems" :key="it.id">
            <button
              type="button"
              class="w-full rounded-lg border-l-2 px-3 py-2.5 text-left transition-colors"
              :class="
                it.id === selectedId
                  ? 'border-l-primary bg-primarysoft/80 text-txt'
                  : 'border-l-transparent text-txt2 hover:bg-[var(--color-hover)]/70 hover:text-txt'
              "
              @click="onSelectItem(it.id)"
            >
              <div class="truncate text-[13.5px] font-medium text-txt">{{ it.title }}</div>
              <div class="mt-1 flex items-center gap-1.5 text-[11.5px] text-muted">
                <span>{{ it.sourceCount ?? 0 }} 处来源</span>
                <template v-if="(it.recallCount || 0) > 0">
                  <span>·</span>
                  <span>召回 {{ it.recallCount }} 次</span>
                </template>
                <span class="ml-auto shrink-0">{{ relativeTime(it.updatedAt) }}</span>
              </div>
            </button>
          </li>
        </ul>
      </aside>

      <!-- 右栏：默认纯阅读详情 -->
      <section class="min-w-0 flex-1 overflow-y-auto px-6 py-5">
        <div v-if="detailLoading && !detail" class="py-12 text-center text-sm text-muted">加载详情…</div>
        <div v-else-if="detailErr" class="text-sm text-danger">读取详情失败：{{ detailErr }}</div>
        <div v-else-if="!detail" class="flex h-full items-center justify-center text-sm text-muted">
          选择左侧条目查看内容
        </div>

        <div v-else class="space-y-5">
          <!-- 已归档提示条 -->
          <div
            v-if="detail.item.status === 'archived'"
            class="flex items-center justify-between gap-3 rounded-lg border border-brd bg-sidebar px-3.5 py-2.5 text-xs text-txt2"
          >
            <span>此条目已归档，当前不参与阅读召回。</span>
            <button
              type="button"
              class="btn btn-ghost shrink-0 py-1 text-xs"
              :disabled="saving"
              @click="restoreItem(detail.item.id)"
            >
              <ArchiveRestore :size="13" />
              恢复到在册
            </button>
          </div>

          <!-- 标题行 + 次级操作 -->
          <div>
            <div class="flex items-start justify-between gap-3">
              <div class="min-w-0 flex-1">
                <div v-if="!editingTitle" class="group flex items-start gap-1.5">
                  <h2 class="text-[16px] leading-snug font-semibold text-txt">{{ detail.item.title }}</h2>
                  <button
                    type="button"
                    class="icon-btn mt-0.5 shrink-0 opacity-60 group-hover:opacity-100"
                    title="修改标题"
                    @click="startEditTitle"
                  >
                    <Pencil :size="13" />
                  </button>
                </div>

                <div v-else class="flex items-center gap-2">
                  <input
                    ref="titleInputRef"
                    v-model="titleDraft"
                    class="input text-sm font-medium"
                    placeholder="输入知识标题"
                    @keydown="onTitleKeydown"
                  />
                  <button
                    type="button"
                    class="btn btn-primary shrink-0 py-1.5 text-xs"
                    :disabled="saving"
                    @click="saveEdits"
                  >
                    保存
                  </button>
                  <button
                    type="button"
                    class="btn btn-ghost shrink-0 py-1.5 text-xs"
                    :disabled="saving"
                    @click="cancelEditTitle"
                  >
                    取消
                  </button>
                </div>
              </div>

              <!-- 弱化的归档/删除操作 -->
              <div class="flex shrink-0 items-center gap-1">
                <button
                  v-if="detail.item.status === 'active'"
                  type="button"
                  class="btn btn-ghost py-1 px-2.5 text-xs"
                  :disabled="saving"
                  title="归档后不再参与阅读召回，可随时恢复"
                  @click="archiveCurrent"
                >
                  <Archive :size="13" />
                  归档
                </button>
                <button
                  type="button"
                  class="icon-btn hover:text-danger!"
                  :disabled="saving"
                  title="永久删除"
                  @click="requestDeleteCurrent"
                >
                  <Trash2 :size="14" />
                </button>
              </div>
            </div>

            <!-- 元信息摘要行 -->
            <div class="mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted">
              <span>{{ detail.sources.length }} 处来源</span>
              <span>·</span>
              <span>召回 {{ detail.item.recallCount || 0 }} 次</span>
              <template v-if="(detail.item.compareCount || 0) > 0">
                <span>·</span>
                <span>对比 {{ detail.item.compareCount }} 次</span>
              </template>
              <span>·</span>
              <span>更新于 {{ formatDateTime(detail.item.updatedAt) }}</span>
            </div>

            <p v-if="actionErr" class="mt-2 text-xs text-danger">{{ actionErr }}</p>
          </div>

          <!-- 一、核心提炼（严格只读） -->
          <div>
            <div class="mb-2 flex items-center justify-between">
              <span class="text-xs font-medium text-muted">核心提炼</span>
              <span class="text-[11px] text-muted">只读</span>
            </div>
            <div
              class="rounded-lg border border-brd bg-sidebar/60 px-4 py-3.5 text-[14px] leading-relaxed whitespace-pre-wrap text-txt"
            >
              {{ detail.item.aiSummary || '（无提炼内容）' }}
            </div>
          </div>

          <!-- 二、我的看法（默认纯阅读；未填写时只露一行轻按钮，无空白表单压迫感） -->
          <div>
            <div class="mb-2 flex items-center justify-between">
              <span class="text-xs font-medium text-muted">我的看法</span>
              <button
                v-if="detail.item.userUnderstanding && !editingView"
                type="button"
                class="text-xs text-muted transition-colors hover:text-primary"
                @click="startEditView"
              >
                编辑
              </button>
            </div>

            <template v-if="!editingView">
              <div
                v-if="detail.item.userUnderstanding"
                class="rounded-lg border border-primary/20 bg-primarysoft/40 px-4 py-3 text-[14px] leading-relaxed whitespace-pre-wrap text-txt"
              >
                {{ detail.item.userUnderstanding }}
              </div>
              <button
                v-else
                type="button"
                class="inline-flex items-center gap-1.5 rounded-lg border border-dashed border-brd px-3 py-1.5 text-xs text-muted transition-colors hover:border-primary/40 hover:bg-primarysoft/30 hover:text-txt"
                @click="startEditView"
              >
                <Plus :size="13" />
                补充我的看法
              </button>
            </template>

            <div v-else class="space-y-2">
              <textarea
                ref="viewInputRef"
                v-model="viewDraft"
                rows="4"
                class="input resize-y text-[14px] leading-relaxed"
                placeholder="记录你自己的判断、反例或实践结论（可选）…"
                @keydown="onViewKeydown"
              />
              <div class="flex items-center justify-between gap-2">
                <span class="text-[11px] text-muted">留空保存可清除 · Ctrl+S 保存</span>
                <div class="flex items-center gap-2">
                  <button
                    type="button"
                    class="btn btn-ghost py-1 text-xs"
                    :disabled="saving"
                    @click="cancelEditView"
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    class="btn btn-primary py-1 text-xs"
                    :disabled="saving"
                    @click="saveEdits"
                  >
                    {{ saving ? '保存中…' : '保存' }}
                  </button>
                </div>
              </div>
            </div>
          </div>

          <!-- 三、原文证据（严格只读） -->
          <div>
            <div class="mb-2 flex items-center justify-between">
              <span class="text-xs font-medium text-muted">原文证据（{{ detail.sources.length }}）</span>
              <span class="text-[11px] text-muted">只读</span>
            </div>

            <div v-if="detail.sources.length === 0" class="text-xs text-muted">暂无关联来源</div>

            <div v-else class="space-y-2.5">
              <article
                v-for="(src, idx) in detail.sources"
                :key="src.id"
                class="rounded-lg border border-brd bg-surface px-3.5 py-3"
              >
                <div class="flex items-start justify-between gap-2">
                  <div class="flex min-w-0 items-center gap-2">
                    <span
                      class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-full bg-sidebar text-[11px] font-medium text-muted"
                    >
                      {{ idx + 1 }}
                    </span>
                    <span class="truncate text-[13px] font-medium text-txt">
                      {{ src.sourceTitle || src.sourceUrl || '未命名来源' }}
                    </span>
                    <span
                      class="shrink-0 rounded border border-brd bg-sidebar px-1.5 py-0.5 text-[11px] text-muted"
                    >
                      {{ src.sourceType === 'quote' ? '划词摘录' : '对话沉淀' }}
                    </span>
                  </div>

                  <button
                    v-if="isHttpUrl(src.sourceUrl)"
                    type="button"
                    class="inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-xs text-primary transition-colors hover:bg-primarysoft"
                    @click="openSourceUrl(src.sourceUrl)"
                  >
                    <span>原文</span>
                    <ExternalLink :size="12" />
                  </button>
                </div>

                <blockquote
                  v-if="src.quoteText"
                  class="mt-2 border-l-2 border-brd pl-3 text-[13px] leading-relaxed whitespace-pre-wrap text-txt2"
                >
                  {{ src.quoteText }}
                </blockquote>
                <p v-else class="mt-1.5 pl-6 text-xs text-muted">整页对话沉淀，无划词摘录</p>

                <div class="mt-2 pl-6 text-[11px] text-muted">{{ formatDateTime(src.createdAt) }}</div>
              </article>
            </div>
          </div>
        </div>
      </section>
    </div>

    <!-- 永久删除二次确认弹窗 -->
    <Transition name="modal">
      <div
        v-if="deleteTarget"
        class="fixed inset-0 z-50 flex items-center justify-center bg-black/30 p-4"
        @click.self="deleteTarget = null"
      >
        <div class="card modal-card w-full max-w-md">
          <h3 class="text-base font-semibold text-txt">永久删除这条知识？</h3>
          <p class="mt-2 text-sm text-txt2">
            「{{ deleteTarget.title }}」及其关联来源将从本地数据库永久移除，无法恢复。
            <template v-if="deleteTarget.status === 'active'">
              如果只是不想它再被召回，建议改为「归档」。
            </template>
          </p>
          <div class="mt-5 flex items-center justify-end gap-2">
            <button type="button" class="btn btn-ghost" :disabled="deleting" @click="deleteTarget = null">
              取消
            </button>
            <button
              v-if="deleteTarget.status === 'active'"
              type="button"
              class="btn btn-ghost"
              :disabled="deleting"
              @click="archiveFromDeleteModal"
            >
              改为归档
            </button>
            <button type="button" class="btn btn-danger" :disabled="deleting" @click="confirmDelete">
              {{ deleting ? '删除中…' : '永久删除' }}
            </button>
          </div>
        </div>
      </div>
    </Transition>

    <!-- 未保存草稿离开确认弹窗 -->
    <Transition name="modal">
      <div
        v-if="pendingNav"
        class="fixed inset-0 z-50 flex items-center justify-center bg-black/30 p-4"
        @click.self="pendingNav = null"
      >
        <div class="card modal-card w-full max-w-sm">
          <h3 class="text-base font-semibold text-txt">放弃未保存的修改？</h3>
          <p class="mt-2 text-sm text-txt2">当前编辑的标题或看法尚未保存，切换后将丢失。</p>
          <div class="mt-5 flex items-center justify-end gap-2">
            <button type="button" class="btn btn-ghost" @click="pendingNav = null">继续编辑</button>
            <button type="button" class="btn btn-primary" @click="confirmDiscardNav">放弃修改</button>
          </div>
        </div>
      </div>
    </Transition>
  </div>
</template>
