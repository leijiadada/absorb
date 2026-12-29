# WPS API 能力矩阵

图例：

- **文档依据**：官方文档或类型定义明确描述  
- **实测**：本机 WPS `12.1.0.29690` 上的运行结果  
- 状态：`通过` / `失败` / `有官方依据未实测` / `信息不足`

## 加载项与宿主

| API / 能力 | 官方依据 | 实测 | 限制 |
|---|---|---|---|
| 加载项 = Chromium 网页 + JS | [加载项概述](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/wps-integration-mode/wps-addin-development/addin-overview) | **通过（加载项已挂载）** | Win/Linux 适配；Mac 需单独验证 |
| `ribbon.xml` CustomUI | 开发说明 | **通过** | 截图见 `screenshots/01-ribbon-absorb-poc.webp` |
| `Application` / `wps` 根对象 | Application 对象文档 | 有官方依据；JS 窗格内调用待人工确认 | COM 侧对象模型可用 |
| `CreateTaskPane(url)` | Task Pane 概述 | **通过（人工截图）** | 见 `screenshots/03-taskpane-fulltext.png` |
| `GetTaskPane(id)` | Application 方法表 | 有官方依据；随打开复用 | 用 PluginStorage 存 ID |
| `PluginStorage` | PluginStorage 对象文档 | PoC 已用；大字符串上限未压测 | 仅简单类型；不持久化 |
| `CreateDataBuffer` | Application 方法表 | 信息不足 | 大文本备选通道，P0 未深入 |
| `ApiEvent.Add/Remove` | ApiEvent 对象 | 有官方依据未实测 | 网页关闭自动反注册；Remove 按事件名清全部回调 |
| `wpsjs debug`（个人版 ≥12.1.0.16910） | wpsjs changelog | **通过** | 已写 `publish.xml`，加载项 `isload=true` |
| `wpsjs publish` / publish.xml | 开发说明 | debug 模式通过；生产 publish **未测** | 文档写企业版分支；个人版正式分发需验证 |
| 旧 jsplugins.xml / oem.ini | 开发说明 | 不适用 | ≥12.1.0.16910 受限 |

## 文档 / 选区读取

| API | 官方依据 | 实测 | 预期用途 |
|---|---|---|---|
| `Application.ActiveDocument` | 常规 Application 成员 | **通过（COM）** | 当前文档 |
| `Document.Name` / `FullName` | Document 对象 | **通过（COM）** | 文档身份 |
| `Application.Selection` | [Selection](https://open.wps.cn/documents/app-integration-dev/wps365/client/wpsoffice/jsapi/wps/Application/member/Selection) | **通过（COM）** | 选区 |
| `Selection.Text` | 同上示例 | **通过（COM）** | 含段落 `\r`；表格含 `\u0007` |
| `Selection.Range` / `Start`/`End` | Range 对象 | **通过（COM）** | 位置；跨编辑稳定性未测 |
| `Document.Range().Text` | Range | **通过（COM）** | 全文纯文本；结构弱 |
| `Document.Paragraphs` | Document/Range | **通过（COM）** | 样本 Count=15 |
| `Document.WordOpenXML` | Document | **通过（COM）** | ~300× Text 体积；含 Heading/Table |
| `Range.WordOpenXML` | Range 属性表 | 有官方依据未实测 | 选区结构 |
| `Range.Tables` / `InlineShapes` | Range | 信息不足 | 表格已在 Text/XML 中间接观察到 |

## 事件（文字组件）

| 事件 | 类型 | 实测 | 备注 |
|---|---|---|---|
| `WindowSelectionChange` | 通知 | **通过（UI 显示监听中）** | 禁止自动 LLM |
| `WindowActivate` / `Deactivate` | 通知 | 有官方依据未实测 | 多文档切换 |
| `DocumentOpen` / `DocumentAfterClose` | 通知 | 有官方依据未实测 | 生命周期 |
| `DocumentChange` / `ContentChange` | 通知 | 有官方依据未实测 | 内容变更；勿与选区混用 |
| `DocumentAfterSave` | 通知 | 有官方依据未实测 | 路径/身份更新 |
| `AfterTaskPaneShow` / `Hidden` | 通知 | 有官方依据未实测 | 侧栏显隐 |

## Absorb 侧已核实（代码级，非 WPS 实测）

| 能力 | 位置 | 结论 |
|---|---|---|
| `/api/ask` 接受外部 context | `internal/chat/invocation.go` `ContextInput` | **可以**：`text`/`pageMd`/`url` 即可，无需扩展专用头 |
| 无 OAuth | 本机桥 | Task Pane `fetch` 本机即可；无 Cookie 依赖 |
| `DocType` | `internal/kind/doctype.go` | 仅 `web`/`pdf`；WPS 暂映射 pageMd 通道 |
| Scope 隔离 | `store.ScopeID` | 需稳定 URL；PoC 用 `wps://document/<id>` |
| 桌面 Vue 非问答 UI | `frontend/src/views/*` | 不能直接当 Task Pane |
| Sidepanel 依赖 chrome.* | `extension/sidepanel/js/*.js` | 不能原样嵌入 |

## 更新规则

每次 `wpsjs debug` 实测后，把对应行的「有官方依据未实测」改为「通过/失败」，并在 `poc-test-report.md` 附证据（截图路径、耗时、样例输出）。
