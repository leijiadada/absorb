# Absorb 全量代码审计报告（2026-12-27）

- **审计基线**：分支 `feat/m3-association-compare`（`HEAD = ed04893`）
- **覆盖范围**：全仓 4 大域并行扫描（后端核心与生命周期 / 存储与知识文档管线 / 浏览器扩展 / 桌面前端与构建发布链路）+ 主代理抽检复核去重
- **分级标准**：
  - **P0（致命 / 安全高危 / 必现故障）**：会导致安全绕过、数据损坏、CI/发布阻断或确定性崩溃
  - **P1（高优功能缺陷 / 并发竞态 / 资源泄漏）**：真实使用场景可稳定复现的功能失效、样式损坏或隐蔽泄漏
  - **P2（中优边界问题 / 工程健壮性）**：特定边界条件或运维/开发脚本缺陷

---

## 一、P0 — 致命 / 安全高危 / 必现阻断（11 项）

### [P0-1] 知识库跨文章 `conversation` 合并必触发唯一索引冲突，且造成数据半提交
- **位置**：[internal/store/sqlite/schema.go:128](../internal/store/sqlite/schema.go#L128)、[internal/store/sqlite/knowledge.go:206-250](../internal/store/sqlite/knowledge.go#L206-L250)、[internal/knowledge/service.go:195-219](../internal/knowledge/service.go#L195-L219)
- **问题**：
  - `uq_knowledge_source_quote` 建在 `(item_id, source_type, quote_text)`，**缺少 `source_url`**；而 `conversation` 类型来源的 `quote_text` 强制为空串 `""`。
  - 当一条来自文章 A 的对话知识与文章 B 的对话知识合并时，`AppendKnowledgeSources` 的 `SELECT COUNT(*)` 查不到重复，但 `INSERT` 必报 `UNIQUE constraint failed`。
  - 更严重的是 `Service.Merge` 先提交 `UpdateKnowledgeText` 再调 `AppendKnowledgeSources`（非单事务），导致条目正文已被改写、来源写入失败、不发 `EventUpdated`，且 `AutoAbsorber` 仍推进 `evaluated_seq`。
- **修复**：调整唯一索引涵盖 `source_url`（或按 `quote` / `conversation` 区分唯一键），并把 `UpdateKnowledgeText` 与 `AppendKnowledgeSources` 放进同一事务。

### [P0-2] `LoadDocumentSections` 查 2 列却只 `Scan` 1 列，有章节文档的推荐提问 100% 报错
- **位置**：[internal/store/sqlite/documentindex.go:162-184](../internal/store/sqlite/documentindex.go#L162-L184)
- **问题**：SQL 为 `SELECT section_path, MIN(chunk_index) AS first_idx`，但循环里只写 `rows.Scan(&p)`，每次命中任何非空章节必报 `sql: expected 2 destination arguments in Scan, not 1`，导致文档推荐提问链路永久失效。
- **修复**：`var p string; var firstIdx int; rows.Scan(&p, &firstIdx)` 或改 SQL 只投影 `section_path`。

### [P0-3] Windows 安装包自启动注册/清理命令语法错误（`reg.exe /add` 必败）
- **位置**：[installer/setup.iss:131-147](../installer/setup.iss#L131-L147)
- **问题**：调用 `reg.exe` 时传了 `'/add ...'` 和 `'/delete ...'`；Windows `reg.exe` 子命令为 `ADD` / `DELETE`（不带斜杠），导致每次安装勾选「开机自启」和卸载清理都以退出码 1 静默失败。
- **修复**：改为 `'ADD ...'` 和 `'DELETE ...'`。

### [P0-4] 前端桌面单测在当前 `HEAD` 必挂（阻塞 CI 与 Release）
- **位置**：[frontend/tests/desktop/App.spec.ts:10-22](../frontend/tests/desktop/App.spec.ts#L10-L22)、[frontend/tests/desktop/helpers.ts:95-105](../frontend/tests/desktop/helpers.ts#L95-L105)、[frontend/tests/desktop/SettingsView.spec.ts:23](../frontend/tests/desktop/SettingsView.spec.ts#L23)
- **问题**：新增 `/knowledge` 导航后，`App.spec.ts` 仍断言 `links` 长度为 3 且 `links[1]` 是 `/models`，`helpers.ts` 的 `testRouter()` 缺 `/knowledge` 路由，且 `KnowledgeView.vue` 尚无单测会拉低覆盖率阈值；`SettingsView.spec.ts:23` 将 `error.value` 赋空串违反 `Friendly | null` 类型。
- **修复**：同步更新 `App.spec.ts` / `helpers.ts` / `SettingsView.spec.ts`，补写 `KnowledgeView.spec.ts`。

### [P0-5] GitHub Release 工作流漏打 `wps-addon` 且跳过 `pkg/document` 测试
- **位置**：[.github/workflows/release.yml:50, 95-126, 142-144](../.github/workflows/release.yml)、[installer/setup.iss:38-39](../installer/setup.iss#L38-L39)
- **问题**：正式发布流水线未执行 `scripts/pack-wps.ps1`，配合 `setup.iss` 的 `skipifsourcedoesntexist` 静默打出缺 WPS 加载项的安装包；`gate` 阶段未跑嵌套模块 `go test -C pkg/document ./...`；构建了 `absorb-agent-cli.exe` 却未打包或上传。
- **修复**：在 `release.yml` 补上 `pack-wps.ps1` 与 `go test -C pkg/document ./...`，明确 CLI exe 的分发或移除死构建。

### [P0-6] 自动升级 `WithHTTPClient` 在生产环境抹掉了 HTTPS-Only 重定向保护
- **位置**：[internal/upgrade/service.go:142-151](../internal/upgrade/service.go#L142-L151)、[internal/upgrade/checker.go:18-23](../internal/upgrade/checker.go#L18-L23)、[main.go:398-406](../main.go#L398-L406)
- **问题**：生产传入的代理 `*http.Client` 的 `CheckRedirect == nil`，`WithHTTPClient` 直接覆盖默认客户端导致 `httpsRedirects` 完全失效（攻击者可借 HTTPS→HTTP 302 降级同时替换 `latest.json` 中的安装包 URL 和 SHA256）；且 `httpsRedirects` 漏了 `len(via) >= 10` 跳数上限。
- **修复**：在 `WithHTTPClient` 中克隆 client 并强制包裹 `httpsRedirects`，同时补上 10 跳上限。

### [P0-7] Windows `file://` 校验存在 UNC/SMB 绕过（可触发 NTLMv2 凭证泄漏）
- **位置**：[pkg/document/extract/localfile.go:20-40](../pkg/document/extract/localfile.go#L20-L40)、[internal/document/localfile.go:20-43](../internal/document/localfile.go#L20-L43)
- **问题**：`file://///host/share/doc.pdf` 或 `file:///%5C%5Chost/share/doc.pdf` 解析后 `u.Host == ""`，`filepath.FromSlash` 拼出 `\\host\share\doc.pdf`，在 Windows 上通过 `filepath.IsAbs` 校验并发起外联 SMB 请求。
- **修复**：Windows 下拒绝含 `\` 或多前导斜杠的路径，强制要求本地盘符格式 `^[A-Za-z]:\\`，阻断所有 UNC 和设备路径。

### [P0-8] HTML 表格解析器（Go 后端 + 扩展前端）未限制 `colspan`/`rowspan`，存在 OOM 崩溃风险
- **位置**：[tool/pageretriever/pageextract.go:256-278](../tool/pageretriever/pageextract.go#L256-L278)、[extension/pageconvert.js:186-200](../extension/pageconvert.js#L186-L200)
- **问题**：`renderPipeTable` 直接按网页 HTML 的 `colspan`/`rowspan` 循环分配二维网格（无上限），含大跨度属性（如 `rowspan="65534"`）的网页表格可直接 OOM 拖垮桌面进程或标签页。
- **修复**：两端统一限制单格跨度上限（如 ≤64）及总单元格数上限（如 ≤10,000），超限直接降级普通文本块。

### [P0-9] 扩展 `streamAssistantReply` 缺少 `try/finally` + `waitAskAnswers` 未判空，异常时永久锁死对话
- **位置**：[extension/sidepanel/js/conversation.js:381-382, 715, 826-831, 939-970](../extension/sidepanel/js/conversation.js#L381-L382)
- **问题**：`setStreaming(true)` 后没有 `try/finally` 收尾；若 `ask_user` 收到空 `questions: []` 或渲染/mermaid/知识挂载阶段抛异常，`_isStreaming` 永远卡在 `true`（阻塞后续所有提问与切换会话），并泄漏 500ms `liveTimer`。
- **修复**：`waitAskAnswers` 兜底空题目数组；整个 `streamAssistantReply` 入口到收尾包进 `try/finally` 统一清理 `liveTimer`、`renderTimer`、`_activeRequest` 和 `setStreaming(false)`。

### [P0-10] 扩展 Markdown / SVG 渲染与宿主页 DOM 注入安全面
- **位置**：
  - [extension/sidepanel/js/render.js:76-86](../extension/sidepanel/js/render.js#L76-L86)（Markdown 链接无 `target="_blank"`，点击直接把整个侧边栏导航走；默认 DOMPurify 允许外链 `<img>` 触发请求）
  - [extension/sidepanel/js/visual/renderer.js:128-141](../extension/sidepanel/js/visual/renderer.js#L128-L141)（SVG 允许 `style` 属性且用字符串正则过滤 `url(...)`，易被 CSS 转义或 `image-set` 绕过；`<use>` 未限制引用深度与局部 ID 隔离）
  - [extension/html-pruner.js:86-98](../extension/html-pruner.js#L86-L98)（把未信任 HTML 通过 `innerHTML` 挂载到宿主页真实 `document.body` 计算样式，会重复实例化图片/iframe 并触发内联事件与 SPA 副作用）
- **修复**：Markdown 强制给 `<a>` 加 `target="_blank" rel="noopener noreferrer"` 并限制协议/外链图片；SVG 禁用 `style` 属性并改用 DOMPurify hook 过滤节点；`pruneHtml` 改在只读遍历真实 DOM 阶段标记不可见节点，避免二次 `innerHTML` 挂载。

### [P0-11] 扩展后台消息处理缺少 `sender` 校验，且暴露生产 `test-menu-click` 钩子
- **位置**：[extension/background/background.js:12-38](../extension/background/background.js#L12-L38)
- **问题**：`get-bridge-port`（返回桌面桥鉴权 token）与 `test-menu-click`（可在任意 `tab.id` 执行脚本）均未校验 `sender.id === chrome.runtime.id && !sender.tab`，且异步 `.then` 链无 `.catch`。
- **修复**：强制校验仅扩展自身页面可调用（`!sender.tab`），`test-menu-click` 加测试开关门控，并补齐 `.catch`。

---

## 二、P1 — 高优功能缺陷 / 并发竞态 / 样式与泄漏（18 项）

### 后端与存储（10 项）

1. **HTTP 桥 CORS 预检阻断 `PUT`/`PATCH`/`DELETE` + `OriginAllowed` 前缀绕过 + 无界 `activePIDs`**
   - [internal/bridge/security.go:60-75, 119, 152](../internal/bridge/security.go#L60-L75)、[internal/bridge/bridge.go:158-167](../internal/bridge/bridge.go#L158-L167)
   - `applyCORS` 硬编码 `GET, POST, OPTIONS`，阻断扩展对 `PUT /api/ext/sessions/{id}/mirror` 和 `PATCH/DELETE /api/knowledge/{id}` 的预检；`OriginAllowed` 用 `HasPrefix("https://localhost")` 会放行 `https://localhost.evil.com`；`/ext/connect` 无 token 鉴权且 `activePIDs` 无上限。
2. **全局 4 MiB `MaxBodyBytes` 直接卡死多模态大图上传（20 MB/32 MiB）**
   - [internal/bridge/security.go:17, 152](../internal/bridge/security.go#L17)、[internal/chat/handler.go:116-123, 198-222](../internal/chat/handler.go#L198-L222)
   - 发送 1 张 ~3.1 MB base64 截图就会在 `Decode` 阶段被 4 MiB 拦死，且错误帧在设置 `Content-Type: text/event-stream` 之前写出。
3. **`Bridge.StartErr()` 消费一次性关闭通道，导致桌面状态页永远显示「服务运行中」**
   - [internal/bridge/bridge.go:196-203](../internal/bridge/bridge.go#L196-L203)、[main.go:374](../main.go#L374)、[app.go:141](../app.go#L141)
   - `main.go` 启动时读一次就耗尽 `errCh`，后续 `GetStatus()` 每 5 秒读到已关闭通道的 `nil`，即使桥启动失败也报绿灯。
4. **`findPendingByTicket` 只看 `Choices[0]`，并行 `ask_user` 提交回答必报「提问已失效」**
   - [internal/chat/pending.go:50-69](../internal/chat/pending.go#L50-L69)
   - 与刚才修复的 `stream.go` 同样原因：并行工具返回打包在 `Choices[0..N-1]`，提交回答时漏查 `Choices[1:]`。
5. **`memory.Service` 从未 `Close()`（泄漏 worker 与 Windows 未关 WAL 句柄）**
   - [internal/chat/agent.go:74, 146](../internal/chat/agent.go#L74)、[internal/chat/memory.go:122](../internal/chat/memory.go#L122)、[main.go:144-155](../main.go#L144-L155)
   - `trpc-agent-go` 的 `runner.Close()` 不关闭 `memoryService`，且 `newMemoryService` 缺少 `os.MkdirAll`。
6. **AutoAbsorber 游标/失败/并发四处缺陷**
   - [internal/knowledge/auto_absorb.go:391-418, 489-490, 521-524, 555-573, 601-606](../internal/knowledge/auto_absorb.go#L555-L606)、[internal/store/sqlite/auto_absorb.go:65](../internal/store/sqlite/auto_absorb.go#L65)
   - 快照 `SessionMaxSeq` 落后于实时事件导致 `evaluated_seq < absorbed_seq`；`Create/Merge` 落库失败却仍推进 `evaluated_seq` 且清零 `fail_count`；`fail_count >= 3` 后该 scope 永久拉黑不会随新活动复位；45s LLM 合并窗口内无乐观锁可能覆盖用户刚在桌面端编辑的条目。
7. **SQLite `InitSchema` 在版本降级拒绝与升级前备份之前就执行了 DDL**
   - [internal/store/sqlite/schema.go:11-16](../internal/store/sqlite/schema.go#L11-L16)、[internal/store/sqlite/migrations.go:237-263](../internal/store/sqlite/migrations.go#L237-L263)
   - 旧程序误开新库前先被 `schemaDDL` 改动；升级前 `VACUUM INTO` 备份里已经混入了新表结构。
8. **`AppendEvent` 持全局写锁做图片解码缩放 + 无像素炸弹上限 + 非事务写**
   - [internal/store/sqlite/sqlite.go:451-489](../internal/store/sqlite/sqlite.go#L451-L489)、[internal/store/sqlite/thumbnail.go:121-127](../internal/store/sqlite/thumbnail.go#L121-L127)
   - 最多 9 张图的解码与缩放全程占住 `ss.mu.Lock()`，阻塞所有读写；`decodeThumbDataURL` 未限制解码前宽高乘积；`SELECT MAX(seq)` 吞掉 error。
9. **Trace 查看器存储型 XSS + Prompt 多处未转义标签注入 + `WithURLGuard` 丢 10 跳上限与 SSRF IP 段遗漏**
   - [internal/obs/static/traces.html:165](../internal/obs/static/traces.html#L165)（`innerHTML` 直接拼接 span 属性）；
   - [internal/chat/prompt.go:191-297](../internal/chat/prompt.go#L191-L297)（`<page_content>` 等块未防 `</...>` 闭合逃逸，`ContentStatus` 未做白名单）；
   - [internal/netproxy/client.go:33-40](../internal/netproxy/client.go#L33-L40)（缺 `len(via) >= 10`）；[pkg/document/fetchhttp/policy.go:71-74](../pkg/document/fetchhttp/policy.go#L71-L74)（漏 `100.64.0.0/10`、`0.0.0.0/8` 等保留段）。
10. **`AskHandler` / `AnswerHandler` 会话锁前置副作用竞态 + `poppler.go` 无 Windows build tag**
    - [internal/chat/handler.go:269-292](../internal/chat/handler.go#L269-L292)、[internal/chat/answer.go:65-103](../internal/chat/answer.go#L65-L103)（未抢到 `reg.trySet` 锁就已写 `scope_urls`/`page_texts`/调 OKF 路由/判重）；
    - [pkg/document/extract/poppler.go:137-143](../pkg/document/extract/poppler.go#L137-L143)（拆分 `hideconsole_windows.go` / `hideconsole_other.go` 即可恢复跨平台测试）。

### 浏览器扩展（5 项）

11. **两处直接必现的前端代码 Bug**
    - [extension/sidepanel/js/conversation.js:260](../extension/sidepanel/js/conversation.js#L260)：`showToast(string)` 传参错误，页面配图自动附带时弹窗显示字面量 `"undefined"`（应传 `{ text: ... }`）；
    - [extension/sidepanel/js/image.js:75, 112](../extension/sidepanel/js/image.js#L75)：区域截图按回车触发 `ReferenceError: confirm_ is not defined`（块级作用域错误）。
12. **`NativeBridge.requestBridgePort()` 断连时不重连，导致「重新检测 / 重连」按钮无效**
    - [extension/background/native-connection.js:72-105](../extension/background/native-connection.js#L72-L105)
    - `this.port == null` 时直接返回 `{ port: 0, token: '' }`，从未触发 `this.connect()`。
13. **`POST /api/ask` 5 秒超时被 `fetchWithRetry` 重试 3 次，制造并发重复 LLM 调用**
    - [extension/sidepanel/js/net.js:107-137](../extension/sidepanel/js/net.js#L107-L137)
    - 后端采用 `DetachedCancel`，若首包前检索耗时超 5s，前端 abort 并重试会并发打出多轮重复问答。
14. **历史切换与 `ask_user` 多处竞态 / 静默截断**
    - [extension/sidepanel/js/sync.js:119-131](../extension/sidepanel/js/sync.js#L119-L131)（忽略 `injectRemoteSession` 去重返回值，双击远程历史会话变空）；
    - [extension/sidepanel/js/render.js:777-804](../extension/sidepanel/js/render.js#L777-L804)（远程拉取完成后未复检 `getStreaming()`，中途会冲毁流式 DOM）；
    - [extension/sidepanel/js/conversation.js:728-782, 967-970](../extension/sidepanel/js/conversation.js#L967-L970)（已 abort 信号下 `finish(null)` 后未 `return` 残留卡片；`contResult.broken` 未处理；续答报错未清 `renderTimer`）；
    - [extension/sidepanel/js/conversation.js:888-898](../extension/sidepanel/js/conversation.js#L888-L898)（首轮未收到 `session` 事件前点停止无法发 `/api/cancel`）；
    - [extension/sidepanel/js/clipboard/index.js:84-94](../extension/sidepanel/js/clipboard/index.js#L84-L94)（粘贴远端图片下载未完就发送，后续回填成不可见幽灵附件）。
15. **`chrome.storage.local` 10MB 配额静默失效 + `reasoning` 双份存储**
    - [extension/sidepanel/js/state.js:103-122](../extension/sidepanel/js/state.js#L103-L122)、[conversation.js:469-479](../extension/sidepanel/js/conversation.js#L469-L479)
    - 思考文本同时存入 `msg.reasoning` 与 `msg.steps[].text`；超 10MB 后 `extension-host.js` 未实现 `onPersistError`，所有保存静默丢失。

### 桌面前端与工具链（3 项）

16. **Tailwind v4 `@theme` 缺 token + 未分层组件类导致样式静默失效**
    - [frontend/src/style.css:35-55, 74-184](../frontend/src/style.css#L35-L55)、[App.vue:117, 147](../frontend/src/App.vue#L117)、[KnowledgeView.vue](../frontend/src/views/KnowledgeView.vue)、[ModelsView.vue:308, 361, 381](../frontend/src/views/ModelsView.vue#L308)、[StatusView.vue:304](../frontend/src/views/StatusView.vue#L304)
    - `--color-sidebar` 不在 `@theme inline`（侧栏与知识库卡片底色丢失）；`bg-primary-soft` 拼写与 `--color-primarysoft` 不一致（更新横幅无背景）；`bg-surface2` / `hover:text-txt1` 未定义；未加 `@layer components` 的 `.btn`/`.input`/`.icon-btn` 覆盖了所有 Tailwind 紧凑尺寸和 `pr-9`、`hover:text-danger`。
17. **`KnowledgeView.vue` / `ModelsView.vue` / `App.vue` 异步竞态与校验缺口**
    - `KnowledgeView.vue`：`loadList` 缺请求序号防乱序；空结果分支未判 `isDirty` 可能清掉草稿；切换加载详情期间旧详情操作按钮仍可误点；`saveEdits` 未核对当前选中 ID；`restoreItem` 缺防重入。
    - `ModelsView.vue` & `app.go`：`maxTokens <= 0` 与 `NaN` 可落库；`doTest()` 关弹窗重开有串写竞态；`showKey` 未重置导致明文泄漏；`load`/`chooseDefault`/`doDelete` 缺错误提示。
    - `App.vue`：`EventsOn` 返回的退订函数未在 `onBeforeUnmount` 释放；`window:maximised`/`unmaximised` 从未被 Go 触发导致最大化按钮图标永不切换。
18. **`scripts/smoke-desktop.ps1` 与 `cmd/absorb-reindex` 路径/判定漂移**
    - `smoke-desktop.ps1` 读错 `bridge.port` 路径、漏带 Bearer token、`-or $true` 假断言、硬编码 CLI 端口 7788；
    - `absorb-reindex` 查错 `bridge.port` 路径，且 `sameLexical` 忽略 `TokenizerVersion` 与向量状态，把向量补建/失败误报成「跳过」。

---

## 三、P2 — 边界问题与工程健壮性精选（12 项）

1. **多轮时间线重载小 Bug**：[extension/sidepanel/js/render.js:518](../extension/sidepanel/js/render.js#L518) 把 `status === 'interrupted'` 渲染成了 `✓` 勾号；[conversation.js:512](../extension/sidepanel/js/conversation.js#L512) 缺 `evt.id` 时未纳入 `toolStepEls`；[conversation.js:859](../extension/sidepanel/js/conversation.js#L859) 断流重试丢了 `images` 和 `compareItemId`。
2. **SSE 终帧边界**：[internal/chat/stream.go:125-148, 372](../internal/chat/stream.go#L372) `finish()` 未调 `flushRemainingTools()`，且 `finish_reason` 报错后未 `return` 仍流出尾部 delta；[extension/sidepanel/js/net.js:250-310](../extension/sidepanel/js/net.js#L250-L310) 未兼容 `\r\n\r\n` 与流末尾残留字节。
3. **画像写入与蒸馏健壮性**：[internal/profile/profile.go:89-95, 227-234, 244](../internal/profile/profile.go#L89-L95) `writeProfileAtomic` 先 `os.Remove` 再 `Rename` 在 Windows 异常时可能丢文件；`generateText` 未检查 `resp.Error`；`IntervalMinutes <= 0` 会 panic（另含已知的缺 `Stop/ctx`）。
4. **L1 工作集对内联图片轮次估算失效**：[internal/chat/workingset.go:64, 96](../internal/chat/workingset.go#L64) 只读 `um.Content` 未统计 `ContentParts`，导致带图轮次记为 0 token 且残留 `[[absorb-image:...]]`。
5. **端口/Token 文件启停竞态 & Windows `localhost` IPv6 延迟**：[main.go:296, 377](../main.go#L377) 先写 `bridge.port` 后写 `bridge.token`；`RemoveTokenFile` 未比对 token 值；[nativehost.go:220](../internal/nativehost/nativehost.go#L220) 同步请求 `localhost` 在 Windows 触发 `::1` 回落延迟。
6. **检索与工具边界 Bug**：[pkg/document/search.go:246-254](../pkg/document/search.go#L246-L254) `expandNeighbors` 取错前驱块且未裁 180 字重叠；[tool/recall_history/recall.go:47-51](../tool/recall_history/recall.go#L47-L51) `file://` PDF scope 未哈希；[tool/read_page/read_page.go:54-75](../tool/read_page/read_page.go#L54-L75) 把代码块里的 `# 注释` 误切成标题节；[pkg/document/structure.go:73-88](../pkg/document/structure.go#L73-L88) FTS5 查询未去 `\x00` 与未限 token 数。
7. **`embedChunks` 与 `extsync` 防御**：[internal/document/index.go:113-137](../internal/document/index.go#L113-L137) 未校验向量返回数等于 chunk 数；[internal/extsync/http.go:73-93](../internal/extsync/http.go#L73-L93) 接受 JSON `null` 覆盖镜像；`document/http.go` 与 `knowledge/http.go` 自身缺 `MaxBytesReader`。
8. **Windows 托盘与配置原子写**：[app.go:113-121, 227](../app.go#L113-L121) 非菜单退出未调 `systray.Quit()` 留幽灵图标；`SaveSettings` 非原子写 `config.yaml` 掉电易损坏。
9. **升级与遥测初始化细节**：[internal/upgrade/service.go:322](../internal/upgrade/service.go#L322) 覆盖了 `checksum`/`insecure_url` 错误码；升级客户端未热跟代理变化；[internal/obs/sqlite_exporter.go:22](../internal/obs/sqlite_exporter.go#L22) 首启目录未建导致 SQLite trace 打开失败。
10. **前端小细节**：[SettingsView.vue:43-82](../frontend/src/views/SettingsView.vue#L43-L82) `save()` 缺错误提示且与 `toggleMemory()` 有并发覆盖；[update.ts:21-31](../frontend/src/lib/update.ts#L21-L31) `subscribed` 过早置位且未校验 `notesUrl` 协议；[storage/knowledge.go:43](../internal/store/storage/knowledge.go#L43) 零值 `LastRecalledAt` 序列化为 `0001-01-01`。
11. **扩展交互细节**：[extension/grab.js:14-21](../extension/grab.js#L14-L21) `new URL` 未 `try/catch` 畸形链接中断整次划词采集；[quote-queue.js:12-62](../extension/background/quote-queue.js#L12-L62) 并发写丢引用；[sync.js:23-44](../extension/sidepanel/js/sync.js#L23-L44) `uploadMirror` 乱序覆盖；[knowledge.js:58-63](../extension/sidepanel/js/knowledge.js#L58-L63) 未校验 `sourceUrl` 协议；切换会话未清 `compareItemId` 与附件。
12. **打包/脚本/CI 卫生**：[installer/setup.iss:267-272](../installer/setup.iss#L267-L272) 安装向导打开前就强杀进程；[scripts/pack-store.ps1:57](../scripts/pack-store.ps1#L57) 版本 3/4 段不匹配；[scripts/judge-visual.mjs:23](../scripts/judge-visual.mjs#L23) 未剥引号；[cmd/absorb-eval/main.go](../cmd/absorb-eval/main.go) `os.Exit` 跳过 `defer` 漏删临时目录；CI 未跑 `vue-tsc` 与 `tests/visual`。

---

## 四、建议修复批次（按投入产出比排序）

| 批次 | 目标 | 包含项 |
|---|---|---|
| **Batch 1 · 立即止血（必现 Bug & CI 阻断）** | 修掉当前确定性必挂/必错项，保证能顺畅打包发布 | P0-1（知识合并唯一索引+事务）、P0-2（`LoadDocumentSections` Scan）、P0-3（`setup.iss` reg 语法）、P0-4（修复 `App.spec.ts`+补 `KnowledgeView.spec.ts`）、P0-5（`release.yml` 补 WPS 与 `pkg/document` 测试）、P1-11（`showToast` `"undefined"` & `confirm_` 报错）、P1-16（Tailwind v4 `@theme` + `@layer components`） |
| **Batch 2 · 安全与核心链路加固** | 堵住高危安全口子与多模态/CORS/并发核心断点 | P0-6（升级 HTTPS 重定向）、P0-7（Windows UNC SSRF）、P0-8（表格 OOM）、P0-9（`streamAssistantReply` `try/finally`）、P0-10（Markdown 外链/SVG/pruneHtml）、P0-11（`background.js` sender 校验）、P1-1~P1-6（CORS/4MiB 大图/`StartErr`/并行 `ask_user`/`memSvc.Close`/AutoAbsorber 游标与失败） |
| **Batch 3 · 体验细节与健壮性收口** | 清理竞态、扩展持久化配额、Windows 退出清理与工具边界 | P1-7~P1-10、P1-12~P1-15、P1-17~P1-18 及 P2 精选项 |
