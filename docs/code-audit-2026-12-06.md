# Absorb Go 代码审计报告

- 日期：2026-12-06
- 范围：`absorb-agent` 根模块全部 Go 代码、测试、构建与质量门禁，以及嵌套模块 `pkg/document`
- 方式：Phase 0 基线与工具校验 + 10 个只读子代理分域审查 + 主代理复核 P0/P1 证据
- 结论：构建、vet、现有测试全部通过；总覆盖率 59.5%。最高风险集中在本地 HTTP 桥的暴露面、抓取工具 SSRF、升级链路、聊天并发、文档索引一致性和大 PDF 内存占用。

## 一、执行摘要

### 1.1 基线结果

| 项目 | 结果 |
|---|---|
| `go build ./...` | 通过 |
| `go vet ./...` | 通过 |
| `go test ./... -count=1` | 37 个根模块包，751 个用例，721 通过，30 跳过，0 失败 |
| 总覆盖率 | 59.5%（7953 语句，覆盖 4731） |
| 格式 | 67 个文件被 `gofmt -l` 标记；其中 56 个是 CRLF，11 个是真实格式差异 |
| 静态检查 | 无 TODO/FIXME；`golangci-lint`、`staticcheck`、`govulncheck` 未安装；race detector 不可用（CGO=0，无 gcc） |
| 嵌套模块 | `pkg/document` 有独立 `go.mod`，不在 `go test ./...`、`go vet ./...`、lint 和 CI 范围内 |

### 1.2 Top 10 风险

| 排名 | ID | 级别 | 问题 | 位置 |
|---|---|---|---|---|
| 1 | P0-01 | P0 | 桌面端 HTTP 桥监听全部网卡，所有端点无鉴权且 CORS 为 `*` | `internal/bridge/bridge.go:75`、`main.go:262` |
| 2 | P1-01 | P1 | 同会话并发请求未互斥，`RunRegistry` 单值映射导致取消失效、状态覆盖 | `internal/chat/handler.go:56-78,238-239` |
| 3 | P1-02 | P1 | `fetch_page` 无 URL 校验，可访问本机/内网，与无鉴权桥组合可外泄知识与会话 | `tool/fetch_page/fetch_service.go:118-134` |
| 4 | P1-03 | P1 | 升级器把远端文件名拼进 PowerShell 单引号；升级链路未校验重定向降级 | `internal/upgrade/applier_windows.go:32-33`、`checker.go:38-45` |
| 5 | P1-04 | P1 | 本地 PDF 上限 256MB 且整文件读入，叠加 poppler/pdftohtml/docling 多份副本，易 OOM | `pkg/document/extract/extract.go:120-143` |
| 6 | P1-05 | P1 | 索引失败标记复用已取消的 ctx；检索不校验索引状态与正文 hash，旧索引继续服务新正文 | `internal/document/index.go:81-91`、`internal/store/sqlite/documentindex.go:235-266` |
| 7 | P1-06 | P1 | 配置读取/解析失败直接 panic，发生在日志初始化之前，桌面端启动即崩溃且无提示 | `internal/conf/config.go:214-222` |
| 8 | P1-07 | P1 | `pkg/document` 的 21 个测试文件、vet、lint 完全不进入 CI/发布门禁 | `Makefile:67`、`.github/workflows/ci.yml:170` |
| 9 | P1-08 | P1 | Native Messaging 协议实现覆盖率仅 7.8%，帧编解码、ping、端口漂移、自愈均无测试 | `internal/nativehost/nativehost_test.go`、`nativehost.go:68` |
| 10 | P1-09 | P1 | 文档评测测试依赖共享临时库与执行顺序，干净环境首轮必跳过；本地 PDF 正向路径在 CI 永不执行 | `internal/document/miss_autopsy_test.go:82`、`localfile_test.go:63` |

> **2026-12-06 修复进度**：P0-01、P1-01、P1-02、P1-03 已修复，明细见各节末尾「修复记录」；其余未动。

## 二、审计范围与方法

### 2.1 范围

包含：

- 根包：`main.go`、`app.go`、`embed.go`、`upgrade.go`
- `cmd/`：9 个开发/验收/发布工具
- `internal/`：chat、retrieval、document、docadapter、store、store/sqlite、store/storage、knowledge、conf、profile、kind、errs、upgrade、nativehost、extsync、bridge、desktop、extension、obs、log、telemetry
- `tool/`：askuser、fetch_page、pageretriever、read_page、recall_history、search_document
- `pkg/document`：嵌套模块，含 extract、fetchhttp、inferhttp、storelite、examples
- 全部 `*_test.go`、`Makefile`、`.golangci.yml`、`.github/workflows/ci.yml`、`release.yml`

不包含：前端 Vue/TS 与扩展 JS 的业务实现；仅在影响 Go 侧契约时引用。

### 2.2 判定依据

权威顺序固定为：

1. 可编译、可测试、可复现的运行结果
2. Go 官方文档、语言规范、标准库实现
3. 项目既有约定（注释、Makefile、go.mod、设计文档）
4. `.codebuddy/skills` 中的 Go 技能，仅作为检查清单

技能适用性：

- 作为硬性依据：`golang-safety`、`golang-concurrency`、`golang-context`、`golang-error-handling`、`golang-database` 的 `database/sql` 语义部分、`golang-testing` 的测试机制部分
- 作为强参考：`golang-code-style`、`golang-naming`、`golang-lint`、`golang-documentation`、`golang-structs-interfaces`、`golang-data-structures`
- 仅作视角：`golang-performance`、`golang-benchmark`、`golang-observability`、`golang-security`、`golang-design-patterns`、`golang-dependency-injection`、`golang-project-layout`、`golang-troubleshooting`、`golang-modernize`
- 未参与：CLI/Cobra/Viper/GraphQL/gRPC/Swagger/samber 系列、`golang-how-to`、`chrome-extension-ui`

风格偏好、作者个人约定不算缺陷；无法用代码或实测证实的判断标为“待确认”。

### 2.3 验证状态

本报告中的 P0/P1 均经过主代理回读源码复核；覆盖率、构建、vet、测试、格式数据来自实际命令。未执行破坏性复现（如真实 SSRF、OOM、升级注入），涉及利用条件的地方在条目中注明。

## 三、基线明细

### 3.1 测试与覆盖率

总覆盖率 59.5%。按包：

| 包 | 覆盖率 | 备注 |
|---|---:|---|
| `cmd/absorb-eval` | 0.0% | 无测试 |
| `cmd/absorb-m2verify` | 0.0% | 无测试 |
| `cmd/cli-probe` | 0.0% | 无测试 |
| `cmd/genfeed` | 0.0% | 无测试 |
| `cmd/m32-accept` | 0.0% | 无测试 |
| `internal/desktop` | 0.0% | 无测试，Windows Win32/tray |
| `internal/docadapter` | 0.0% | 无测试，生产入口使用 |
| `internal/log` | 0.0% | 无测试 |
| `tool/askuser` | 0.0% | 无直接测试，主链路由 chat 间接覆盖 |
| `internal/nativehost` | 7.8% | 仅白名单/manifest 测试 |
| 根包 | 23.9% | 启动/装配为主 |
| `internal/conf` | 36.8% | 配置默认值/panic 路径未测 |
| `tool/pageretriever` | 39.8% | 仅图片占位测试 |
| `internal/extension` | 40.9% | 安装/定位路径 |
| `cmd/absorb-reindex` | 53.3% | smoke 测试 |
| `internal/store/sqlite` | 57.6% | 事务/迁移/检索部分覆盖 |
| `internal/retrieval` | 59.5% | |
| `cmd/syncversion` | 61.2% | |
| `tool/recall_history` | 61.8% | |
| `internal/kind` | 63.0% | |
| `cmd/genicon` | 65.5% | |
| `internal/obs` | 68.2% | |
| `internal/errs` | 69.4% | |
| `internal/store` | 69.9% | |
| `internal/extsync` | 70.1% | |
| `cmd/visual-check` | 21.9% | 工具类 |
| `internal/profile` | 72.1% | |
| `absorb-agent/skills` | 75.0% | |
| `internal/bridge` | 78.5% | |
| `internal/document` | 82.2% | 默认模式；28 个评测用例被跳过 |
| `internal/chat` | 82.6% | |
| `internal/document` 之外的 `pkg/document` | 未统计 | 嵌套 module，CI 不执行 |
| `internal/store/storage` | 82.8% | |
| `tool/fetch_page` | 82.6% | |
| `internal/knowledge` | 83.4% | |
| `internal/telemetry/tokentracker` | 86.3% | |
| `tool/search_document` | 90.3% | |
| `internal/upgrade` | 92.1% | |
| `tool/read_page` | 96.9% | |

