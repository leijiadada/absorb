# Absorb for WPS 技术预研（P0）

**阶段：** Technical Feasibility Study  
**对象：** WPS Office 桌面版文字组件（Writer）  
**本机锚定环境：** Windows · WPS `12.1.0.29690`（个人版）· `wpsjs@2.2.3`  
**决策：** **CONDITIONAL GO**

## P0.5 技术收敛（2026-12-14）

→ **[p0.5-review.md](./p0.5-review.md)**（评审摘要）

| 文件 | 内容 |
|---|---|
| [wps-e2e-test-report.md](./wps-e2e-test-report.md) | Task Pane 执行面 + Ask 闭环 |
| [bridge-security-review.md](./bridge-security-review.md) | 本机 HTTP 桥安全与整改 |
| [context-contract-v2.md](./context-contract-v2.md) | WPS 上下文契约 v2 |
| [document-identity-design.md](./document-identity-design.md) | 文档身份 / Scope |
| [document-extraction-benchmark.md](./document-extraction-benchmark.md) | Text vs OpenXML 基准 |
| [publish-deployment-test.md](./publish-deployment-test.md) | wpsjs publish 验证状态 |
| [long-doc-coverage-and-next-poc.md](./long-doc-coverage-and-next-poc.md) | 长文档能力覆盖审计与后续预研 |

## 完整报告

→ **[FULL-REPORT.md](./FULL-REPORT.md)**（汇总版，优先阅读）

## 分册索引

| 文件 | 内容 |
|---|---|
| [feasibility-report.md](./feasibility-report.md) | 可行性结论与 GO / CONDITIONAL GO / NO GO |
| [architecture.md](./architecture.md) | 推荐架构与职责边界 |
| [api-capability-matrix.md](./api-capability-matrix.md) | WPS API 能力矩阵（文档依据 + 实测状态） |
| [compatibility-matrix.md](./compatibility-matrix.md) | 版本 / OS / 工具链矩阵 |
| [risk-register.md](./risk-register.md) | R1–R12 风险登记 |
| [poc-test-report.md](./poc-test-report.md) | PoC 测试记录 |
| [context-contract-proposal.md](./context-contract-proposal.md) | 上下文契约与 Absorb 映射 |
| [implementation-roadmap.md](./implementation-roadmap.md) | MVP 边界与 PR 拆分 |

## 工程目录

| 目录 | 角色 |
|---|---|
| [`integrations/wps/`](../../../integrations/wps/) | **产品主线**（MVP 骨架） |
| [`integrations/wps-poc/`](../../../integrations/wps-poc/) | 预研冻结 / 探针与历史联调 |

```bash
cd integrations/wps
npm install
npm run debug
```

代码级复用结论（与 `internal/chat/invocation.go`、扩展 `sidepanel/js/net.js` 对齐）：后端 **P0 可零改**（`context.text` + `pageMd` + 稳定 `url`）；前端须 **WPS Adapter**，不能原样嵌入 sidepanel；docx **不要**走 `page.prepare` 直至提取器扩展。

## 预研原则

1. 官方文档不等于实测结论。  
2. WPS API ≠ Microsoft Office.js。  
3. 不因「能打开网页」判定可行；核心是**可靠获取文档上下文 → 传入 Absorb 理解链路 → 上下文隔离与部署可控**。  
4. 无法验证的项明确标注，不编造。
