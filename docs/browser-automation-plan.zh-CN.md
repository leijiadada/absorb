# Absorb Agent 网页操作能力（填表 / 发推广文章）技术方案

> 状态：**评审稿 v0.4**。HITL 底座（批量提问 / kind / 连环 / 续答状态注入）已实现并通过测试。v0.4 方向调整：**agent 不再代按发布按钮**——confirm_publish / browser_submit 裁撤，发布/提交由用户在网页上核对渲染结果后亲手点击，工具集只剩 inspect / fill（§10）。
>
> 真实诉求：用户希望直接让 agent 帮忙**填写网页表单、撰写并发表推广文章**，而不是只做网页阅读/抓取。
> 参考对象：本机已安装的 Trae 浏览器扩展 `C:\Users\58483\.trae-cn\plugins\extension`（只读研究，不复制代码）。

---

## 0. 结论先行

1. **技术路线选 CDP（`chrome.debugger`）**，不选现有注入脚本链路，也不选 Playwright/chromedp。原因：填表/发文必须触发真实输入事件（`Input.insertText` / `Input.dispatchMouseEvent`），React/Vue 受控组件和富文本编辑器才不会状态错乱；CDP 直接复用用户已登录的浏览器标签页。
2. **首批命令通道走“侧栏轮询 HTTP 桥 → 扩展后台执行 CDP → 回写结果”**，不改 Native Messaging 协议。NM 宿主目前是阻塞 stdin 循环、只有 `ping/get-port` 两个消息类型（`internal/nativehost/nativehost.go:101-120`），为一次填表去改造成双向 RPC 收益不划算；侧栏本身已经会通过 HTTP 桥轮询/请求（`extension/sidepanel/js/net.js:8-42`）。
3. **权限只需新增 `debugger`**；若做 Trae 那种多步脚本编排再加 `offscreen`。不动 `host_permissions`，不需要 `cookies` / `webNavigation`。
4. **HITL 底座已就绪；v0.4 起无发布工具**：
   - `POST /api/ask/answer` 已补工具运行态注入（`internal/chat/answer.go`，与 `resume.go` 同口径），续跑不会丢浏览器会话状态。
   - pending 契约已统一为 `questions[] + kind`（`tool/askuser`、`internal/chat/pending.go`）：一次最多 4 题一次性作答，续答轮可再提问形成连环，前端上限 `MAX_PENDING_CHAIN=4`。
   - **发布/提交按钮由用户在网页上亲手点击**（2026-11-29 拍板，§10）：`confirm_publish` / `browser_submit` 已裁撤（`tool/confirm` 删除、工具集只剩 inspect/fill），确认票 TTL/幂等键/skip 机制随之移除；扩展端对 click 命令命中配方 submit/saveDraft 选择器直接拒绝（`REFUSED_SUBMIT_SELECTOR`）。`kind=confirm` 常量保留但暂无消费方。
5. 发布前必须**钉住目标 tabId + 快照版本号**，并要求用户确认；禁止代填密码/验证码，禁止批量群发与绕过平台风控。

---

## 1. 诉求、目标与非目标

### 1.1 目标

- 用户用自然语言让 agent：打开 Reddit 发帖页 → 读取表单结构 → 填入 `subreddit`、标题、正文、可选 flair → 预览 → **经用户确认后**提交发布（首版仅文字帖，不做图片上传，见 §10）。
- 首批支持“有明确表单结构的站点”，用**站点配方（site recipe）**把选择器和步骤固化，模型只负责生成内容。
- 操作用户当前浏览器、沿用用户登录态；操作过程可视、可中断、可审计。

### 1.2 非目标（首版）

- 不做验证码/短信/2FA 自动破解（需要时由用户手动完成）。
- 不做批量注册、批量群发、平台风控绕过、模拟真人行为对抗检测。
- 不做“用户关闭侧栏后 agent 仍能后台发文”。
- 不做完全通用的“任意网站任意操作”——首版走白名单站点 + 配方。

---

## 2. 源码核查记录（方案依据）

### 2.1 Absorb 现有 agent 工具链

- 工具集中注册在 `internal/chat/agent.go:122-128`：`read_page`、`search_document`、`fetch_page`、`recall_history`、`ask_user`，全部用 `trpc-agent-go` 的 `function.NewFunctionTool` 构造。
- 工具运行态通过 context 注入：`internal/chat/invocation.go:265-267` 调 `injectToolState`，实现在 `:334-341`（`readpage.WithPageSectionState`、`searchdoc.WithDocumentQueryState`、`recall.WithRecallState`）；中断恢复轮在 `internal/chat/resume.go:118-130` 复用同一函数。
- `fetch_page` 是服务端 HTTP 抓取（`tool/fetch_page/fetch_service.go`），**不带用户登录态**，不能代替浏览器操作。
- 框架不做运行时 JSON Schema 校验，参数约束全部在工具函数内手写（见 `tool/recall_history/recall.go:98-103`、`tool/search_document/search_document.go:199-209`）。
- 目前**没有任何工具级权限策略**（`tool.PermissionPolicy` 未接入），取消靠 `/api/cancel` + `RunRegistry`（`internal/chat/handler.go:47-80,473-508`），run 上限 5 分钟（`:44-45`）。

### 2.2 扩展与桌面端通道

- 扩展权限（`extension/manifest.json:9-10`）：`activeTab`、`scripting`、`tabs`、`nativeMessaging` 等，`host_permissions` 含 `<all_urls>` 与 localhost；**无 `debugger`、无 content_scripts**。
- 真正的业务数据走 localhost HTTP 桥：端口由 OS 动态分配后写入数据根 `bridge.port`（`main.go:251-284`），扩展通过 `get-port` NM 消息问端口（`extension/sidepanel/js/net.js:8-25` → `extension/background/native-connection.js:83-110` → `internal/nativehost/nativehost.go:115-116`）。
- 桥路由在 `internal/bridge/bridge.go:47-66`，业务端点通过 `Deps.Extra` 挂载（`main.go:266-276`）。新增 `/api/browser/*` 端点不需要改 bridge 核心。
- NM 宿主是浏览器拉起的**独立无 GUI 进程**（`main.go:70-81`、`nativehost.go:39-47`），主循环阻塞读 stdin（`:101-120`），已有 `msgWriter` 互斥写出（`:159-170`）和 `watchBridgePort` 后台 goroutine 写 `probe`（`:172-192`）——技术上可以扩展成 RPC，但侵入面大。
- 侧栏页面 `net.js` 已有 `desktopBase()`、`fetchWithRetry()`、`callAgent()` 的 HTTP/SSE 封装（`:38-42,51-78,124-200`），新增轮询端点成本很低；侧栏与后台 SW 通过 `chrome.runtime.sendMessage` 通信（`extension/background/background.js:18-22` 已有先例）。