覆盖率口径问题：

- 未使用 `-coverpkg=./...`，跨包调用不计入，`internal/store/sqlite/modelconfig.go` 显示 0% 但被根包测试大量间接覆盖。
- 5 个零测试 cmd 工具约 620 条语句，把总覆盖率向下拉约 7.8 个百分点；剔除后约 64.5%。
- 30 个测试级跳过集中在 `internal/document`、`tool/search_document`、`internal/obs`；默认覆盖率不包含被跳过的评测断言。

### 3.2 格式与仓库卫生

- 11 个文件存在真实 gofmt 差异：`cmd/m32-accept/main.go`、`internal/chat/prior_knowledge_test.go`、`internal/docadapter/adapter.go`、`internal/knowledge/retrieval_test.go`、`pkg/document/chunker_bench_test.go`、`pkg/document/ingest.go`、`pkg/document/options.go`、`pkg/document/pipeline.go`、`pkg/document/types.go`、`pkg/document/inferhttp/inferhttp.go`、`pkg/document/inferhttp/inferhttp_test.go`。
- 56 个文件使用 CRLF。仓库无 `.gitattributes`，`core.autocrlf=true`，导致 `gofmt -l` 在 Windows 上持续报脏。
- 无 TODO/FIXME/HACK。
- 根目录存在未跟踪的构建产物与日志（`absorb-m2verify.exe`、`m32-accept.exe`、`pw-live.log`、`vitest-*.log`），已被 `.gitignore` 忽略，不影响提交。

### 3.3 静态扫描摘要

- `panic`/`os.Exit`/`log.Fatal` 主要位于 `main.go`、`cmd/*`；库代码中有 `internal/conf/config.go:218/221`、`internal/chat/prompt.go:142`、`internal/nativehost/nativehost.go:91`。
- 生产 HTTP 客户端大多设置了超时；`tool/fetch_page/fetch_service.go:82` 依赖调用方 ctx，服务层无兜底超时。
- `io.ReadAll` 的生产路径多数带 `io.LimitReader`；`cmd/cli-probe` 为本地探活。
- 未发现 SQL 字符串拼接注入；迁移中的 `PRAGMA user_version = %d` 为常量整数。
- 测试中 8 处 `time.Sleep`，包括 1100ms、500ms、50ms；多处固定端口、全局 env、共享临时 SQLite。

## 四、P0 发现

### P0-01 桌面端 HTTP 桥监听全部网卡，所有端点无鉴权且 CORS 为 `*`

位置：

- `internal/bridge/bridge.go:75`：`net.Listen("tcp", ":"+strconv.Itoa(int(b.port.Load())))`
- `main.go:262`：桌面形态 `bridge.New(0, ...)`，即监听 `0.0.0.0:<随机端口>`
- `internal/bridge/bridge.go:68`：`http.Server{Handler: mux}`，未设置 `ReadHeaderTimeout/ReadTimeout/WriteTimeout/IdleTimeout`
- `main.go:266-278`：桥内注册知识库、文档准备、扩展会话镜像、ask_user 续答、可视化事件、trace 查看器
- `internal/chat/handler.go:138`、`internal/knowledge/http.go:53`、`internal/extsync/http.go:46`、`internal/document/http.go:30`、`internal/obs/visualevent.go:52`：统一 `Access-Control-Allow-Origin: *`

证据：

- `bridge.Start()` 直接监听 `":"+port`，注释和日志却写 `http://localhost:%d`。
- CLI 分支 `main.go:169` 明确使用 `127.0.0.1:0`，obs 调试端口也绑定 `127.0.0.1`，桌面桥是唯一的不一致。
- 桥内所有 handler 没有 token、Origin、Sec-Fetch 或来源校验；`bridge.CorsPreflight` 对任意 Origin 返回 204 并放行 POST。

影响：

- 同一局域网主机可调用 `/api/ask` 消耗用户付费模型额度、读写知识库、读取 `ext_session_mirror` 中的完整会话、读取 trace（含问题截断、session、SQL 错误原文）。
- 任意网页可对 `http://127.0.0.1:<port>` 发起简单 GET（`/api/knowledge`、`/api/ext/sessions`）或经预检的写请求；是否被 Private Network Access 阻断取决于浏览器版本，不能作为防线。
- 与 P1-02 的 `fetch_page` SSRF 组合，可把本机桥数据读入模型上下文再外带。

验证：代码路径确认；未在真实局域网环境做未授权访问探测。

建议：

1. 桌面桥改为 `net.Listen("tcp", "127.0.0.1:"+port)`。
2. 启动时生成随机 token，写入 `bridge.port` 同目录的旁路文件或经 Native Messaging 下发给扩展；所有 `/api/*`、`/ext/*` 校验 token。
3. CORS 只回显 `chrome-extension://<白名单 ID>`，不使用 `*`。
4. 服务端补 `ReadHeaderTimeout`、`ReadTimeout`、`IdleTimeout`；SSE 可保留 `WriteTimeout=0` 但需写截止时间（见 P2-01）。

**修复记录（2026-12-06）**：已按建议 1、4 修复——

- `bridge.Start()` 改绑 `127.0.0.1:<port>`；`http.Server` 补 `ReadHeaderTimeout=10s`、`IdleTimeout=120s`（SSE 依赖流式写，Read/WriteTimeout 保持零值）。
- 建议 2（token 鉴权）暂缓：需 nativehost 下发 + 扩展存储 + 桥中间件 + e2e mock 同步改的跨层协议变更，单独立项。
- 建议 3（CORS 白名单）不可行：扩展为解包加载（无固定 key），ID 随安装路径变化，nativehost manifest 本就允许所有 ID；收紧前提是固定扩展 key，属产品决策。
- 残余暴露面从「局域网任意主机」缩至「本机进程」，本机无鉴权访问归入 P2-51 本地信任边界范畴。

## 五、P1 发现

### P1-01 同会话并发请求未互斥，取消映射与状态写入会互相破坏

位置：

- `internal/chat/handler.go:56-78`：`RunRegistry.bySession` 为 `map[string]string`，`set` 直接覆盖，`del` 无条件删除
- `internal/chat/handler.go:238-239`、`answer.go:104-105`、`resume.go:148-149`：三个入口都是 `set` 后 `defer del`
- `internal/store/sqlite/sqlite.go:441-470`：`AppendEvent` 先把事件合并进内存 session，再把整行 `sess.State` 写回

证据：

- 同一 session 同时存在 Ask 和 Answer（双击、前端重试、旧卡片续答）时，后者覆盖前者的 requestID；先结束的请求 `del` 掉仍存活 run 的映射，`/api/cancel` 查不到或命中旧 ID。
- 两个 run 各自持有启动时的会话副本，后写者用整行 `State` 覆盖前者的 `StateDelta`；两条用户消息先落库、两份回答再落库，轮次交错。

影响：

- “停止生成”失效或中断错误 run；run 继续跑到 5 分钟上限。
- 摘要、L1 工作集、参考材料重申读到半轮历史；同步摘要、await-user-reply 等状态键可能丢失。

建议：

- 入口加会话级 try-lock：同 session 有在途 run 时返回 409 或明确提示“上一轮仍在生成”。
- `RunRegistry` 改为按 requestID 存储，`del` 使用 compare-and-delete；`set` 时若已有在途 run，先取消或拒绝。
- 会话状态改为按 delta 合并持久化，避免整行覆盖。

**修复记录（2026-12-06）**：已按建议 1、2 修复——

- `RunRegistry.set` → `trySet`：同会话已有在途 run 时拒绝注册（不再覆盖）；`del` 改为按请求比对删除（CAS），先结束的请求不得误删后启动 run 的映射。
- 三入口接入互斥：`/api/ask` 忙碌回 SSE error「上一轮回答仍在生成，请等待完成或先停止后再提问」；`/api/ask/answer` 回 HTTP 409 JSON；恢复轮忙碌时跳过（主轮 `trySet` 兜底，不与在途 run 重叠）；`/api/cancel` 的 del 同步改 CAS。
- 建议 3（State 按 delta 合并）未做：入口互斥后同会话并发 run 不复存在，整行覆盖的触发条件已消除；`AppendEvent` 无事务/静默吞错仍存在（P2-24），但仅剩单写者，风险降级。
- 新增 `TestRunRegistryConcurrencyGuard`（互斥、CAS、跨会话、空参数防御）。

