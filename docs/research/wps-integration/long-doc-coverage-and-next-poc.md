# WPS PoC 对「长文档阅读解答」能力的覆盖审计与后续预研

- 日期：2026-12-14
- 范围：`integrations/wps-poc/`（源码） × `extension/sidepanel/` + `extension/grab.js` + `extension/pageconvert.js`（浏览器扩展基准） × 本目录既有研究报告
- 结论：**未完全覆盖**。当前 PoC 只实现了「硬截断的平文本整页灌入」这一最简形态，能证明链路可达，但不具备扩展在长文档上的结构保真、分块检索、证据回指、知识闭环等能力。整体与既有研究一致：**CONDITIONAL GO，长文档质量（R4–R6）仍是最大剩余风险**。
- 本文先出文档、不改代码；「后续预研」一节给出可在 WPS JSAPI 环境落地的验证任务与判定标准。

---

## 1. 基准：扩展的「长文档阅读解答」到底有哪些能力

扩展本身不做 AI 生成，它是采集端 + 渲染端，问答/提取在 Go 本机桥。拆成四层：

### 1.1 采集与转换（决定长文档信息保真度）

| 能力 | 扩展实现 | 关键位置 |
|---|---|---|
| 划词选区 + 所在段落 | `grabContextInPage()`，非完整句向上取所在段，超 1200 字截取前后各 300 字 | `extension/grab.js:211-256` |
| 整页正文三级降级 | Defuddle → 常见选择器 → 选区向上找 >2000 字块，`content>500 且 >正文 5%` 才认 | `extension/grab.js:80-140` |
| 标题 / 章节路径 / meta | `document.title` + 选区锚点回溯最近 H1→H3（最多 3 级）+ description | `extension/grab.js:39-70` |
| HTML → Markdown 结构保真 | 标题 `#`~`######`、管道表（含 colspan/rowspan 填充）、列表（含 start/嵌套）、`<pre>` 代码块、图片占位 + Manifest | `extension/pageconvert.js:139-335` |
| 噪声剪枝 | 负选择：hidden / display:none / visibility:hidden，computed 兜底 | `extension/html-pruner.js:45-125` |
| 截断 | 扩展 100K 字符 + Go 端 30K rune 二次截断 + prompt 头部 6K rune | `extension/grab.js:11,172-177`、`tool/pageretriever/pageextract.go:27-29,158-164`、`internal/chat/prompt.go:338` |

> 重要事实：扩展端**也不做语义分块**。它是「结构保真转换 → 单一字符串 → 截断 → prompt 头部注入」，更深的检索靠后端工具 `expand_context`。所以 WPS 要对齐的不是「分块算法」，而是**结构保真 + 截断策略 + 后端可检索**这套组合。

### 1.2 问答链路

| 能力 | 扩展实现 | 关键位置 |
|---|---|---|
| `/api/ask` SSE 流式 | reasoning/token/session/phase/ask_user/associations/done/error 八类事件 | `extension/sidepanel/js/net.js:167-322` |
| 多轮 sessionId | 会话对象持有，首轮回填、追问复用，50 轮软提示新建 | `extension/sidepanel/js/state.js:204-218`、`conversation.js:299-301,348,808-836` |
| 停止生成 | 本地 abort + `POST /api/cancel` | `conversation.js:506-516`、`net.js:136-149` |
| 流式渲染 | 80ms 合帧、思考块折叠、智能粘底、终帧才做高亮 | `conversation.js:210-504` |
| 引用 evidence | `context.quotes[{text,paragraph,pageContext,url,pageMd}]` + `quoteTexts[]` → 后端 `<reference_material>`，UI quote chip「保留证据」 | `net.js:171-218`、`knowledge.js:342-361` |
| HITL 追问卡片 / 断流重试 / 连接重试 | `ask_user` → `/api/ask/answer`；半截回答手动重发；连接类错误 3 次退避 | `conversation.js:469-806`、`net.js:87-121,324-384` |

### 1.3 文档处理（长文档专用）