### 2.3 HITL（提问/确认）链路与坑

- `ask_user` 是 LongRunning 工具（`tool/askuser/askuser.go:74-131`），返回 `{status:"pending", ticket_id, kind, questions:[{id,question,options}]}`；`internal/chat/pending.go` 抽出 `detectPendingAsk`（`:21-26`）、`emitAskCard`（`:29-44`，SSE `type:"ask_user"` 带 `kind/questions`）、`findPendingByTicket`（`:50-73`，倒序回读 + 后续 `answered/skipped` 去重）；`handler.go:262-275` 与 `answer.go:159-171` 共用这套函数。
- `ParsePending` 按形状校验 `status==pending && ticket_id!="" && len(questions)>0`（`askuser.go:171-180`），**不校验工具名和 kind** → `confirm_publish` 返回同形状即可复用卡片与续答链路，前端无需新增事件类型。
- **坑 1（已修复）**：`AnswerHandler` 现已在 `r.Run` 前 `LoadPageText` + `injectToolState`（`answer.go:114-121`），与 `resume.go:120-130` 同口径；此前“确认续跑丢工具状态”的风险已消除。
- **坑 2（已随 v0.4 失效）**：`ask_user` 描述仍限定两种场景（`askuser.go`）；v0.4 方向调整后**不存在发布确认工具**——发布由用户在网页亲手点击，`confirm_publish` 已删除。
- **剩余待补**：① ~~`KindConfirm` 待加~~ 已存在（`askuser.go`，v0.4 后暂无消费方）；② ~~skip/TTL~~ 已随 confirm_publish 裁撤（`BuildSkippedUpdate` 保留备用）；③ 连环上限只在前端（`MAX_PENDING_CHAIN=4`），后端不记账；④ ~~老扩展兼容~~ **不需要**：扩展与桌面端同仓同发版且无存量用户（§10 / ask-user 方案 §0），扩展侧 `net.js` 已按 `kind/questions` 新契约解析（§6 已标完成），不存在"老侧栏只认 question/options"的窗口。

### 2.4 参考扩展（Trae）的实现路线（只读核查）

| 维度 | 证据 | 结论 |
|---|---|---|
| 权限 | `C:\Users\58483\.trae-cn\plugins\extension\manifest.json:8` | `debugger` + `nativeMessaging` + `tabs` + `tabGroups` + `offscreen`；**无 host_permissions、无 content_scripts** |
| Agent 入口 | `extension\manifest.json:30-35` + `background\agent-tools.js:1219-1256` | `externally_connectable` 允许 `*.bytedance.net` 与 `localhost` 网页直接调扩展，`onMessageExternal` 按 `message.tool` 分发到 `AGENT_TOOL_HANDLERS`（`:1174-1217`） |
| 真实输入 | `background\agent-tools.js:314-330,455-527` | `Accessibility.getFullAXTree` 生成 `e1/e2...` uid → `backendNodeId`；点击用 `Input.dispatchMouseEvent`，填表用 `DOM.focus` + `Ctrl+A` + `Input.insertText`；`fill_form` 批量填 |
| 底层通道 | `background\native-bridge.js:8,107-145,151-208,216-281` | NM JSON-RPC 2.0 → `chrome.debugger.sendCommand`；每 tab 串行队列（`:256-260`）、60s CDP 超时、30s 空闲 detach |
| 多步脚本 | `background\agent-tools.js:1064-1106` + `offscreen\offscreen.js` + `sandbox\sandbox.js:26-65` | 模型写 JS，在沙箱 iframe 里通过 `browser.fill/click/...` 代理连续调用工具 |
| 读页面 | `background\native-bridge.js:414-463` + `extractors\*.js` | `Runtime.evaluate` 执行按站点定制的提取脚本（掘金/小红书/知乎等），**只读，不负责发布** |
| tab 隔离 | `background\agent-tools.js:232-302` | 有 `selectedPageId` 就钉住，否则取活动 tab；`click/fill` 用快照里的 `mapping.tabId`，`type_text/press_key/evaluate_script` 用活动 tab——混用会串台 |

**对 Absorb 的启示**：CDP + uid 快照 + 真实输入事件这条主线可直接借鉴；但它的“活动 tab 兜底”和“无确认直接提交”不能照搬。

---

## 3. 技术选型

| 方案 | 优点 | 致命问题 | 结论 |
|---|---|---|---|
| 现有 `scripting` 注入 DOM | 零新权限 | `.value=` 不触发 React/Vue 的 input 事件；富文本/contenteditable 不可靠；无全页截图 | 只继续用于“读页面”，不用于填表 |
| **`chrome.debugger` / CDP** | 真实输入事件、可控 uid、全页截图、复用登录态 | 需 `debugger` 权限、浏览器显示调试条、商店审核更严 | **采用** |
| Playwright / chromedp 独立浏览器 | 能力最全 | 新浏览器无用户登录态，依赖重，产品语义变了 | 不采用 |

---

## 4. 总体架构

```text
用户在侧栏提问“帮我在 Reddit 发这篇帖子”
        │
        ▼
[侧栏 sidepanel] ──POST /api/ask──► [桌面端 Go 桥]
                                        │  chat.Runner
                                        │  ├─ browser_inspect_form 工具
                                        │  └─ browser_fill_form 工具（发布由用户在网页亲手点击）
                                        ▼
                              [浏览器命令管理器（`internal/browser.Manager`）]
                              按 sessionId 排队，一次一条，带 id/超时
                                        ▲ 轮询 GET /api/browser/command
                                        │ 回写 POST /api/browser/result
[侧栏 poller] ◄───────────────────────────┘
        │ chrome.runtime.sendMessage({type:'absorb_browser_action', ...})
        ▼
[扩展 background] ── browser-cdp.js（attach / 串行队列 / 超时）
                  ── form-tools.js（snapshot / click / fill / wait）
                  ── sites/<host>.js（字段选择器与步骤配方）
        │ chrome.debugger.sendCommand(CDP)
        ▼
[用户当前标签页]（已登录，真实输入事件）
```

### 4.1 为什么命令通道先走侧栏轮询，而不是 NM RPC

- 侧栏本来就开着（用户正在这里和 agent 对话），轮询不需要常驻后台。
- `net.js` 已有端口发现 + 重试封装（`net.js:8-78`），新增两个端点即可。
- NM 宿主主循环阻塞（`nativehost.go:101-120`），要支持 GUI→扩展必须新增 goroutine 轮询桥 + 响应关联；而且 NM 现在只有 4 字节长度前缀 JSON（`:219-244`）、无 requestId，改造后还要处理孤儿宿主自杀（`:72-95`）与端口漂移（`:172-192`）。收益不足以放进首版。
- **升级路径**：若以后要支持“关掉侧栏仍可后台操作”，再把同一套命令 envelope 接到 NM JSON-RPC 上，工具层不用变。

