<p align="center">
  <img src="extension/icons/icon128.png" width="88" alt="Absorb 阅读助手 logo" />
</p>

<h1 align="center">Absorb 阅读助手</h1>

<p align="center">
  本地优先的 AI 阅读助手与个人知识沉淀工具
</p>

<p align="center">
  <a href="README.md">English</a> | <strong>中文</strong>
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-green" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/platform-Windows%2010%2F11-blue" alt="Windows 10/11" />
  <img src="https://img.shields.io/badge/status-early%20preview-lightgrey" alt="Early Preview" />
</p>

---

Absorb 由浏览器扩展（Manifest V3）与本地桌面端（Wails / Go）组成，面向深度技术阅读场景。你可以在网页或 PDF 中划词提问、围绕全文持续追问，并用图表辅助理解复杂机制；阅读结束后，后台自动筛出高价值认知沉淀至本地 SQLite，后续读到相关主题时通过 OKF 精炼索引按需召回并对比新旧观点。

<p align="center">
  <img src="assets/screenshot-article.png" width="880" alt="Absorb 侧栏解读整篇文章的核心要点" />
</p>

## 工作原理

### 1. 上下文阅读、多模态与可视化

- **网页与划词**：支持选中文本结合所在段落与整页正文解读，或直接围绕整篇文章多轮追问；与问题相关的页面插图会自动随请求发送，指代不清时模型会主动发起澄清提问。
- **PDF 文档**：通过文档卡完成正文提取与 FTS5 / 向量混合检索，支持基于整份文档的证据溯源与按页阅读。
- **图表与可视化**：针对架构分层、流程时序与多维对比场景，支持 Mermaid 图表与结构化可视化解释面板。

<p align="center">
  <img src="assets/screenshot-selection.png" width="880" alt="选中一句话，结合上下文获得解读" />
</p>

<p align="center">
  <img src="assets/screenshot-pdf.png" width="880" alt="PDF 文档卡：读取正文后基于整份文档提问" />
</p>

### 2. 后台异步沉淀（高信号门控 + 合并优先）

阅读中的查表问答、临时排错和泛泛摘要不会进入知识库。Absorb 按页面 Scope 维护持久化双游标，在单页静默后（或桌面端重启补扫时）异步执行沉淀：

- **上下文清洗**：剥离注入的页面正文与历史召回块，防止 token 膨胀与回声环。
- **高信号门控**：结合现有知识目录判断对话是否理清了核心机制、适用边界或形成个人判断；通用非阅读聊天默认不参与沉淀。
- **合并优先于新建**：命中已有主题时走二次无损合并，保留旧条目细节与既有个人观点，并追加新的来源记录；仅在全新主题出现时新建条目。
- **三层结构与归属边界**：每条知识区分**原文证据**（不可变来源链接与划词摘录）、**AI 提炼**与**我的理解**（仅记录用户在对话中明确表达的观点，未表态则留空）。

### 3. OKF 精炼索引与按需语义召回

个人知识检索采用 **OKF（Open Knowledge Framework）** 风格的精炼目录设计，替代传统的切块向量召回：

- **稳定目录与 Prefix Caching**：将活跃知识按创建时间稳定排序为单行精炼索引（ID + 标题 + 核心观点），最大化服务端 Prompt Prefix Caching 命中率。
- **语义路由与词法兜底**：提问前由轻量后台路由在目录层按语义挑选实质相关条目并按需加载完整正文与原文摘录，避免跨领域同名术语误匹配（如 `Go context` 与 `LLM Long Context`）；路由失败时自动降级词法检索。
- **新旧观点对比**：召回结果一方面进入当轮回答上下文，另一方面以折叠关联卡片呈现（同会话去重），支持一键发起新旧理解对比。

## 特性概览

- **多模型可切换**：内置智谱、DeepSeek、Kimi 等九家 OpenAI 兼容服务商，按需随时切换默认模型。
- **本地存储**：API 密钥、会话历史、文档索引与个人知识全部保存在本机 SQLite；阅读内容仅发往你配置的模型服务商。
- **用户画像与知识分离**：后台画像仅提炼稳定背景与交互偏好，具体知识点统一归 OKF 个人知识库，可在设置页随时开关画像。
- **可观测与反馈账本**：本地记录按调用类型分账的 token 用量、沉淀决策日志及知识召回/对比频次，便于持续调优。

## 路线图

| 阶段 | 内容 | 状态 |
|---|---|---|
| **M1 · 上下文阅读** | 划词与整页多轮对话、配图自动采集、PDF 提取与混合检索、图表与可视化解释 | 已上线 |
| **M2 · 自动知识沉淀** | 按页双游标静默巡检、高信号门控、基于 OKF 目录的合并优先与二次无损合并 | 已上线 |
| **M3 · 语义召回与对比** | OKF 精炼目录语义路由（词法兜底）、会话级去重关联卡片与精准新旧对比 | 已上线 |
| **M4 · 认知演化** | 知识库管理视图、新旧观点冲突提示与理解变化追踪 | 规划中 |

## 开始使用

