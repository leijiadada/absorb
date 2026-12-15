# 实施路线图（若进入 MVP）

## MVP 功能边界（建议）

**做：**

1. WPS Writer Ribbon 入口 + 右侧 Task Pane  
2. 解释选区 / 理解全文（用户主动触发）  
3. 多轮追问（复用 `/api/ask` sessionId）  
4. 文档 scope 隔离（`wps://document/<id>`）  
5. publish.xml 安装说明（目标 WPS 版本）  
6. 选区监听仅更新 UI 提示，不自动请求模型  

**不做（MVP）：**

- Excel / PPT  
- 写回批注 / 自动改写  
- OpenXML→完美 Markdown  
- 图片 OCR / 公式  
- 插件市场商业分发  
- 重构 RAG / Agent 核心  

## 架构改造点

| 模块 | 改动 | 优先级 |
|---|---|---|
| `integrations/wps-addon/` | 由 PoC 产品化（Adapter） | P0 |
| `extension/sidepanel` | 抽离「无 chrome 依赖」的 UI/net 核，供 Task Pane 复用 | P1 |
| `internal/kind.DocType` | 增加 `wps`/`docx` 并调整 prompt 来源文案 | P1 |
| `internal/document` | docx prepare/提取（当前 **仅 PDF** `localfile.go`）；不做则 WPS 持续 `pageMd` | P2 |
| `internal/chat` | 通常零改或极小改（识别 wps://、禁用无意义 `fetch_page`） | P1 |
| 端口发现 | Task Pane 读 bridge.port（FileSystem）或 Absorb 固定本地发现协议 | P1 |
| 知识关联入口 | 复用既有 retrieval；WPS 仅换 context | P2 |

## 建议 PR 拆分

1. **PR-WPS-0** 本预研：`docs/research/wps-integration/*` + `integrations/wps-poc`（已起草）  
2. **PR-WPS-1** 加载项骨架：Ribbon + Task Pane + 选区/全文读取 + 事件（无后端）  
3. **PR-WPS-2** AbsorbClient：health + ask SSE + scope URL 约定  
4. **PR-WPS-3** 目标版本 publish 安装包 / 内网静态托管  
5. **PR-WPS-4** DocType=wps + prompt 微调  
6. **PR-WPS-5** UI 核抽离，收敛轻量页与扩展侧栏差异  
7. **PR-WPS-6** 知识关联入口与保存体验  

## 前置条件（CONDITIONAL GO 清单）

- [x] 本机 `wpsjs debug` 截图证明 Ribbon/Task Pane/选区读取  
- [x] localhost `/api/ask` 成功（HTTP 契约；Task Pane 按钮联调建议补截图）  
- [ ] 至少再测一个目标客户 WPS 版本（优先企业版）  
- [ ] 完成一次生产向 publish.xml 安装/卸载  
- [ ] 明确个人版 vs 企业版分发策略  