### 4.2 命令协议

```jsonc
// Go 入队 → 扩展轮询取走
{
  "id": "cmd_uuid",
  "sessionId": "...",
  "requestId": "...",       // 用于取消联动
  "action": "snapshot",     // snapshot|click|fill|fillForm|wait|readResult|submit（upload 首版不做，见 §10）
  "params": { "tabId": 42, "pageToken": "...", "snapshotId": "s1", "uid": "e7", ... },
  "expiresAt": 1730000000000
}

// 扩展回写
{ "id": "cmd_uuid", "ok": true,  "data": { "...": "..." } }
{ "id": "cmd_uuid", "ok": false, "error": { "code": "STALE_SNAPSHOT", "message": "..." } }
```

- `GET /api/browser/command?sessionId=&since=` 长轮询最多 20s，一次返回一条；`POST /api/browser/result` 回写。
- 浏览器命令管理器（`internal/browser.Manager`） 按 `sessionId` 串行，工具调用 `select { case <-ctx.Done(): case res := <-ch: }`，取消/超时立即解阻塞。
- 过期命令扩展直接丢弃并回 `EXPIRED`，不执行。

---

## 5. 详细设计

### 5.1 权限与 manifest

`extension/manifest.json:9` 增加：

```json
"permissions": [..., "nativeMessaging", "debugger"]
```

若首版就做多步脚本编排，再加 `"offscreen"`（本方案首版**不加**，多步编排放阶段 3）。

配套：
- `docs/store/permission-justification.md` 新增 `debugger` 中英双语 justification（当前无该条目）。
- `docs/store/privacy-policy.html:65-77` 与 `:138-143` 的权限表同步。
- `manifest.json:4` 版本号升级。

### 5.2 扩展侧新增模块

| 新文件 | 职责 | 借鉴来源 |
|---|---|---|
| `extension/background/browser-cdp.js` | `ensureAttach(tabId)`、每 tab Promise 串行队列、`cdpSend(method, params)` 60s 超时、30s 空闲 detach | Trae `native-bridge.js:216-281,256-260` |
| `extension/background/form-tools.js` | `snapshot` / `click` / `fill` / `fillForm` / `waitForText` / `readResult` / `pressKey`（upload 首版不做，见 §10）；uid→`backendNodeId` 映射表，按 `snapshotId` 失效 | Trae `agent-tools.js:314-330,455-527,589-602` |
| `extension/background/command-router.js` | 接收侧栏 `absorb_browser_action`，校验 `pageToken`，调 form-tools，回结果 | 新增 |
| `extension/sites/<host>.js` | 站点配方：字段选择器、提交按钮、成功判据、步骤编排 | Trae `extractors/*.js` 的思路，但用于写入 |

**tab 钉住与快照校验（关键）**

- 侧栏 `getActivePage()`（`conversation.js:65-103`）在 `page` 对象里补 `tabId`（`:87` 的普通页分支，以及 PDF 分支），`net.js:169-175` 会把整个 `page` 原样发给后端。
- Go 侧 `PageInput`（`internal/chat/invocation.go:51-55`）新增 `TabID int json:"tabId"`，`PrepareInvocation` 把它写入浏览器会话状态。
- 第一次动作时后台以该 `tabId` 生成 `pageToken` 并记住 `tab.url`；后续每条命令都带 `pageToken` + `snapshotId`。
- 每次 action 前校验：tab 仍存在、`tab.url` 与 token 绑定 URL 一致、`snapshotId` 是最新；否则返回 `STALE_PAGE` / `STALE_SNAPSHOT`，要求重新 `snapshot`。这样“你切到别的 tab”不会串台，“你刷新了目标页”会安全失败。
- 提交前由扩展执行 `chrome.tabs.update(tabId,{active:true})` + `chrome.windows.update(...,{focused:true})`（借鉴 Trae `bringToFront`，`agent-tools.js:296-302`），确保富文本编辑器有焦点。

### 5.3 站点配方格式（首版唯一配方 = Reddit 文字帖，见 §10；selector 为示意，阶段 2 按实际 DOM 核对后固化）

```js
// extension/sites/reddit.js
self.siteRecipes = self.siteRecipes || {};
self.siteRecipes['reddit.com'] = {
  match: /^https?:\/\/(www\.)?reddit\.com\//,
  // 发帖入口（r/<sub>/submit 或 shreddit 表单），以实际页面结构核对后固化
  fields: [
    { key: 'subreddit', label: '目标版块', selector: '…', kind: 'input' },
    { key: 'title',     label: '标题',     selector: '…', kind: 'input' },
    { key: 'content',   label: '正文',     selector: '[contenteditable="true"], textarea', kind: 'richtext' },
    { key: 'flair',     label: 'Flair',    selector: '…', kind: 'tags', optional: true }
  ],
  submit: { selector: '…', text: 'Post' },   // 提交按钮只经 browser_submit 暴露（§9 落地约定 3）
  success: { urlIncludes: '/comments/' }
};
```

- `inspect_form` 用 `Runtime.evaluate` 读取配方字段的存在性、当前值、可编辑状态，返回给模型；**不回传整页 HTML**，省 token。
- 模型只产出 `{subreddit, title, content, flair?}`，由 `browser_fill_form` 按 key 逐项执行，不直接给 CSS selector（避免模型瞎猜选择器）。
- 富文本用 `DOM.focus` + `Input.insertText`；flair 用 click → type → Enter（图片上传首版不做，见 §10）。

### 5.4 Go 工具层

新增 `tool/browser/`（2 个 CallableTool，均 `WithConcurrencySafe(false)`）：

| 工具名 | 入参 | 动作 | 超时 |
|---|---|---|---|
| `browser_inspect_form` | `site?` | 取配方 + 字段现状；用户点击发布后可用它只读复核结果（如 URL 变 /comments/） | 20s |
| `browser_fill_form` | `fields: [{key,value}]`, `snapshotId` | 批量填入，返回新 snapshot；只填不提交 | 30s |

~~`confirm_publish` / `browser_submit` 已裁撤（v0.4，见 §10）~~。

- 工具从 ctx 取 `browser.WithBrowserState(ctx)`（由 `injectToolState` 注入，内容为 `sessionId` + `tabId` + CommandManager 引用），不再从“活动 tab”推断目标。
- 返回结构沿用项目风格：`{success, message, content}`，失败用 `Success:false` 而不是返回业务 error；加 `otel.Tracer("absorb/browser")` span 与 `log.Infof`。
- 单工具 `context.WithTimeout`；run 级 `/api/cancel` 经 ctx 取消联动命令队列。

