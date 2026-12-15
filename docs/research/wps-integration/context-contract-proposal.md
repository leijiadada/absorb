# 上下文契约建议

## Absorb 现有模型（代码事实）

`POST /api/ask` 体为 `InvocationInput`（`internal/chat/invocation.go`）：

```go
type ContextInput struct {
    Text          string   `json:"text"`
    QuoteTexts    []string `json:"quoteTexts"`
    Paragraph     string   `json:"paragraph"`
    PageContext   string   `json:"pageContext"`
    URL           string   `json:"url"`
    PageMd        string   `json:"pageMd"`        // 上限约 100K 字符
    ContentStatus string   `json:"contentStatus"` // full/partial/selected_only/unavailable
    PageImages    []PageImageInput `json:"pageImages"`
}

type PageInput struct {
    URL        string `json:"url"`
    Title      string `json:"title"`
    DocumentID string `json:"documentId"` // /api/page/prepare 产物；可空
}
```

`DocType` 目前仅 `web` / `pdf`（`internal/kind/doctype.go`）。空串按网页口径。

Scope 身份：`store.ScopeID(NormalizeScopeID(url))`；无 URL 时落 `kind.ScopeGeneral`。

**Scope URL 推导优先级**（`PrepareInvocation`，`internal/chat/invocation.go`）：`context.url`（划词）→ `page.url` → 会话近期 URL → `kind.ScopeGeneral`。WPS 必须在 `context.url` 与 `page.url` 使用**同一稳定** `wps://document/<id>`，避免多文档混 scope。

**请求体不存在** `source_type`、`full_text`、`selected_text` 字段。对应关系：`selected_text` → `context.text`；`full_text` → `context.pageMd`。

## WPS → Absorb 映射（PoC 已实现）

| WPS 字段 | Absorb 字段 | 说明 |
|---|---|---|
| 选区文本 | `context.text` + `quoteTexts[0]` | 解释选区 |
| 全文 `Range.Text` → 宽松 markdown | `context.pageMd` | 复用整页通道；**显式用户操作后才填** |
| 文档稳定 ID | `context.url` = `wps://document/<id>` | 驱动 Scope 隔离 |
| 文档名 | `page.title` | 展示 |
| Start/End | 仅 Adapter 侧保留 | 后端暂无对应字段；定位增强属 P1 |
| OpenXML | 不直接进 ask | 先作结构分析原料，经转换后再进 pageMd |

## 是否拆分 SelectionContext / DocumentContext

建议 **Adapter 内拆分、过桥时合并**：

- 本地状态始终维护 `selection` 快照（可被事件更新）。  
- `fullText` / `pageMd` 仅在用户点「理解全文」时物化。  
- 发送到 `/api/ask` 时仍合并为现有 `ContextInput`，避免后端分叉。

## 临时解读 vs 持久 Document

- 临时选区/全文解读：**不要**默认调用 `/api/page/prepare` 落库。  
- 用户明确「吸收/保存知识」时再走 knowledge 链路。  
- `PageInput.documentId` 可空；与现有网页「仅 pageMd」路径一致。  
- **现状限制**：`POST /api/page/prepare` 本地路径仅 **`.pdf`**（`internal/document/localfile.go`）。**Word/docx 不能**假定为 PDF 走 `documentId` 轮次；MVP0 应持续用 `pageMd` 通道。docx 索引需新提取器或 WPS 侧转换后再评估 prepare。

## 鉴权与桥

- `POST /api/ask`：`Access-Control-Allow-Origin: *`，请求体 JSON，**无 Authorization**（单用户桌面，`UserID = absorb-user`）。  
- LLM 密钥在桌面配置，不在 WPS 侧栏持有。  
- 审计文档提及未来 bridge token → **尚未实现**；WPS 与扩展当前同为「知端口即可调」。

## 知识检索（M3，无需 WPS 专用 API）

生成前 `knowledge.Service.SearchRelevant`：有 `context.text` 时按 **selection** 类查询，否则按问题；`pageMd` 可参与 PageContext 抽取。回答后 SSE `associations` 与召回同源。WPS 只要传对 `text`/`pageMd`/`url` 即可进入既有链路。

## 前端复用边界（相对扩展侧栏）

| 可抽复用 | 需替换 / 丢弃 |
|---|---|
| `render.js`、流式/SSE 解析模式、`/api/knowledge*` 协议 | `chrome.runtime.sendMessage(get-bridge-port)` |
| 对话状态机思路（对齐 `conversation.js`） | `page-context.js` / `grab.js` / `quote-collector` |
| `sidepanel.css` + vendor（marked 等） | `chrome.storage`、`chrome.tabs`、`chrome.scripting` |
| — | `background/`、Native Messaging |

桌面 Vue（`frontend/src/views/*`）**不是**问答 UI，不进 WPS Task Pane 复用路径。

## 是否需要 `source_type=wps`

- **P0/MVP0**：不必改后端；`wps://` URL + pageMd 足够跑通。  
- **MVP1**：建议扩展 `DocType` 增加 `wps`（或 `docx`），便于 prompt 来源标注与工具引导（禁用无意义的 `fetch_page` 等）。  
- 不建议另起 `/api/ask-wps`。

## Hash 与串线防护

- Adapter 计算 `contentHash`（PoC：FNV 文本哈希）用于检测文档变化。  
- 切换文档必须更换 `url`/`documentId`，并清空上一文档的 pageMd 缓存。  
- Start/End **不具备**跨编辑的稳定定位语义；长期定位需书签或内容指纹（P1）。

## 预研稿中的 DocumentContext

方案稿中的结构可作为 Adapter DTO；过桥到 Absorb 时映射到 `InvocationInput`，而不是让后端新增平行模型。
