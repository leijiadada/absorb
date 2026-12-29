# 扫描件 PDF 本地 OCR 预研与架构设计（RapidOCR C++ 子进程 + 按需下载）

- **状态**：已定稿（方案 A：本地 RapidOCR 打底 + 侧栏截图/VLM 补精读；PoC 三书实测通过，进入 M1 开发）
- **日期**：2026-12-27
- **目标模块**：
  - 文档提取与渲染：[pkg/document/extract/](../../pkg/document/extract/)
  - 文档准备与异步任务：[internal/document/](../../internal/document/)
  - 组件按需下载与管理：新增 `internal/ocr/`（复用 [internal/upgrade/download.go](../../internal/upgrade/download.go) 与 [internal/netproxy/](../../internal/netproxy/) 模式）
  - 交互入口：[extension/sidepanel/js/doccard.js](../../extension/sidepanel/js/doccard.js)、桌面端设置页、后续复用至 [integrations/wps/](../../integrations/wps/)

---

## 1. 背景与目标

### 1.1 现状问题
当前 PDF 链路（远程 `httpfetch + pdftotext`，本地 `file://` 纯 `pdftotext`）仅读取文本层：
- 纯扫描件 / 图片型 PDF 在 [extract.go](../../pkg/document/extract/extract.go#L144-L152) 被整本拒收，返回 `no_text`；
- 混合型 PDF（部分页为文字层、部分页为扫描图）会静默漏掉扫描页；
- [extract.go](../../pkg/document/extract/extract.go#L144) 当前把本地加密/损坏也一并归为 `no_text`，需先拆分状态；
- `POST /api/page/prepare` 为同步阻塞请求（[http.go](../../internal/document/http.go#L33-L57)），无法承载几分钟级的长耗时 OCR 任务与页级进度展示。

### 1.2 已具备的有利条件
- **渲染工具零增量**：`runtime/poppler/` 已随安装包全量分发，且**已经包含 `pdftoppm.exe`、`pdftocairo.exe`、`pdfinfo.exe`**（见 [setup.iss](../../installer/setup.iss#L45)），PDF 转 PNG 与查页数/加密状态无需引入新依赖。
- **下载校验体系成熟**：[internal/upgrade/download.go](../../internal/upgrade/download.go) 已有 HTTPS + 进度回调 + `.part` 临时文件 + SHA-256 校验的标准范式。
- **下游加工管线可直接复用**：只要 OCR 结果保持 `\f` 分页符对齐物理页码，现有的去页眉页脚（`stripPDFFurniture`）、原生书签融合（`HybridOutlinePaths`，很多扫描书自带目录书签）、去目录页（`stripTOC`）、切块与 FTS5/向量检索均可无缝复用。

### 1.3 本期目标与非目标
- **目标**：
  1. 主安装包体积 **0 增长**：OCR 引擎与模型在用户首次需要扫描件能力时按需下载。
  2. 支持**纯扫描件**与**混合型 PDF**（仅对无文字/乱码页跑 OCR）。
  3. 支持**指定页范围快速识别**与**全本后台异步识别**，具备真实页级进度、随时取消与增量补扫合并。
  4. 纯 Go `os/exec` 管控 C++ 常驻子进程，**零 CGO**，进程崩溃不影响桌面端主进程。
- **非目标（首期不做）**：
  - 复杂数学公式转 LaTeX、复杂合并单元格表格转 Markdown（留待后续可选 VLM 单页增强）；
  - macOS / Linux 二进制打包（首期聚焦 Windows x64，但 Go 抽象接口保持 OS 中立）。

---

## 2. RapidOCR C++ 子进程选型对比

| 维度 | 方案 1：基于 `RapidOCR-json` 重打包（推荐 MVP） | 方案 2：基于 `RapidAI/RapidOcrOnnx` 自编译 C++ Worker |
|---|---|---|
| **上游项目** | `hiroi-sora/RapidOCR-json`（Apache-2.0，Umi-OCR 成熟底座） | `RapidAI/RapidOcrOnnx`（Apache-2.0）+ 自写 ~150 行 stdin/stdout 包装 |
| **交互协议** | 开箱即用常驻管道：`stdin` 传 JSON → `stdout` 返回 JSON（含坐标/文本/置信度） | 自定义 JSON-lines 协议，与 Go 侧完全贴合 |
| **模型版本** | 默认 PP-OCRv4 mobile ONNX（支持传参替换模型路径） | 可自由跟进最新 PP-OCRv4 / PP-OCRv5 与新版 ONNX Runtime |
| **分发格式** | 上游为 `.7z`；需在自家 CI/脚本中**重打包为 `.zip`**（Go stdlib 原生解压，免引入 7z 解压库） | CI 直接产出 `.zip` + `sha256` |
| **体量预估** | `.zip` 约 **18–25 MB**，解压后约 **45–55 MB** | 相当（`.zip` ~20–25 MB，解压 ~45–55 MB） |
| **前期成本** | **极低**（1 天内可接通真机实测） | 中等（需维护 VS/CMake + OpenCV + ONNX Runtime 构建链路） |
| **长期可控性** | 受限于上游维护节奏与旧版 ONNX Runtime | 完全可控，可做针对性裁剪（如去多余 OpenCV 模块减体积） |

> **建议策略**：Go 侧通过**统一的 `OCRWorker` 接口**隔离底层协议。预研与 MVP 先用 **方案 1（`RapidOCR-json` 重打包 `.zip`）**快速验证效果与业务闭环；若后续需要升级 PP-OCRv5 或修底层兼容问题，只需替换按需下载的组件包，业务代码零改动。

---

## 3. 整体架构设计

```mermaid
flowchart TD
    A["PDF 入口 (file:// 或远程 URL)"] --> B["pdfinfo 检查页数与加密状态"]
    B -->|"加密"| E1["返回 StatusEncrypted"]
    B -->|"正常"| C["pdftotext 逐页提取 (按 \\f 切页)"]
    C --> D{"逐页文本质量评估"}
    D -->|"全部正常文字页"| F["走现有 finishPDF + 索引落库"]
    D -->|"存在大量空白/乱码页 (未开启 OCR)"| G["返回 needs_ocr (含总页数/扫描页数/组件状态)"]
    G -->|"用户选择页范围或全本 OCR"| H{"RapidOCR 组件已就绪?"}
    H -->|"否"| I["按需下载组件 (HTTPS + 代理 + SHA256 + 解压)"]
    I --> J["启动异步 OCR Job (SSE 推进度 / 可取消)"]
    H -->|"是"| J
    J --> K["分批 pdftoppm -png -r 180 (每批 5-10 页)"]
    K --> L["常驻 RapidOCR C++ Worker (stdin/stdout JSON)"]
    L --> M["版面后处理 (噪点过滤 / 双栏排序 / 段落合并)"]
    M --> N["按页写入页级缓存 + 拼回 \\f 分页全文"]
    N --> O["复用 finishPDF (去页眉页脚 / 书签融合 / 去目录)"]
    O --> P["切块 + FTS5 + Embedding 入库"]
```

---

## 4. 核心模块详细设计

### 4.1 按需下载与组件管理（新增 `internal/ocr/manager.go`）

1. **存储路径与探测顺序**（对齐 Absorb 现有路径规范）：
   1. 环境变量 `ABSORB_RAPIDOCR_BIN`（显式覆盖，供开发/单测，对齐 `ABSORB_PDFTOTEXT`）；
   2. 便携模式或手动放置：`<exeDir>/runtime/rapidocr/RapidOCR-json.exe`；
   3. **按需下载落点**：`os.UserCacheDir()/absorb-agent/components/rapidocr/<version>/`（Windows 即 `%LOCALAPPDATA%\absorb-agent\components\rapidocr\<version>\`）。
      - **不放 `Program Files`**（安装模式无管理员权限无法写入）；
      - **不放 `%APPDATA%`**（避免 50MB 二进制进入 Roaming 同步目录，对齐 [skillconf.go](../../internal/conf/skillconf.go#L53) 缓存约定）。

2. **组件清单（`ocr-manifest.json`）与国内下载容灾**：
   ```json
   {
     "component": "rapidocr",
     "version": "v0.2.0-ppocrv4-1",
     "platform": "windows-amd64",
     "size": 21450000,
     "sha256": "<64-hex>",
     "urls": [
       "https://mirror.example.com/absorb/components/rapidocr-v0.2.0-win-x64.zip",
       "https://github.com/leijiadada/absorb/releases/download/ocr-v0.2.0/rapidocr-v0.2.0-win-x64.zip"
     ],
     "entry": "RapidOCR-json.exe"
   }
   ```
   - 复刻 [internal/upgrade/download.go](../../internal/upgrade/download.go) 的安全约束：**仅允许 HTTPS**、接入 `internal/netproxy`（自动跟随系统/配置代理）、流式写 `.part`、全量校验 **SHA-256**、解压时严格防 **ZipSlip**（检查每个 entry 清洗后仍在目标目录内）、完成后原子 `os.Rename` 切换并写 `current.json` 指针。
   - **多源顺序回退**：主镜像超时/失败自动切 GitHub Release；支持**离线手动导入 `.zip`**（同样走 SHA-256 校验，兜底内网/断网用户）。
   - **空间管理**：设置页提供组件状态展示（未安装 / 版本 / 占用 MB / 一键卸载删除）。

### 4.2 C++ 常驻子进程管理（`pkg/document/extract/rapidocr.go`）

- **启动参数**：
  - 隐藏控制台窗口：复用 [hideconsole_windows.go](../../pkg/document/extract/hideconsole_windows.go) 的 `hideConsole(cmd)`，杜绝闪黑框。
  - 线程约束：透传 `--numThread=<N>`（建议 `clamp(runtime.NumCPU()/2, 1, 4)`），避免跑 OCR 时把用户电脑卡死。
  - 避免中文路径编码坑：向 `RapidOCR-json` 传临时英文路径（如 `%TEMP%\absorb-ocr-<job>\p0001.png`）或直接传 ASCII 转义 JSON。
- **进程生命周期（Worker Pool）**：
  - 默认 **单常驻 Worker（最多 2 个）**：因为单个 ONNX 进程常驻内存 ~300–500MB，多开不如给单进程配合理线程数；
  - 首次请求启动并等待 `OCR init completed.` 就绪行（超时 15s）；
  - 批次内连续复用同一进程，省去每页 ~0.8s 的模型加载开销；
  - **空闲自动回收**：连续 **60 秒**无任务自动关闭子进程，把 300–500MB 内存还给系统；
  - **异常自愈**：若单页超时（如 30s）或子进程意外退出（崩溃/OOM），仅失败当前页并重建子进程，不中断整本任务，也不影响桌面端主进程。
  - **退出清理**：桌面端退出及任务 `ctx.Done()` 时立即终止子进程并删除临时渲染目录。

### 4.3 PDF 探测、渲染与混合页分流（`pkg/document/extract/`）

1. **`pdfinfo` 前置探测**：
   - 获取 `Pages`（总页数）与 `Encrypted`（是否密码保护）；
   - 加密且无法读取时直接返回 `StatusEncrypted`，修正现有 [extract.go](../../pkg/document/extract/extract.go#L144) 把加密误报成 `no_text` 的缺陷。
2. **本地大文件零整读优化**：
   - 本地 `file://` 扫描件常达 100–300MB。对于扫描件链路，`pdfinfo` / `pdftotext` / `pdftoppm` **直接传入本地文件路径**（不再先 `os.ReadFile` 吃进 256MB 堆内存，顺带缓解 [code-audit-2026-12-06.md](../../docs/code-audit-2026-12-06.md#L30) 中的 P1-04 内存峰值问题）。
3. **逐页分流判定（混合 PDF 关键）**：
   - 将 `pdftotext` 输出按 `\f` 拆分为 `pages[0..N-1]`，逐页判定是否需要 OCR：
     - 去除空白后有效字符 `< 30`（且该页非纯空白封面/扉页可由图片存在性或用户页范围覆盖），**或**单页 `garbledRatio > 0.05` → 标记该页为 `needOCR`。
   - **分流结果**：
     - `needOCRCount == 0`：纯文字 PDF，直接走原路径（零性能损失）。
     - `needOCRCount > 0` 且调用未授权 OCR：
       - 若有效文字页极少（纯扫描件，如扫描页占比 ≥ 80%）：不落库，返回 `status: "needs_ocr"`（附 `totalPages`、`scannedPages`、`ocrInstalled`、`ocrDownloadMB`）；
       - 若为**混合 PDF**（如 100 页里有 10 页扫描图）：首期可先入库文字页并在元数据标记 `hasScannedPages: true, scannedPageCount: 10`，提示用户可一键补扫缺失页（或在读取前弹窗选择）。
4. **分批渲染（`pdftoppm`）**：
   - 按 **每批 8 页** 调用 `pdftoppm -png -r 180 -f <start> -l <end> <pdf> <tmpPrefix>`；
   - 边渲染边送 OCR，每批识别完立刻删除该批 PNG，确保 500 页大书磁盘临时峰值 < 20MB。

### 4.4 OCR 版面后处理（决定阅读与检索质量的关键）

RapidOCR 输出为文本框数组 `[{box: [[x1,y1]..[x4,y4]], text, score}]`，不能直接按返回顺序 `strings.Join`，需要做 4 步轻量几何后处理：
1. **低置信度与页边噪点过滤**：丢弃 `score < 0.5` 的单字符碎片（常见于扫描黑边/污点/装订孔）。
2. **双栏检测与分栏排序**：
   - 统计页面主体文本框的水平区间，若存在贯通页面中部的明显垂直空白带（如页面宽度的 45%–55% 区域无跨栏长框，且左右两侧均有充足文本框），判定为双栏页；
   - 先排通栏标题（顶部跨中线），再排左栏（按 y 升序），最后排右栏（按 y 升序），解决论文与教材左右串行问题。
3. **同行合并**：y 中心差小于行高 0.5 倍的框合并为同一物理行（中英文之间自动补空格）。
4. **段落与分页组装**：行间垂直间距 > 1.5 倍中位行高或行尾为句末标点且缩进变化时分段；页尾拼 `\f`，交给现有 `stripPDFFurniture`（自动清掉扫描出来的重复页眉页脚）与 `HybridOutlinePaths`（若扫描书自带书签，自动恢复章节结构）。

### 4.5 异步任务 API 与页级增量存储（`internal/document/` & SQLite）

为避免破坏现有文字 PDF 的同步链路，**保持 `POST /api/page/prepare` 兼容**，新增任务与组件接口：

| 端点 | 方法 | 作用 |
|---|---|---|
| `/api/ocr/status` | `GET` | 返回组件是否安装、版本、路径、磁盘占用、当前是否在下载及进度 |
| `/api/ocr/install` | `POST` | 触发按需下载（支持传 `offlineZipPath` 本地导入），返回下载进度 SSE 或任务 ID |
| `/api/ocr` | `DELETE` | 卸载本地 OCR 组件（运行中先拒或先取消） |
| `/api/page/prepare/ocr` | `POST` | 提交扫描件 OCR 任务：`{ url, title, pageRange: "1-20" \| "all" }` → 返回 `{ jobId }` |
| `/api/page/prepare/jobs/{id}/events` | `GET` (SSE) | 推送真实进度：`{ phase, currentPage, totalPages, percent, etaSec, documentId?, error? }` |
| `/api/page/prepare/jobs/{id}/cancel` | `POST` | 取消任务，立即终止 `pdftoppm` / `RapidOCR` 子进程并清理临时文件 |

**页级增量缓存（新增 1 张轻量 SQLite 表 `document_ocr_pages`）**：
- 主键 `(app_name, user_id, url, page_no)`，字段：`content_hash`（源 PDF 指纹）、`source`（`text_layer` / `rapidocr`）、`text`、`ocr_version`、`updated_at`。
- **核心收益**：
  1. 用户先扫 `1-20` 页提问，稍后翻到第 5 章再补扫 `120-150` 页时，**第 1–20 页直接复用缓存不重扫**，自动合并生成新全文并更新 FTS5/向量索引；
  2. 整本 400 页识别到第 180 页时用户点了「取消」或电脑休眠，**已识别的 180 页不白费**，下次续扫可断点续传；
  3. 在 `document_contents` 记录 `ocr_coverage`（如 `1-20/420`），注入给 Agent 的系统提示词里明确告知已覆盖页范围，避免模型对未识别页产生幻觉。

### 4.6 前端交互体验（`extension/sidepanel/js/doccard.js`）

```text
┌─ [PDF] 现代操作系统（扫描版）.pdf  [扫描件 · 420 页]  ⌄ × ─┐
│  该 PDF 为图片扫描件，需本地 OCR 识别后才能全文检索与问答。 │
│                                                            │
│  识别范围：[ 1 - 20 ] 页（快速开始，预计 ~20 秒）           │
│  [ 识别所选页 ]   [ 全本识别（约 6 分钟） ]                 │
│                                                            │
│  ⓘ 首次使用将自动下载本地离线 OCR 组件（约 22 MB）          │
└────────────────────────────────────────────────────────────┘
```

识别进行中：
```text
┌─ [PDF] 现代操作系统（扫描版）.pdf  [OCR 识别中 14/20]  ⌄ × ─┐
│  ██████████████░░░░░░  70% · 预计剩余 6 秒                  │
│  正在识别第 14 页（本地离线，不消耗 Token）      [ 取消 ]   │
└────────────────────────────────────────────────────────────┘
```

完成后：
- 卡片转为就绪态，标明 `已识别 1–20 / 420 页 · 18,420 字`，面板内提供**「继续识别更多页」**入口（可随时补扫指定页段或全本）。

---

## 5. 风险评估与缓解措施

| 风险 | 严重度 | 表现 | 缓解方案 |
|---|---|---|---|
| **国内下载组件失败** | 高 | GitHub Releases 直连超时或限速 | 清单配多源（国内 CDN/镜像 + GitHub 回退）+ 复用 `proxy.url` + 支持手动导入离线 `.zip` |
| **杀毒软件误报** | 中高 | `%LOCALAPPDATA%` 下动态下载的未签名 `.exe` 被 Defender/360 拦截 | 预研阶段真机在 Windows Defender 下实测；正式发布若遇误报，需做代码签名或提供清晰引导 |
| **大书整本耗时与发热** | 中 | 500 页 CPU 跑 5–12 分钟，风扇狂转 | 默认引导「先识别前 20 页 / 当前章节」；限制线程数 `<=4`；支持随时取消且断点保留已识别页 |
| **双栏/表格/公式失真** | 中 | 学术论文双栏串行、公式变乱码 | 双栏几何排序解决 80% 排版；公式/表格页引导用户直接用现有侧栏「区域截图」发视觉模型 |
| **子进程僵尸/内存泄漏** | 中 | 连续跑几百页内存上涨或取消后残留进程 | 60s 空闲回收 + 每识别 100 页主动重启一次 worker 防内存碎片 + Windows Job Object 保证主进程退出子进程必死 |
| **WPS PDF 复用** | 低 | WPS 侧栏也需要扫描件能力 | 后端 `/api/ocr/*` 与 `/api/page/prepare/ocr` 是通用桌面桥接口，WPS 侧栏只需调用同一组 HTTP/SSE 接口即可复用 |

---

## 6. 预研 PoC 验证计划（建议先花 1–2 天跑出真实数据）

在正式写产品代码前，建议先做一个极简 Go CLI 探针（不改主业务），用 **4 类真实样书** 拿定量结论：

1. **样本集**：
   - 中文纯扫描技术书（如《现代操作系统》扫描版，取 20 页含目录+正文+代码图）；
   - 英文双栏学术 PDF（扫描/无文本层，取 10 页）；
   - 模糊/倾斜老旧扫描件（取 10 页）；
   - 混合型 PDF（文字页 + 扫描图页混排）。
2. **量化验收指标**：
   - **DPI 拐点**：对比 `150 / 180 / 200 DPI` 下的 `pdftoppm` 耗时、RapidOCR 耗时、中文错字率，确定默认 DPI；
   - **速度与资源**：单页平均耗时（目标 ≤ 1.5s/页）、连续跑 100 页的 RSS 内存曲线（确认是否需要每 N 页重启）；
   - **准确率对照**：与之前测过的 Windows OCR 对比同页识别结果（中文正文、代码块、中英混排标点）；
   - **下游兼容**：把 OCR 拼出的 `\f` 文本直接喂给现有 `stripPDFFurniture` + `HybridOutlinePaths` + `stripTOC` + `ChunkText`，检查切块和搜索命中率；
   - **环境兼容**：在干净 Windows 11 + Windows Defender 默认开启环境下测试下载、解压、静默启动（无黑框）与强杀回收。

---

## 7. 决策记录与 PoC 探针使用说明

### 已确认方向与三书 PoC 实测结论（2026-12-27）

- **产品定位（方案 A）**：本地 RapidOCR 负责免费、离线给纯扫描件建全文索引和常规文字问答；复杂代码框、公式（如上标 `O(n²)`）、复杂表格与架构示意图，由侧栏现有的「区域截图 → 视觉模型」互补精读。
- **按需下载源**：先挂 GitHub Releases（manifest 置仓库 `releases/ocr.json`，走系统/配置代理，同时支持离线 `.zip` 手动导入兜底）。
- **默认触发策略**：始终由用户选择页范围（或全本）后触发，不做静默自动 OCR。
- **引擎策略**：专一做本地 RapidOCR（基于 `RapidOCR-json v0.2.0` 重打包 `.zip`），不引入 Windows OCR 双引擎维护成本。
- **实测锁定默认参数**：
  - 渲染格式：**彩色 JPEG（`pdftoppm -jpeg`）**（兼顾彩色底纹/彩底白字对比度，单页渲染仅 ~80–110ms，比 PNG 快 5 倍以上）；
  - 分辨率：**目标 `180 DPI` + 长边像素封顶 `2200px`**（按 `pdfinfo` 页面尺寸自动收敛，如 15.33in 虚大页自动降到 143 DPI）；
  - 推理参数：**`--ensureAscii=1 --doAngle=0 --mostAngle=0`**（避免 `--mostAngle=1` 把示意图密集页误投成倒置 180°；低分单页可按需回退 `--doAngle=1 --mostAngle=0`）；
  - 三书实测基线（4 线程）：冷启动 `197–338ms`、单页 OCR `1.16–1.97s`、峰值内存 `355–368MB`、正文置信度 `89.5%–96%`。

### 分阶段实施计划
- **M1（本期）**：`internal/ocr/` 按需下载、SHA-256 校验、防 ZipSlip 原子解压、离线 `.zip` 导入、卸载清理 + 桌面桥 `/api/ocr/*` 端点 + `releases/ocr.json` 清单与重打包脚本。
- **M2**：`pkg/document/extract/` 正式化 OCR 提取管线（`pdfinfo` / `pdftoppm` / 常驻 Worker 池 + 60s 空闲回收 + 取消即杀进程 + 布局后处理）+ SQLite `document_ocr_pages` 页级增量缓存 + `/api/page/prepare/ocr` 异步 SSE 进度端点。
- **M3**：浏览器扩展侧栏扫描件选页卡片/进度条/取消 UI + 桌面端设置页 OCR 组件管理 + WPS PDF 侧栏复用。

### PoC 探针（[cmd/ocr-probe/](../../cmd/ocr-probe/)）实测命令（Windows PowerShell）

1. 从 `hiroi-sora/RapidOCR-json` Releases 下载 Windows x64 包并解压到临时目录（或 `runtime/rapidocr/`）。
2. 在仓库根目录构建或直接运行探针（自动探测 `runtime/poppler/` 下的 `pdfinfo.exe`、`pdftotext.exe`、`pdftoppm.exe`）：

```powershell
# 1) 混合/扫描件抽样实测（默认 180 DPI，前 5 页，导出文本与 JSON 报告）
go run ./cmd/ocr-probe `
  -pdf "D:\电子书\现代操作系统扫描版.pdf" `
  -pages "1-3,17-19" `
  -dpi 180 `
  -ocr-bin "D:\tools\RapidOCR-json\RapidOCR-json.exe" `
  -out "tmp\ocr-180dpi.txt" `
  -json-report "tmp\ocr-180dpi.json"

# 2) DPI 对比（150 vs 180 vs 200，同一页范围）
foreach ($d in 150, 180, 200) {
  go run ./cmd/ocr-probe -pdf "D:\电子书\现代操作系统扫描版.pdf" -pages "17-19" -dpi $d -force `
    -ocr-bin "D:\tools\RapidOCR-json\RapidOCR-json.exe" `
    -out "tmp\ocr-${d}dpi.txt" -json-report "tmp\ocr-${d}dpi.json"
}
```

> 观察重点：`workerInitMs`（冷启动）、`avgOcrMsPerPage`（单页均值）、`totalRenderMs`（渲染耗时）、`doubleColumn`（双栏检测命中）、任务管理器中 `RapidOCR-json.exe` 的工作集内存峰值，以及 `tmp\ocr-*.txt` 人工可读性。