**发布交接（v0.4 方向调整）**

1. 工具集只剩 inspect / fill；fill 完成即结束本轮，模型明确告知用户"内容已填入页面，请在网页上核对并自行点击发布/提交"（`agent.go` 系统提示词硬约束）。
2. 用户在**真实渲染页面**上核对（消除"字段摘要 ≠ 渲染结果"的鸿沟）后亲手点击发布——授权即执行即结束，不存在授权后异步执行的窗口。
3. **结构化禁触护栏**：站点配方声明 submit/saveDraft 选择器，扩展端 form-tools 对 click 命令命中这些选择器直接拒绝（`REFUSED_SUBMIT_SELECTOR`）——删掉 browser_submit 后通用 click 是唯一可能碰到发布按钮的通道，必须用护栏堵死，不能只靠提示词。
4. 发布结果复核：用户点击后发来新消息，agent 用 inspect 只读检查成功判据（`success.urlIncludes`，如 /comments/）。
5. 原确认票机制（TTL/幂等键/skip/`MarkAnswered`）随 `browser_submit` 裁撤一并移除。

### 5.5 状态注入与跨轮一致性

- 扩展 浏览器命令管理器（`internal/browser.Manager`） 是进程内单例，按 `sessionId` 存：`tabId`、`pageToken`、`snapshotId`、`latestSnapshot`、`pendingConfirmation`。
- `injectToolState`（`invocation.go:334-341`）末尾追加 `browser.WithBrowserState(runCtx, sessionId)`；`resume.go:130` 与**已注入的** `answer.go:114-121` 自动复用。
- 页面全文/URL 仍用现有 `SavePageText` / `RecentPageURL`（`invocation.go:198-215`、`answer.go:94-121`），浏览器状态不落 SQLite（重启需重新 inspect，安全默认）。
- **目标 tabId 会话记忆**：首轮（tabID>0，扩展经 page 上报）由 `injectToolState` 记入 `Manager`（`RememberTabID`）；续答/恢复轮传 0，回读首轮记忆。重启后记忆为空 → TabID=0 → 扩展 `NO_TAB` 拦截，安全默认（重新提问即重新上报）。tab 过期/关闭仍由扩展端 `TAB_CLOSED`/`STALE_PAGE` 门兜底。

### 5.6 能力发现与前端开关

- `GET /api/capabilities`（`internal/chat/handler.go`，注册于 `main.go:265`）增加 `browserAutomation: bool`。
- 扩展侧栏加载时 `POST /api/ext/browser/capabilities`（新端点）上报 `{debuggerAvailable:true, tools:[...], recipes:['reddit.com']}`，桥端按 PID/会话缓存；未上报时工具直接返回“扩展未就绪”，不让模型空转。
- 前端能力卡片/文案按 `browserAutomation` 显示，避免能力未上报时误调用浏览器工具。

### 5.7 安全与合规

- **站点白名单**：只有 `sites/` 中注册且用户配置开启的站点允许 `fill_form`/`submit`；其他站点只给 `snapshot/read`，不给写权限。
- **发布由用户亲手执行**：agent 只读表单与填表（inspect/fill），填完交接给用户在网页上核对并点击发布；扩展端对 click 命令命中配方 submit/saveDraft 选择器直接拒绝（`REFUSED_SUBMIT_SELECTOR`），结构上杜绝代按发布。
- **不碰凭据**：密码框、验证码、2FA、支付信息一律拒绝填入；识别到 `type=password`/字段名含 `code|otp|captcha` 直接返回 `REFUSED_SENSITIVE_FIELD`。
- **审计**：每次动作写结构化日志（sessionId、tabId、host、action、结果码），复用 `internal/log` + `internal/obs` 的 OTel span；不记录正文全文与令牌。
- **频率**：同一 `tabId` 任一时刻只允许一条命令；同一会话 1 分钟内最多 N 次 `submit`（配置项，默认 3）。
- **平台合规**：定位为“辅助用户本人填写”，不做批量群发、不做风控对抗；用户需自行遵守目标平台规则。

### 5.8 配置项

`internal/conf/config.go` 新增 `BrowserConfig`（默认值在 `config.go:264-268` 附近）：

- `enabled bool`（默认 false，显式开启才注册工具）
- `allowedHosts []string`
- `actionTimeoutMs int`（默认 30000）
- `maxSubmitsPerMinute int`（默认 3）

经 `cfgH.Get()` 闭包实时读取（与 `fetch_page` 的代理/超时同款，`main.go:245-247`、`agent.go:84-90`）。

---

## 6. 文件级改动清单

### 必改（阶段 1）

| 文件 | 变化 |
|---|---|
| `extension/manifest.json` | 加 `debugger` 权限、升版本 |
| `extension/background/browser-cdp.js`（新） | attach / 串行队列 / cdpSend / detach |
| `extension/background/form-tools.js`（新） | snapshot / click / fill / fillForm / wait / readResult（upload 首版不做，见 §10） |
| `extension/background/command-router.js`（新） | 接收侧栏消息、校验 pageToken、路由动作 |
| `extension/background/background.js` | import 新模块 + `onMessage` 分发 `absorb_browser_action` |
| `extension/sidepanel/js/net.js` | **已完成**：解析 `kind/questions`、4xx JSON 错误读取、续答轮返回 `{pending,askUser}`；待加 `/api/browser/command` 轮询与 `/api/browser/result` 回写 |
| `extension/sidepanel/js/conversation.js` | **已完成**：多题卡片、`MAX_PENDING_CHAIN=4` 连环循环、`kind=confirm` 标题；待在 `getActivePage()` 的 page 对象补 `tabId` |
| `tool/askuser/askuser.go` | **已完成**：`questions[] + kind` 契约、批量答案更新 JSON（无需再改，仅需补 `KindConfirm`） |
| `internal/chat/pending.go` | **已完成**：pending 检测 / 卡片帧 / 会话回读去重公共函数（无需再改） |
| `tool/browser/browser.go`（新） | **已完成**：inspect / fill 两个工具 + ctx state（发布类工具已裁撤） |
| `internal/browser/manager.go`（新） | 会话命令队列、pending 确认、超时/取消、幂等键、回放护栏 |
| `internal/browser/http.go`（新） | `/api/browser/command`、`/api/browser/result`、`/api/ext/browser/capabilities` 端点 |
| ~~`tool/confirm/confirm.go`~~ | **已裁撤（v0.4）**：发布确认由用户在网页亲手点击，无此工具 |
| `internal/chat/agent.go` | 注册浏览器工具（受 `BrowserConfig.enabled` 控制） |
| `internal/chat/invocation.go` | `PageInput.TabID`；`injectToolState` 注入 browser state |
| `internal/chat/answer.go` | **已完成**：续答轮 `injectToolState` + pending 回读去重 + 连环卡片帧（保留，不再列为必改） |
| `internal/chat/handler.go` | **已完成**：首轮 pending 改用 `pending.go` 公共函数；**阶段 1 必改**：`evt.Error`/`finishReason` 分支补 `managed.Cancel` + `manager.ExpireByRequest`。为免 import 环，`internal/chat` 只定义轻量 `CommandExpirer` 接口，由 `tool/browser` manager 实现注入（manager 未启用时 no-op） |
| `internal/chat/prompt.go` | 工具引导与“先确认后提交”硬约束 |
| `internal/bridge/bridge.go` / `main.go` | 通过 `Deps.Extra` 挂 `/api/browser/command`、`/api/browser/result`、`/api/ext/browser/capabilities` |
| `internal/conf/config.go` | `BrowserConfig` 与默认值 |
| `docs/store/permission-justification.md`、`docs/store/privacy-policy.html` | `debugger` 权限说明（中英） |