### P1-02 `fetch_page` 无 URL 校验，可被提示注入用于 SSRF

位置：

- `tool/fetch_page/fetch_page.go:45-57`：工具只接收 `URL`，直接交给 `FetchPageService`
- `tool/fetch_page/fetch_service.go:118-134`：仅 `strings.TrimSpace`，无 scheme/host 校验
- `tool/fetch_page/fetch_service.go:79-83`：`httpfetch.NewTool` 未注册 `WithAllowedDomains/WithBlockedDomains`
- `pkg/document/fetchhttp/policy.go:34`：项目已有 `ValidatePublicURL`，但 `fetch_page` 未调用
- `internal/docadapter/pdfsource.go:61-84`：第二条独立 HTTP 客户端，重定向同样不逐跳校验

证据：

- httpfetch 的 URL 校验依赖可选的 `urlValidators`；Absorb 未配置，默认不拒绝 loopback/私网/链路本地地址。
- 默认 `http.Client` 跟随重定向且无 `CheckRedirect`。
- `internal/document/prepare.go` 使用策略终审，但 `fetch_page` 是对模型开放的工具入口，路径不同。

影响：

- 阅读不可信网页时，页面可诱导模型调用 `fetch_page` 访问 `127.0.0.1:<bridge port>`、内网服务、云元数据地址，把返回内容写入知识库或下一轮上下文。
- 与 P0-01 组合可读取本地知识/会话并经模型输出外带；重定向可绕过仅校验初始 URL 的策略。

建议：

- `Fetch` 入口复用/迁移 `ValidatePublicURL`，拒绝 loopback、私网、链路本地、`.local`、`.internal`。
- 用 `Transport.DialContext`/`DialControl` 校验实际连接 IP，防 DNS rebinding。
- 设置 `CheckRedirect`，逐跳校验；跨主机重定向直接拒绝。
- `pkg/document/fetchhttp/policy.go` 与 `internal/docadapter/pdfsource.go` 共用同一策略。

**修复记录（2026-12-06）**：已按建议 1、3、4 修复——

- `Fetch` 入口复用 `fetchhttp.ValidatePublicURL`（默认构造即严格）；`http.Client` 加 `CheckRedirect` 逐跳复用同一校验器；`pdfsource.FetchBytes` 第二客户端同防线（入口校验 + CheckRedirect）。
- 新增 `WithURLValidator` 注入缝：httptest 夹具在 127.0.0.1，测试注入放行函数；回归测试 `TestFetchService_RejectsPrivateURL` 锁定「默认构造必须拒绝环回/私网/链路本地/`file://`」语义，防防线被测试悄悄绕过。
- 建议 2（`DialContext` 校验实际连接 IP 防 DNS rebinding）未做：与 document 路径同口径，留后续增强。
- 刻意取舍：内网页面经工具抓取失败（公网校验优先）；用户浏览的内网页面仍走扩展端内容采集，不受影响。

### P1-03 升级链路：PowerShell 文件名注入与重定向降级

位置：

- `internal/upgrade/applier_windows.go:32-33`：`fmt.Sprintf("Start-Process -FilePath '%s'", pkgPath)`
- `internal/upgrade/feed.go:39-42`：artifact `Name` 只校验非空
- `internal/upgrade/download.go:45-52`：`pkgPath` 由 `filepath.Base(a.Name)` 拼接
- `internal/upgrade/checker.go:38-45`：只校验初始 URL 为 HTTPS，默认 client 跟随重定向
- `internal/upgrade/download.go:36-38`：下载同样只校验初始 URL
- `internal/upgrade/download.go:51-52,67`：固定 `<name>.part`，`O_CREATE|O_TRUNC`，非 `CreateTemp`

证据：

- 文件名允许单引号、分号、反引号；拼进 PowerShell 单引号字符串后形成命令注入。
- Windows 文件名允许单引号；合法名字含 `'` 时安装也会失败。
- feed 的 `notes_url` 未校验协议，前端直接 `BrowserOpenURL`。
- 下载无字节上限、无文件锁；校验完成到安装启动之间存在 TOCTOU。

影响：

- feed 被篡改或由第三方控制时，可在用户无 UAC 确认的情况下执行任意 PowerShell；安装包本身仍受 SHA256 约束，但注入点在提升之前。
- HTTPS→HTTP 重定向可被利用伪造整份 feed（需要 feed 服务端配合或 open redirect）。
- 并发升级、磁盘占满、临时文件被替换。

验证：代码路径确认；未构造真实 feed 做注入复现。

建议：

- artifact `Name` 白名单：`^[A-Za-z0-9._-]+\.exe$`。
- 改用 `ShellExecute`/`exec.Command` 直接传递参数，或至少对单引号做 `''` 转义并使用绝对路径调用 PowerShell。
- `CheckRedirect` 拒绝非 HTTPS 目标，最好同 host；下载与 feed 均加 `io.LimitReader` 和 `Artifact.Size` 校验。
- 临时文件用 `os.CreateTemp` + 独占句柄；安装前重新校验 SHA256。

**修复记录（2026-12-06）**：已按建议 1、2、3（部分）修复——

- `feed.go` artifact 名白名单 `^[A-Za-z0-9][A-Za-z0-9._-]*$`：比建议更宽（不强制 `.exe` 后缀，兼容多平台产物命名），同样拒绝单引号/分号/空白/路径分隔符。
- feed 拉取与安装包下载共 3 个 client 加 `httpsRedirects`（拒绝 HTTPS→HTTP 降级；未做同 host 限制——feed 与下载 host 不同属正常部署）。
- `applier_windows.go` 单引号 `''` 转义兜底（保留 PowerShell 方案，未改 ShellExecute，最小改动）。
- 未做：`io.LimitReader`/`Artifact.Size` 校验与 `CreateTemp`/TOCTOU（P2-48/P2-49 范畴）；`notes_url` 协议校验（前端 `BrowserOpenURL`，随前端批次）。

### P1-04 大 PDF 提取的内存峰值不可控

位置：

- `pkg/document/extract/extract.go:120-143`：`maxLocalPDFBytes = 256MB`，随后 `os.ReadFile` 整文件进内存
- `pkg/document/extract/poppler.go:106-136`：写临时文件并 `cmd.Output()` 全量缓冲 stdout
- `pkg/document/extract/outline.go:92-104`：`pdftohtml -xml -stdout` 全量 XML 进内存
- `pkg/document/extract/structure.go:68-75`：docling 再解析一份，签名不含 ctx
- `internal/docadapter/pdfsource.go:76-82`：远程 PDF 同样整块读入，`MaxContentMB` 可被用户调大且无上限校验

影响：

- 200MB 级 PDF 的峰值可达文件大小的 3~5 倍，桌面 Wails 进程可能被 OOM 杀掉；不是单请求失败，而是整个应用崩溃。
- 大文件重复解析（httpfetch、poppler、pdftohtml、docling），临时文件异常退出会残留。
- docling 解析不可取消，客户端断开后仍继续占用 CPU/内存。

建议：

- 本地门限降到 50~80MB，或改为流式/共享临时文件。
- `Fetch.MaxContentMB` 加硬上限；`pdftohtml` 加 `-i` 并只取 `<outline>`，必要时限定页范围。
- 对超大文件跳过 docling/pdftohtml，仅保留 poppler 文本。
- 给外部进程 stdout 加 `io.LimitReader`，给 docling 加可取消包装或总时长护栏。

### P1-05 文档索引失败后旧索引继续服务新正文

位置：

- `internal/document/index.go:81-91`：索引构建失败时用同一个 `ctx` 调 `ReplaceDocumentIndex(..., nil, failedState)`；若失败原因就是 ctx 取消/超时，标记也写不进去
- `internal/store/sqlite/documentindex.go:98-104,235-266`：失败时保留旧 chunks；检索 SQL 不检查 `index_status` 或 `indexed_content_hash`
- `internal/store/sqlite/documents.go:48-52`：正文已更新为新版本
- `tool/search_document/search_document.go:250-255`：用旧 chunk 的偏移在新正文上算页号/回链

影响：

- 用户看到新正文，但问答引用、页码、高亮、建议问题来自旧索引；章节可能已经不存在。
- 取消/超时场景下状态既不是 failed 也不是新版本，后续只能靠下一次 prepare 全量重建。