| 能力 | 扩展实现 | 关键位置 |
|---|---|---|
| PDF 文档类型识别 + 服务端提取 | `docType` 注册表当前仅 `pdf`；`/api/page/prepare` 最长 10 分钟；返回 `documentId/charCount/truncated/suggestions` | `doccard.js:22-30,366-415`、`net.js:462-493` |
| documentId 透传问答 | 免重复提取 | `doccard.js:89-100`、`conversation.js:86-94` |
| 章节树建议问题 | 服务端双通道生成，≥2 条才渲染 | `doccard.js:265-280` |
| 保存知识 + 来源证据回链 | 每条回答可存，`buildSources()` 记 `sourceUrl/sourceTitle/quoteText` | `knowledge.js:265-325,342-361` |
| 文档状态机 / 字数 / 读取进度 | idle/reading/ready/error + 重试；charCount；步骤 1/2/3 | `doccard.js:111-120,175-182,206-262,291-301` |

### 1.4 可视化与富媒体（增强层）

Visual DSL（`:::absorb-visual` 容器 + callout/kv/timeline/tree/chart/diagram + mermaid 八种图）由 `skills/visual-explanation/SKILL.md` 触发，`visual/parser.js` + `renderer.js` 渲染，带消毒与失败降级；另有截图/上传/粘贴/页面配图自动提取/图表 PNG 三键导出。位置：`extension/sidepanel/js/visual/SPEC.md:1-243`、`renderer.js:13-211`、`figToolbar.js:17-162`、`image.js:19-665`。

---

## 2. PoC 覆盖度逐项判定

图例：✅ 已覆盖 ｜ ⚠️ 部分覆盖 ｜ ❌ 未覆盖 ｜ ⛔ 研究议程都尚未提出

### 2.1 采集与转换

| 能力 | 判定 | PoC 现状 | 证据 |
|---|---|---|---|
| 选区读取 + Start/End + 插入点判定 | ✅ | `readSelection` | `js/document/reader.js:16-65` |
| 全文读取（上限/哈希/耗时） | ✅ | `readFullText`，full 模式 100K 上限 | `reader.js:67-97,215` |
| 标题 / 章节路径 | ⚠️ | `readParagraphSummary` 只取前 20 段带 style，无 H1→H3 章节路径还原 | `reader.js:151-188` |
| HTML → Markdown 结构保真 | ❌ | `toLooseMarkdown` 仅去 `\u0007` + `\r` 切段，表格被压平、标题层级/列表/代码块全丢 | `reader.js:228-238` |
| WordOpenXML 结构探针 | ⚠️ | 能读 XML，但 heading/table/drawing 只作布尔 hint 进探针区，**从不进 ask payload**（契约明令禁止） | `reader.js:99-149`、`context-contract-v2.md:87-90` |
| 噪声剪枝 | ⛔ | `Range.Text` 无隐藏元素过滤概念；未列为预研项 | — |
| 截断状态回传 `partial` | ❌ | `fullTextTruncated` 算了但 `contentStatus` 从不发 `partial`，截断被静默吞掉 | `reader.js:222`、`absorb-client.js:69` |
| 大文本通道 | ⚠️ | 只有 PluginStorage 写入失败的被动 slim 降级（全文整段丢失），上限未实测；`CreateDataBuffer` 未深入 | `js/bridge/context.js:41-65`、`api-capability-matrix.md:18-19` |
| 语义分块 / 章节索引 | ❌ | 无。唯一 `slice` 是硬截断 | `reader.js:79,130,215` |

### 2.2 问答链路

| 能力 | 判定 | PoC 现状 | 证据 |
|---|---|---|---|
| `/health` 探测 + 端口 | ⚠️ | 有探测，端口手输/缓存，无 SW 自动发现、无服务身份校验 | `absorb-client.js:39-53`、`architecture.md:55` |
| SSE 流式 token/session/error/done | ✅ | 对齐扩展 `net.js` | `absorb-client.js:86-206` |
| 停止生成 + `/api/cancel` | ✅ | `AbortController` + `/api/cancel` | `absorb-client.js:208-225` |
| 多轮 sessionId | ⚠️ | 代码层有复用，但仅 Task Pane 页面内存、无会话列表/持久化；实测仅单轮 | `taskpane.js:2,125-128`、`ask-poc-result.md:4` |
| 引用 evidence | ❌ | payload 无 `context.quotes` / `quoteTexts` 结构；SSE 无 evidence 分支；回答纯文本覆盖渲染 | `absorb-client.js:55-84,98-118`、`taskpane.js:122` |
| 断流重试 / 连接重试 / phase | ❌ | 无 | `absorb-client.js:98-121` |
| HITL 追问卡片 | ❌ | 无（研究认为 MVP 不做） | `implementation-roadmap.md:14-21` |
| 流式富渲染（Markdown/高亮/粘底） | ❌ | `setText(answerBox, full)` 纯文本 | `taskpane.js:122` |

