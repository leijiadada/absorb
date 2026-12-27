# 浏览器扩展端「多轮思考与步骤过程展示」设计方案

- **状态**：已定稿（1B · 2A · 3A）
- **目标模块**：后端 SSE 事件泵（[internal/chat/stream.go](../internal/chat/stream.go) / [handler.go](../internal/chat/handler.go)）+ 浏览器扩展侧栏（[extension/sidepanel/js/](../extension/sidepanel/js/)）
- **核心问题**：当前模型在多轮工具调用时会产生多次思考，但扩展端每条消息只建一个 `<details class="reasoning">`，所有轮次的思考被无分隔地拼在一起，中途调用的工具也完全不可见；且若模型在调工具前先输出了过渡文字，`reasoningDone` 会永久锁死导致后续轮次思考不再展开。

---

## 1. 主流厂商的标准做法对照

针对 Agent「思考 → 调工具 → 再思考 → 回答」的**交错推理（Interleaved Thinking & Tool Use）**，业界主流产品已高度收敛：

| 产品 | 展示形态 | 流式进行中 | 正文开始输出后 | 工具步骤展示 |
|---|---|---|---|---|
| **Claude (Claude.ai / Claude Code)** | **单折叠容器 + 内部竖向时间线** | 展开显示最新思考片段与当前工具动作 | 自动折叠为单行摘要（如「已思考 8s · 使用 2 项工具」） | 自然语言动作行 + 状态图标，不露原始函数名 |
| **ChatGPT (o3 / Search / Deep Research)** | **单行动态状态头 + 可展开步骤时间线** | 顶部标题随阶段切换（如「正在检索…」「正在推理…」） | 自动折叠为「Thought for Xs」 | 每步带简短动作标签与引用来源 |
| **Perplexity (Pro / Deep Research)** | **过程卡片 + 步骤列表** | 逐步亮起当前执行步骤 | 折叠为「已完成 N 步」 | 人类可读查询词与阅读页数 |
| **Gemini (Deep Think / Tools)** | **单折叠思考区 + 工具动作标签** | 流式展示当前思路 | 自动折叠 | 动作描述 + 状态 |
| **DeepSeek Web** | **单折叠块（「已深度思考」）** | 展开流式输出 | 自动折叠，显示总耗时 | 联网搜索单独一行置于思考上方 |

### 对 Absorb 浏览器侧栏的直接启示
Absorb 扩展运行在 **360px–420px 宽的浏览器侧边栏**，比桌面 Web 窄得多，因此有 4 条硬约束：
1. **单外层容器，严禁平铺多块大思考框**：否则 3 轮工具调用就会把整屏挤爆，用户看不到最终回答。
2. **用自然语言描述动作，绝不暴露内部工具名**：与 [system.md](../internal/chat/prompts/system.md) 的既有约定一致（「阅读章节」而非 `read_page`，「检索文档」而非 `search_document`）。
3. **流式有明确阶段感，结束后一键收干净**：流式期间让用户看清「现在卡在思考还是卡在读页面」，正文开始输出后立刻收成单行摘要（如 `思考与查阅 · 2 步 · 6.4s`），想复盘随时点开看完整交错时间线。
4. **不阻塞低复杂度单轮问答**：如果一次提问没调任何工具、只有 1 轮思考，退化回极简的「思考过程（耗时 Xs）」——不强行画多余的时间线节点。

---

## 2. 方案对比（供评估）

### 方案 A：单外层过程容器 + 内部交错时间线（推荐 · 业界标准）

流式进行中（展开态）：
```text
┌─ ▾ 思考与查阅中…（已耗时 4.2s）──────────────────────┐
│  ● 思考                                              │
│    用户问的是锁争用排查，我先看文章目录定位对应章节…    │
│                                                      │
│  ✓ 查看页面目录（0.3s）                               │
│                                                      │
│  ● 思考                                              │
│    目录第 4 节讲 mutex 与 block 区别，读取该节原文…   │
│                                                      │
│  ◌ 正在阅读章节「Mutex 与 Block 剖面」…               │
└──────────────────────────────────────────────────────┘
```

正文开始输出后（自动折叠态）：
```text
▸ 已思考并查阅 2 步（6.4s）          ← 点击可展开回看上面完整时间线

mutex 剖面和 block 剖面最核心的区别在归因方向……
```

单轮纯思考（无工具调用时自动降级，保持极简）：
```text
▸ 思考过程（2.1s）
```

