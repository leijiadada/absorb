# WPS 侧栏实现审查与修复交接

关联方案见 [WPS 侧栏复用架构](wps-sidepanel-reuse-architecture.md)。本次审查结论为暂缓合入，优先修复会话归属、提交与取消，再处理构建边界和正式验收。

## 修复范围

维护当前工作区已有改动。保持 WPS 首版历史仅本地、正文仅经用户显式操作发送、现有 Go/HTTP/SSE 协议以及扩展原有行为。任务完成以本文件的回归用例为准，WPS 真机验收单独记录。

## P0 阻塞项

### 1. 文档会话归属与历史续问

当前在文档 B 中打开 A 的本地历史会直接激活 A 的会话，随后「理解全文」可能把 B 的正文和 A 的 `sessionId` 一起发送。

- WPS 会话保存文档归属。单独处理普通聊天、归属明确的文档会话及缺少归属的旧记录。历史查看入口允许跨文档只读预览。
- 在提交入口重新检查当前文档和会话归属。无法匹配时阻止沿用旧 `sessionId`，并提供开新会话的路径。同一实例可继续，重开已保存文件可按稳定文件键核对。
- 验收用例覆盖 A → B → 查看 A → 普通续问和全文操作，同时断言请求没有复用 A 的 `sessionId`。覆盖同文档续问和无归属旧记录。

