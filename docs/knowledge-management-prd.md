# Absorb 桌面端「知识库」页面需求文档（PRD）

- **状态**：已定稿（待实施）
- **目标版本**：M4（知识可见、可查、可控）
- **端侧落点**：桌面端（Wails v2 + Vue 3，[frontend/](../frontend)）
- **关联代码基线**：[internal/knowledge/service.go](../internal/knowledge/service.go)、[internal/store/storage/knowledge.go](../internal/store/storage/knowledge.go)、[app.go](../app.go)

---

## 1. 产品定位与边界

### 1.1 核心定位：自动长出来的个人知识速查本（零管理负担）
用户不需要“管理”知识库，也不应该因为打开这个页面产生整理焦虑。本页默认是**纯阅读、可速查的知识回看台**，只解决 3 个真实场景：

1. **看见积累与掌控感**：一眼看到后台自动沉淀、跨文章合并出了哪些干货，确认系统在可靠工作，且不想要的随时能删。
2. **回看与速查（高频主场景）**：按关键词找回以前啃懂过的某条结论、原文摘录与原网页链接。
3. **异常止损与轻补充（低频兜底）**：某条知识过时或不想再被召回时，一键归档或永久删除；偶有个人新判断时，随手补一句「我的看法」。

即使客户从不点任何编辑或管理按钮，整套「阅读 → 自动沉淀 → 合并 → 提问前召回」闭环仍 100% 正常运行。

### 1.2 明确不做什么（边界约束）
- **不提供手动「新建知识」入口**：沉淀统一由后台 `AutoAbsorber` 守门，不退回手动记笔记模式。
- **不给用户布置「整理作业」**：不显示「待补理解」催促标签，不做文件夹树、手动标签、双向链接图谱。
- **不展示开发者调试日志**：`auto_absorb_logs` 仅供开发者排查与调优门控，不暴露给终端用户。
- **不混入用户画像**：`profile.md` 与 OKF 知识库保持严格分离，本页只呈现个人知识。
- **只读边界严格不可越**：
  - `AI 提炼（aiSummary）` **严格只读**，不可编辑；
  - `原文证据（sources）` **严格只读**，不可篡改；
  - 仅允许修改 `标题（title）` 与可选补充/编辑 `我的理解（userUnderstanding）`。

---

## 2. 信息架构与页面布局

### 2.1 导航入口
在桌面端左侧导航栏（[App.vue](../frontend/src/App.vue)）新增第 2 项路由 `/knowledge`：
- 导航顺序：`状态` → **`知识库`**（图标 `BookOpen`）→ `模型` → `设置`
- 严格沿用现有亮色设计体系与语义 CSS token（[style.css](../frontend/src/style.css)），不引入额外主题或裸色值。

### 2.2 页面结构：主从双栏（Master-Detail，默认阅读态）

```text
+-----------------------------------------------------------------------------+
| 知识库                                                     [在册 12] [已归档 2] |
| [🔍 搜索标题、提炼内容或我的看法...                       ]      [最近更新 ▾]  |
+-------------------------------+---------------------------------------------+
| 左栏：条目列表（固定 ~340px）     | 右栏：当前选中条目详情（默认纯阅读态）            |
|                               |                                             |
| ┌───────────────────────────┐ | pprof 采样陷阱与剖面选择方法论 [✎]   [归档] [删除] |
| │▎pprof 采样陷阱与剖面选择    │ | 2 处来源 · 召回 3 次 · 对比 1 次 · 2026-12-20  |
| │ 2 处来源 · 召回 3 · 3天前  │ |                                             |
| └───────────────────────────┘ | ── 核心提炼（只读）─────────────────────────── |
|  信任工程四学科：委派、安全...  | profile?seconds=10 窗口短，易漏周期性任务与 GC |
|  1 处来源 · 召回 1 · 1周前    | 高峰；heap 默认 512KiB 采样一次会低估小对象…   |
|                               |                                             |
|  Go 协程：运行时调度与可增长栈  | ── 我的看法 ────────────────────────────────── |
|  1 处来源 · 2周前             | + 补充我的看法                                |
|                               | （已填写时展示为正文卡片，点击可编辑；空时只露   |
|                               |   此轻按钮，不放空白大输入框）                  |
|                               |                                             |
|                               | ── 原文证据（共 2 处 · 只读）────────────────── |
|                               | ① Farmer 博客《Go 性能分析工具》 ↗            |
|                               |   「mutex 剖面测锁争用等待时间而非 CPU 时间…」  |
|                               | ② 《Go 线上锁争用排查实战》 ↗                 |
|                               |   （对话沉淀，无划词摘录）                     |
+-------------------------------+---------------------------------------------+
```