### 阶段 2 / 3

| 文件 | 变化 |
|---|---|
| `extension/sites/reddit.js`（阶段 2）、更多站点配方（阶段 3） | 站点配方按实际页面结构补；首版只实现 reddit.js（见 §10） |
| `extension/manifest.json` | 阶段 3 再加 `offscreen` |
| `extension/sandbox/*`、`extension/offscreen/*`（新） | 阶段 3 多步脚本编排 |
| 各 `*_test.go`、`e2e/extension/specs/*` | 单测与真机 e2e |

---

## 7. 分阶段实施与验收

**阶段 0（已完成）**：站点=Reddit 文字帖、每次提交都确认、不上传图片、按用户指示+背景写正文、首版侧栏保持打开（见 §10）。

**阶段 1（最小闭环，测试站点用本地表单页）**
- CDP attach + snapshot + click + fill 跑通；
- 侧栏轮询命令通道跑通；配方机制先落 `sites/test-local.js`（**仅本地测试夹具，不计入产品配方**），顺带验证配方加载与校验；
- 真机验证 React 受控输入、`contenteditable` 富文本、JS dialog（首版不做文件上传）。
- 验收：agent 能把一段中文填入测试表单并读出字段值，切 tab 不串台，刷新目标页报 `STALE_SNAPSHOT`。

**阶段 2（真实站点 + 确认闭环）**
- 站点配方聚焦 Reddit 文字帖；流程为 `inspect → fill → 交接用户点击发布`（v0.4 无发布工具，见 §10）；`answer.go` 状态注入已具备。
- 真机验证：填完 → 卡片确认 → 提交 → 读成功态；取消不提交；确认后 tab 被关闭能安全报错。
- 验收：至少在一个真实站点完成“草稿填写 + 确认 + 发布/保存草稿”，并能在历史会话看到审计日志。

**阶段 3（多步脚本编排与扩展）**
- `offscreen` + 沙箱 `browser.*` 代理；更多站点配方；后台命令通道升级到 NM（可选）。

---

## 8. 风险与对策

| 风险 | 对策 |
|---|---|
| `debugger` 权限导致商店审核/用户观感变差 | 权限说明写清“仅在你主动要求代填时 attach，30s 空闲自动 detach”；白名单站点 |
| 浏览器顶部“正在调试”提示打扰 | attach 按需、空闲 detach；提交前置前 |
| 用户切 tab / 刷新 / 关闭目标页 | `pageToken` + `snapshotId` 双重校验，安全失败不误操作 |
| 用户与 agent 同时操作同一 tab | 一批操作内置前并提示“请勿操作当前页面”；命令串行 |
| 富文本不稳定 | 站点配方固化步骤；失败返回字段级结果，不整批回滚 |
| 确认续答丢状态 | **已修复**：`answer.go:114-121` 注入工具状态（不再是待办） |
| 确认 ticket 长期有效 | **已随 confirm_publish 裁撤**：不存在确认票，发布由用户亲手点击；澄清票无授权语义不设 TTL |
| 侧栏关闭导致命令无人领取 | 命令带 `expiresAt`，工具超时返回明确错误；不静默重试 |
| 平台规则/风控 | 只做用户本人操作辅助，禁止批量与对抗；确认环节强制 |

---

## 9. 边缘场景与失败路径覆盖（源码核查 + 方案补丁）

> 结论：现有代码具备散落的基础设施（NM 断开上报、状态机、/api/cancel、悬挂恢复），但**没有一条是为"浏览器写操作"设计的**。最危险的是悬挂工具恢复会原参数重放写命令，必须加回放护栏。
> **v0.4 裁撤说明**：`browser_submit` / `confirm_publish` 已移除，本节 submit 类场景（幂等键、确认卡 TTL、原验收 7/11）随之失效；fill 类 mutate 的回放跳过与 Cancel+Expire 仍有效。发布动作由用户亲手点击，不存在重复发帖的重放风险。

