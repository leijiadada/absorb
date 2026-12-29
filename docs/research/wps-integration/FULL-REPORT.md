# Absorb for WPS 技术预研完整报告（P0）

| 项 | 内容 |
|---|---|
| 项目类型 | 技术可行性预研（Technical Feasibility Study） |
| 预研对象 | WPS Office 桌面版文字组件（Writer） |
| 目标产品 | 将 Absorb 作为 WPS 加载项嵌入文档阅读环境 |
| 报告日期 | 2026-12-14 |
| 决策 | **CONDITIONAL GO**（核心链路已闭环，差生产 publish / 多版本） |
| PoC 工程 | `integrations/wps-poc/` |
| 分册索引 | 同目录下 `feasibility-report.md` 等 |

---

## 一、执行摘要

Absorb 现以浏览器扩展采集网页/PDF 上下文。本预研验证：能否在 WPS Writer 内可靠取得文档上下文，并接入既有 Absorb 理解链路（本机 HTTP 桥 `/api/ask`），同时保持主动发送、上下文隔离与部署可控。

**结论：CONDITIONAL GO。**

已在本机（Windows + WPS 个人版 `12.1.0.29690`）验证：

1. 官方加载项机制可用（`wpsjs debug` → Ribbon「Absorb PoC」+ 右侧 Task Pane）  
2. 选区 / 全文可读（Task Pane + COM 同源对象模型）  
3. 选区变化可监听（不自动调 LLM）  
4. WPS 形态上下文（`wps://` + `context.text` + `pageMd`）可直接调用 Absorb `/api/ask` 并获 SSE 回答  

未完成：生产向 `wpsjs publish`、第二 WPS 版本 / 内网矩阵、Task Pane 内一键 ask 的 UI 截图闭环（HTTP 契约已证）。

**不建议 NO GO**：未发现「无法读文档」或「无法接 Absorb」的硬否决项。  
**不给无条件 GO**：分发与多版本仍是产品落地前置条件。

---

## 二、背景与预研目标（回顾）

期望产品形态：WPS 工具栏入口 → 右侧 Absorb 侧栏 → 解释选区 / 理解全文 / 追问 → 后续关联历史知识。

P0 核心问题：

- 是否有稳定官方加载项机制？  
- 能否读当前文档、选区、全文？  
- 能否感知选区变化？  
- 能否嵌入 Web UI？  
- 如何与 Absorb 后端通信？  
- 是否需要独立 Adapter？  
- 部署 / 兼容 / 安全成本？  

原则：先证技术边界；不开发完整产品；证据优先于文档宣传。

---

## 三、官方机制调研结论

### 3.1 加载项本质

- 基于 **Chromium** 的 Web 加载项（HTML/CSS/JS）  
- 三种交互：Ribbon（CustomUI）、Task Pane、Web 对话框  
- API 挂在 `Application` / `wps`  
- ≥ `12.1.0.16910`：旧 oem.ini / jsplugins.xml 受限 → 推荐 **publish.xml**  
- 个人版 ≥16910：`wpsjs debug` 官方 changelog 明确支持（本机已验证）  

### 3.2 关键 API（文字）

| 能力 | API |
|---|---|
| 任务窗格 | `CreateTaskPane` / `GetTaskPane` |
| 跨页共享 | `PluginStorage`（简单类型；JSON 需 stringify） |
| 选区 | `Application.Selection` / `Selection.Text` / `Range.Start|End` |
| 全文 | `ActiveDocument.Range().Text` |
| 结构 | `Document.WordOpenXML` / `Range.WordOpenXML` |
| 事件 | `WindowSelectionChange`、`WindowActivate`、`DocumentOpen/AfterClose`、`ContentChange` 等 |

参考：

- https://open.wps.cn/documents/.../addin-overview  
- https://open.wps.cn/documents/.../wps-addin-development-instructions  
- https://open.wps.cn/documents/.../TaskPane/task-pane-overview  
- https://open.wps.cn/documents/.../ApiEvent/obj  