---

## 3. 功能与交互规格

### 3.1 列表、搜索与排序
- **状态切换**：右上角轻量分段控件切换「在册（N）」/「已归档（M）」，默认展示「在册」并自动选中第 1 条。
- **即时搜索**：本地前端即时过滤，匹配 `title`、`aiSummary`、`userUnderstanding`，带一键清空按钮。
- **排序**：仅保留 2 个贴合回看场景的排序项：
  - `最近更新`（默认，`updatedAt` 降序）
  - `最常召回`（`recallCount` 降序，同分按 `updatedAt` 降序）
- **单行列表卡密度（最多 2 行）**：
  - 第 1 行：条目标题（单行省略）
  - 第 2 行：`N 处来源` · （若 `recallCount > 0` 展示 `召回 M 次`）· 相对更新时间

### 3.2 详情页阅读与轻量编辑
- **标题**：默认纯文本展示；点击旁侧弱图标 `✎` 切为内联输入框，回车或点「保存」提交，`Esc` 取消。去空白后不可为空。
- **核心提炼（`aiSummary`）**：**严格只读卡片**，不提供任何编辑入口。
- **我的看法（`userUnderstanding`）**：
  - **未填写时**：仅展示一行柔和文字按钮 `+ 补充我的看法`（零空白表单压迫感）；点击后展开紧凑文本域与「保存 / 取消」（支持 `Ctrl+S` 保存）。
  - **已填写时**：展示为清晰正文区，右上角提供轻按钮「编辑」；允许清空（清空后回落到未填写态）。
- **未保存保护（Dirty Guard）**：仅当标题或「我的看法」处于展开编辑且内容有改动时，切换左侧条目或切换状态 Tab 才弹出轻量确认「当前编辑尚未保存，是否放弃？」。
- **原文证据（`sources`，只读）**：
  - 按时间倒序展示每条来源的标题、类型标签（`划词摘录` / `对话沉淀`）、摘录正文（`conversation` 类型显示柔和提示「整页对话沉淀，无划词摘录」）。
  - 若 `sourceUrl` 为 `http://` 或 `https://`，标题旁展示外链图标 `↗`，点击通过 Wails `BrowserOpenURL` 在系统默认浏览器打开；非 HTTP 协议不渲染外链跳转。

### 3.3 归档、恢复与永久删除
- **归档（`active → archived`）**：点击即生效（可逆，无弹窗阻断），条目移出在册列表，顶部给出 4 秒轻提示「已归档，不再参与阅读召回」并附「撤销」按钮（点击即调 `SetKnowledgeStatus(id, "active")` 复原）。
- **恢复（`archived → active`）**：在「已归档」视图详情页顶部显示柔和提示条「已归档，当前不参与阅读召回」与「恢复到在册」按钮。
- **永久删除（硬删除）**：必须弹出二次确认框，说明「删除后该条目及其关联来源将永久移除且无法恢复；若仅希望不再被召回，可改为『归档』」。确认后删除并自动选中下一条。

### 3.4 实时同步（后台沉淀即时可见）
- 后台 `AutoAbsorber` 创建或合并条目时，通过 Wails 事件 `knowledge:changed` 推送通知。
- 前端收到事件后静默刷新列表与计数；保留当前选中项，若用户正在编辑标题或看法则不覆盖输入中的草稿。

