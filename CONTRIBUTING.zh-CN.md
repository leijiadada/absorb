# 贡献指南

[English](CONTRIBUTING.md) | **中文**

感谢你愿意参与 Absorb 阅读助手。本文件说明如何提 issue、提交 PR、搭建开发环境与代码规范。

## 行为准则

请保持友善、就事论事。我们欢迎建设性的讨论与批评。

## 如何开始

1. 提 issue：bug、功能建议或设计讨论，请先搜索是否已有相关 issue。
2. 认领 / 讨论：在 issue 中说明你的打算，避免重复劳动。

## 开发环境

依赖：Go 1.27+、Node.js 24+、[Wails v2 CLI](https://wails.io/docs/gettingstarted/installation)、Windows 10/11（WebView2 Runtime）。

```bash
make build      # 构建桌面端完整产物（build/bin）
make build-cli  # 构建 CLI 控制台版
make run        # 构建并启动桌面端
make test       # Go 单元测试 + 前端/扩展 vitest + 可视化单测（E2E 用 make test-extension-e2e 单独跑）
```

调试扩展链路可用 `make run-cli` 启动前台 CLI 服务模式。

## 组件分层架构与依赖边界

`README.zh-CN.md` 展示的是运行边界与同步/异步数据流；下图展示 Go 宿主侧的**静态包分层与依赖方向**（实线 `A --> B` 表示编译期依赖，虚线表示装配注入或接口实现）：

```mermaid
flowchart TB
    ROOT["装配根 Composition Root (main.go · cmd/* · 路由挂载与生命周期编排)"]

    subgraph L1["接入层 · Interface / Transport"]
        EXT["extension/ (MV3 侧栏)"]
        GUI["frontend/ (Wails Vue 3)"]
        BR["internal/bridge (HTTP/SSE · 鉴权 · CORS · 零业务包依赖)"]
        NM["internal/nativehost (Native Messaging)"]
    end

    subgraph L2["应用编排层 · Application / Orchestration"]
        CHAT["internal/chat (Prompt · Runner · 摘要 · 工作集)"]
        TOOLS["tool/* (read_page · search_document · fetch_page · recall_history · ask_user)"]
        ADAPT["internal/docadapter (工具 ↔ 存储/检索适配)"]
    end

    subgraph L3["领域服务层 · Domain Services"]
        KB["internal/knowledge (OKF 目录路由 · AutoAbsorber · 最小 Store 契约)"]
        DOC["internal/document (摄入 · 索引编排 · 最小 Store 契约)"]
        PROF["internal/profile (人物画像蒸馏)"]
        SYNC["internal/extsync (扩展会话镜像 · 最小 Store 契约)"]
    end

    subgraph L4["内核与抽象契约层 · Core & Ports"]
        PORT["internal/store/storage (8 个领域存储子接口 · TurnMeta 契约)"]
        PKGDOC["pkg/document (提取 · 切块 · 公网策略)"]
        RET["internal/retrieval (Embedding / Rerank 抽象)"]
    end

    subgraph L5["基础设施实现层 · Infrastructure"]
        FACADE["internal/store (SessionService 门面 · 窄视图暴露)"]
        SQLITE["internal/store/sqlite (SQLite WAL + FTS5 + RWMutex 实现)"]
        MEM["trpc-agent-go/memory (memory.db · 仅存人物特征原料)"]
    end

    subgraph XC["横切支撑 · Cross-Cutting (可被任意层只读引用，不反向依赖业务)"]
        INFRA["internal/conf · internal/log · internal/kind · internal/obs · tokentracker · netproxy"]
    end

    ROOT -.->|"装配注入与路由注册"| L1
    ROOT -.->|"装配注入"| L2
    ROOT -.->|"装配注入"| L3
    ROOT -.->|"装配注入"| L5

    EXT -->|"HTTP/SSE"| BR
    EXT -->|"stdio"| NM
    GUI -->|"Wails IPC"| ROOT

    CHAT --> TOOLS
    CHAT --> KB
    CHAT --> PROF
    CHAT --> FACADE
    CHAT --> MEM
    TOOLS --> ADAPT
    TOOLS --> PORT
    ADAPT --> PORT
    ADAPT --> RET

    KB --> PORT
    DOC --> PORT
    DOC --> PKGDOC
    DOC --> RET
    PROF --> MEM
    SYNC --> PORT

    FACADE --> PORT
    SQLITE -.->|"实现 Storage"| PORT
```

依赖约束（PR 评审基线）：

- **依赖倒置**：业务域（`knowledge`、`document`、`extsync`、`docadapter`、`tool/*`）只依赖自身声明的最小消费侧接口或 `internal/store/storage` 子接口，禁止直接引用 `internal/store/sqlite` 或持有全量 `storage.Storage`。
- **接入层解耦**：`internal/bridge` 仅通过函数/路由回调接入处理器，不反向 import 任何业务域包。
- **领域隔离**：`knowledge`、`document`、`extsync` 三者横向解耦；需要跨领域数据（如 `AutoAbsorber` 读取原始提问）必须经 `storage.TurnMeta` 等显式结构化契约传递，禁止跨模块解析其他域的 Prompt 文本格式。

## 代码规范

- Go：遵循 `gofmt` / `go vet`；新增业务逻辑放入对应的 `internal/` 子模块；通用的文档处理能力（提取、切块、检索三管线）在 `pkg/document` 独立模块内迭代，宿主经 `go.mod` replace 引用。
- 前端 / 扩展：Vue 3 + Vite + Tailwind，组件与脚本需有 vitest 覆盖。
- 注释规范：只写非显而易见的 Why（兼容性坑、安全边界、并发/时序约束）与简洁接口契约；禁止写里程碑/PR 编号、设计文档路径、历史演进日记及复述代码逻辑的长注释。
- 提交信息：用清晰的中文或英文描述「做了什么、为什么」。

## PR 流程

1. Fork 并新建分支。
2. 确保 `make test` 通过。
3. 提交 PR，描述动机、改动与测试方式；关联相关 issue。