建议：

- 失败标记使用 `context.WithoutCancel(ctx)` + 短超时。
- 检索/注入入口校验 `index_status == ready && indexed_content_hash == content_hash`，不匹配则对该文档降级为“无索引/待重建”。
- 或把正文更新与索引替换放进同一事务，取消时整体不提交。

### P1-06 配置读取/解析失败直接 panic，桌面端启动即崩溃

位置：

- `internal/conf/config.go:214-222`：`os.ReadFile` 失败、`yaml.Unmarshal` 失败均 `panic`
- `main.go:115`（CLI）、`main.go:230`（桌面）、`upgrade.go:163` 调用前只保证文件存在，不保证可读/语法正确
- `app.go:202-214`：`SaveSettings` 用启动时快照全量覆盖 `config.yaml`，原地截断写入

影响：

- 用户手改 YAML（缩进/引号错误、权限、文件占用）会导致启动崩溃，且 panic 发生在 `log.InitLogging` 之前，桌面双击无控制台、无日志、无错误对话框。
- 写入过程崩溃/断电会留下损坏 YAML，下次启动继续 panic，无法自愈。
- 运行期外部修改或新版本新增配置键会被 `SaveSettings` 静默丢弃。

建议：

- `LoadConfig(path) (Config, error)`；调用方记录日志、弹窗或返回退出码。
- 解析失败时回退内嵌默认配置并提示用户；启用 `yaml.Decoder.KnownFields(true)` 暴露未知字段。
- `SaveSettings` 只合并变更字段，写临时文件后 `os.Rename` 原子替换。

### P1-07 嵌套模块 `pkg/document` 完全不在 CI/质量门禁内

位置：

- `pkg/document/go.mod`：独立 module；根 `go.mod:165` 通过 `replace` 引用
- `Makefile:67`、`.github/workflows/ci.yml:170`、`release.yml:56`：只执行根目录 `go test ./...`
- `ci.yml:66,96,98-104,139-140`：`go mod tidy -diff`、`go vet`、`golangci-lint`、`go build/test -c` 也只覆盖根 module

证据：

- `pkg/document` 有 21 个 `_test.go`、4 个 benchmark，包含 SSRF 校验、chunker、PDF 提取、storelite 测试。
- 这些测试从未在 CI 或 `make test` 中执行；`go vet`/lint 也不进入嵌套 module。

影响：

- 核心文档库的改动没有自动化门禁；SSRF 策略、切块、PDF 解析回归只能在本地手工发现。
- 覆盖率分母不含该库，整体质量指标失真。

建议：

- Makefile 增加 `go -C pkg/document test ./...`、`go -C pkg/document vet ./...`、lint 与 `go mod tidy -diff`。
- CI 增加独立 job 或矩阵步骤；release 依赖该 job。

> **P1-07 修复记录（2026-12-07）**：Makefile 新增 `test-pkgdoc` 目标（`go test -C pkg/document`）并纳入 `make test` 链；ci.yml 的 test-go job 新增"嵌套文档库 pkg/document 测试与 vet"步骤（`go test -C` + `go vet -C`）。lint/tidy 暂未纳入（golangci 配置未覆盖嵌套 module），21 个测试文件与 vet 已进 CI。

### P1-08 Native Messaging 协议实现覆盖率仅 7.8%

位置：

- `internal/nativehost/nativehost.go:68`：`runHost` 注释声明“stdin/stdout/上报/端口读取均可注入（单测）”
- `internal/nativehost/nativehost_test.go`：仅覆盖 `allowedOrigin` 与 `nativeHostManifest`
- 覆盖率：`RunNativeHost`、`runHost`、`readNMMessage`、`writeNMMessage`、`watchBridgePort`、`readBridgePort`、`bridgePortReply`、`reportExtEvent` 全部 0%

影响：

- 4 字节长度前缀、零长/超 1MB 帧拒绝、ping/pong、get-port、端口漂移 probe、2 分钟自愈上报均无测试。
- 这些路径出错只表现为“扩展连不上”，回归不可见。
- `nativehost.go:91` 的自愈 goroutine 直接 `os.Exit(0)`，使其不可在进程内测试。

建议：

- 用 `bytes.Buffer`/`io.Pipe` 覆盖帧编解码边界与 `runHost` 消息分派。
- 注入 exit 函数替代 `os.Exit`；`watchBridgePort` 用短 interval + 可注入 `readPort` 断言 probe 只发一次。

> **P1-08 修复记录（2026-12-07）**：nativehost_test.go 从 2 个测试扩到 12 个，新增覆盖：帧编解码（round-trip/小端前缀/零长与超 1MB 与截断拒绝）、runHost 分派（ping→pong、get-port→bridge 应答、坏 JSON 与未知类型跳过、损坏帧退出）、上报序列（connect 首报 + 每消息重报 + disconnect/eof，锁定"重报"设计语义）、watchBridgePort（漂移发 probe/稳定期零流量）、readBridgePort 四分支（经 t.Setenv APPDATA 重定向）、reportExtEvent（httptest 桥端点 + pid/reason 载荷 + 端口未知静默放弃）。runHost 自愈 2 分钟自杀路径因 os.Exit 不可进程内测试，仍以评审覆盖。

### P1-09 文档评测测试依赖执行顺序与共享状态

位置：

- `internal/document/miss_autopsy_test.go:80-91`：要求先跑 `TestSynonymRetrievalMarksAB` 建镜像
- `internal/document/poppler_eval_test.go:542`：`TestSynonymRetrievalMarksAB` 位于字典序更晚的文件
- 28 个测试级 skip 集中在 `internal/document`，共享 `%TEMP%\absorb-m1-check.db`
- 18 处 `retrieval.SetSharedEmbedder` 未在 `t.Cleanup` 中恢复；只有 `snapshot_golden_test.go:263-269` 做了还原
- `internal/document/localfile_test.go:63,147-153`：`docs/pdf` 被 `.gitignore:26` 忽略，CI 中必然跳过本地 PDF 正向路径
- `pkg/document/extract/poppler_test.go`：poppler 缺失时同样跳过

影响：

- 干净副本首次运行必跳过，第二次才可能通过；评测结果依赖机器状态和轮次。
- 全局 embedder/reranker 污染同包后续用例；skip 在报告里显示为绿色，掩盖检索质量回归。
- “拖入本地 PDF 成功”的核心链路在 CI 零覆盖。

建议：

- 每个用例复制独立 DB 到 `t.TempDir()`；把建镜像抽成 fixture helper 或 `t.Run` 前置步骤。
- 全局共享组件一律 `t.Cleanup` 还原。
- 评测用例使用 `//go:build eval` 与默认单测隔离。
- 用 `pkg/document/extract/testdata/minimal.pdf` 作为固定 fixture，或 CI 安装 poppler。

### P1-10 本地 HTTP 服务缺少请求体上限与服务器超时

位置：

- `internal/bridge/bridge.go:68`：`http.Server` 无 `ReadHeaderTimeout/ReadTimeout/WriteTimeout/IdleTimeout`
- `main.go:184`：CLI 模式 `http.Serve(l, mux)` 同样无超时
- `internal/chat/handler.go:141`、`answer.go:54`、`internal/knowledge/http.go:74,139`、`internal/document/http.go:50`、`internal/obs/visualevent.go:61`、`bridge.go:152`：裸 `json.NewDecoder(req.Body).Decode`
- 对照：`internal/extsync/http.go:73` 已使用 `http.MaxBytesReader`

影响：

- 慢速头/慢速体可占满连接与内存；图片 32MiB 预算在完整解码后才校验。
- 任意大 JSON 在解码阶段即可把桌面进程内存拉高；与 P0-01 组合放大攻击面。

建议：

- 桥统一设置 `ReadHeaderTimeout`、`ReadTimeout`、`IdleTimeout`。
- 所有 JSON 端点加 `http.MaxBytesReader`，超限返回 413；图片预算在流式解码前预检。

## 六、P2 发现

以下条目均至少有代码路径证据；标注“子代理”的条目未逐行回读，但位置与行为描述一致。

### 6.1 聊天与检索