相关代码见 [历史抽屉](../../../extension/sidepanel/js/render.js#L854)、[全文提交](../../../extension/sidepanel/js/conversation.js#L138)。

### 2. 全文提交互斥和 Ribbon 确认

WPS Host 调用异步订阅后立即确认事件。共享提交直到保存状态完成后才进入流式状态，连续动作可同时通过忙碌检查并覆盖共享取消控制器。

- 在首个异步间隙前建立 WPS 提交占用，覆盖正文读取、状态保存、请求和收尾。普通发送与全文操作共用这一边界。忙碌时明确拒绝额外全文动作，后续不自动补发。
- 将事件确认绑定到明确的接受、拒绝或失效结果。等待初始化和切换窗口期间重新校验文档实例。保留有效选区动作的发布顺序及去重。
- 用延迟持久化和 SSE 的测试夹具，同一轮询间隔内连续触发两次全文，并覆盖普通发送与全文并发。只允许一个请求获得运行权，忙碌动作可见，后续没有补发。

相关代码见 [WPS 事件消费](../../../integrations/wps/js/host/wps-host.js#L277)、[应用事件订阅](../../../extension/sidepanel/js/app.js#L323)、[消息保存及开流](../../../extension/sidepanel/js/conversation.js#L181)。

### 3. 首轮提前取消与请求隔离

切换发生在首个 `session` 帧前时，当前逻辑先断开 SSE，随后因为没有 `sessionId` 跳过取消。即使已收到 ID，后端也可能尚未登记任务并返回 `canceled:false`。

- 将取消绑定到旧请求及其会话。切换后立即隔离旧请求的 UI 和持久化回调，保留有界窗口处理旧连接的控制帧，以便拿到 ID 后补发取消并处理响应。
- 取消窗口内禁止复用旧会话 ID 发起新请求。区分本地停止、后端确认和超时未确认。保留扩展原有接口和停止行为。
- 覆盖 ID 到达前、ID 到达但任务尚未登记、已流式生成及断连无法确认。断言取消请求不会误伤新一轮，旧回复不会写进新会话。

相关代码见 [侧栏停止](../../../extension/sidepanel/js/conversation.js#L505)、[取消请求](../../../extension/sidepanel/js/net.js#L158)、[会话帧与任务登记](../../../internal/chat/handler.go#L203)。

## P1 修复项

### 4. 文档实例与切换清理

当前把路径和文件名生成的 `buildDocIdHint` 用作实例 ID，同路径双开无法区分。切换只清当前输入框和整个待消费队列，旧草稿及防抖写入仍在，新实例已经排队的引用也可能被删。

复审补充：不同路径切换的草稿清理在内置浏览器通过。**同路径双开已在 Writer 真机复现。** 在 EPUB 派生的 `real-long.docx` 输入草稿后，选择「视图 → 新建窗口」。Writer 生成同一文件的 `:1` 和 `:2` 窗口，新窗口仍显示旧草稿与对话，未走实例切换清理。另有内置浏览器模拟及代码证据，`instanceId` 仅由路径和名称推导，已保存文件的 `fileKey` 也复用该值。[身份推导](../../../integrations/wps/js/document/reader.js#L253) · [真实文档验收](wps-real-document-test-matrix.md)

- Ribbon 与 Task Pane 使用同一套经过真机验证的实例识别规则。区分文件级身份和打开实例。身份无法确认时拒绝执行依赖实例归属的动作。
- 切换时撤销旧草稿的延迟写入、清除对应已持久化草稿和过期引用，同时保留新实例有效的动作和已保存历史。
- 覆盖同名不同路径、同路径双开、未保存和另存为、最后一份文档关闭、草稿防抖期间切换，以及新实例引用已先入队。
- 同路径双开回归必须经过真实 Reader 的身份计算，测试夹具不要直接返回预设的两个文档 ID。验收时两份打开实例的 `fileKey` 相同、`instanceId` 不同。切到 B 后，A 的草稿、引用和在途回复不能进入 B，A 的已保存历史仍可查看。若目标 Writer 无法同时打开两个可区分窗口，记录实际限制并验证无法确认身份时的拒绝行为。

相关代码见 [实例识别](../../../integrations/wps/js/host/wps-host.js#L113)、[切换清理](../../../extension/sidepanel/js/app.js#L241)、[草稿计时器](../../../extension/sidepanel/js/state.js#L238)。

### 5. 全文单次读取和产物依赖边界

当前 Ribbon 在发布全文事件后仍走旧调测分支读取正文，WPS Host 又会读取一次。最新正式构建已生成并接入 IIFE 入口，但在实际 `dist/assets/taskpane.js` 中仍查到 `chrome.tabs` 和 `/api/page/prepare`。

- 正式 Ribbon 全文入口仅发布动作及目标实例。由 Task Pane 校验归属后读取一次。若保留旧调测页，让它使用显式独立路径。请求继续通过 `context.pageMd` 传正文，`page` 仅带 URL 和标题。
- 让 WPS 与扩展入口装配各自的可选功能，确保 WPS 产物排除扩展专属模块。校验生成的 HTML、打包依赖和运行时请求，保留普通 Markdown 与纯文本粘贴。
- 仪表化文档读取计数，验证一次全文动作只读一次，普通和选区问答零全文读取。断言 WPS 带正文时省略 `page.documentId`，历史无镜像请求，扩展专属功能无模块加载或接口调用。

相关代码见 [Ribbon 全文动作](../../../integrations/wps/js/ribbon.js#L108)、[Task Pane 构建](../../../integrations/wps/vite.taskpane.config.js#L74)。

## 已有证据和复验要求

- 最新工作区代码已在临时目录执行 WPS 构建，成功生成并引用 `dist/assets/taskpane.js`。此前内置浏览器探针使用真实侧栏代码、模拟 WPS 与本地 SSE，验证了普通提问、连续选区、全文请求映射及浏览器重载后恢复本地历史，并复现双读、切换草稿和提前取消问题。最新构建尚未在内置浏览器复验。
- WPS 与扩展单测最新结果为 **254 通过、1 失败**。失败测试期望后台响应不含 `token`，实际返回 `token: ""`。修复时先确认协议事实和基线，再调整断言或行为。[失败断言](../../../frontend/tests/extension/ExtensionBackground.spec.ts#L99)
- 完成修复后重跑 WPS 和扩展测试、实际构建及内置浏览器端到端用例。WPS Writer 的 Ribbon 跨页事件、窗口身份、安装升级、重启持久化和真实后端取消按架构文档 Phase 0 留证。汇报时标出模拟和真机各自覆盖的用例。

### 补充真机验证

- 使用 WPS Writer `12.1.0.30321`、最新 Task Pane 构建产物及仓库中支持 `bridge.token` 的桌面端构建 `0.3.0 (2026-12-15T17:18)`。桌面端在临时便携目录运行，使用独立会话库和隔离的模型配置。测试结束后恢复原安装版及其发现文件。
- 全文流式通过。两次 Ribbon「理解全文」分别发送 35 和 2,033 个正文码点。两次均通过 `context.pageMd` 传递正文、均省略 `page.documentId`，分别收到 126 和 209 个 SSE 文本事件并正常结束，真实模型回复包含合成文档中的编号 `ALPHA-3901`。
- 后端主动取消通过。真实 Writer 在该文档的续问收到首个 SSE 文本事件后点击停止，侧栏显示「已停止」。同一旧会话的 `POST /api/cancel` 返回 HTTP 200 与 `canceled: true`，桌面桥日志确认命中运行中的任务。本轮覆盖生成阶段取消，首个会话帧前的切换见下节。
- 同路径双开仍待实现和真机验收，按第 4 项执行。上述全文和取消通过不改变文档实例及切换隔离问题的修复优先级。

### 真机复验：首个会话帧到达前切换文档

环境为 WPS Writer `12.1.0.30321`、WPS Task Pane 构建产物和仓库支持 `bridge.token` 的桌面端构建 `0.3.0 (2026-12-15T17:18)`。使用临时便携目录和独立 SQLite。两份合成文档分别以 `ALPHA-3901`、`BETA-SESSION` 区分。真实桌面桥执行问答和取消，本地可控模型生成带 `OLD-A` 标记的旧回复及带 `BETA-SESSION` 标记的新回复。中继暂扣 A 的首个 SSE `session` 帧及后续片段约 1,200 毫秒。

| 真机用例 | 观察结果 |
|---|---|
| A 请求已发出，Writer 尚未收到首个会话帧时切到 B | 切换完成早于 A 会话帧转发约 966 毫秒。帧释放时已积压带 `OLD-A` 标记的旧文本。侧栏随后以 A 的 `sessionId` 补发 `POST /api/cancel`，返回 HTTP 200 和 `canceled: true`。模型连接提前结束。B 侧栏在提问前保持空态，随后只显示自己的回答 |
| A 的帧仍在暂扣，切到 B 并立即发起 B 的全文问答 | B 的请求比 A 会话帧转发早约 141 毫秒。A 后续仍按自己的会话 ID 取消成功，B 使用独立会话正常收到 SSE 结束帧。B 的界面以及两轮 B 会话的后端事件均含 `BETA-SESSION`，均无 `OLD-A` |

两轮均在收到旧会话帧后补发取消成功，未观察到旧回复串入新文档。此次验证的前提是旧请求已经发往后端，并且会话帧能在客户端等待窗口内抵达。此前发现的提交尚未发出时切换、采集与会话选择之间切换、引用队列跨文档残留，以及同路径双开，仍按本交接的相应用例处理。测试结束后恢复已安装桌面端和原桥发现路径，撤销临时凭证。

## WPS 桌面 PDF 接入与真机验证

目标是在 WPS 桌面 PDF 模块中为文字型 PDF、扫描件和混合 PDF 提供 Absorb 入口。普通 PDF 支持解释文字选区和读取正文。扫描件支持显式框选区域或选择页范围后做 OCR，再将识别结果用于问答。打开文件时可以出现入口，读取和发送材料由用户动作触发。

### 已验证与待验证

| 项目 | 结果 |
|---|---|
| PDF Ribbon 和任务窗格 | Windows WPS `12.1.0.30321` 独立注册 `type="pdf"`、正常重开 WPS 并确认本机加载项后，普通和扫描 PDF 均触发 `OnAction`，`Application.CreateTaskPane` 打开原生右侧窗格。仓库构建也用两本真实 PDF 复测通过。此前只有 `type="wps"` 注册，所以 PDF 无入口 |
| 桌面 PDF 对象和选区 | `Application.ActiveDocument.FullName` 提供本地路径，`ActiveDocument.Selection.Text()` 读取 WPS 高亮选区。《人月神话》封面单页拖选后，选区经 Ribbon 成为产品侧栏引用。该样本返回的选区有重复字符，需保留文字质量限制。WebOffice 在线 SDK 的 `ActivePDF.GetTextSelection()` 等方法在此桌面版本未暴露 |
| 桌面 PDF 正文 | 《人月神话》`ActiveDocument.DocumentText` 返回 208,727 个 UTF-16 代码单元，`PageText(index)` 可读单页文本。产品点击「理解全文」先提示最多提交 30,000 个字符，测试在确认框取消。扫描件诊断时 `DocumentTextCount` 初读为 265，读取 `DocumentText` 后归零。已改为先读正文再检查计数，最终构建从普通 PDF 切到扫描件后，正确提示无文字层并打开侧栏 |
| 普通 PDF 文本层 | 本地用 Poppler 读取《人月神话》PDF 第 8–10 页，分别得到 4,075、4,543、4,444 个非空白字符。样本包含大量目录点线，且有字体映射风险，字符量只能证明有可提取文本。验收还需核对正文可读性与页序 |
| 扫描 PDF 文本层及 OCR | 《现代操作系统》扫描版第 1–3、17–19 页文本层均为空。将第 1、17 页以 180 DPI 渲染后，本机 Windows OCR `zh-Hans-CN` 分别识别 163、1,413 个非空白字符。第 17 页另用固定像素框裁切，识别 214 个非空白字符。三次都识别到「操作系统」，OCR 步骤分别耗时约 193、378、90 毫秒，未计入渲染。固定像素框用于验证区域 OCR，未接入 WPS 框选坐标 |

依据见 [WPS 加载项任务窗格 API](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/jsapi/addin-api/Application/member/CreateTaskpane)、[WPS WebOffice PDF 对象](https://open.wps.cn/documents/app-integration-dev/docs-center/online-preview-edit/client/PDF/ActivePDF)、[WPS 社区 PDF 加载项记录](https://bbs.wps.cn/topic/93221)、[Windows OCR API](https://learn.microsoft.com/en-us/uwp/api/windows.media.ocr.ocrengine)、[现有本地 PDF 提取](../../../pkg/document/extract/extract.go#L146)。

### 当前实现与后续验收

1. **独立注册 PDF，复用仓库构建。** `type="pdf"` 使用独立加载项名称，Writer 继续注册 `type="wps"`。两者可指向同一静态构建，PDF 使用独立侧栏本地存储前缀。构建和注册方法见 [WPS 开发说明](../../../integrations/wps/README.md)。目前需要单独注册 PDF，安装包尚未自动部署该注册项。
2. **选区与文字层用桌面原生接口。** Ribbon 在侧栏打开前捕获原生文字选区，最多 8,000 个字符。全文只有在用户确认后才入队，侧栏核对身份并将最多 30,000 个 Unicode 码点作为 `context.pageMd`。提交前再次校验当前文档身份。扫描件没有可用文字层时，提示用户识别所需页后粘贴，侧栏已实测接受纯文本粘贴。自动 OCR、区域选取和页范围识别待实现。
3. **扫描件按页或区域做本地 OCR。** 有图像或页码加矩形时，区域 OCR 识别后预览并引用。缺少区域 API 时，从已授权 PDF 本地渲染当前页或用户选择的页范围，侧栏可提供框选。整份扫描件按页分批识别，显示进度、可取消、可重试与实际页范围。混合 PDF 按页优先读文本层，只对空白或提取质量不足的页 OCR。页码保留到引用和正文；无语言包、受保护文件、识别为空时明确反馈。
4. **窗口身份和请求隔离继续验证。** 现有本地历史和取消链路已复用，窗口实例和文件缓存将来需要分别建键。同路径双开仍缺少可靠窗口标识。普通 PDF 如走现有索引，可携带后端生成的 `page.documentId`。尚未入库的 OCR 或页级正文使用 `context.pageMd` 并标识覆盖范围，省略 `page.documentId`。

### 本次验证边界

- WPS 构建通过，WPS 与侧栏取消相关的 34 个自动化用例通过，包含扫描件计数刷新和取正文后切换文档的回归。
- 发布前还需验证混合 PDF 的逐页分流、跨页选区、后段正文可读性、同路径双开，以及 OCR 页范围、框选、取消和失败提示。OCR 证据目前覆盖本机中文抽样与固定像素框。

### PDF 真机续测（2026-12-20）

Windows WPS `12.1.0.30321` 使用仓库 WPS 构建和支持 `bridge.token` 的仓库桌面桥。临时桌面构建仅替换单实例标识，绕开与已安装版本的互斥，保留已安装进程运行。临时加载项的桥发现指向隔离目录，经本机中继转发到桌面桥。模型为本机可控流式桩。A 为《人月神话》，B 为《程序员的自我修养：链接、装载与库》。

| 用例 | 真机结果 |
|---|---|
| A 全文正常完成 | `/api/ask` 收到 30,000 个 Unicode 码点的 `context.pageMd`。WPS 侧栏逐段显示，完整收到 60 个文本帧和结束帧 |
| 收到 A 会话帧后切到 B | A 的请求仍在流式输出，切换后向 A 的 `sessionId` 发 `/api/cancel`，返回 HTTP 200、`canceled: true`。本机模型在输出 40 段后提前断开 |
| 首个会话帧前切到 B | 中继暂扣 A 的首个会话帧 1,200 毫秒。切换完成约早于帧放行 466 毫秒，期间已积压含 A 标记的文本帧。帧放行后约 29 毫秒，侧栏用 A 的 `sessionId` 补发取消，返回 HTTP 200、`canceled: true`，模型在输出 5 段后提前断开。B 侧栏切换后为空，随后以新会话提问并正常收到结束帧，界面仅显示 B 的测试回复 |
| A 流式中点侧栏停止 | 侧栏显示「已停止」，`/api/cancel` 返回 HTTP 200、`canceled: true`，模型在输出 19 段后提前断开 |
| 扫描件 OCR 文字粘贴问答 | 《现代操作系统》第 17 页区域通过 Windows OCR 本地识别。将一小段结果手动粘贴至 WPS 侧栏后，独立会话正常收到模型文本和结束帧。请求没有自动附带 PDF 正文 |

**另发现连接不稳定。** 隔离环境中，冷开侧栏直接触发全文，以及切到 B 后直接触发全文，都有一次显示「桌面端未就绪」，中继未收到对应的 `/api/ask`。先打开侧栏等连接建立，或点「重连」后重试可恢复。该现象在隔离桥路径中观察到，尚需在标准安装路径核对根因。B 的后续独立问答使用手动输入，该样本的全文请求未录得成功。测试用临时 PDF 注册已撤销，已安装桌面端保持运行。

## WPS EPUB 阅读器接入评估

Windows WPS `12.1.0.30321`，样本为 `D:\lj\电子书` 中的《领域驱动设计：软件核心复杂性应对之道》。使用本机回环只读探针，冷启动直接打开 EPUB。探针只记录状态、书签定位和字符计数，没有向模型提交书籍内容。

| 验证项 | 真机结果 |
|---|---|
| Ribbon 和原生侧栏 | 同时放入 `pdf`、`wps` 及候选 `epub`、`reader` 四个独立临时注册项。只有 `type="pdf"` 发起探针资源请求并执行 Ribbon 回调，`Application.CreateTaskPane` 成功打开右侧窗格。Ribbon 与窗格都读到 `ActiveDocument.FullName` 为 `.epub` 文件，窗格内验证该本地路径存在 |
| 原生选区 | 已在 16.2 小节的正文拖出多行高亮。直接点击 Ribbon 读到空选区，侧栏保持开启并在高亮期间采样时，`ActiveDocument.Selection` 仍为 `null`，`GetNormalSelectionSectionTextRanges()` 为 `[]`。WPS 自带「复制」可取到选区，手动粘贴到探针侧栏收到 41 个非空白字符，内容与所选段落相符 |
| 阅读位置与目录 | `CurrentViewPageIndex` 随翻页从 653 变为 655、657。侧栏开关后同一阅读位置的分页总数由 714 变为 800。通过 `OutlineManager.RootOutline.Children(index)` 遍历了 225 个条目，但第 16 章与 16.1、16.2、16.3 的书签 `PageIndex` 均为 496。现有页索引不足以定位当前小节 |
| WPS 原生章节正文 | 探针未看到 `CurrentChapter`、`CurrentChapterText`、`Chapters`。可见页及相邻页的 `PageText(index)` 返回空，`DocumentText` 为空且字符计数为 0。虽然 EPUB 暴露了 PDF 风格对象，普通 PDF 的正文读取逻辑在这个样本上拿不到文字 |
| 从原 EPUB 读取章节 | 只读解析 `META-INF/container.xml`、`OEBPS/content.opf` 与 NCX。包内有 20 个 spine 条目、225 个目录条目。第 16 章与 16.2 小节都位于 `OEBPS/Text/part0012.xhtml`。第 16 章从 `#bw185` 读至第 17 章前的 `#bw197`，取得 24,448 个非空白字符。16.2 从 `#bw187` 读至 16.3 的 `#bw188` 前，取得 1,724 个非空白字符、16 个段落，和真机可见标题与正文相符 |

### 接入建议

1. **复用 PDF 注册和原生侧栏。** 在现有加载项里用活动文档扩展名分流 EPUB 与 PDF。验证时的 EPUB 文档也暴露了 `PageText` 和 `PageCount`，现有 PDF 形状判断会把 EPUB 当作 PDF。EPUB 单独提供「按章节解读」和显式粘贴引用。当前可交付的选区流程是 WPS 原生复制后，在 Absorb 侧栏粘贴。
2. **由桌面端读取 EPUB，侧栏选章。** 用已验证的活动文档路径做本地读取，按照 OPF spine 保持阅读顺序，用 EPUB 2 NCX 或 EPUB 3 Navigation Document 的目录链接和锚点确定章节边界。父级章节读到下一个同级或更高层级条目前，小节读到其边界，允许跨 spine 文件。优先保留标题、段落、列表、表格、代码和图片引用，向用户显示即将使用的章节与截断范围。打开书、打开侧栏、翻页和浏览目录均只在本地执行，用户触发问答后才提交对应章节正文。读取路径、目录锚点和 ZIP 资源需在桌面端校验，限制解压大小并禁用嵌入脚本与远程资源加载。 [EPUB 3.3 阅读顺序](https://www.w3.org/TR/epub-33/#sec-spine-elem)
3. **当前章节自动跟随另行验证。** 首版让用户在 Absorb 目录中选择章或节。若后续 WPS 提供稳定的章节锚点或位置映射，再实现跟随。验收用 16.2 → 16.3，包括同一 XHTML 内切换、小节跨页、侧栏宽度引发重排、切到另一册后的请求与缓存归属。WPS 页码可作可见位置提示，章节身份使用 EPUB 内部路径与锚点。

本轮验证范围为单个 WPS Windows 版本和单份 EPUB。临时注册已撤销，仓库只更新本交接文档。EPUB 产品侧栏、章节问答和自动跟随尚未实现。 [WPS 任务窗格接口](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/jsapi/addin-api/Application/member/CreateTaskpane) · [WPS 加载项开发说明](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/wps-integration-mode/wps-addin-development/wps-addin-development-instructions)

### 续测：书签跳转与粘贴选区定位

仍用《领域驱动设计》和 WPS `12.1.0.30321`。侧栏打开时全书为 800 个显示页。

| 用例 | 真机结果 |
|---|---|
| 侧栏调用 16.2、16.3 的 `Outline.DoAction()` | 两个书签都报告 `PageIndex=496`，调用后都到第 497 显示页，正文为「第四部分 战略设计」开头。WPS 自带目录点击 16.2 也落到该页。直接跳转到第 653、657 显示页才分别看到 16.2、16.3 标题 |
| 从 16.2、16.3 分别复制并粘贴真实选区 | 每段归一化后为 41 个字符。分别在原 EPUB 全书正文中只命中一次，匹配到 16.2 和 16.3，对应目录锚点 `#bw187` 和 `#bw188` |
| 多处命中和零命中 | 短词「模型」命中探针划分的 182 个目录分段。书中不存在的测试串命中 0 个分段 |

首版可在用户主动粘贴引用后，在当前书内按章节锚点索引做本地精确匹配。唯一命中时提示章节并让用户确认使用范围，多处命中时仍由用户选章，零命中时保留原引用供提问。匹配用归一化文本，展示和提交保留原文。探针按目录标题聚合用于验证，产品应使用 EPUB 内部路径和锚点区分同名章节。这个入口可辅助定位引用来源。翻页自动跟随和「返回 WPS 对应小节」仍缺乏可靠位置映射。

源 EPUB 只读，粘贴文本只经过本机回环服务，日志只保留字符数、命中次数和章节标题。临时书籍文本、探针服务和注册项已清理。

## TXT、MOBI 和混排 PDF 补测结论

- **TXT 可沿用 Writer。** 真机验证 `redis.txt` 选「WPS 文字」后，现有 Absorb 能采集引用，`Range().Text` 也能读取正文。TXT 全文问答和 WPS 表格打开 TXT 的路径需要单独验收。
- **MOBI 暂定为手动复制输入。** 两本真实样本进入 WPS 阅读器，原生选区和正文接口没有返回内容。PDF 已打开的探针窗格能随文档切换保留，但 MOBI 本身未出现探针 Ribbon，《Go 并发编程实战课》冷启动也未出现。在验证可部署的入口和本地 MOBI 章节提取前，暂不列入原生侧栏或章节解读支持范围。MOBI 冷启动的候选 `type="mobi"` 未验证，准备该额外对照的组合命令被执行策略拒绝。
- **混排 PDF 优先修正来源归属，再接逐页 OCR。** 实测同一份 PDF 的第 1 页有文字层，第 2 页为空，但文档级字数仍为正数。后续应逐页判断并向用户标明实际覆盖页。更重要的是，在第 1 页选区后翻页，或者再框选第 2 页扫描图像，WPS 仍返回第 1 页的原选区。文本范围对象提供 `pageIndex` 字段。实现前复核其基准和双页、连续滚动、跨页选区语义，明确采样到的范围属于哪一页。不能确认来源或选区仍为旧页时，应提示重新选择，避免把旧文送入当前页问答。

样本、计数及冷热启动的范围记在[真机测试矩阵](wps-real-document-test-matrix.md)。本轮为读取能力和交互补测，未修改实现。

## WPS PDF 选区右键菜单只读探针

Windows WPS `12.1.0.30321`，使用截图中的《数据库索引设计与优化》PDF，停在印刷页 2（WPS 第 27/322 页）。启用 PDF「选择」工具，高亮页眉书名并在选区内实际右键。临时 `type="pdf"` 加载项只读取命令栏和控件属性，并尝试注册事件。探针使用本机回环记录菜单名称、控件标签和事件计数。

| 验证项 | 真机结果 |
|---|---|
| `Application.CommandBars` | 右键前后均为 29 项，其中 28 项为弹出菜单。`ActiveDocument.CommandBars` 和全局 `CommandBars` 均为 `undefined`。按 `Text`、`文本`、`ContextMenuText`、`ContextMenuPdfText` 查询均未命中。 |
| 选区右键菜单是否可辨认 | 定时采样覆盖菜单展开期间，28 个弹出菜单中有 26 个包含控件，累计读到 169 个控件标签。展开前后的菜单数和标签对照结果一致。`ViewportNone` 包含「字数统计」和「添加书签」等重叠项，也包含截图菜单里没有的「页面属性」「打印」等项。`FreeTextSelectionMenu` 仅有两个控件。没有找到包含截图菜单各项特征的命令栏，现有结果不足以定位可追加按钮的目标。 |
| `WindowBeforeRightClick` | `Application.ApiEvent.AddApiEventListener` 立即抛出 `WindowBeforeRightClick is not a valid event name.`。高亮内容后实际打开了 WPS 原生右键菜单，回调计数保持 0。对照事件 `WindowSelectionChange` 也在注册时被当前 PDF 宿主拒绝。 |

当前版本继续使用顶部「Absorb → 解释选区」。若再接原生右键入口，需要先确认 WPS PDF 专用的菜单标识或扩展 API，然后验证菜单追加和点击回调。此结论限上述桌面版本与样本。 [WPS CommandBars 对象](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/jsapi/kso/CommandBars/obj) · [WPS 文字事件](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/jsapi/addin-api/event/wps-event)
