# Absorb × WPS Writer PoC

独立预研工程，验证 WPS 加载项能否可靠获取文档上下文并接入 Absorb 本机桥。

**不修改** Absorb 核心业务代码。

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

1. 启动 Absorb 桌面端或 `make run-cli`（会写入端口文件）。
2. 打开 Task Pane：自动经 `Application.FileSystem` 读  
   `%APPDATA%\absorb-agent\bridge.port`（桌面）或  
   `%APPDATA%\absorb-agent\data\cli.port`（CLI），再 `/health` 验活。  
   - 桌面：JSON `service=absorb-agent && ok`  
   - CLI：兼容纯文本 `ok`（仅本 PoC 客户端）
3. 选中文字后点「解释选区 → Absorb」（无端口手填）。

实现：`js/bridge/port-discovery.js` + `absorb-client.js`。  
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