### 3.3 与 Microsoft Office.js 的差异（勿混用）

- WPS 为自有 JS API + `wpsjs` 工具链，不是 Office.js 清单模型  
- 跨页通信官方主推 **PluginStorage**，不能预设 `postMessage`  
- 部署以 publish.xml / 二次打包为主，不是商店同一套流程  

---

## 四、Absorb 现有工程复用分析

### 4.1 前端

| 载体 | 结论 |
|---|---|
| `extension/sidepanel/` | **真正的问答 UI**；大量 `chrome.tabs` / `storage` / `scripting` / Native Messaging |
| `frontend/`（Vue） | 仅状态 / 模型 / 设置，**不是**问答页 |
| Task Pane 直接加载 sidepanel | **不可行** |
| P0 策略 | 轻量独立 Task Pane（已实现于 `integrations/wps-poc`） |
| MVP 策略 | 抽离无 chrome 依赖的 UI/net 核后再收敛 |

### 4.2 后端

- `POST /api/ask` 请求体为 `InvocationInput`（`internal/chat/invocation.go`）  
- **无 Bearer / Cookie**；CORS `*`；本机单用户  
- 外部调用方只需传 `question` + `context.text` + `context.pageMd` + 稳定 `url`  
- **不存在**请求字段 `source_type` / `full_text` / `selected_text`  
- `DocType` 仅 `web`/`pdf`；WPS 暂走 pageMd 网页通道  
- `/api/page/prepare` 本地 **仅 .pdf** → docx **不要**走 `documentId` 轮次  

### 4.3 是否需要 WPS Adapter

**需要。** WPS 只做上下文采集入口，映射到既有 `/api/ask`，不另建 AI 系统。

---

## 五、推荐架构

```text
WPS Writer
  Ribbon Host (reader / events)
       │ CreateTaskPane
       ▼
  Task Pane（轻量 UI）
       │ PluginStorage（加载项内）
       │ HTTP 127.0.0.1:<port>
       ▼
Absorb Desktop / CLI
  POST /api/ask (SSE)
  knowledge / session scope
```

| 组件 | 职责 |
|---|---|
| WPS Adapter | Ribbon、Task Pane、读文档、事件、主动发送 |
| Context Bridge | PluginStorage + 版本号轮询 |
| Absorb Backend | 既有 ask / 知识 / scope；P0 可不改 |

通信：

- 加载项内：`PluginStorage`  
- 到 Absorb：与扩展相同的本机桥（`bridge.port` / `cli.port`）  
- PoC 端口暂选手输；MVP 可用 FileSystem 读数据目录  

文档隔离：`wps://document/<stableId>` → `store.ScopeID(url)`。

---

## 六、上下文契约

### 6.1 Absorb 既有形状

```go
ContextInput{ Text, QuoteTexts, Paragraph, PageContext, URL, PageMd, ContentStatus, PageImages }
PageInput{ URL, Title, DocumentID }
InvocationInput{ Question, Images, Context, Page, SessionID }
```

Scope 优先级：`context.url` → `page.url` → 近期 URL → `general`。

### 6.2 WPS → Absorb 映射（PoC 已实现）

| WPS | Absorb |
|---|---|
| 选区 | `context.text` + `quoteTexts` |
| 全文 | `context.pageMd`（用户主动「理解全文」才填） |
| 文档身份 | `context.url` = `page.url` = `wps://document/<id>` |
| 文档名 | `page.title` |
| Start/End | 仅 Adapter 侧 |
| OpenXML | 不直接进 ask |

临时解读不默认 `prepare`；知识保存再走 knowledge。

---

## 七、PoC 与实测证据

### 7.1 工程

```text
integrations/wps-poc/
  ribbon.xml / manifest.xml / main.js
  js/document/{reader,events}.js
  js/bridge/{context,absorb-client}.js
  ui/taskpane.html
  test-documents/01-mixed-probe.docx
```