| 场景 | 现有源码覆盖 | 缺口 | 方案补丁 |
|---|---|---|---|
| **目标 tab 被关闭 / 刷新 / 导航** | `getActivePage()` 在无 tab/url 时返回 null（`conversation.js:65-68`）；`tabs.onUpdated` 仅用于文档卡与 chips（`doccard.js:551`、`webchips.js:140`），**无 `tabs.onRemoved`**。参考扩展的 uid 绑定 `tabId`，但无关闭监听（`agent-tools.js:60-63,1057-1062`） | `backendNodeId` 过期后 `click/fill` 会失败或点错；命令仍在队列里等待 | 每次动作前 `chrome.tabs.get(tabId)` + 比对 `tab.url` + `document.readyState`，失败回 `TAB_CLOSED` / `STALE_PAGE`；新增 `tabs.onRemoved`、`tabs.onUpdated(url/status)`、`debugger.onDetach` 监听，立即作废旧 token 与全部 uid，并让在途命令失败；超时统一回 `NAV_TIMEOUT`，不自动重开页面，提示用户重新 inspect |
| **浏览器关闭 / 扩展禁用 / SW 重启** | NM 断连链路完整：扩展 `port.onDisconnect`（`native-connection.js:46,56-70`）→ 宿主 EOF 退出并上报 `/ext/disconnect`（`nativehost.go:68-70`）→ 桥按 PID 计数（`bridge.go:138-143,171-183`）→ `State()` 借 `BrowserRunning()`（`extension.go:34-75`）区分 `disconnected` / `browser-closed`；30s ping、5s 重连、2min 宿主自杀、端口漂移 probe 都在 | 这套状态只喂桌面 UI（`app.go:123-139`），工具层不查；在途命令不会因管道断开而失败；确认卡片可无限挂起 | `/api/browser/*` Enqueue 前检查 `extension.State(...) != "connected"` 直接回 `EXT_UNAVAILABLE`；侧栏 poller 监听 `getHostStatus()` 变化，断开即停轮询并清本地 in-flight；扩展侧 `onDisconnect`/`onSuspend` 把所有挂起 action 标 `BROWSER_CLOSED`；能力心跳 >30s 未续约即过期；文案明确“不会自动重新提交，请重新打开后重试” |
| **Absorb 桌面端退出 / 崩溃 / 重启** | `App.shutdown()` 调 `bridge.Stop()`（`app.go:101-104`），2s 优雅停机（`bridge.go:206-211`）；端口写 `bridge.port`（`main.go:281-283`），宿主读该文件发现端口（`nativehost.go:134-147`），漂移时发 `probe`（`:97-99,172-192`） | **退出时不删 `bridge.port`**（全仓只有 `cmd/cli-probe` 会删）；`watchBridgePort` 只在端口“变化”时发 probe，不处理文件消失；命令队列在进程内存，退出即丢，工具只能等超时；pending 确认也不落盘 | 在 `main.go:281-283` 旁加退出清理：正常 shutdown 删除 `bridge.port`；启动时先清旧队列并要求扩展重新上报 capabilities；`shutdown` 里把全部 pending 命令标 `DESKTOP_EXIT` 并释放等待中的工具（无法再回写 HTTP，靠工具侧 ctx 解除）；确认记录不跨重启，用户必须重新确认；宿主侧对 `port=0` 静默降级已有，避免频繁重试 |
| **LLM 异常 / 用户取消 / run 超时** | 取消链路完整：`/api/cancel` + `RunRegistry` + `managed.Cancel`（`handler.go:473-508`），DetachedCancel 使 SSE 断连不误杀（`invocation.go:106-110`），run 上限 5 分钟（`handler.go:44-45`）。但模型错误分支只 `emitModelErr` 后 `break`（`handler.go:242-258`），**没有 Cancel、没有命令过期**；`finishReason` 异常仅置 `sentError`（`:285-294`） | 用户看到错误后，已排队的 CDP 动作仍可能继续执行；`confirm_publish` 的 pending 无 TTL；最危险的是悬挂恢复：`resumeIfDangling`（`resume.go:61-102`）在下一轮用原参数重放工具，`resumePhase`（`:104-146`）带 `WithResume(true)`，会把被打断的 `browser_submit` **再执行一次** | ① `resumePhase` 注入 `browser.WithReplayGuard(ctx,true)`：写操作在回放轮直接返回“已跳过，请重新发起”，只读快照可回放；② `browser_submit` 用 `(sessionId, tabId, targetUrl, contentHash)` 作幂等键，命中已有结果则回放结果不重发；③ `evt.Error` 与 `finishReason` 异常分支补 `managed.Cancel(requestID)` + `manager.ExpireByRequest(requestID)`（**已拍板纳入阶段 1 必改**，manager 未启用时为 no-op）；④ ~~确认 pending TTL~~ 已随 confirm_publish 裁撤；⑤ 侧栏收到 `error` / `done` 帧立即清 in-flight poller |
| **用户操作其他 tab**（前节已述） | 参考扩展 uid 映射带 `tabId`，但部分工具取活动 tab（`agent-tools.js:529-695`） | 串台或点错页 | 本方案钉 `tabId`，每次动作校验 `pageToken`，不取活动 tab；提交前置前 |
| **侧栏被用户关闭 / 网络抖动**（v1 已知限制） | `fetchWithRetry` 仅重试连接类错误（`net.js:51-78`），SSE broken 有标记（`:249`） | 侧栏关闭后无人领取命令；重试可能重复非幂等动作 | 命令带 `expiresAt`，`pagehide` 时停 poller；结果端点按 `commandId` 幂等；读操作可重试，写操作超时后一律要求用户重新发起，不自动重放 |

### 与既有 HITL 语义的冲突说明

`handler.go:226-231` 明确**不在 ask_user pending 时 Cancel**，因为立即取消会产生悬挂 tool_calls，导致后续轮次模型端 400。这个约束对 `confirm_publish` 同样成立，所以：

- 挂起时不能靠 Cancel 收尾，必须让 run 自然跑完、发 `done{pending:true}`（`:347-353`）。
- 因此清理工作放在 浏览器命令管理器（`internal/browser.Manager`） 的 TTL/`pagehide`/能力心跳上，而不是 Cancel。
- **v0.4 后失效**：`confirm_publish` 已裁撤，不存在确认票——skip/TTL 机制整体移除（`BuildSkippedUpdate` 保留备用）；澄清票（clarify）无授权语义，永久可答无妨。
- 只有**模型异常**和**用户显式停止**才走 Cancel + Expire 组合，且不清除已落库的 pending 提问事件（避免破坏会话历史）。

### 回放策略细化（按动作语义，不按工具名一刀切）

上表「LLM 异常 / 用户取消」行只给了“读/写”粗线。评审补充：**回放判定不能按工具名，必须按动作的副作用类型**，否则 `click` 既可能是展开折叠、也可能是点“发布”，一并跳过会误伤，一律允许又太危险。

| 类别 | 判定依据 | 回放轮行为 | 代表动作 | 理由 |
|---|---|---|---|---|
| 只读 / 无副作用 | CDP 仅读 DOM/AX/文本，不写页面状态 | **允许回放** | `take_snapshot`、`inspect_form`、`read_result`、`read_page` | 恢复轮本就需要重拍快照重建失效 uid 映射；重读无副作用 |
| UI 导航类且配方标记安全 | 站点配方显式声明 `replaySafe:true`（展开折叠、滚动、聚焦、切换 tab 内视图） | **允许回放**，但必须先重拍快照再解 uid | 安全版 `click` / `press_key` | 不改变数据，且重拍后 uid 才可信 |
| 有副作用但未命中幂等键 | 任何会改变页面/服务端状态的动作，且没有可核对的幂等结果 | **直接跳过**，返回“已跳过，请重新发起” | `fill`、`type`、通用 `click`、未来若添加的 `upload`/`navigate` | 中断前可能已成功也可能只执行一半，无法区分，宁可不重放 |

（v0.4：原“命中幂等键回放 browser_submit 结果”与“HITL 确认卡”两行已随工具裁撤删除。）

落地约定：