| ID | 位置 | 问题 | 影响 | 建议 |
|---|---|---|---|---|
| P2-01 | `internal/chat/handler.go:405-408,161-164` | `writeSSE` 丢弃写错误，`Flush` 不检查，无写截止时间 | 客户端停止读取但保持 TCP 时写永久阻塞，goroutine/连接泄漏 | 用 `http.NewResponseController.SetWriteDeadline`，写失败即判定断连并计数 |
| P2-02 | `internal/chat/workingset.go:79-88,112-131` | L1 token 估算只统计 `Content`，忽略 `ContentParts` 文本 | 多模态轮次预算被低估，实际注入超限 | 按 ContentParts 文本一并计数 |
| P2-03 | `internal/chat/prompt.go:185,201-215` | 记忆检索用 `context.WithTimeout(context.Background(), 1.5s)`，未透传请求 ctx | 取消后仍阻塞 1.5s，占用 SQLite 连接 | `BuildUserMessage(ctx, ...)` 透传请求 ctx |
| P2-04 | `internal/chat/model.go:61-67`、`invocation.go:341`、`handler.go:325-329` | Debug 日志打印完整请求体（含 base64 图片）、完整 prompt 与回答 | 隐私内容落盘，日志 GB 级膨胀 | 剥离 image part、截断正文，归入显式排障开关 |
| P2-05 | `internal/telemetry/tokentracker/tracker.go:117-139` | 每次上报裸起 goroutine，无队列上限/Close/Flush，buckets 只增不清理 | 进程退出丢尾部用量，长期运行内存增长 | 单 worker + 有界队列 + Close drain；按天清理 |
| P2-06 | `internal/chat/model.go:124-132` | `DynamicModel.cache` 无上限，每个 key 持有独立 Transport | 频繁改 Key/BaseURL 造成内存与空闲连接慢性泄漏 | 淘汰旧 key 并 `CloseIdleConnections`，或只缓存当前默认模型 |
| P2-07 | `internal/chat/memory.go:96-116` | 长期记忆服务的 SQLite 句柄与异步 worker 从未关闭 | 退出时在途记忆写入可能丢失，重复构造累积连接 | 由装配层持有并在 shutdown 调用 `Close()` |
| P2-08 | `tool/askuser/askuser.go:268-276`、`internal/chat/pending.go:77-93` | `BuildSkippedUpdate` 无调用方；用户跳过旧提问后旧 ticket 永远“未回答” | 延迟/重试/旧卡片仍可续答，过期答案注入当前会话 | 新问题路径写入 skipped 更新，或拒绝非最新 pending ticket |

### 6.2 文档与文档库

| ID | 位置 | 问题 | 影响 | 建议 |
|---|---|---|---|---|
| P2-09 | `internal/document/index.go:127-141` | `vecs` 长度未校验，`rows[i]` 可能越界 panic | 外部 Embedder 少返回向量时 prepare 中断，正文已落库、索引未建 | 长度不等标记 failed 并返回 |
| P2-10 | `internal/document/index.go:44-52` | 词法幂等快路径只比对 content/chunker/tokenizer hash，不刷新 FTS title | 页面改标题后 FTS 仍用旧标题加权 | title 纳入索引指纹或原地更新 FTS title |
| P2-11 | `internal/document/prepare.go:104`、`internal/store/sqlite/documents.go:48-52` | 空 title 会覆盖既有标题 | 知识来源展示与 FTS 权重丢失 | 空 title 不覆盖非空旧值 |
| P2-12 | `internal/document/prepare.go:177-208` | 重新 prepare 可把 ready 全文降级为 partial | 站点临时返回不完整内容会覆盖全文并重建索引 | ready→partial 时保留旧正文或要求显式确认 |
| P2-13 | `internal/document/prepare.go:121`、`index.go:74,181` | `Process` 已切块，`BuildIndex` 又完整切一次 | 大文档 CPU/内存翻倍 | 复用 `bundle.Chunks` 或提供仅提取入口 |
| P2-14 | `internal/docadapter/pdfsource.go:89-107` | `classify` 依赖第三方错误字符串映射产品状态；包无测试 | 依赖升级/本地化后状态静默退化为 network_error | 表驱动测试 401/403/超限/加密/空文本；错误带 `Err` |
| P2-15 | `internal/docadapter/pdfsource.go:61-84` | 独立 HTTP 客户端，重定向不逐跳校验；`http.DefaultTransport` 裸断言 | SSRF 绕过面；替换 Transport 时 panic | 复用统一策略；安全断言 |
| P2-16 | `pkg/document/extract/extract.go:154-157` | 本地加密/损坏/取消统一映射为 `no_text` | 用户提示与重试语义错误 | 解析 stderr/退出码区分 encrypted/corrupt/canceled |
| P2-17 | `pkg/document/types.go:105`、`search.go:40-41,127` | `TopK` 注释为上限/默认 8，`Search` 明确不截断，实际返回 recall 条并可翻倍 | 接入端展示/拼上下文拿到超量结果 | 出口截断或重命名字段并统一注释 |
| P2-18 | `pkg/document/doc.go:7-9`、`ports.go:8`、`README.md:34` | 文档声称 `fetchhttp.DefaultFetcher` 与 20MB 默认上限，实际不存在 | 按文档接入找不到类型，Fetcher 实现无默认 | 补实现或删改文档 |
| P2-19 | `pkg/document/ports.go:42-44`、`inferhttp/inferhttp.go:230`、`internal/docadapter/adapter.go:88-89` | Reranker 哨兵 `-1e9` 未导出，三处复制 | 任一侧改值即静默失配 | 导出 `RerankMissingScore` 单一符号 |

> **P2-19 修复记录（2026-12-07）**：ports.go 导出 `RerankMissingScore` 单一符号，inferhttp（库实现）改引端口符号、删除复刻常量。复核发现实际是**四份**：第四份在 `internal/retrieval/reranker.go:43`（审计遗漏）——该侧保持私有常量并注明契约（避免给底层 retrieval 引入对嵌套库的依赖），契约锁定落在桥接层：新增 `docadapter/adapter_test.go` 断言 retrieval 哨兵经 float32 转换后精确等于端口哨兵，两侧任一改值即测试失败。adapter.go:88-89 经核实仅注释提及哨兵、无独立常量（靠数值等价巧合，现已有测试兜底）。
| P2-20 | `pkg/document/pipeline.go:39-44` | `Pipeline.Fetch` 不执行 `FetchPolicy`，`Process` 执行 | 同一稳定面安全语义不一致 | `Fetch` 内执行 Check，或注释明确由 Fetcher 负责 |
| P2-21 | `pkg/document/storelite/sources.go:56-60,75-96` | 向量检索先全表加载每行完整正文，再排序截断 | 10 万块规模常驻 100MB 级内存 | 两阶段：先取 chunk_id+vector 算 topK，再回查详情 |
| P2-22 | `pkg/document/examples/basic/main.go:30-37` | 示例把端口入参当普通文本，忽略 Filter/topK，`Score=-Index` 未命中为 1 | 照抄示例得到全命中与错误排序 | 按词表/分词过滤，遵守 Filter/topK |
| P2-23 | `pkg/document/extract/outline.go:92` | `pdftohtml -xml -stdout` 未加 `-i` | 含图 PDF 可能在工作目录生成图片文件 | 加 `-i` 或输出到临时目录 |

### 6.3 存储层