### 2.3 文档处理

| 能力 | 判定 | PoC 现状 | 证据 |
|---|---|---|---|
| 文档类型识别 + 服务端提取 | ❌ | payload 写死 `documentType="docx"`；后端 DocType 仅 web/pdf；`/api/page/prepare` 仅 pdf | `reader.js:199`、`FULL-REPORT.md:106-108` |
| documentId 透传 | ❌ | `page.documentId=""`，docx 不走 prepare 轮 | `absorb-client.js:80`、`context-contract-v2.md:31` |
| 章节树建议问题 | ❌ | 无 | — |
| 保存知识 + 证据回链 | ❌ | PoC 无（研究列为 PR-WPS-6，MVP 不做） | `FULL-REPORT.md:316` |
| 文档身份稳定（scopeUrl/instanceId/documentKey） | ❌ | 仅弱哈希 `wps://document/<hash>`，未保存文档 `untitled-<timestamp>` 每次变导致 Scope 漂移 | `reader.js:253-258`、`document-identity-design.md:24` |
| 富文档测试集（页眉/脚注/公式/修订/长篇） | ❌ | 仅 `01-mixed-probe.docx`(172 字符) + `wpsDemo.docx`；`06-large.docx` 等建议样本未创建 | `document-extraction-benchmark.md:11`、`TEST_CASES.md:7-16` |
| 多实例 / 另存为 / 切换文档缓存隔离 | ❌ | 未压测；研究明确「切换文档禁止沿用上一文档 pageMd」 | `document-identity-design.md:24-28`、`architecture.md:68-71` |

### 2.4 增强层

| 能力 | 判定 | 说明 |
|---|---|---|
| Visual DSL / mermaid / 图表导出 | ❌ | PoC 纯文本侧栏，无渲染器；且 `chrome.*` 不可嵌，需 UI 核抽离（`FULL-REPORT.md:97-99`） |
| 图片读取 / 截图 / 页面配图 | ❌ | reader 只读文本，无 `InlineShapes`/`Shapes` 提取（`api-capability-matrix.md:38` 信息不足） |
| 关联旧知识 `/ associations` | ⛔ | PoC 无；研究有 PR-WPS-6 但未深化协议 |
| 事件监听 | ⚠️ | 仅 `WindowSelectionChange` / `WindowActivate`，且只写本地状态不触发提问（符合预期）；`ContentChange`/`DocumentOpen`/`DocumentAfterSave` 等未实测 | `events.js:70-99`、`api-capability-matrix.md:45-49` |

### 2.5 汇总

- **已覆盖**：选区/全文读取、OpenXML 探针、稳定-ish URL、Text→宽松 Markdown、payload 基础映射、`/api/ask` SSE 主链路 + cancel、PluginStorage 跨页、被动降级、选区回退、基础多轮（内存）、执行面探针。
- **部分覆盖**：结构保真（仅布尔 hint）、多轮（无持久化）、大文本（被动降级）、contentStatus（缺 partial）、表格（被压平）、探针展示（无大纲）。
- **未覆盖**：结构转换器、分块/章节索引、evidence 引用、docType=wps/docx、三层文档身份、大文档实测与测试集、富渲染、知识闭环、可视化、图片、更多事件。

**一句话**：PoC 回答了「能不能把 WPS 文档文字送进 Absorb 拿到回答」——能；但没有回答「长文档能否读得全、读得准、可追溯、可追问」。

---

## 3. 为什么这些差距对「长文档」尤其关键