1. `resumePhase`（`resume.go:104-146`）在 `r.Run` 前注入 `browser.WithReplayGuard(ctx, true)`；工具层读该标记决定走哪一行策略。
2. 命令 envelope 增补 `replay: boolean` 与 `risk: "read"|"ui-safe"|"mutate"|"submit"` 两个字段。**扩展后台做第二道护栏**：即使 Go 层护栏失效，`replay=true && risk ∈ {mutate,submit}` 的命令一律拒绝执行（`REPLAY_REFUSED`）。
3. 站点配方必须为每个写动作声明 `risk`；发布/保存草稿按钮的选择器只用于**禁触护栏**——扩展端对 click 命令命中配方 submit/saveDraft 选择器回 `REFUSED_SUBMIT_SELECTOR`，禁止任何 agent 命令触碰；确需安全展开的 click 才标 `replaySafe:true`。
4. ~~幂等键 contentHash~~ **已随 browser_submit 裁撤**（发布由用户亲手点击，无重复发帖风险）；恢复轮对 fill 类写动作一律跳过（不重放），无需幂等表。
5. `navigate` 当前首版不注册；若后续加入，默认 `risk=mutate`，不进安全白名单。

### 新增验收用例（阶段 1/2 必测）

1. 填表途中关闭目标 tab → 工具返回 `TAB_CLOSED`，无残留命令，侧栏提示重新打开页面。
2. 提交前刷新目标页 → `STALE_PAGE`，确认卡片失效，需重新 inspect + 重新确认。
3. 浏览器完全退出 → ExtState 变 `browser-closed`，在途命令失败，不发任何写操作。
4. 强杀 Absorb 桌面端 → `bridge.port` 被清理/重启后重新握手，旧 pending 全部失效，不自动提交。
5. 模拟 LLM 在 fill 后报错 → SSE error 后立即 Cancel + Expire，页面停止被操作。
6. 制造悬挂 `browser_fill_form` 工具事件，下一轮用户输入触发恢复 → 回放护栏命中，跳过不重放。
7. 用户在网页亲手点击发布 → URL 变 /comments/，下一轮 agent 用 inspect 只读确认发布结果。
8. 悬挂的 `take_snapshot` 在恢复轮回放 → 允许执行，且返回新的快照与 uid。
9. 站点配方中 `replaySafe:true` 的展开 click 在恢复轮回放 → 允许；把同一 click 改成发布按钮后必须被配方校验拒绝注册。
10. 绕过 Go 层护栏、直接向扩展投递 `replay:true, risk:"mutate"` 命令 → 扩展返回 `REPLAY_REFUSED`。
11. click 命令命中配方 submit/saveDraft 选择器 → 扩展返回 `REFUSED_SUBMIT_SELECTOR`，页面无变化。

## 10. 已确认决策记录

> 用户已于 2026-11-29 拍板，以下为执行口径；首版在分支 `feat/browser-form-automation`（基于 `feat/document-lib`）上实施。

| 维度 | 决策 | 对方案的影响 |
|---|---|---|
| 首批站点 | **Reddit**，且首版只做文字帖（text post） | 站点配方只实现 `extension/sites/reddit.js`；字段为 subreddit、标题、正文、可选 flair；不实现其它平台配方 |
| 图片上传 | 首版**不做**。此前提及图片上传是泛平台考虑（国内平台常有封面字段）；Reddit 文字帖没有封面字段，图片帖是另一种 post 类型 | 砍掉阶段 1 的 `upload` 动作；若以后要做 Reddit 图片帖，另立配方并由用户手动选图，不由 agent 扫磁盘 |
| 提交确认 | **每次提交都确认**，不做“按站点/会话记住授权” | `confirm_publish` 每次发布都调用，pending TTL 5 分钟；`/api/ask/answer` 校验 ticket 后才放行 `browser_submit` |
| 内容来源 | 正文由 agent 撰写，但必须**严格按用户指示和提供的背景**来写，不自由发挥主题 | 提示词在 `internal/chat/prompt.go` 明确“先确认背景与写作要求，再生成正文”；用户提供的背景作为本次输入材料，不引入无关知识 |
| 侧栏生命周期 | 首版**要求侧栏保持打开**；下一版可能需要关掉侧栏后仍能继续操作 | 首版命令通道走侧栏轮询（第 4.1 节）；v2 把同一套命令 envelope 迁到 NM RPC 双向协议，工具层与站点配方不改，只换通道 |
| 分支 | 基于当前 `feat/document-lib` 新建 `feat/browser-form-automation` | 工作区原有未提交改动原样带到新分支；未 stash、未重置；文档当前未提交 |
| 扩展版本兼容 | 扩展与桌面端**同仓同发版、无存量用户**，不做 `question/options` 旧形状兼容 | `net.js` 已按 `kind/questions` 新契约解析；老形状兼容需求不存在（§2.3 / §6 已标完成） |
| HITL 底座补项（2026-11-29 二次拍板） | ① TTL：**仅 confirm** 设 5 分钟，落在 `AnswerHandler` 回读校验（事件时间戳），clarify 不设；② 停止：**不接线 skipped**，只靠 TTL（`BuildSkippedUpdate` 保留备用）；③ handler 错误分支 Cancel+Expire **纳入阶段 1 必改**（manager 未启用时 no-op）；④ contentHash 由 **Go 层 enqueue 时算**（sha256(targetUrl+字段值)），扩展只回放 | **v0.4 更新**：confirm_publish 裁撤后 ①②④ 失效（已实现的部分随之移除），仅 ③ 保留对 fill 类命令 |
| 发布动作归属（2026-11-29 三次拍板，v0.4） | **agent 不代按发布按钮**：`confirm_publish` / `browser_submit` 裁撤（`tool/confirm` 删除、工具集只剩 inspect/fill），用户在网页上核对渲染结果后亲手点击发布；扩展端 click 命令命中配方 submit/saveDraft 选择器拒绝执行（`REFUSED_SUBMIT_SELECTOR`）；发布结果由 agent 用 inspect 只读复核（URL /comments/）。TTL/幂等键/确认票机制随之裁撤 | §0/§2.3/§4/§5.4/§5.7/§7/§9 已同步；ask-user 批量协议不受影响（kind=confirm 保留无消费方） |

---

## 11. 站点规则库（RPA 化）演进规划

> **本章只做规划，不改变首版范围**。首版仍按 §5.3 的 Reddit 文字帖字段配方实现；规则库是后续“扩站点、提准确性”的演进方向。

### 11.1 为什么要做

不同站点的发帖流程差异很大：Reddit 文字帖是单页表单；知乎可能是“写文章 → 编辑器 → 发布设置 → 确认发布”；公众号还可能包含“图文编辑 → 封面 → 保存草稿 → 发布确认”。如果让模型每次现读 DOM、现猜选择器和步骤，准确性与可回归性都无法保证。