- **优点**：最省侧栏垂直空间；清晰呈现「第 1 轮思考 → 工具动作 → 第 2 轮思考」的因果链；流式卡顿时用户立刻知道是在等工具还是等模型；完全贴合 Claude / ChatGPT / Perplexity 主流心智。
- **缺点**：需要后端多下发 2 个轻量 SSE 事件（`tool_start` / `tool_end`），前端维护 `steps[]` 列表。

### 方案 B：每轮独立平铺多个 `<details>` 折叠块（不推荐）

```text
▸ 第 1 轮思考
▸ 第 2 轮思考
▸ 第 3 轮思考
mutex 剖面和 block 剖面最核心的区别……
```

- **优点**：改动极小，几乎不需要工具信息。
- **缺点**：只看到「第 1 轮 / 第 2 轮 / 第 3 轮」却不知道两轮之间发生了什么（为什么突然又想了一遍？）；超过 3 轮时侧栏顶部堆满灰色折叠条，视觉杂乱。

> **建议采用方案 A**。下面按方案 A 给出完整前后端设计。

---

## 3. 技术方案设计（基于方案 A）

### 3.1 后端 SSE 协议增量（完全向后兼容）
现有事件保持不变（`reasoning`、`token`、`session`、`phase`、`ask_user`、`associations`、`done`、`error`），仅新增 **2 个轻量工具过程事件**，在 [internal/chat/stream.go](../internal/chat/stream.go) 的 `streamPump.handleChoice` 发出：

1. **工具开始调用**（命中非 partial assistant 事件且 `len(Message.ToolCalls) > 0`）：
```json
{
  "type": "tool_start",
  "id": "call_abc123",
  "action": "read_page",
  "label": "正在查看页面目录"
}
```
2. **工具返回结果**（命中 `Message.Role == RoleTool` 且非 `ask_user` pending）：
```json
{
  "type": "tool_end",
  "id": "call_abc123",
  "status": "ok",
  "label": "已查看页面目录",
  "durationMs": 320
}
```
> 若工具执行失败或返回错误，`status` 为 `"error"`，文案如「网页抓取失败，尝试直接回答」，不暴露底层 Go error 栈。

### 3.2 后端工具名 → 自然语言文案映射（服务端统一生成）
所有文案由 Go 后端解析工具参数生成（扩展端只负责展示 `label`，不硬编码业务规则，彻底杜绝泄露内部工具名）：

| 内部工具名 | 参数特征 | 进行中文案（`tool_start`） | 完成文案（`tool_end`） |
|---|---|---|---|
| `read_page` | 读目录（`action=toc` / 无节号） | `正在查看页面目录` | `已查看页面目录` |
| `read_page` | 读指定节（带节号/标题） | `正在阅读页面相关章节` | `已阅读页面相关章节` |
| `search_document` | 检索关键词（`query` 非空） | `正在检索文档「{query 截断≤16字}」` | `已检索文档「{query}」` |
| `search_document` | 按页读原文（`page` 非空） | `正在阅读文档第 {start}–{end} 页` | `已阅读文档第 {start}–{end} 页` |
| `fetch_page` | 抓取 URL | `正在读取网页正文` | `已读取网页正文` |
| `recall_history` | 回溯历史 | `正在回溯较早对话记录` | `已回溯较早对话记录` |
| `skill_load` | 加载解释技能 | **见 §4 决策 2**（默认静默不展示，或归为极轻提示） | 同左 |
| `ask_user` | 发起澄清提问 | **不发 `tool_start`**，沿用现有 `ask_user` 卡片机制 | 同左 |

> **并行工具调用支持**：同一轮模型可能一次发出多个 `ToolCalls`（如同时读 2 个章节），每个 call 有独立 `id`，后端逐个发 `tool_start` 并记录开始时间戳，对应 `RoleTool` 返回时按 `ToolID` 精确配对发 `tool_end` 并计算 `durationMs`。

### 3.3 前端状态机（彻底修复 `reasoningDone` 锁死问题）
在 [extension/sidepanel/js/conversation.js](../extension/sidepanel/js/conversation.js) 中，用结构化步骤数组 `msg.steps` 替代单一 `reasoningDone` 布尔值：

```ts
type ProcessStep =
  | { type: 'reasoning'; text: string; startedAt: number; durationMs?: number }
  | { type: 'tool'; id: string; label: string; status: 'running' | 'ok' | 'error'; durationMs?: number }
```