1. **结构丢失在长文档被放大**：短样本（172 字符）压平无所谓；50 页含标题层级/表格/脚注的文档，`toLooseMarkdown` 会把章节结构和表格语义全部抹掉，直接命中 R4/R5/R6（`FULL-REPORT.md:271-282`）。
2. **100K 硬截断 + 无 partial 回传**：超长文档静默丢尾，用户和模型都不知道被截断，答案可能只覆盖前半本。
3. **无 evidence**：长文档问答最核心的信任机制是「答案能指回原文」，PoC 连协议字段都没有。
4. **身份漂移**：未保存文档每次生成新 ID，追问/保存知识无法稳定关联到同一篇（长文档往往边写边问）。

---

## 4. 后续预研方案（POC 继续，按优先级）

> 原则：先补「读得全 + 读得准 + 可追溯」这三件长文档刚需，再谈富 UI。全部可在 `integrations/wps-poc/` 内独立验证，不依赖 Absorb 核心改造。每项给出验证方法与**判定标准**。

### POC-L1：结构保真转换（OpenXML → 结构化 pageMd）— 最高优先级

- **目标**：把 WPS 的 `WordOpenXML` 转成保留 H1–H6、表格、列表、代码块的 Markdown，替换 `toLooseMarkdown`。
- **方法**：在 Task Pane / Ribbon 宿主用 `DOMParser` 解析 `doc.WordOpenXML`；对照 `extension/pageconvert.js:139-335` 的标题/管道表/列表逻辑写 `js/document/openxml-to-md.js`；用 `01-mixed-probe.docx` 的结构提示做断言。
- **判定**：标题层级、表格行列数、列表缩进三项在转换结果中可机器校验；转换后文本送 `/api/ask`，能正确回答「文档里有几个章节 / 某表格某单元格的值」。
- **依据**：`context-contract-v2.md:89-90`、`document-extraction-benchmark.md:44-51`、`implementation-roadmap.md:18`。

### POC-L2：大文档通道压测 + partial 回传

- **目标**：确定 PluginStorage 大字符串上限，验证 `CreateDataBuffer` 作为备选通道；让截断显式可见。
- **方法**：构造 10K/50K/100K/500K 字符样本，逐档写 PluginStorage 记录成功/失败阈值；若 `CreateDataBuffer` 可用则测其尺寸与跨页读取；把 `fullTextTruncated` 映射为 `contentStatus:"partial"` 并在侧栏显式提示。
- **判定**：给出 PluginStorage 实测上限数字与降级曲线；超限时用户/模型能看到 partial 标记而非静默丢尾。
- **依据**：`context.js:41-42`、`api-capability-matrix.md:18-19`、`context-contract-v2.md:84`、`FULL-REPORT.md:248`。

### POC-L3：章节索引 / 轻量分块（对齐后端可检索）

- **目标**：为超长文档建立章节索引，让问答能定位到局部而非只靠 prompt 头部 6K。
- **方法**：基于 L1 的结构化 Markdown 抽取标题行生成 `{title, start, end}` 章节表；探索向 Absorb 传 `scopeUrl#anchor` 或分段请求（需与后端确认是否已有 `expand_context` 可复用，避免重复造轮子）。
- **判定**：能回答「第 N 章讲了什么」且位置正确；确认复用后端工具还是需新增轻量接口。
- **依据**：`document-extraction-benchmark.md:55-57`（"分块、章节索引、上限截断"）、`internal/chat/prompt.go:338`。**注意**：扩展端本身不分块，此项须先确认后端现状再定范围。

### POC-L4：长文档测试集与性能基线

- **目标**：把「172 字符不可推断长篇」的缺口补上。
- **方法**：按 `TEST_CASES.md:9-16` 创建 `02-headings / 03-table / 05-textbox-image / 06-large(>50 页)` 等 docx；用 `scripts/com-extract-benchmark.ps1` 和 Task Pane `probe` 各跑一遍，记录字符数、XML 体积、耗时、结构还原率。
- **判定**：至少 4 类样本有可复现基准；长文档读取耗时在可接受范围并写入报告。
- **依据**：`document-extraction-benchmark.md:11,55-57`、`TEST_CASES.md:7-16`。

### POC-L5：evidence 回指协议（新空白，需先确认后端）