| ID | 位置 | 问题 | 影响 | 建议 |
|---|---|---|---|---|
| P2-24 | `internal/store/sqlite/sqlite.go:445-470` | `AppendEvent` 的 `MAX(seq)`、INSERT、UPDATE 无事务，MAX 错误被吞 | 事件落库但 state/updated_at 未更新；并发写丢事件 | 三段写包进 `BeginTx`；MAX 错误必须返回 |
| P2-25 | `internal/store/sqlite/sqlite.go:230-234` | `json.Unmarshal("null", &state)` 后 map 为 nil，随后写入 panic | 摘要 worker panic（被 recover 后该轮摘要失败） | `if state == nil` 重新初始化，检查 Unmarshal 错误 |
| P2-26 | `internal/store/sqlite/sqlite.go:292`、`documentindex.go:28,243`、`chunkvectors.go:102` | 全局 `sync.Mutex` 覆盖读与写；GetSession 锁内解码全部事件 | 长会话/建索引期间所有检索与落库被串行阻塞 | 读写分离/RWMutex；锁内只扫描，锁外解码 |
| P2-27 | `internal/store/sqlite/sqlite.go:169` | `latestTagContent` 全量倒序扫描并逐行解码，持全局锁 | 从未划词的 scope 每轮追问都全量读历史 | 增加 scope 冗余列或单独存最新引用材料 |
| P2-28 | `internal/store/sqlite/sqlite.go:741` | `FetchEventSlice` 全 scope 加载后在内存按 seq 过滤 | recall_history 取 ≤12 条也付 O(N) | 改为 `WHERE seq BETWEEN ? AND ?` |
| P2-29 | `internal/store/sqlite/migrations.go:355` | `tableExists` 吞掉 Scan 错误，错误时按 fresh 处理 | 查询失败时跳过迁移前 `VACUUM INTO` 备份 | 返回 `(bool, error)`，查询失败中止启动 |
| P2-30 | `internal/store/sqlite/chunkvectors.go:39` | 空 `ChunkID` 自动生成 UUID，nil 向量静默跳过，但上层 Count 仍计入 | 孤儿向量，`VectorCount==ChunkCount` 误判就绪 | 空 ChunkID 报错；返回实际写入行数 |
| P2-31 | `internal/store/sqlite/documentindex.go:220` | `UpdateDocumentVectorState` 不检查 `RowsAffected` | 状态行缺失时静默返回 nil，向量状态丢失 | `RowsAffected==0` 视为错误或 upsert |
| P2-32 | `internal/store/sqlite/documentindex.go:243` | 检索 `limit` 静默夹到 50，接口注释未说明 | 评测按 400 取全量实际只得 50，召回结论失真 | 注释写明硬顶，或允许显式更大上限 |
| P2-33 | `pkg/document/storelite/storelite.go:103-110` | `PRAGMA busy_timeout` 只在一条连接上执行，未设 `SetMaxOpenConns` | 新连接 busy_timeout=0，并发写遇锁立即 `SQLITE_BUSY` | DSN `_pragma` 逐连接设置，或 `SetMaxOpenConns(1)` |
| P2-34 | `internal/store/sqlite/sqlite.go:37` | DSN 直接拼 `?_pragma=...`，无连接池参数；`:memory:` 每连接独立库 | 带 query 的 DSN 参数失效；测试池一旦放开第二条连接即 no such table | 用 `url.Values` 合并参数；测试用共享内存 DSN |
| P2-35 | `internal/store/sqlite/sqlite.go:398` | `DeleteSession` 两条 DELETE 无事务，不清理 `scope_urls`/`page_texts` | 启用删除会话后留下孤儿行 | 包事务并清理关联表 |
| P2-36 | `internal/store/sqlite/migrations.go:113`、`schema.go:248` | 升级库 `heading_marks` 可空，新库 `NOT NULL DEFAULT ''` | 新旧库约束漂移，未来 INSERT 行为不一致 | 迁移改为 NOT NULL DEFAULT '' |
| P2-37 | `internal/store/sqlite/migrations.go:395` | 备份名去重循环仅在 `os.IsNotExist` 退出 | 权限错误时无限追加后缀，启动卡死 | 其他错误直接返回 |
| P2-38 | `internal/store/sqlite/tokenusage.go:46` | Token 统计全表扫描，`kind` 无索引，无保留策略 | 长期使用后统计变慢并阻塞写 | 加索引/日汇总/保留窗口，聚合移出写锁 |

### 6.4 知识、配置与错误体系

| ID | 位置 | 问题 | 影响 | 建议 |
|---|---|---|---|---|
| P2-39 | `internal/store/sqlite/schema.go:135`、`internal/knowledge/service.go:103-114` | 唯一索引 `(item_id, source_type, quote_text)`，服务层允许多个 conversation 来源且 quote 为空 | 同一知识含 ≥2 个对话来源时第二条 INSERT 冲突，整个创建回滚返回 500 | 部分索引排除空 quote，或服务层按类型去重并映射 400 |
| P2-40 | `internal/knowledge/service.go:101` | dedupKey 由 session+event 生成，未校验 event ID 非空 | 旧扩展不传 event ID 时同会话所有保存共用一个 key，后续保存静默返回旧条目 | 空 event ID 返回 400，或改用客户端唯一保存 ID |
| P2-41 | `internal/errs/errs.go:173-177` | 限流分支包含裸 `"quota"`，先于额度分支命中 | OpenAI `quota` 类错误被归为“稍后重试”而非“额度不足” | 额度判断前置，限流只保留 rate limit/too many requests |
| P2-42 | `internal/profile/profile.go:58-64,79-91` | 画像与状态文件 0644；状态文件直接覆盖；原子写先 Remove 再 Rename | PII 可被其他用户读取；中断产生坏 JSON 或丢画像 | 改 0600；状态也用 tmp+rename；Windows 保留旧文件直到 rename 成功 |
| P2-43 | `internal/conf/config.go:246,264`、`internal/profile/profile.go:241` | 默认值只在 `==0` 时补齐，负值原样通过；`time.NewTicker(interval<=0)` panic | 手改负值可让桌面进程崩溃或超时策略失效 | 加载时做范围校验，非法值回退默认并告警 |
| P2-44 | `internal/knowledge/http.go:291`、`internal/extsync/http.go:174-177`、`internal/document/http.go:58-62`、`internal/obs/http.go:119-123` | HTTP 500 直接拼接内部 err.Error()，部分路径不记日志 | 泄漏 SQLite 表名/约束/文件路径；与 errs 设计目标冲突 | 统一 500 固定文案 + 服务端日志 |
| P2-45 | `internal/conf/config.go:14,214`、`internal/conf/config.go:223`、`internal/kind/*` | 注释声称支持环境变量但实现只读 YAML；provider/variant 需多处同步，`VariantQwen` 不可达 | 文档与实现不一致，扩展易漏改 | 修正注释或实现 env 覆盖；provider 改单一表驱动 |

### 6.5 平台、升级与应用入口

| ID | 位置 | 问题 | 影响 | 建议 |
|---|---|---|---|---|
| P2-46 | `internal/bridge/bridge.go:130-183` | `activePIDs` 无 TTL/存活校验，`/ext/connect` 无鉴权、无 body 上限 | 宿主强杀后扩展状态永久“已连接”；任意请求可写 map | pid<=0 拒绝；按 lastSeen 过期；MaxBytesReader |
| P2-47 | `internal/bridge/bridge.go:197-204`、`app.go:124` | `StartErr` 从只写一次即关闭的 channel 读取，main 已消费唯一错误 | 桥启动失败后状态页仍显示“服务运行中” | 用 `atomic.Value`/`sync.Once` 保存错误，读取不消费 |
| P2-48 | `internal/upgrade/download.go:51-52,67,74-96` | 固定 `.part`、`O_TRUNC` 非独占、无字节上限、无文件锁 | 并发升级互相截断；磁盘/内存 DoS；校验后安装前可被替换 | `CreateTemp`+独占句柄；按 Size/硬上限截断；安装前重校验 |
| P2-49 | `internal/extension/extension.go:80-96` | `RemoveAll(target)` → 解压无事务/回滚；Windows 权限位不生效 | 解压失败留下“旧扩展已删、新扩展不完整” | 解压到临时目录，成功后 Rename 原子替换 |
| P2-50 | `internal/desktop/window.go:31,155-162`、`internal/nativehost/nativehost.go:1` | Win32 返回值全部丢弃；desktop/nativehost 无 `//go:build windows` | 托盘样式偶发失效；非 Windows 构建失败 | 检查关键返回值；补 build tag |
| P2-51 | `internal/nativehost/nativehost.go:41-62,273-347` | 白名单只比值不构成信任边界；便携判定只 Stat 不校验 IsDir；Unregister 对不存在键报错 | 本机任意进程可拿管道；便携模式误判写入 Program Files；卸载误报失败 | 鉴权下沉到桥；统一 IsDir；DeleteKey 忽略 NotExist |
| P2-52 | `main.go:126-186` | CLI `http.Serve` 永不返回，defer 不可达；`log.Fatalf` 跳过 defer；无 signal.Notify | 退出不 checkpoint/关闭 SQLite/删除 port 文件 | `signal.NotifyContext` + `srv.Shutdown`，显式按序关闭 |
| P2-53 | `main.go:105-107` | `cfgPath = os.Args[2]` 假定 `-cli` 是第一个参数 | 其他 flag 顺序下把参数当配置路径，误建/误读文件 | 用 `flag.Arg(0)` 或 `--config` |
| P2-54 | `cmd/m32-accept/main.go:74-99` | 直接 `io.Copy` 复制 WAL 数据库，不复制 `-wal/-shm`，不 checkpoint | 运行中复制得到不一致副本，验收随机失败 | 要求退出，或 `BackupNow`/`VACUUM INTO` |
| P2-55 | `cmd/absorb-reindex/main.go:125-130` | `LoadDocumentContentByID` 错误与“无正文”合并；failed>0 仍退出 0；死常量 | 真实 DB 错误被掩盖，CI 无法感知失败 | 区分错误与空正文；failed>0 返回非 0 |
| P2-56 | `internal/obs/obs.go:363-366` | 按字节截断属性值，中文可被切成半个 UTF-8 | trace 参数乱码/非法 UTF-8 | 复用 rune 安全截断 |
| P2-57 | `internal/log/log.go:59-66,75-84,113-117` | zap 级别固定，`SetLevel` 死代码；每次 Init 新建 lumberjack 不关旧句柄；启动 RemoveAll `data/logs` | 级别热调无效；Windows 文件句柄泄漏；误删当前日志目录 | `zap.AtomicLevel`；关闭旧 writer；比较配置目录后再清理 |
| P2-58 | `embed.go:10,34` | 根包无条件 embed `frontend/dist`；便携模式 `os.Chdir` 忽略错误 | clean 后直接 go build/test 失败；chdir 失败时数据落点错位 | build tag/占位 dist；chdir 失败显式报错 |
| P2-59 | `app.go:535-537,267,297` | Wails 绑定方法统一 `context.Background()`；升级下载/安装不可取消 | 用户无法取消长任务，退出后仍有后台网络活动 | 从 `a.ctx` 派生可取消 context，暴露 cancel |

