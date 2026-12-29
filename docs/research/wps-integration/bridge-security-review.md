# Absorb 本机 HTTP Bridge 安全审查（P0.5）

- 范围：`internal/bridge/bridge.go`、`internal/chat/handler.go`（`/api/ask`、`/api/cancel` CORS）
- 审计背景：[`docs/code-audit-2026-12-06.md`](../../code-audit-2026-12-06.md) P0-01 已修复为 **仅 127.0.0.1**（与本文复测一致）
- 攻击脚本：`integrations/wps-poc/scripts/bridge-security-probe.ps1`
- 结果 JSON：[`artifacts/bridge-security-probe-20261214-014552.json`](./artifacts/bridge-security-probe-20261214-014552.json)

## 1. 结论摘要

| 问题 | 现状 | 风险级别 |
|------|------|----------|
| 监听地址 | **127.0.0.1**（CLI 55478 实测） | 中（仅本机，非「全网卡=安全」） |
| 鉴权 | **已落地**：`bridge.token` + `Authorization` / `X-Absorb-Bridge-Token`（`internal/bridge/security.go`） | 无 token → **401** |
| CORS | **白名单反射**：`chrome-extension://*`、`http(s)://127.0.0.1|localhost`；evil → **403** | 已收紧 |
| 请求体大小 | `MaxBytesReader` **4MiB**（Protect 中间件） | 超限 → 413 |
| 频率 / 并发 | 会话级 `RunRegistry` 互斥；**无**全局限流 | 中 |
| 日志 | 问答内容可进桌面日志 | 中（敏感文档） |

**判定（阶段一后）**：localhost + **token + CORS 白名单 + body 上限** 为 MVP 硬门槛；知端口但无 token 的本机脚本 / 恶意页不得读 SSE。OS 级恶意软件仍不在范围内。

## 2. 威胁模型

### 2.1 攻击者能力

- 与本机用户**相同权限**的进程或浏览器标签页。
- 已知或枚举 `cli.port` / `bridge.port`（明文文件于 `%APPDATA%\absorb-agent\data\`）。
- 构造 `POST /api/ask` JSON（含大 `pageMd`、会话 ID）。

### 2.2 不成立或较弱的向量

- **远程互联网**直接访问桥：当前监听回环，**不可**跨机器直达（除非用户另做端口转发）。
- **CSRF 无 Cookie 场景**：无 cookie 会话，但 **CORS 放开**使恶意站可**读响应**（区别于纯 no-cors 盲打）。

## 3. 攻击验证（本机复现）

脚本默认读取 `cli.port`，在 **55478** 上执行：

| 测试 | 结果 | 含义 |
|------|------|------|
| `netstat` | `127.0.0.1:55478 LISTENING` | 未监听 0.0.0.0 |
| `GET /health` | 200，无认证 | 信息泄露（版本在扩展路径；health 为 `ok`） |
| `POST /api/ask` + `Origin: http://evil.local` | SSE `session` + `token` | **跨 Origin 可读生成内容** |
| `OPTIONS /api/ask` | `204` + `ACAO: *` | 浏览器可预检通过 |
| ~500KB body | HTTP 200（无 413） | 缺体积硬闸 |

复现命令：

```powershell
cd integrations/wps-poc
powershell -File .\scripts\bridge-security-probe.ps1
```

## 4. `Access-Control-Allow-Origin: *` 的实际风险

- 扩展 / WPS Task Pane 从 `http://127.0.0.1:<vite>` 访问 `http://127.0.0.1:<bridge>` 属于跨源，**需要** CORS。
- 当前实现同时对 **任意 Origin** 返回 `*`，故用户访问恶意网页时，脚本可：
  1. `fetch('http://127.0.0.1:55478/api/ask', { method:'POST', … })`  
  2. **读取** SSE 流中的模型输出（含用户提交的文档片段）。
- 这等同于 **本机知识与文档片段** 对同源浏览器环境中的恶意页面可读。

## 5. 其它端点

| 端点 | 鉴权 | 备注 |
|------|------|------|
| `POST /api/ask` | 无 | 主风险面 |
| `POST /api/cancel` | 无 | 可骚扰取消他会话（需猜 sessionId） |
| `GET /api/capabilities` | 无 | 低敏 |
| `POST /ext/connect` | 无 | 扩展连接登记 |
| Knowledge 等 `Extra` | 无 | 与 P0 审计一致 |

WPS MVP 路径与扩展相同：**知端口即可调**。

## 6. 短期整改方案（建议 MVP 前落地）

### P0（必须）

1. **Bridge Token**  
   - 桌面/CLI 启动时生成随机 token，写入仅用户可读文件（如 `bridge.token`）。  
   - 请求头 `Authorization: Bearer <token>` 或 `X-Absorb-Bridge-Token`。  
   - WPS Adapter 启动时读 token（或 OAuth 式一次性握手）；**禁止**把 token 放进加载项包内明文。

2. **收紧 CORS**  
   - `Access-Control-Allow-Origin` 改为反射 **允许列表**：`chrome-extension://<id>`、`http://127.0.0.1:<vite>`、`http://localhost:<vite>`。  
   - 恶意 `evil.local` 应 **被拒**。

3. **请求体限制**  
   - `http.MaxBytesReader`（建议 ≤ 2–4MB JSON）。  
   - `pageMd` 维持 `TruncatePageText`；拒绝超大 payload 返回 **413**。

### P1（应尽快）

4. **限流**：每 token / 每 IP（127.0.0.1）令牌桶；`/api/ask` 并发上限。  
5. **日志脱敏**：`pageMd` / `context.text` 默认不全文落盘；调试开关控制。  
6. **端口文件权限**：仅当前用户 ACL；考虑命名管道替代明文 port 文件（长期）。

### WPS 加载项侧（配合）

- 不要缓存 token 到 `PluginStorage` 明文长期存储；会话级内存 + 桌面托管 UI 输入一次性配对码（MVP 可简化为「首次配对」）。

## 7. 验证整改的回归清单

- [ ] evil Origin `fetch` → **CORS 失败**，无 SSE 正文。  
- [ ] 无 token → **401**。  
- [ ] 扩展 / WPS 白名单 Origin + token → 200。  
- [ ] body > 上限 → **413**。  
- [ ] `bridge-security-probe.ps1` 新增用例全部 FAIL（攻击面）/ PASS（合法客户端）。

## 8. 与 WPS 的关系

WPS Task Pane 与 Chrome 扩展 **同等信任模型**：一旦 token 进入 Task Pane 内存，恶意本地进程仍可能读取 WPS 进程空间——故 **OS 级恶意软件**不在本桥设计范围内；目标是阻断 **浏览器任意页面** 与 **低权限本机脚本** 的未授权调用。