### 3.5 空状态
- **在册知识为空**：居中展示简明说明——「在浏览器阅读网页或 PDF 并与侧栏深入讨论后，系统会在单页静默后自动提炼高价值认知沉淀到这里」，零额外操作按钮。
- **已归档为空**：展示「暂无已归档的知识」。
- **搜索无结果**：展示「未找到匹配的知识条目」+「清空搜索」按钮。

---

## 4. 技术与接口设计（零数据库迁移）

### 4.1 存储层小幅增强（无需建表或改表结构）
- 在 [storage.KnowledgeItem](../internal/store/storage/knowledge.go) 新增只读聚合字段 `SourceCount int \`json:"sourceCount"\``。
- 在 SQLite `ListKnowledge` 查询中通过 `LEFT JOIN (SELECT item_id, COUNT(*) AS source_count FROM knowledge_sources GROUP BY item_id)` 一次带出每条知识的来源数（零 N+1 查询，不改表结构）。

### 4.2 桌面端 Wails 绑定方法（[app.go](../app.go)）
延续 `ModelsView` / `SettingsView` 的 Wails IPC 模式，直接委托进程内 `*knowledge.Service`，不绕道 HTTP 桥：

| Wails 绑定方法 | 入参 | 返回值 | 说明 |
|---|---|---|---|
| `ListKnowledge(status string)` | `"" \| "active" \| "archived"` | `[]storage.KnowledgeItem` | 复用 `ksvc.List`，含 `sourceCount` |
| `GetKnowledge(id string)` | `id` | `KnowledgeDetail` (`item` + `sources`) | 复用 `ksvc.Get` |
| `UpdateKnowledge(in KnowledgeUpdateInput)` | `id, title, userUnderstanding` | `storage.KnowledgeItem` | 服务端保持既有 `aiSummary` 不变，仅更新 `title` 与 `userUnderstanding` |
| `SetKnowledgeStatus(id, status string)` | `id`, `"active" \| "archived"` | `void` | 复用 `ksvc.SetStatus` |
| `DeleteKnowledge(id string)` | `id` | `void` | 复用 `ksvc.Delete` |
| `OpenExternalURL(rawURL string)` | `url` | `void` | 严格校验仅放行 `http/https`，调 `runtime.BrowserOpenURL` |

> **安全边界**：`UpdateKnowledge` 绑定入参根本不接收 `aiSummary`，服务端先 `Get` 取现有 `aiSummary` 原样回传 `ksvc.Update`，从接口层保证 `aiSummary` 严格只读。

### 4.3 多订阅变更事件
- 将 [knowledge.Service](../internal/knowledge/service.go) 的单回调 `SetOnChange` 升级为 `AddOnChange`（支持同时挂接扩展侧 HTTP SSE hub 与桌面端 Wails `runtime.EventsEmit(ctx, "knowledge:changed", evt)`），确保扩展侧与桌面端状态一致。

---

## 5. 验收清单

- [ ] 左侧导航新增「知识库」，路由 `/knowledge` 正常切换且高亮状态正确。
- [ ] 在册 / 已归档 Tab 计数实时准确；列表正确展示来源数、召回次数与更新时间。
- [ ] 搜索与排序（最近更新 / 最常召回）即时生效且不丢失选中态。
- [ ] 详情页默认纯阅读态；`aiSummary` 与 `sources` 无任何编辑入口，后端 `UpdateKnowledge` 同样不覆盖 `aiSummary`。
- [ ] `userUnderstanding` 为空时仅显示 `+ 补充我的看法`，无大段空输入框；编辑保存、清空恢复均正常且有脏状态离开保护。
- [ ] 归档支持一键撤销，删除有二次确认弹窗；归档/删除后 OKF 召回立刻不再命中该条目。
- [ ] 合法 `http/https` 来源链接可调用系统默认浏览器打开，非 HTTP 协议不渲染跳转。
- [ ] 后台 `AutoAbsorber` 沉淀新条目时，页面无需手动刷新即可自动出现。
- [ ] Go 单测（`ListKnowledge` 来源计数、多 `OnChange` 订阅、`UpdateKnowledge` 保护 `aiSummary`）与前端 Vitest 全部通过。