引入**站点规则库**后，职责变成：

- **Agent**：理解用户意图、按背景生成内容、选择规则、解释异常；
- **规则**：固化“怎么操作”（字段、步骤、顺序、等待、成功判据、安全边界）；
- **引擎**：把规则编译成 CDP 命令，按 §9 的回放/幂等/失败策略执行。

这相当于“受控 RPA”：规则是确定性脚本，模型不直接决定 DOM 操作细节。

### 11.2 分层架构

```text
用户意图 + 背景材料
        ▼
LLM：选规则 / 生成字段内容 / 解释失败
        ▼
规则注册表：host + URL pattern → 规则（按优先级匹配）
        ▼
规则引擎：校验 schema → 展开 steps → 编译 CDP 命令
          （snapshot / uid 绑定 / wait / retry / checkpoint）
        ▼
§5.2 扩展后台 CDP 执行器 + §5.4 Go 工具层
        ▼
用户当前标签页（已登录）
```

`tool/browser` 的四个工具基本保持不变，只是语义升级：

- `browser_inspect_form`：从“返回页面字段现状”升级为“返回匹配规则的字段摘要”；
- `browser_fill_form`：按规则字段 key 批量填充；
- `confirm_publish`：按规则 `safety.confirmBeforeSubmit` 决定是否挂起；
- `browser_submit`：按规则 `submit` + `success` 执行与校验，继续使用 §9 的幂等键。

### 11.3 规则格式（建议）

规则以声明式 JSON 为主，放在 `extension/rules/<id>.json`；首版**禁止规则内任意 JS**。复杂站点以后可通过受审的“站点适配器 JS”补充，但必须运行在沙箱里并受 op 白名单约束。

```jsonc
{
  "id": "reddit-text-post",
  "version": 1,
  "match": { "hosts": ["reddit.com", "www.reddit.com"], "pathPrefix": "/r/" },
  "entry": "https://www.reddit.com/",
  "fields": [
    { "key": "subreddit", "label": "目标版块", "type": "input",
      "selectors": ["...primary...", "...fallback..."] },
    { "key": "title", "label": "标题", "type": "input", "selectors": ["..."] },
    { "key": "content", "label": "正文", "type": "richtext",
      "selectors": ["[contenteditable='true']", "textarea"] },
    { "key": "flair", "label": "Flair", "type": "tags", "optional": true, "selectors": ["..."] }
  ],
  "steps": [
    { "op": "navigate", "value": "{entry}" },
    { "op": "snapshot" },
    { "op": "fill", "field": "title", "value": "{title}" },
    { "op": "fill", "field": "content", "value": "{content}" },
    { "op": "click", "when": "submit", "risk": "submit" }
  ],
  "submit": { "selector": "...", "text": "Post" },
  "success": { "urlIncludes": "/comments/" },
  "safety": {
    "confirmBeforeSubmit": true,
    "denyFieldPatterns": ["password", "captcha", "otp", "2fa"]
  }
}
```

规则要点：

- `match` 支持 host 精确/通配与路径前缀，冲突时按 `priority` 或最具体匹配选中；
- 每个字段允许多个 `selectors` 与语义锚点（label / aria-label / placeholder），引擎逐个尝试并记失败原因；
- `steps` 只使用 op 白名单：`navigate / snapshot / click / fill / fillForm / select / pressKey / waitForText / assert / submit`；
- `risk` 与 §9 回放策略表对齐：`read / ui-safe / mutate / submit`；
- `success` 与 `failure` 都显式声明，不能只靠模型判断“发出去没有”；
- 每条规则带 `version` 与 `checksum`，由引擎校验后再加载。

### 11.4 规则引擎职责

1. **匹配与加载**：按当前 tab URL 找规则；找不到时只开放只读能力，不开放写操作。
2. **校验**：schema 校验、op 白名单、字段 key 唯一性、`risk=submit` 必须走 `browser_submit`、禁止密码/验证码字段。
3. **执行**：把 steps 编译成 §4.2 命令 envelope；每步带 `snapshotId`，字段定位失败就停并回具体字段，不让模型临场猜 selector。
4. **等待与断言**：`waitForText` / `assert` 替代固定 sleep；导航、富文本上传、弹窗都要显式等待。
5. **Checkpoint**：长流程每完成一个阶段记录 `(stepIndex, snapshotId, result)`；失败后从最近安全点重试，而不是整条重跑。
6. **回放安全**：`replay` 与 `risk` 按 §9 落地约定执行；`risk=submit` 永不自动回放，未命中幂等键一律跳过。

### 11.5 治理与安全

- **版本与回归**：规则变更必须升 `version`，并在对应 fixture 页跑 e2e；记录 `lastVerifiedAt` 与验证人。
- **DOM 漂移检测**：规则执行失败时区分“站点改版”与“偶发超时”；同一 selector 连续失败 N 次进入“待维护”状态，停止对该站点写操作并告警。
- **最小权限**：规则只能声明白名单 op；新 op 需要改引擎代码并走评审，不允许规则文件自行扩展执行面。
- **不碰凭据**：密码、验证码、2FA、支付字段即使出现在规则里也被引擎拒绝（`denyFieldPatterns` + 字段类型双重拦截）。
- **人工确认**：`confirmBeforeSubmit: true` 时强制 `confirm_publish`；每次提交都确认的现有决策不因规则库而改变。
- **审计**：日志记 `ruleId/version/stepIndex/resultCode`，不记正文全文与令牌。

### 11.6 演进阶段

| 阶段 | 内容 | 与首版关系 |
|---|---|---|
| 阶段 1 | 首版 Reddit 字段配方（§5.3），不做规则引擎 | 当前实现范围 |
| 阶段 2 | 把字段配方升级为规则 schema + 规则引擎；Reddit 规则迁移；新增本地 fixture 回归 | 不改 `tool/browser` 四大工具接口 |
| 阶段 3 | 支持知乎/公众号等站点规则；引入多 selector 回退、checkpoint、DOM 漂移告警 | 规则文件增加，引擎与工具层稳定 |
| 阶段 4 | 规则录制/自检工具：真机录制动作生成候选规则，人工审核后入库；受限 JS 适配器（沙箱） | 降低规则编写成本，不改变安全边界 |

### 11.7 待定问题

1. 规则文件格式最终用 JSON 还是 YAML？（建议 JSON，便于 schema 校验与前端展示）
2. 规则仓库位置：`extension/rules/` 随扩展分发，还是独立数据目录可热更新？（建议首版随扩展分发，避免不受控更新）
3. 是否在本迭代就做规则录制工具？（建议放到阶段 4，先手工写 2~3 条规则验证模型）

