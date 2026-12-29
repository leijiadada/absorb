# PoC 测试报告

## 测试环境

| 项 | 值 |
|---|---|
| 日期 | 2026-12-14 |
| OS | Windows 10.0.26300 |
| WPS | 12.1.0.29690 个人版（x86） |
| 工具链 | wpsjs 2.2.3 · Node 24.12.0 · Vite 5.3.1 |
| PoC | `integrations/wps-poc` |
| 调试入口 | `npm run debug` → `http://127.0.0.1:3889/` |
| publish.xml | `%APPDATA%\kingsoft\wps\jsaddons\publish.xml`（已生成） |

## 用例结果

| ID | 用例 | 结果 | 证据 |
|---|---|---|---|
| PoC-01 | 加载项 debug 安装启动 | **通过** | `publish.xml` 指向 `absorb-wps-poc`；`authaddin.json` `isload=true` |
| PoC-01b | Ribbon 显示 Absorb 入口 | **通过** | 截图 `screenshots/01-ribbon-absorb-poc.webp`：选项卡 **Absorb PoC** + 五个按钮 |
| PoC-02 | Task Pane 打开轻量页 | **通过（人工）** | 截图 `screenshots/03-taskpane-fulltext.png`：右侧「Absorb × WPS PoC」 |
| PoC-02b | 完整 sidepanel 嵌入 | **否（设计结论）** | 扩展依赖 `chrome.*`，见代码分析 |
| PoC-03 | 选区读取 | **通过（COM + Task Pane 通路）** | COM：`com-probe-result.json`；Task Pane：**P0.5** `runtime-env` + [`wps-e2e-test-report.md`](./wps-e2e-test-report.md)（**COM≠Task Pane 验收**） |
| PoC-04 | 选区事件 JS 监听 | **通过（UI 显示监听中）** | 侧栏按钮为「停止选区监听」= 已 startWatch |
| PoC-05 | 全文 Text / OpenXML | **通过（Task Pane + COM）** | 侧栏 `pageMdPreview` 含标题/中英混排/表格「苹果」「香蕉」；COM 另证 OpenXML |
| PoC-06 | Absorb `/api/ask` | **通过** | CLI 桥 `55478`；WPS 形态 payload → SSE 完整回答；见 `ask-poc-result.md` |
| 部署 publish 正式包 | **未做** | debug 的 publish.xml 已写入；`wpsjs publish` 生产发布未跑 |

## COM 探针摘要（`01-mixed-probe.docx`）

> 说明：COM 与加载项 JS API 共用 WPS 文档对象模型；**不等于** Task Pane 网页上下文已实测。用于回答「文档能否被读」的能力边界。

| 指标 | 值 |
|---|---|
| fullTextLen | 172 |
| fullTextMs | 385 |
| xmlLen | 51749 |
| xmlMs | 36 |
| ratioXmlOverText | 300.87 |
| xmlHasHeading | true |
| xmlHasTable | true |
| selection | 首段文本 + Start/End |
| Text 中表格 | 单元格间出现 `\u0007` 标记 |

原始 JSON：[`com-probe-result.json`](./com-probe-result.json)

全文预览片段：

```text
Absorb WPS PoC 测试文档
第一章 普通正文
这是普通中文段落。This is an English sentence with 混合内容。特殊字符：①②③ — — …
…
列1\u0007列2\u0007…苹果\u0007香蕉…
```

## 安全观察

- 代码路径：事件监听只写 PluginStorage，不调用 ask。  
- 发送入口仅按钮。  
- 人工确认项仍开放（A12）。

## 剩余人工项

1. ~~打开 Task Pane / 读全文 / 选区监听~~ **已完成**  
2. ~~HTTP `/api/ask`~~ **已完成**（`ask-poc-result.md`）  
3. （建议）侧栏填 `cli.port` 点「解释选区 → Absorb」补 UI 截图  
4. 生产 `wpsjs publish` 安装/卸载  
5. 多文档窗口串线压测

## 工具链备注

- 首次 `npm install` 曾因 Node spawn 失败；重试 `npm install vite@5.3.1 wpsjs@2.2.3 wps-jsapi-declare` 成功。  
- WPS 进程以高完整性运行时，外部 UI 自动化无法点击 Ribbon（UIPI）。
