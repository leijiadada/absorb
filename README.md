<p align="center">
  <img src="extension/icons/icon128.png" width="88" alt="Absorb Reading Assistant logo" />
</p>

<h1 align="center">Absorb Reading Assistant</h1>

<p align="center">
  Local-first AI reading assistant and personal knowledge distillation tool
</p>

<p align="center">
  <strong>English</strong> | <a href="README.zh-CN.md">中文</a>
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-green" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/platform-Windows%2010%2F11-blue" alt="Windows 10/11" />
  <img src="https://img.shields.io/badge/status-early%20preview-lightgrey" alt="Early Preview" />
</p>

---

Absorb combines a browser extension (Manifest V3) with a local desktop host (Wails / Go) for deep technical reading. You can ask about selected passages or full articles/PDFs with diagrams and structured visual explanations; once a reading session settles, Absorb distills high-signal insights into local SQLite in the background and recalls them on demand via an OKF index whenever related topics come up again.

<p align="center">
  <img src="assets/screenshot-article.png" width="880" alt="Absorb side panel distilling the core points of a whole article" />
</p>

## How it works

### 1. Context-aware reading, multimodal input, and visuals

- **Web pages & selections**: Interpret a selected sentence with its surrounding paragraph and page text, or follow up across the whole article. Relevant page images are attached automatically, and the model asks clarifying questions when references are ambiguous.
- **PDF documents**: Extract full PDF text with FTS5 + vector hybrid retrieval for grounded Q&A and page-level lookup.
- **Diagrams & visual explanations**: Render Mermaid diagrams and structured visual panels for architectures, workflows, and multi-dimensional comparisons.

<p align="center">
  <img src="assets/screenshot-selection.png" width="880" alt="Select a sentence and get an explanation with full context" />
</p>

<p align="center">
  <img src="assets/screenshot-pdf.png" width="880" alt="PDF document card: read the text, then ask about the whole document" />
</p>

### 2. Background distillation (signal gate + merge-first)

Quick lookups, one-off troubleshooting, and shallow summaries stay out of the knowledge base. Absorb persists per-page dual cursors and runs background sweeps once a page goes idle (with catch-up on app restart):

- **Context stripping**: Removes injected page bodies and prior-knowledge blocks before evaluation to control token cost and prevent echo loops.
- **Signal gate**: Evaluates cleaned dialogue against the existing knowledge index, keeping only discussions that unpack core mechanisms, boundaries, or explicit user judgments. General non-reading chat is excluded.
- **Merge before create**: When a topic already exists in the index, Absorb runs a two-pass lossless merge — preserving existing details and user views while appending new sources — and creates a new record only for genuinely new topics.
- **Three-part attribution**: Every record separates **source evidence** (immutable URLs and quotes), **AI distillation**, and **user understanding** (recorded only when explicitly stated by the user, left blank otherwise).

### 3. OKF index and on-demand semantic recall

Personal knowledge retrieval uses an **OKF (Open Knowledge Framework)** style concise index instead of chunk-based vector search:

- **Stable index & Prompt Prefix Caching**: Active entries are rendered in stable creation order as a one-line index (ID + title + core gist) to maximize server-side prefix cache hits.
- **Semantic routing with lexical fallback**: A lightweight background routing pass picks substantively relevant entry IDs from the index and loads full records on demand, avoiding cross-domain lexical collisions (e.g., `Go context` vs. `LLM Long Context`), and falls back to lexical search if routing fails.
- **Old-vs-new comparison**: Recalled entries feed into the answer context and appear in a collapsed, session-deduplicated association card with one-click comparison.

## Highlights

- **Model-agnostic**: Nine built-in OpenAI-compatible providers (Zhipu, DeepSeek, Kimi, etc.), switchable at any time.
- **Local storage**: API keys, chat history, document indexes, and personal knowledge stay in local SQLite; reading content is sent only to your configured model provider.
- **Separated profile & knowledge**: Background profile distillation tracks only stable background and interaction preferences while OKF remains the sole source of truth for knowledge, toggleable in Settings.
- **Built-in telemetry ledger**: Local token usage breakdown by call type, background distillation decision logs, and recall/compare usage counters for data-driven iteration.

## Roadmap

| Milestone | Scope | Status |
|---|---|---|
| **M1 · Context-aware reading** | Selection & full-page multi-turn Q&A, automatic page image attachment, PDF hybrid retrieval, Mermaid & visual panels | Shipped |
| **M2 · Background auto-absorb** | Per-page dual-cursor idle sweep, signal gate, OKF-guided merge-first distillation, and two-pass lossless merge | Shipped |
| **M3 · Semantic recall & compare** | OKF index semantic routing (lexical fallback), session-deduplicated association cards, and pinned old-vs-new comparison | Shipped |
| **M4 · Knowledge evolution** | Knowledge management UI, conflict detection across views, and belief-change tracking | Planned |