### 6.6 架构、重复与工程门禁

| ID | 位置 | 问题 | 影响 | 建议 |
|---|---|---|---|---|
| P2-60 | `internal/retrieval/embedder.go:17`、`reranker.go:20`、`internal/docadapter/pdfsource.go:16`、`internal/chat/model.go:16` | 领域层为取 `ProxyResolver` 反向依赖 `tool/fetch_page` | internal → tool → internal 层次倒挂，tool 无法独立替换 | 抽出 `internal/netproxy` 中立的代理工具 |

> **P2-60 修复记录（2026-12-06）**：已整体下沉至 `internal/netproxy`（ProxyResolver + WinINET 系统代理解析/例外匹配/快照，含 windows/other 平台文件与 5 个单测）。`tool/fetch_page`、`internal/{retrieval,chat,docadapter}`、根 `app.go/upgrade.go` 全部改引 netproxy，internal 不再依赖 tool/fetch_page（pdfsource 保留 fetch_page import——组合 FetchPageService 属合法构成，非类型借用）。
| P2-61 | `internal/retrieval/embedder.go:61-79` 与 `pkg/document/inferhttp/inferhttp.go:52-70`；6 处 HTTP client 构建 | Embedder/Reranker 协议两份实现；超时/代理/重试策略逐处漂移 | 修复需多点同步，行为不一致 | 保留单一实现；抽 `newOutboundClient` 统一超时/连接池 |

> **P2-61 修复记录（2026-12-06，部分收敛）**：新增 `netproxy.NewOutboundClient(timeout, opts...)` 统一装配点（WithProxy 代理解析 / WithURLGuard 逐跳 SSRF 校验 / WithCheckRedirect 自定义策略），fetch_page、docadapter、retrieval×2 四处已迁移。**有意不迁**：upgrade 包（arch_test.go 架构断言禁止 internal import，解耦靠测试兜底）；inferhttp（嵌套 module 无根 require，引 internal 会破坏独立形态）；nativehost（2s 环回上报）；upgrade.go 根绑定（刻意固定代理 transport）。Embedder/Reranker 协议双实现维持暂缓决策。
| P2-62 | `main.go:135-164` 与 `main.go:266-278` | CLI 与桌面两套路由装配已分叉（`/health`、trace/visual 端点不同） | 功能与安全策略漂移 | 抽唯一 `registerRoutes`，两端复用 |
| P2-63 | `Makefile:67`、`ci.yml:170`、`.golangci.yml:40-47` | 无 `-race`、无覆盖率阈值；errcheck 对 Close/Rollback/Write/Call 全豁免；测试文件整体豁免 staticcheck/unused | 并发竞争与写错误不拦门禁；测试死代码/空断言不被发现 | 加 race job 与覆盖率门槛；收窄豁免到具体函数；启用 gosec/bodyclose |
| P2-64 | `internal/chat`、`internal/store`、`internal/obs`、`internal/nativehost` | 仅 `cmd/visual-check` 使用 `goleak.VerifyTestMain` | 常驻 goroutine/worker 泄漏只能靠偶发 flake | 关键包加 TestMain + goleak，第三方常驻 goroutine 加白名单 |
| P2-65 | 多处测试 | 8 处 `time.Sleep`、固定端口、`os.Setenv` 改全局 PATH、共享临时 SQLite | 慢机器/并行执行易 flake | 轮询+deadline 或 `testing/synctest`；`t.Setenv`；每测试独立临时目录 |
| P2-66 | `internal/observability` 与 `internal/log` | `internal/log` 声明为唯一门面，但 `internal/document/index.go:13` 等直接 `log/slog` | 日志格式/级别不统一 | 统一门面或明确允许的边界 |
| P2-67 | `pkg/document`、根 `go.mod` | 嵌套 module + 模块名 `absorb-agent` 与仓库 URL 不一致 | 发布/版本/工具链复杂度上升 | 明确发布形态，补 CI 与版本策略 |

## 七、P3 与仓库卫生

- 11 个文件需 `gofmt`（清单见 3.2）。
- 56 个文件 CRLF；建议新增 `.gitattributes`：`*.go text eol=lf`，避免 Windows 上 `gofmt -l` 永久报脏。
- 死代码/未使用符号：`pkg/document/storelite.nowMilli`、`cmd/absorb-reindex.documentChunkerVersion`、`internal/log.SetLevel`、`tool/askuser.BuildSkippedUpdate`、`kind.VariantQwen`。
- 文档与实现不一致：`pkg/document` 的 `DefaultFetcher`/20MB、`Input.Title` 自动推断、`DocMeta.Pages`、`Query.TopK`、storelite 规模上限（注释 10 万块 vs README 10k 块）。
- `internal/log` 暴露 `Fatal/Fatalf`，库层调用会跳过清理；建议下沉到 `main`。
- `cmd/cli-probe` 的 `cmd.ProcessState` 在 `Start` 后恒为 nil，提前退出分支不可达。（2026-12-06：该工具已整体移除，此项随之消除）
- `cmd/m32-accept` 的 `copyFile` 同时 `defer out.Close()` 与 `return out.Close()`，重复关闭。（2026-12-06：已修复——错误路径手动关闭，成功路径由 return 显式 Close 上抛错误）
- `cmd/*` 多处 `os.Exit` 早于 `defer os.RemoveAll`，临时目录残留。
- `pkg/document/extract/poppler.go` 的 `hideConsole` 无 build tag，非 Windows 构建会失败。
- `pkg/document/chunker.go` 围栏闭合判定过宽，带信息串的围栏行会被当作闭合。
- `skills/embed.go` 的 `Materialize` 只覆盖写不清理旧文件，删除技能后缓存仍会被加载。
- `internal/extension/extension.go` 的 `os.RemoveAll(target)` 无回滚；`tasklist` 参数为常量，未发现注入。
- `internal/desktop`、`internal/nativehost` 缺 `//go:build windows`。
- `internal/obs` 直接依赖 `sqliteStore` 的 `TraceTablesDDL`，与 store 的 DSN/锁策略不一致。

## 八、测试覆盖与测试质量

### 8.1 结论

- 覆盖率 59.5% 不能直接作为质量结论：它既低估跨包覆盖（未用 `-coverpkg`），又被 5 个零测试 cmd 工具拉低约 7.8pp。
- 真正的风险不是“数字低”，而是关键链路没有直接测试：Native Messaging 协议、docadapter 状态映射、conf 默认值/panic、askuser 协议边界、pageretriever 表格转换、chat cancel 与 memory gate。
- 测试“绿色”有水分：30 个 skip 中 28 个在 `internal/document`，干净环境首轮必跳过；本地 PDF 正向路径在 CI 永不执行。

### 8.2 关键缺口

