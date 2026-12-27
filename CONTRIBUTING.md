# Contributing Guide

**English** | [中文](CONTRIBUTING.zh-CN.md)

Thanks for your interest in contributing to Absorb Reading Assistant. This file explains how to file issues, open PRs, set up the dev environment, and our code conventions.

## Code of Conduct

Be kind and stick to the topic. Constructive discussion and critique are welcome.

## How to start

1. File an issue: for bugs, feature ideas, or design discussion, search existing issues first.
2. Claim / discuss: comment on the issue about your plan to avoid duplicate work.

## Development setup

Requirements: Go 1.27+, Node.js 24+, [Wails v2 CLI](https://wails.io/docs/gettingstarted/installation), Windows 10/11 (WebView2 Runtime).

```bash
make build      # Build the full desktop artifacts (build/bin)
make build-cli  # Build the CLI console version
make run        # Build and launch the desktop app
make test       # Go unit tests + frontend/extension vitest + visual tests (run E2E separately via make test-extension-e2e)
```

Use `make run-cli` to start the headless CLI service when debugging the extension link.

## Layered Architecture & Dependency Rules

While `README.md` shows runtime process boundaries and sync/async data flows, the diagram below documents the Go host's **static package layers and dependency direction** (solid `A --> B` = compile-time dependency; dashed = wiring or interface implementation):

```mermaid
flowchart TB
    ROOT["Composition Root (main.go · cmd/* · Wiring & Lifecycle)"]

    subgraph L1["Interface & Transport Layer"]
        EXT["extension/ (MV3 Side Panel)"]
        GUI["frontend/ (Wails Vue 3)"]
        BR["internal/bridge (HTTP/SSE · Auth · CORS · Domain-Agnostic)"]
        NM["internal/nativehost (Native Messaging)"]
    end

    subgraph L2["Application & Orchestration Layer"]
        CHAT["internal/chat (Prompt · Runner · Summaries · Working Set)"]
        TOOLS["tool/* (read_page · search_document · fetch_page · recall_history · ask_user)"]
        ADAPT["internal/docadapter (Tool ↔ Storage/Retrieval Adapters)"]
    end

    subgraph L3["Domain Services Layer"]
        KB["internal/knowledge (OKF Router · AutoAbsorber · Narrow Store)"]
        DOC["internal/document (Ingest · Indexing · Narrow Store)"]
        PROF["internal/profile (Persona Profile Distiller)"]
        SYNC["internal/extsync (Extension Mirror · Narrow Store)"]
    end

    subgraph L4["Core & Ports Layer"]
        PORT["internal/store/storage (8 Domain Sub-Interfaces · TurnMeta Contract)"]
        PKGDOC["pkg/document (Extract · Chunk · Fetch Policy)"]
        RET["internal/retrieval (Embedding / Rerank Abstractions)"]
    end

    subgraph L5["Infrastructure Layer"]
        FACADE["internal/store (SessionService Facade · Narrow Views)"]
        SQLITE["internal/store/sqlite (SQLite WAL + FTS5 + RWMutex)"]
        MEM["trpc-agent-go/memory (memory.db · Persona Signals Only)"]
    end

    subgraph XC["Cross-Cutting Support (Referenced by Any Layer; No Reverse Business Deps)"]
        INFRA["internal/conf · internal/log · internal/kind · internal/obs · tokentracker · netproxy"]
    end

    ROOT -.->|"Wire & register routes"| L1
    ROOT -.->|"Wire dependencies"| L2
    ROOT -.->|"Wire dependencies"| L3
    ROOT -.->|"Wire backends"| L5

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
    SQLITE -.->|"implements Storage"| PORT
```

Dependency rules enforced in code review:

- **Dependency inversion**: Domain packages (`knowledge`, `document`, `extsync`, `docadapter`, `tool/*`) depend only on narrow consumer-side interfaces or `internal/store/storage` sub-interfaces—never on `internal/store/sqlite` or the full `storage.Storage` monolith.
- **Transport decoupling**: `internal/bridge` accepts handler callbacks wired by the composition root and never imports business domain packages.
- **Domain isolation**: `knowledge`, `document`, and `extsync` remain horizontally decoupled; cross-domain data (such as `AutoAbsorber` reading original user turns) flows through explicit structured contracts like `storage.TurnMeta` rather than parsing another package's prompt format.

## Code conventions

- Go: follow `gofmt` / `go vet`; place new business logic in the appropriate `internal/` submodule. General document-processing capabilities (extraction, chunking, retrieval pipelines) live in the standalone `pkg/document` module, referenced by the host via a `go.mod` replace.
- Frontend / extension: Vue 3 + Vite + Tailwind; components and scripts should have vitest coverage.
- Comments: only explain non-obvious *why* (compatibility workarounds, security boundaries, concurrency invariants) and concise interface contracts. Avoid milestone/PR tags, design doc paths, historical migration diaries, and long comments that restate the code.
- Commit messages: describe *what* and *why* clearly, in Chinese or English.

## PR workflow

1. Fork and create a feature branch.
2. Make sure `make test` passes.
3. Open a PR describing the motivation, changes, and how to test; link the related issue.
