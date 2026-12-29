# WPS Task Pane E2E 联调报告（P0.5）

- 日期：2026-12-14（本机实测）
- 环境：Windows；WPS 个人版 **12.1.0.29690**；`wpsjs@2.2.3`；Vite debug **3890**（Task Pane 历史会话亦见 **3889**）
- Absorb：`absorb-cli --cli`，端口 **55478**（`%APPDATA%\absorb-agent\data\cli.port`）

> P0 结论见 [`FULL-REPORT.md`](./FULL-REPORT.md)，本文件仅增量记录 P0.5 闭环证据。

## 1. 文档读取执行面（任务一）

| 执行面 | 是否读文档 | 证据 |
|--------|------------|------|
| **Task Pane WebView** | 是 | `runtime-env.js` 探针；侧栏 JSON |
| **Ribbon 宿主页**（`index.html` → `main.js`） | 是 | Ribbon「解释选区」写入 `PluginStorage`；可选 `probe("ribbon")` |
| **加载项主入口** | 与 Ribbon 同页 | `main.js` 注入 `ribbon.js` + `reader.js` |
| **Windows COM** | 是（**不计入 Task Pane 验收**） | [`com-probe-result.json`](./com-probe-result.json)、[`artifacts/document-extract-benchmark-com.json`](./artifacts/document-extract-benchmark-com.json) |

### Task Pane JS API 探针（非 COM）

侧栏 **§2 执行环境** 在加载时调用 `AbsorbRuntimeEnv.probe("taskpane")`，典型字段：

```json
{
  "hostLabel": "taskpane",
  "executionSurface": "wps-jsapi-webview",
  "hasApplication": true,
  "jsApiSelection": {
    "ok": true,
    "apiPath": "Application.ActiveDocument + Application.Selection",
    "textLen": 40
  },
  "jsApiFullText": {
    "ok": true,
    "apiPath": "ActiveDocument.Range().Text",
    "textLen": 172
  }
}
```

持久化键：`PluginStorage.absorb_runtime_latest`、`absorb_runtime_env_log`（仅 WPS 内写入，**COM 探针不得写入**）。

### 截图

| 文件 | 说明 |
|------|------|
| [`screenshots/p0.5-taskpane-env-health.webp`](./screenshots/p0.5-taskpane-env-health.webp) | §1 `/health` OK + §2 执行环境 + §3 选区 JSON |
| [`screenshots/03-taskpane-fulltext.png`](./screenshots/03-taskpane-fulltext.png) | P0 全文预览（保留） |

## 2. 一键 Ask 闭环（任务二）

### 操作序列（本机 Computer Use + 人工等效）

1. Task Pane 端口 **55478** →「探测 /health」→ `OK`。
2. Ribbon 选项卡 **Absorb PoC** →「**解释选区**」（在 Ribbon 宿主读选区并 `publishContext`）。
3. Task Pane「**解释选区 → Absorb**」（**不自动**发 LLM；仅按钮触发）。
4. 侧栏 `askMeta` 显示 **「请求中…」→「完成 · sessionId=…」**；`answerBox` 出现流式汇总正文。

### 行为约束（PoC）

- 不监听选区自动提问（`WindowSelectionChange` 仅写 storage）。
- 不改写 `Document` / `Selection`（只读 API）。
- SSE：`token` / `session` / `error` / `done`；「取消请求」→ `AbortController` + `POST /api/cancel`。
- 侧栏失焦导致选区清空时：使用 **PluginStorage 上下文回退**（`taskpane.js`，Ribbon 已 publish 后有效）。

### 请求/响应归档

| 产物 | 路径 |
|------|------|
| 样例 payload | [`ask-poc-payload.json`](./ask-poc-payload.json) |
| CLI SSE 片段 | [`artifacts/wps-taskpane-ask-sse-sample.txt`](./artifacts/wps-taskpane-ask-sse-sample.txt) |
| P0 SSE 全文 | [`ask-poc-sse.txt`](./ask-poc-sse.txt) |
| 侧栏轨迹键 | `PluginStorage.absorb_last_ask_trace` / `absorb_ask_trace_log` |

### 网络失败

Absorb 未启动时：`AbsorbClient` 将 `Failed to fetch` 归类为 **offline**，侧栏提示连接 Absorb/检查端口（需在未启动 CLI 时复测截图，方法与 P0 相同）。

## 3. 与 P0 差异说明

| 项 | P0 | P0.5 |
|----|-----|------|
| Task Pane 内 `/api/ask` 按钮闭环 | 未截图钉死 | **已在本机完成** |
| `runtime-env` 区分 COM / Task Pane | 无 | **有** |
| `absorb-client` SSE/取消 | 简化版 | **对齐 extension `net.js`** |

## 4. 未在本轮执行的 E2E

- 多版本 WPS / 企业版 publish 安装链（见 [`publish-deployment-test.md`](./publish-deployment-test.md)）。
- 恶意网页浏览器实测盗读（脚本见 `integrations/wps-poc/scripts/bridge-security-probe.ps1`；浏览器 fetch 需另页）。