# WPS 上下文契约 v2（P0.5）

- 基线：[`context-contract-proposal.md`](./context-contract-proposal.md)（P0，不覆盖）
- 后端入口：`internal/chat/invocation.go` → `PrepareInvocation`
- Prompt：`internal/chat/prompt.go` → `pageContentBlock`

## 1. 设计目标

在 **不重构后端** 的前提下，用 Adapter 内结构化 DTO，过桥时仍映射为 `InvocationInput`。

### 1.1 正交维度

| 维度 | 字段（Adapter 内） | 过桥后 |
|------|-------------------|--------|
| 来源入口 | `source=sps`，`entry=ribbon|taskpane|selection_watch` | 无独立字段；可进 `contentStatus` / 日志 |
| 文档格式 | `documentType=docx` | 暂无 `DocType=wps`（P0）；空≈web |
| 内容表示 | `plainText` / `pageMd` / `openXml`（分析用） | `context.pageMd`；OpenXML **不进** ask |
| 当前选区 | `selectedText`, `start`, `end` | `context.text`, `quoteTexts` |
| 文档正文 | `fullText`（物化） | `context.pageMd`（全文模式） |
| 文档身份 | `documentId`, `url` | `context.url`, `page.url` |
| 打开实例 | `instanceId`（MVP 引入） | 建议编码进 `url` 查询或 path |
| Scope 隔离 | `scopeKey` | `store.ScopeID(url)` |

## 2. `InvocationInput` 映射（不变）

```text
selectedText  → context.text (+ quoteTexts[0])
fullText      → toLooseMarkdown → context.pageMd
documentId    → wps://document/<stableId> → context.url + page.url（必须一致）
documentName  → page.title
page.documentId → ""（docx 不走 /api/page/prepare）
```

## 3. 代码路径：`text` / `pageMd` / `url` / `page.url`

```mermaid
flowchart LR
  subgraph adapter [WPS Adapter PoC]
    R[reader.buildContextPayload]
    C[absorb-client.toAskPayload]
  end
  subgraph http [HTTP Bridge]
    A["POST /api/ask"]
  end
  subgraph backend [PrepareInvocation]
    U[askCtx.URL from context.url]
    P[page.url if URL empty]
    S[scopeURL → ScopeID]
    M[pageMd → pageText cache]
    PC[pageContentBlock in prompt]
  end
  R --> C --> A --> U
  U --> S
  P --> S
  M --> PC
```

| 阶段 | 行为 |
|------|------|
| `scopeURL` | **优先** `context.url`；追问继承 session scope |
| `pageMd` 非空 | 写入 scope 页文本缓存；`pageContentBlock` 注入 `<page_content>` |
| `DocumentID` 空 | **不走** PDF 文档轮；`read_page` 仍按网页缓存逻辑 |
| `fetch_page` | `pageMd` 非空时 **跳过**（`prompt.go`） |

## 4. `pageMd` 是否触发「网页专属」逻辑？

**会部分触发**——这是 MVP 的 **刻意复用**：

| 机制 | WPS 带 `pageMd` 时 |
|------|---------------------|
| `<page_content>` 块 | **是**（与网页整页采集相同） |
| `fetch_page` 工具 | **否**（已有 pageMd） |
| `/api/page/prepare` + `documentId` | **否**（WPS 不传） |
| `DocType` / 来源标注 | **弱**（仍为 web 默认；标题靠 `page.title`） |

**建议 MVP1**：`DocType` 增 `wps` 或 `docx`，在 `pageContentBlock` / 系统提示中标注「WPS 文档正文」，避免模型当成 HTML 网页。

## 5. `contentStatus` 约定（WPS）

| 值 | 含义 |
|----|------|
| `selected_only` | 仅 `context.text` |
| `full` | 含 `pageMd`（用户点「理解全文」） |
| `partial` | 全文截断（`fullTextTruncated`） |
| `unavailable` | 读取失败 |

## 6. OpenXML 与 pageMd

- Task Pane / Ribbon：`readWordOpenXML` **仅探针**；过桥 **禁止** 直接塞 `pageMd`。
- 结构增强 MVP1：OpenXML → 转换器 → `pageMd`（或新字段，需后端评审）。

## 7. 与扩展差异

| 扩展 | WPS Adapter |
|------|-------------|
| `chrome.*` / Native Messaging 发现端口 | 用户填端口 / 未来配对 token |
| `page-context.js` / `grab.js` | `reader.js` + `PluginStorage` |
| 自动采集整页 | **仅按钮**物化 `pageMd` |

## 8. PoC 文件索引

- 读取：`integrations/wps-poc/js/document/reader.js`
- 过桥：`integrations/wps-poc/js/bridge/absorb-client.js`
- 后端：`internal/chat/invocation.go`、`internal/chat/prompt.go`