| 缺口 | 证据 | 影响 |
|---|---|---|
| Native Messaging 协议 | `nativehost` 7.8%，帧编解码/分派 0% | 扩展连接回归不可见 |
| docadapter 状态映射 | 包 0%，无测试文件 | 401/403/超限/加密/空文本映射错误只能人工发现 |
| conf 默认值与 panic | 36.8%，`LoadConfig` 未测 | 默认值/坏 YAML 契约无护栏 |
| askuser 纯函数 | 0%，仅 chat 间接覆盖 happy path | 截断/对象选项/坏 JSON/缺 ticket 无测试 |
| pageretriever 表格/行内/代码块 | 39.8%，仅图片占位 | 阅读主信息形态无回归 |
| chat cancel | `CancelHandler` 0% | “停止生成”分支回归只能手测 |
| memory gate | 6 个方法 0% | 关闭记忆的隐私语义无测试 |
| 本地 PDF 正向路径 | `docs/pdf` 被 gitignore，CI 必 skip | 核心“拖入 PDF”链路零覆盖 |
| pkg/document 全库 | 嵌套 module 不在 CI | 21 个测试文件从不执行 |

### 8.3 测试质量问题

- 顺序依赖：`miss_autopsy_test.go:82` 依赖 `poppler_eval_test.go:542` 先建镜像；按文件名排序首次必 skip。
- 全局状态污染：18 处 `retrieval.SetSharedEmbedder` 未恢复；仅 `snapshot_golden_test.go` 做了 Cleanup。
- 时序脆弱：8 处 `time.Sleep`（1100ms/500ms/50ms/10ms/1ms），固定端口，`os.Setenv` 改全局 PATH。
- 断言质量：`pkg/document/extract/localfile_test.go:32` 的断言近似恒真，`:35` 显式“仅执行不断言”。
- 门禁缺口：无 `-race`、无覆盖率阈值、`make release` 不依赖 lint、`.golangci.yml` 对测试文件整体豁免 staticcheck/unused。
- benchmark：`pkg/document/chunker_bench_test.go` 未用 `b.Loop()`，不在 CI 运行；无性能回归门禁。

## 九、架构与重复实现

- 依赖方向：领域层为 `ProxyResolver` 反向依赖 `tool/fetch_page`，形成 `internal → tool → internal` 的层次倒挂；无 import 环，但 tool 无法独立演进。
- 重复实现：`internal/retrieval` 与 `pkg/document/inferhttp` 各有一套 Embedder/Reranker 协议；HTTP client 构建散落 6 处（upgrade、retrieval×2、docadapter、fetch_page、inferhttp），超时/代理/连接池策略已开始漂移。
- 路由装配：CLI 与桌面两套 mux 已分叉（`/health`、trace、visual 端点不同），安全策略可能继续漂移。
- 全局状态：`DynamicModel.cache` 无淘汰；记忆服务未关闭；`tokentracker` 每上报起 goroutine；`profile` 蒸馏 goroutine 无停止通道。
- 日志门面：`internal/log` 与直接 `slog` 混用；`log.Fatal` 暴露给库层。
- 嵌套 module：`pkg/document` 独立发布形态合理，但当前缺少 CI、lint、vet、覆盖率与版本策略。

## 十、改进路线图

### 立即处理（P0/P1）

1. 桥绑定改为 `127.0.0.1`，加 token/Origin 白名单，去掉 `ACAO: *`。
2. `fetch_page` 与 `pdfsource` 复用 `ValidatePublicURL`，补 `CheckRedirect` 与 `DialControl`。
3. 升级器 artifact 名称白名单；改用参数化 ShellExecute/exec；拒绝非 HTTPS 重定向；下载加大小上限。
4. 聊天入口加会话互斥；`RunRegistry` 改按 requestID + CAS 删除；状态按 delta 合并。
5. 文档索引失败标记用 `WithoutCancel`；检索前校验 `index_status` 与 content hash。
6. `LoadConfig` 返回 error；启动失败弹窗/日志；`SaveSettings` 原子写。
7. 大 PDF 限流/流式化，给 `MaxContentMB` 加硬上限。
8. CI 增加 `pkg/document` 独立 job；`make release` 依赖 lint/vet/test。
9. 补 Native Messaging 协议测试；补 docadapter/conf/askuser/pageretriever 关键单测。
10. 文档评测测试改 build tag + 每用例独立 DB；本地 PDF 用固定 fixture。

### 下一批（P2）

- 统一 HTTP client 构建与超时/代理策略；统一 500 错误文案。
- SQLite：AppendEvent 事务化、SaveSummaries nil map、读写锁分离、迁移备份错误处理、向量状态行数校验。
- 知识：唯一索引与多来源语义统一；空 event ID 拒绝；quota/rate-limit 分类修正。
- 观测：SSE 写截止时间、token 估算补 ContentParts、Debug 日志脱敏、trace 截断按 rune。
- 平台：CLI signal 优雅退出、`os.Args[2]` 修正、m32-accept 用 SQLite 备份 API、obs/visual 请求体限制。
- 架构：ProxyResolver 下沉、Embedder/Reranker 单实现、路由装配统一。
- 工程：`-race`、覆盖率阈值、收窄 lint 豁免、补 .gitattributes。

### 持续（P3）

- gofmt/CRLF 清理；死代码删除；文档与实现对齐；补 build tag；修正测试 sleep/全局 env；补 benchmark 门禁。

## 十一、附录

### 11.1 执行命令

```text
go build ./...
go vet ./...
go test ./... -count=1 -timeout 10m -coverprofile=<temp>/cover.out
go test ./... -count=1 -json
go tool cover -func=<temp>/cover.out
gofmt -l <Go files>
python -c "<CRLF 统计>"
```

### 11.2 覆盖率原始结果

- 总覆盖率：59.5%（7953 statements / 4731 covered）
- 包级结果见 3.1。
- 测试事件：751 run / 721 pass / 30 skip / 0 fail；29 个包报告 ok。

### 11.3 子代理覆盖矩阵

| 子代理 | 范围 | 主要产出 |
|---|---|---|
| A | chat、retrieval、tokentracker | 同会话并发、SSE 写阻塞、token 估算、日志隐私 |
| B | tool/*、skills | fetch_page SSRF/超时/截断、askuser 死代码、pageretriever 边界 |
| C | internal/document、docadapter | PDF OOM、索引失败/旧索引、docadapter 0% 覆盖 |
| D | pkg/document | storelite busy_timeout、TopK 契约、向量搜索内存、示例错误 |
| E | store、sqlite、storage | 事务/seq、nil map、全局锁、迁移备份、向量状态 |
| F | knowledge、conf、profile、kind、errs | 桥/知识端点、配置 panic、唯一索引冲突、quota 分类 |
| G | upgrade、nativehost、extsync、bridge、desktop、extension | PowerShell 注入、重定向降级、桥暴露、Native 协议 |
| H | 根包、cmd、log、obs | 启动/退出、CLI 参数、WAL 复制、日志/观测 |
| I | 全部测试、Makefile/CI | 嵌套 module 未测、nativehost 7.8%、测试顺序依赖 |
| J | 跨包架构/安全/性能 | 桥 P0、反向依赖、重复实现、门禁缺口 |

### 11.4 待确认项

- Windows 防火墙默认策略是否阻断桥的随机端口；不改变“应绑定 127.0.0.1”的结论。
- 浏览器 Private Network Access 对 `http://127.0.0.1` 的拦截范围；不能作为唯一防线。
- 安装器是否请求管理员权限，决定升级 TOCTOU 是用户级还是提权级。
- `finish_reason=length` 在 GLM/DeepSeek 的语义是否与 OpenAI 一致。
- 大 PDF 的峰值倍数与 docling/poppler 实际耗时，需 heap profile 与真实样书实测。
- `pdftohtml -i` 对含图 PDF 的临时文件行为，需带图样书复现。
- docling 解析是否可被外部超时/子进程完全取消，需库实现确认。
- `bridge.StartErr` 是否还有 `/health` 兜底；当前代码路径下状态页误报成立。

### 11.5 技能使用说明

- `.codebuddy/skills` 仅作为检查清单，不作为唯一事实来源。
- 风格、设计模式、项目布局类建议最高定为 P2，且以“建议”表述。
- 与官方实践冲突时以 Go 官方文档、标准库和实测为准；未把技能作者偏好写成项目缺陷。
- 未使用的技能：CLI/Cobra/Viper/GraphQL/gRPC/Swagger/samber 系列、`golang-how-to`、`chrome-extension-ui`。

---

报告结束。所有 P0/P1 均有代码位置与影响链；P2/P3 可在修复时逐条建立 issue。