启动：`cd integrations/wps-poc && npm install && npm run debug`

### 7.2 环境

| 项 | 值 |
|---|---|
| OS | Windows 10.0.26300 |
| WPS | 12.1.0.29690 个人版 x86 |
| 工具链 | wpsjs 2.2.3 · Node 24 · Vite 5.3 |
| Absorb 联调 | `absorb-cli --cli`，`cli.port=55478` |

### 7.3 验收 A1–A12

| 编号 | 验收项 | 状态 |
|---|---|---|
| A1 | 加载项安装 | **通过** |
| A2 | Ribbon | **通过** |
| A3 | Task Pane 开/关 | **通过** |
| A4 | 前端页 | 轻量页 **通过**；完整 sidepanel **否**（预期） |
| A5 | 选区读取 | **通过** |
| A6 | 全文读取 | **通过** |
| A7 | 选区事件 | **通过**（监听开启；不自动 LLM） |
| A8 | 页面通信 | Task Pane 内直调 **通过** |
| A9 | 后端 ask | **通过**（HTTP 契约） |
| A10 | 多文档隔离 | 契约有；**未多窗口压测** |
| A11 | 生产 publish | **未做** |
| A12 | 主动发送原则 | 代码符合；**待产品签收** |

### 7.4 COM 探针（`01-mixed-probe.docx`）

| 指标 | 值 |
|---|---|
| fullTextLen | 172 |
| fullTextMs | 385 |
| xmlLen | 51749 |
| xmlMs | 36 |
| ratioXmlOverText | ≈300.9 |
| Heading / Table in XML | true / true |
| 表格 Text | 含 `\u0007` 单元格标记 |

### 7.5 Ask 联调样例

- URL：`wps://document/poc-mixed-probe`  
- 选区：`段落 A：上下文感知需要稳定的选区读取。`  
- sessionId：`6552fcae-d1f2-4dc2-9a6b-4da2d2345374`  
- 模型回答摘要：划选内容是助手理解提问所指的上下文依据。  

证据文件：`ask-poc-result.md`、`ask-poc-sse.txt`、`com-probe-result.json`、`screenshots/`。

---

## 八、API 能力矩阵（摘要）

| 能力 | 状态 |
|---|---|
| Chromium 加载项 / Ribbon / debug 挂载 | 通过 |
| CreateTaskPane 轻量页 | 通过（人工） |
| Selection / Range.Text / Paragraphs | 通过（COM + Task Pane） |
| WordOpenXML | 通过（COM）；体积大 |
| WindowSelectionChange | 通过（UI 监听中） |
| PluginStorage | 官方依据 + PoC 实现；大字符串上限未压测 |
| 生产 wpsjs publish | 未测 |
| Mac | 不假设支持 |

---

## 九、兼容性

| 环境 | 状态 |
|---|---|
| Win + WPS 12.1.0.29690 个人版 | **本预研锚定，核心通过** |
| Win + 其他/企业版 | 未测 |
| Linux WPS | 官方称适配，未测 |
| Mac WPS | 不假设 |

注意：勿将个人版 debug 成功外推为企业内网 / 全平台。

---

## 十、风险登记（R1–R12）

| ID | 风险 | 状态 | 应对 |
|---|---|---|---|
| R1 | 版本 API 差异 | 信息不足 | 目标版本矩阵 |
| R2 | Task Pane 调 WPS API | **已通过** | — |
| R3 | 跨页通信 | 方案落地；大文本待压 | PluginStorage → DataBuffer 备选 |
| R4 | Text 丢结构 | 部分验证 | P0 Text；P1 OpenXML 转换 |
| R5 | 表/图/文本框 | 部分验证 | 声明限制；清洗 `\u0007` |
| R6 | 大文档性能 | 信息不足 | 截断 100K；进度提示 |
| R7 | 事件过频 | 设计已约束 | 禁止自动 LLM |
| R8 | 多文档串线 | 契约有未压测 | `wps://` + WindowActivate |
| R9 | 前端不兼容 | **确认：不能原样嵌 sidepanel** | 轻量页 → UI 核抽离 |
| R10 | 内网部署 | 未测 | publish / 离线包分项验证 |
| R11 | 认证/CORS | 低；HTTP ask 已通 | 端口发现产品化 |
| R12 | 误上传 | 设计约束 | 仅主动按钮发送 |