## Getting started

1. **Install the desktop app**: Download `absorb-agent-setup-<version>.exe` from [GitHub Releases](https://github.com/leijiadada/absorb/releases) (or [Gitee Releases](https://gitee.com/leij1/absorb/releases)) and run the installer. It registers the Native Messaging host automatically, with optional launch at login.
2. **Configure a model key**: Open the Models page and add an API key for any supported provider; check the Status page until ready.
3. **Install the browser extension**: Follow the extension guide on the Status page (or install from the store); once enabled, it connects to the local host automatically.
4. **Start reading**: Select text on any web page and click "Ask Absorb", or open the side panel to discuss the full page or PDF.

> Requirements: Windows 10/11 (WebView2), Chrome or Edge. Build from source below if no installer is available.

## Architecture & development

- **Stack**: Chrome/Edge extension (Manifest V3) + desktop host (Wails v2 / Go / Vue 3) + local SQLite (FTS5 + vector search + OKF knowledge store).
- **Transport**: Extension discovers the local host via Native Messaging and communicates over an authenticated local HTTP bridge; LLM calls use OpenAI-compatible endpoints.

```mermaid
flowchart TB
    subgraph L1["1. Client & Presentation Layer"]
        EXT["Browser Extension extension/ (MV3 Side Panel · Selection/Page/Image Capture · Visuals)"]
        GUI["Desktop App frontend/ (Wails + Vue 3 · Models · Status · Settings · Tray)"]
    end

    subgraph L2["2. Transport & Security Bridge"]
        NM["Native Messaging internal/nativehost (Port & Token Discovery)"]
        BR["Local HTTP/SSE Bridge internal/bridge (Token Auth · Origin Guard · SSE)"]
    end

    subgraph L3["3. Orchestration & Domain Services"]
        CHAT["Chat Orchestrator internal/chat (Prompt Assembly · Runner · Summaries · Working Set)"]
        KB["Knowledge Domain internal/knowledge (OKF Index Router · AutoAbsorber Sweeper & Merger)"]
        DOC["Document Pipeline internal/document + pkg/document (Extract · Chunk · FTS5/Vector Search)"]
    end

    subgraph L4["4. Agent Tools & Infrastructure"]
        TOOLS["Agent Tools tool/ (read_page · search_document · fetch_page · recall_history · ask_user)"]
        OBS["Config & Telemetry internal/conf · internal/obs · tokentracker · netproxy"]
    end

    subgraph L5["5. Storage & External Providers"]
        SQLITE[("Local SQLite internal/store/sqlite (Sessions · Doc Index · OKF Store · Cursors & Logs)")]
        LLM["OpenAI-Compatible LLM & Embedding / Rerank APIs"]
    end

    EXT -->|"Discover port"| NM
    EXT -->|"1. Ask / PDF prepare (HTTP+SSE)"| BR
    GUI -->|"Wails IPC"| OBS

    BR --> CHAT
    BR --> DOC
    CHAT -->|"2. Pre-generation OKF recall"| KB
    CHAT -->|"Tool calls"| TOOLS
    TOOLS --> DOC

    CHAT <-->|"3. Session & page cache"| SQLITE
    DOC <-->|"Index & hybrid search"| SQLITE
    KB <-->|"Read index / Write items & logs"| SQLITE
    KB -.->|"Background dual-cursor delta read"| SQLITE

    CHAT <-->|"4. Streaming inference"| LLM
    KB -.->|"OKF routing / Signal gate & lossless merge"| LLM
    DOC -.->|"Embeddings & reranking"| LLM
```

- **Sync reading & recall (solid)**: The extension discovers the local host via Native Messaging and sends reading context through the authenticated HTTP/SSE bridge; `chat` recalls prior knowledge through `knowledge` (OKF index router), invokes `tool/` and `document` as needed, streams the response, and emits session-deduplicated association cards.
- **Async background distillation (dashed)**: Once a page goes idle, `AutoAbsorber` reads unabsorbed turns from SQLite via persistent dual cursors, strips injected context blocks, runs the signal gate and two-pass lossless merge, and writes items, sources, and decision logs back to SQLite for future recall.

```bash
make run        # Build and launch the desktop app
make build      # Build the desktop app
make test       # Go unit tests + frontend / extension tests
make installer  # Generate the installer
```

See [CONTRIBUTING.md](CONTRIBUTING.md) (中文：[CONTRIBUTING.zh-CN.md](CONTRIBUTING.zh-CN.md)) for the extraction pipeline, repo layout, evaluation corpora, and CI setup.

## License

Released under the [MIT License](LICENSE). Bundled third-party components follow their own licenses (MinGit — GPL-2.0; embedded Python — PSF License); see [runtime/README.md](runtime/README.md).
