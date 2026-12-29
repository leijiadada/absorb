# Absorb × WPS Writer PoC（预研冻结）

> **产品主线已迁至 [`integrations/wps/`](../wps/)。** 本目录保留预研探针、测试文档与历史联调脚本；新功能优先落正式包。

独立预研工程，验证 WPS 加载项能否可靠获取文档上下文并接入 Absorb 本机桥。

## 环境

| 项 | 本机已记录值（预研启动时） |
|---|---|
| OS | Windows 10/11 |
| WPS | `12.1.0.29690`（个人版，InstallRoot `D:\WPS Office\12.1.0.29690`） |
| Node | 24+ |
| 工具链 | `wpsjs@2.2.3` |
| Vite debug 端口 | **3890**（`package.json`；ribbon 回退 URL 已对齐） |

> 官方 publish.xml 文档写「企业版」分支；个人版 ≥ `12.1.0.16910` 已支持 `wpsjs debug`（见 wpsjs changelog）。正式部署仍需在目标发行版实测 publish。

## 快速开始

```bash
cd integrations/wps-poc
npm install
npm run debug
```

`wpsjs debug` 会启动本地静态服务并拉起 WPS；Ribbon 出现 **Absorb PoC**。

调试主网页：在 WPS 中 `Alt+F12`。Task Pane 内可按 F12。

## Ribbon 能力

| 按钮 | 行为 |
|---|---|
| 打开 Absorb | 创建/切换右侧 Task Pane |
| 解释选区 | 读取选区 → PluginStorage → 通知侧栏 |
| 理解全文 | 读取全文 → 通知侧栏（不自动调 LLM） |
| 开始/停止选区监听 | `WindowSelectionChange` |
| 读取探针 | Text / WordOpenXML / 段落摘要写入探针区 |

## 与 Absorb 联调

1. 启动 Absorb 桌面端或 `make run-cli`（写入 `bridge.port`/`cli.port` + **`bridge.token`**）。
2. 打开 Task Pane：自动读端口文件 → `/health` → 读同目录 `bridge.token`，请求带  
   `Authorization: Bearer` / `X-Absorb-Bridge-Token`。
3. 选中文字后点「解释选区 → Absorb」。

实现：`port-discovery.js` + `auth.js` + `absorb-client.js`；事件由 Ribbon 宿主注册，PluginStorage 只传小型引用。  
请求映射：`selectedText→context.text`，`fullText→context.pageMd`，`url=wps://document/<id>`。

## 目录

```text
integrations/wps-poc/
├── ribbon.xml / manifest.xml / main.js
├── js/
│   ├── ribbon.js
│   ├── taskpane.js
│   ├── document/   # 选区、全文、OpenXML、事件
│   └── bridge/     # PluginStorage + 端口发现 + Absorb HTTP 客户端
├── ui/taskpane.html
└── test-documents/
```

## 已知边界（代码层假设，以实测报告为准）

- Task Pane 与 Ribbon 宿主为**不同网页上下文**；跨页通信用 `PluginStorage`，不用假定 `postMessage`。
- 现有 Absorb 扩展侧栏强依赖 `chrome.*`，本 PoC 使用**轻量独立页**优先验证链路。
- `DocType` 目前仅 `web`/`pdf`；WPS 暂经 `pageMd` + `wps://` URL 复用问答通道，正式 MVP 再评估 `docType=wps`。