1. **安装桌面端**：下载 `absorb-agent-setup-<版本>.exe`（[GitHub Releases](https://github.com/leijiadada/absorb/releases) / [Gitee Releases](https://gitee.com/leij1/absorb/releases)），双击按向导安装。安装程序会自动注册扩展所需的 Native Messaging 宿主，并可选开机自启。
2. **配置模型密钥**：启动桌面端后打开「模型」页，填入任意服务商的 API Key；「状态」页显示就绪即可。
3. **安装浏览器扩展**：在「状态」页打开扩展安装引导（或通过商店安装），启用后自动连接本地服务。
4. **开始阅读**：在网页中划词右键「Absorb 解读」，或直接打开侧栏围绕整页 / PDF 提问。

> 系统要求：Windows 10 / 11（需 WebView2）、Chrome 或 Edge。无安装包时可按下文自行构建。

## 架构与开发

- **技术栈**：Chrome/Edge 扩展（Manifest V3）+ 桌面端（Wails v2 / Go / Vue 3）+ 本地 SQLite（FTS5 + 向量检索 + OKF 知识库）。
- **通信链路**：扩展与桌面端通过 Native Messaging 发现端口并经本地鉴权 HTTP 桥通信，模型调用走 OpenAI 兼容接口。

```mermaid
flowchart TB
    subgraph Browser["浏览器进程 · Chrome / Edge 扩展 (MV3)"]
        EXT["extension/ 侧栏与采集器 (划词 · 整页 · 配图 · 可视化渲染)"]
    end

    subgraph Host["本地桌面宿主进程 · Go / Wails v2"]
        NM["Native Messaging · internal/nativehost"]
        BR["鉴权 HTTP/SSE 桥 · internal/bridge"]
        GUI["桌面管理端 · frontend/ (Vue 3 · 模型 / 设置 / 状态)"]

        CHAT["问答编排 · internal/chat (Prompt · Runner · 摘要 · 工作集)"]
        KB["个人知识域 · internal/knowledge (OKF 路由 · AutoAbsorber)"]
        DOC["文档管线 · internal/document + pkg/document"]
        PROF["用户画像 · internal/profile (身份与偏好蒸馏)"]
        TOOLS["Agent 工具集 · tool/ (read_page · search_document · fetch_page · recall_history · ask_user)"]
    end

    subgraph LocalFS["本机持久化存储"]
        SQLITE[("sessions.db · SQLite WAL (会话 · 文档/FTS5/向量 · OKF 知识 · 账本)")]
        MEMFS[("memory.db & profile.md (人物特征池 · 精炼用户画像)")]
    end

    subgraph External["外部模型服务 · HTTPS"]
        LLM["OpenAI 兼容 LLM 与 Embedding / Rerank API"]
    end

    EXT -->|"stdio 发现端口与 Token"| NM
    EXT -->|"HTTP / SSE 提问与文档准备"| BR

    BR --> CHAT
    BR --> DOC
    CHAT -->|"OKF 语义召回"| KB
    CHAT -->|"按需工具调用"| TOOLS
    TOOLS --> DOC

    GUI <-->|"Wails IPC (配置 / 状态 / 用量)"| SQLITE
    CHAT <-->|"会话与页面缓存"| SQLITE
    KB <-->|"OKF 目录与知识"| SQLITE
    DOC <-->|"正文 / 索引 / 向量"| SQLITE
    CHAT -->|"读用户画像"| MEMFS

    CHAT <-->|"流式推理"| LLM
    KB -->|"同步 OKF 路由"| LLM
    DOC -->|"向量化与精排"| LLM

    KB -.->|"异步双游标门控与无损合并"| LLM
    PROF <-.->|"异步蒸馏精炼画像"| MEMFS
    PROF -.->|"后台画像蒸馏"| LLM
```

- **边界与职责**：浏览器扩展与本地 Go 宿主分属独立进程（经 Native Messaging 发现端口并通过鉴权 HTTP/SSE 通信）；进程内通过领域窄接口隔离存储访问，横切配置、代理与可观测能力由 `internal/conf`、`internal/obs` 与 `tokentracker` 提供。
- **同步主链路（实线）**：扩展提交上下文 → `chat` 加载精炼用户画像（管人）并调用 `knowledge` 做 OKF 目录语义召回（管知识）→ Runner 按需经 `tool/` 与 `document` 完成全文/PDF 混合检索并流式推理 → 回传回答与去重关联卡片。
- **异步后台闭环（虚线）**：单页静默后，`AutoAbsorber` 按 SQLite 持久化双游标读取增量，经高信号门控与二次无损合并回写 OKF 知识库与决策账本；`profile` 仅从人物特征池按水位异步蒸馏精炼用户画像，不混入具体阅读知识点。

```bash
make run        # 构建并启动桌面端
make build      # 构建桌面端产物
make test       # Go 单元测试 + 前端 / 扩展测试
make installer  # 生成安装程序
```

内容提取链路、目录结构、评测语料与 CI 说明见 [CONTRIBUTING.zh-CN.md](CONTRIBUTING.zh-CN.md)（English: [CONTRIBUTING.md](CONTRIBUTING.md)）。

## License

本项目基于 [MIT License](LICENSE) 开源。随包分发的第三方组件遵循其自身许可证（MinGit — GPL-2.0；嵌入式 Python — PSF License），详见 [runtime/README.md](runtime/README.md)。