- **目标**：让回答能指回原文，建立长文档问答的信任链。
- **方法**：先查后端是否已有 `<reference_material>` 渲染与 `context.quotes`/`quoteTexts` 约定（`net.js:171-218`）；在 PoC payload 补 `paragraph/pageContext` 与 quote 结构；SSE 增加 evidence 解析与侧栏引用区展示。
- **判定**：回答中能点击引用跳回 WPS 文档对应段落（`Start/End` 定位，P1 范围）。
- **依据**：这是**代码与研究双重空白**——全部 17 份研究 md 未出现 evidence 概念，需作为新预研项立项。

### POC-L6：文档身份稳定化

- **目标**：修复未保存/另存为/多实例导致的 Scope 漂移。
- **方法**：每个 Task Pane 实例生成 `instanceId`；用标题 + 内容哈希而非纯时间戳做未保存文档标识；切换文档时强制换 `url` 并清 `pageMd` 缓存。
- **判定**：未保存文档追问 ID 稳定；同路径双开各自隔离；切换文档不串上下文。
- **依据**：`document-identity-design.md:24-28,84-89`、`architecture.md:68-71`。

### POC-L7：docType=wps 来源标注（低成本、防止误判）

- **目标**：避免 WPS 纯文本被后端当 HTML 网页处理。
- **方法**：payload 增 `sourceType:"wps"` / `docType:"docx"` 标注（改 PoC 即可），并向后端提 `docType=wps` 需求；不落后的情况下在 prompt 注入「WPS 文档正文」说明。
- **判定**：后端日志/回答能区分来源；无「网页专属」逻辑误触发。
- **依据**：`context-contract-v2.md:65-76`、`implementation-roadmap.md:29`。

### 暂不做（明确边界）

可视化 DSL / mermaid（`FULL-REPORT.md:97-99` 需 UI 核抽离）、图片 OCR/公式（`implementation-roadmap.md:14-21`）、HITL 追问、知识关联深度集成——均超出当前「长文档读得准」的预研范围，列为 MVP 之后。

---

## 5. 建议的预研顺序与门槛

```
L1 结构保真 ──> L3 章节索引 ──> L5 evidence
     │                              │
     └──> L2 大文档通道 <────────────┘
              │
     L4 测试集（贯穿，先建样本）
              │
     L6 身份稳定 / L7 docType（可与 L1 并行，低耦合）
```

- **第 1 批（必做）**：L4 建样本 → L1 结构转换 → L2 通道压测。这三项决定「能不能读得全、读得准」。
- **第 2 批（取决于第 1 批结果）**：L3 章节索引、L7 docType 标注。
- **第 3 批（需后端配合确认）**：L5 evidence、L6 身份稳定。
- **进入 MVP 的门槛**：L1 三项结构断言通过、L2 给出实测上限且不静默丢尾、L4 长文档可读且性能可接受。任一不过，长文档质量风险（R4–R6）不解除，维持 CONDITIONAL GO。

---

## 6. 与既有研究的关系

- 本文不推翻 `FULL-REPORT.md` 的 CONDITIONAL GO，而是把其中「长文档质量」一支展开为可执行的 POC 清单。
- 与 `p0.5-review.md:41-48` 的阻塞项一致：结构丢失（低→MVP1）、未保存/多实例 scope（中）、富文档测试集缺失均在此落地为 L1/L6/L4。
- 与 `implementation-roadmap.md` 的 PR-WPS-4/5/6 对齐：L7 ≈ PR-WPS-4 前置，L1 是 OpenXML 转换的 POC 形态，知识关联（PR-WPS-6）暂不做。
- **新增一项既有研究没有的预研**：L5 evidence 回指（代码与研究双重空白），建议补入风险登记与 roadmap。

---

## 7. 实跑回填（2026-12-14，真实电子书库）

> 用本机真实文档库 `D:\lj\电子书`（135 个 PDF/EPUB）执行第 1 批预研的 L4 基准与 L1 结构保真转换。全部只读源文档，产物落在 `artifacts/`。

### 7.1 素材现状（L4 基准）

扫描脚本 `integrations/wps-poc/scripts/longdoc-scan.py`，`pdftotext` 抽样每本第 3/10/30/60 页判文本层，结果（`artifacts/longdoc-scan.json`）：

