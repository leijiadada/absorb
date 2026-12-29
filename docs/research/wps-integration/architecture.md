# 推荐架构（P0 → MVP）

## 结论先行

WPS 只作为**新的上下文采集入口**，不另建一套 AI 问答系统。

```text
┌─────────────────────────────────────────────────────────┐
│  WPS Writer                                              │
│  ┌──────────────┐   CreateTaskPane    ┌───────────────┐ │
│  │ Ribbon Host  │ ──────────────────► │ Task Pane     │ │
│  │ (main.js)    │   PluginStorage      │ (轻量 UI 或    │ │
│  │ Doc Reader   │ ◄────────────────── │  适配后 Sidepanel)│
│  │ Event Watch  │   version+context    └───────┬───────┘ │
│  └──────────────┘                              │         │
└────────────────────────────────────────────────┼─────────┘
                                                 │ HTTP
                                                 ▼
                                    ┌────────────────────────┐
                                    │ Absorb Desktop / CLI   │
                                    │ bridge.port 动态发现    │
                                    │ POST /api/ask (SSE)    │
                                    │ knowledge / document   │
                                    └────────────────────────┘
```

## 组件职责

| 组件 | 职责 | 不做 |
|---|---|---|
| **WPS Adapter（加载项）** | Ribbon、Task Pane、选区/全文读取、事件、文档身份、主动触发发送 | 不跑 LLM；不持久化全文到云 |
| **Context Bridge** | `PluginStorage` 传递上下文与 pending action；版本号轮询 | 不假定 `postMessage` |
| **Absorb Task UI** | 展示对话、触发 ask、显示结果 | P0 用轻量页；MVP 评估复用 sidepanel |
| **Absorb Backend** | 既有 `/api/ask`、知识召回、会话 scope | 不因 WPS 分叉新 Agent |

## 为何需要独立 WPS Adapter

浏览器扩展依赖 `chrome.tabs` / `chrome.storage` / Native Messaging / 页面脚本注入。WPS Chromium 任务窗格**没有**这些 API。

因此：

- **不能**把现有 `extension/sidepanel` 原样塞进 Task Pane（方案 A 需适配层）。
- **应该**有清晰的 Adapter：采集 WPS 上下文 → 映射为既有 `InvocationInput`。

## 通信机制（推荐）

1. **加载项内（Ribbon ↔ Task Pane）**  
   - 官方：`Application.PluginStorage`（简单类型；JSON 先 stringify）  
   - 备选：`CreateDataBuffer`（大二进制；P0 后验证）  
   - **不**优先依赖跨页 `postMessage`（需实测才启用）

2. **加载项 → Absorb**  
   - 与扩展相同：本机 `http://127.0.0.1:<bridge.port>`  
   - 无 Cookie / Bearer；桥仅绑定本机（契约见 `internal/chat/handler.go`）  
   - 扩展经 Native Messaging 发现端口；WPS 需 **读数据目录 `bridge.port`**（`Application.FileSystem` 或用户粘贴）— PoC 暂用手输端口

## 前端复用策略

| 方案 | P0 | MVP 建议 |
|---|---|---|
| A. 直接加载现有 sidepanel | **不可行**（`chrome.tabs` / `storage` / `scripting` / NM） | 抽 `net.js` 桥发现 + `render.js` 等，替换采集层 |
| B. 轻量独立 Task Pane | **P0 采用**（`integrations/wps-poc`） | MVP 再并入共享 UI 包 |

问答 UI 仅在 `extension/sidepanel/`；`frontend/` 仅为状态/模型/设置。

## 文档隔离

- Scope 键：复用 `store.ScopeID(url)`  
- WPS URL 约定：`wps://document/<stableId>`  
- `stableId`：路径/名称哈希（见 PoC `buildDocIdHint`）；保存后路径变化需在 MVP 处理  
- 切换文档：`WindowActivate` + 重读 `ActiveDocument`，禁止沿用上一文档 `pageMd` 缓存