当前最大剩余风险：**R1/R10（发行版与部署）**、**R4–R6（正文质量）**、**R9（UI 统一成本）**。

---

## 十一、安全与隐私原则

1. 默认不自动发送全文  
2. 选区解读 / 全文解读均需用户点击  
3. 选区事件只更新本地状态，不调 LLM  
4. 临时解读不默认持久化原始 docx  
5. 密钥留在 Absorb 桌面端，不进 WPS 加载项  

---

## 十二、MVP 边界与路线图

### 做

Ribbon + Task Pane；解释选区；理解全文；多轮 session；scope 隔离；目标版 publish 安装；监听仅提示。

### 不做

Excel/PPT；写回改写；完美 OpenXML→MD；OCR/公式；插件市场；重构 RAG/Agent。

### PR 建议

1. PR-WPS-0 预研文档 + PoC（本交付）  
2. PR-WPS-1 加载项产品化骨架  
3. PR-WPS-2 AbsorbClient + 端口发现  
4. PR-WPS-3 publish / 内网托管  
5. PR-WPS-4 DocType=wps + prompt  
6. PR-WPS-5 UI 核抽离  
7. PR-WPS-6 知识关联入口  

---

## 十三、十二问最终答复

1. **是否适合作正式入口？** 适合（CONDITIONAL），需锁定发行版与 publish。  
2. **直接复用现有 Web UI？** 不能直接复用 sidepanel；轻量页先行。  
3. **选区/全文能力？** 普通正文与选区可用；表格 Text 带控制符；结构需 OpenXML 另管线。  
4. **OpenXML？** 值得作 P1 原料，P0 不直喂模型（约 300× 体积）。  
5. **事件体验？** 可支撑；必须禁止自动 LLM。  
6. **通信？** PluginStorage + 本机 HTTP 桥。  
7. **要 Adapter？** 要。  
8. **改后端？** P0 可不改；MVP 建议 DocType/prompt 微调。  
9. **安装升级？** 机制可行；生产 publish / 内网未证。  
10. **最大风险？** 部署与版本矩阵；UI 统一成本；大文档质量。  
11. **MVP 含什么？** 见第十二节。  
12. **是否投入正式开发？** **值得**，在完成 publish 与目标版本验证后进入 MVP。  

---

## 十四、最终决策

# CONDITIONAL GO

**含义：** 核心技术链路（读上下文 → 传 Absorb → 获解读）已用本机证据证明可行；进入正式 MVP 前须完成：

1. 目标客户 WPS 发行版上的生产 `publish` 安装/卸载  
2. 产品接受「轻量侧栏先行」  
3. （建议）Task Pane 内填端口完成一次 UI 级 ask 截图归档  
4. （建议）至少再测一个企业/目标版本  

若目标环境无法使用加载项、禁止本机桥，或仅 Mac → 转为 **NO GO**。

---

## 附录：交付物清单

```text
docs/research/wps-integration/
├── FULL-REPORT.md                 ← 本完整报告
├── README.md
├── feasibility-report.md
├── architecture.md
├── api-capability-matrix.md
├── compatibility-matrix.md
├── risk-register.md
├── poc-test-report.md
├── context-contract-proposal.md
├── implementation-roadmap.md
├── ask-poc-result.md / ask-poc-sse.txt / ask-poc-payload.json
├── com-probe-result.json
└── screenshots/

integrations/wps-poc/              ← 可运行 PoC
```