事件流转规则：
1. **收到 `reasoning` 增量**：
   - 若外层过程块尚未创建，或之前因正文/空块收起，重新确保其挂载在气泡上方并置为展开态（标题更新为「思考中…」）；
   - 若 `steps` 末尾已经是 `type === 'reasoning'`，直接追加文字到该段；
   - **若 `steps` 为空或末尾是 `type === 'tool'`**（说明刚跑完一轮工具进入新一轮推理），自动 push 一个新的 `{ type: 'reasoning', text: chunk }` 节点——天然实现按轮分段！
2. **收到 `tool_start`**：
   - 封口前一段 `reasoning` 的耗时；
   - 追加一条 `{ type: 'tool', id, label, status: 'running' }` 动作行（带微弱旋转图标），外层标题实时同步为当前动作文案（如 `正在检索文档「mutex」…`）。
3. **收到 `tool_end`**：
   - 按 `id` 找到对应动作行，更新 `status`（`ok` → 绿/灰勾，`error` → 柔和警告标）、`label` 与 `durationMs`。
4. **收到正式正文 `token`**：
   - 仅当外层容器仍处于展开状态时，自动将其折叠，summary 更新为汇总文案：
     - 有工具步骤：`已思考并查阅 {N} 步（{总耗时}s）`（如 `已思考并查阅 2 步（6.4s）`）
     - 无工具步骤（纯单轮思考）：`思考过程（{总耗时}s）`
     - 若 `steps` 为空（关思考且没调工具）：直接移除空容器。
   - **不再永久锁死**：如果模型在吐了少量文字后又进入下一轮工具调用，收到新 `tool_start` / `reasoning` 时容器自动恢复活跃，不会吞掉后续思考。
5. **流结束 / 主动停止 / 报错**：
   - 将所有未结束的 `running` 工具行标记为已中断，若总 `steps` 为空则移除容器；否则自动折叠定格，并随消息持久化。

### 3.4 持久化与向后兼容
- 新消息结构：
  - 保留 `msg.steps` 存储完整时间线（供刷新后 `buildMsgNode` 完整还原）；
  - 同时保留 `msg.reasoning`（由各段 reasoning 拼接而成，确保现有导出/复制/历史镜像零破坏）。
- 历史老消息重建（[extension/sidepanel/js/render.js](../extension/sidepanel/js/render.js#L602)）：
  - 若 `msg.steps?.length > 0` → 渲染时间线折叠块（默认折叠）；
  - 否则若旧字段 `msg.reasoning` 非空 → 沿用原单一折叠块渲染，老会话 100% 兼容。
- 扩展镜像同步（`PUT /api/ext/sessions/{id}/mirror`）：已按整段 JSON 原样落库，天然兼容新增 `steps` 字段，后端存储无需任何改动。

### 3.5 视觉与交互细节（贴合现有侧栏风格）
- 沿用 [sidepanel.css](../extension/sidepanel/sidepanel.css#L992-L1024) 现有的轻量灰底左边框视觉语言（不引入花哨彩色卡片抢正文风头）：
  - 外层过程容器复用 `.reasoning` 视觉基调，顶部 summary 带精致折叠小箭头与动态耗时；
  - 内部多步时用细竖线（`border-left`）串联各节点：思考节点用淡灰圆点 + 紧凑 12px 文本；工具动作行用单行紧凑布局（状态 icon + 文案 + 右对齐弱耗时 `0.3s`）；
  - 当单轮思考文本较长时，流式展开态给内部思考区设最大高度（如 `max-height: 220px; overflow-y: auto`）并自动滚底，避免思考过程把整个侧栏拉出几屏。

---

## 4. 已确认的设计决策

1. **流式期间默认形态（1B）**：流式期保持清爽的**单行动态状态头**（实时切换「思考中…」「正在查看页面目录…」并计时），用户可随时点击展开看完整实时思考与交错时间线；用户手动展开期间不强制收起，未展开则全程不占屏。
2. **内部 `skill_load` 处理（2A）**：静默隐藏 `skill_load` / `skill_*`，仅展示面向用户材料的真实动作（`read_page` / `search_document` / `fetch_page` / `recall_history`）；隐藏技能调用后的新一轮思考自动插入段落分隔，不粘连。
3. **耗时统计口径（3A）**：展示从发问到首个正文输出的总思考/查阅耗时（如 `6.4s`），并在时间线中标注每步工具耗时（如 `0.3s`）。