| 类别 | 数量 | 说明 |
|---|---|---|
| PDF 文本层良好 | 57 | 可直接抽取，如 kubernetes权威指南第5版（991 页） |
| PDF 混合层 | 26 | 部分页扫描图，需 OCR 补 |
| PDF 扫描版 | 30 | 无文本层（如 Go程序设计语言 302 页仅换页符），**当前链路不可读** |
| PDF 其他 | 2 | 加密/异常 |
| EPUB | 20 | 文本层完好，结构最丰富 |

**关键发现 1**：`D:\lj\电子书` 无 docx，恰好覆盖既有研究「富文档测试集缺失」的空白，但格式是 PDF/EPUB 而非预研设计的 docx。后端 `/api/page/prepare` 当前**仅支持 PDF**（`pkg/document/extract/extract.go:6-8` 注释明确 docx 是「未来接入」），且需 HTTP URL——本地 EPUB/PDF 无法直接进问答链路。PoC 走 `pageMd` 直传的价值因此被坐实。

**关键发现 2**：结构最丰富的样本是 EPUB「图灵程序设计丛书·大规模数据处理」（采样 40 章即 2288 标题 / 148 表格 / 516 列表 / 238 万字符）。其 XHTML 章节与 WordOpenXML 同为 `h/table/list/pre` 树，可先作 L1 算法验证，再等价映射到 WPS。

### 7.2 L1 结构保真转换器：验证通过

- 实现：`integrations/wps-poc/js/document/structured-to-md.js`（纯函数，DOM-like 树 → 结构化 Markdown，与 `extension/pageconvert.js` 同构）。
- 真实输入：`scripts/extract-xhtml-tree.py` 从上述 EPUB 抽取 `part0001.xhtml`（349,735 字符）成节点树（`artifacts/xhtml-tree.json`，911KB）。
- 断言：真实节点树共 h1×20 / h2×90 / h3×150 / table×20 / img×119 / pre×112。
- 结果（`artifacts/l1-conversion-report.json`）：**11/11 断言 PASS**——

| 断言 | 期望 | 实测 | 结果 |
|---|---|---|---|
| h1 / h2 / h3 | 20/90/150 | 20/90/150 | PASS |
| table | 20 | 20 | PASS |
| img | 119 | 119 | PASS |
| code block | 112 | 112 | PASS |
| 标题行 / 管道表 / 代码块围栏 / 列表标记 | — | 均存在 | PASS |
| 100K 截断 + 显式标记 | truncated | 100,009 字符带「已截断」 | PASS |

全量转换 259,338 字符结构无损；100K 上限时按扩展同款策略截断并标记。

### 7.3 实跑暴露并当场修复的两个缺陷

1. **网页布局表格启发式误杀文档表格**：`pageconvert.js:169-182` 的「>50% 单元格含 `<p>` 即判布局表格回退散行」是为网页调的；EPUB/WordOpenXML 的 `<td>`/`<w:tc>` 内**天然**包 `<p>`/`<w:p>`，实测 20 个真表格只剩 13 个。修复：给转换器加 `assumeStructured` 开关，文档源关闭该判定（`structured-to-md.js` renderPipeTable）。
2. **统计字段命名不一致**：`stats.images/codeBlocks` 与返回体 `imageCount/codeBlockCount` 不统一导致验证脚本 TypeError；已统一为 `images/codeBlocks/images`。

> 这两条是「从网页算法移植到文档场景」的典型坑，也印证了 `FULL-REPORT.md:97-99`「前端不能原样嵌 sidepanel、须做 WPS Adapter」的判断。

### 7.4 对覆盖度结论的影响

- L1（结构保真）预研目标达成：算法层已证可在真实长文档上无损保留标题/表格/列表/代码块/图片结构。仍需补的一步是**WordOpenXML → 同构节点树的 DOMParser 适配**（本期用 EPUB XHTML 代替，因库内无 docx），以及接入 `reader.js` 替换 `toLooseMarkdown`。
- L4（测试集）达成：真实库提供了巨大规模与多样文本层样本；建议把上述 EPUB 章节节点树固化为一个标准夹具。
- L2（PluginStorage 大文本上限 / DataBuffer）尚未实测——需在有 WPS 运行时的环境用 `wpsjs debug` 跑，列为下一步。
- 覆盖度总判定不变：**未完全覆盖**；但 R4（结构丢失）从「信息不足」推进到「算法已验证、待 WPS 集成」。
