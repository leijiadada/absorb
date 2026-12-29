# WPS 文档身份与会话实例设计（P0.5）

- PoC 实现：`integrations/wps-poc/js/document/reader.js` → `buildDocIdHint`
- 后端 Scope：`store.ScopeID(NormalizeScopeID(url))`（`internal/chat/invocation.go`）

## 1. 问题陈述

WPS 存在 **路径不稳定**、**多窗口同名**、**未保存**、**另存为** 等场景；若仅用 `Name` 或弱哈希，会导致：

- Scope 串线（会话历史 / 摘要 / filterKey 混淆）
- 同一文档两次打开应否共享 scope？
- 未保存文档无 `FullName` 时如何标识？

## 2. PoC 现状（已验证局限）

```javascript
// buildDocIdHint: hash(FullName||Name) + hash(Name)
// url = "wps://document/" + encodeURIComponent(docId)
```

| 场景 | PoC 行为 | 风险 |
|------|----------|------|
| 已保存单实例 | 稳定（FullName 不变） | 低 |
| 未保存 | `untitled-<timestamp>` **每次变** | Scope 漂移 |
| 另存为 | FullName 变 → **新 scope** | 符合预期 |
| 两份同名不同路径 | 依赖 FullName | 低（路径不同） |
| 同路径双开 | WPS 是否共文件锁未知 | **未测** → 可能同 id |
| 多窗口切换 | ActiveDocument 切换 | 应用层需刷新 context |

## 3. 正式 MVP 身份模型（建议）

### 3.1 三层 ID

```text
documentKey   — 文件级稳定身份（磁盘路径规范后哈希，或云文档 GUID）
instanceId    — 一次「打开」会话（窗口/进程内唯一）
scopeUrl      — wps://document/<documentKey>?instance=<instanceId>
```

| 层 | 用途 |
|----|------|
| `documentKey` | 用户认知「同一篇文章」；可选知识库去重 |
| `instanceId` | Absorb **会话 scope**；防止两窗口抢同一 session |
| `scopeUrl` | 后端 `filterKey` 唯一输入 |

### 3.2 `documentKey` 推导优先级

1. 规范绝对路径（`FullName`，小写、`\` 统一、`file://` 解码）→ SHA256 前 16 字节  
2. 云/WPS 驱动器：若 API 暴露 `DocumentID` / 云 fileId → 直接用  
3. 未保存：`wps://unsaved/<instanceId>` **单独 scope**（不假装稳定）  
4. 只读/无路径：回退 `hash(Name)` + **警示** `contentStatus`

### 3.3 `instanceId` 分配

- Task Pane 首次 `OnAddinLoad` / 文档 `WindowActivate`：  
  `instanceId = uuid()` 存入 `PluginStorage["absorb_inst_"+documentKey]`  
- **切换 ActiveDocument**：读对键；无则新建  
- 关闭文档：清除实例键（`DocumentBeforeClose` 若可用）

### 3.4 Scope 与会话

| 策略 | 说明 |
|------|------|
| 默认 | **instance 级 scope**（`scopeUrl` 含 instance） |
| 用户可选「同一文档共享对话」 | 去掉 query，仅用 `documentKey`（设置项） |
| 追问 | `sessionId` 不变；`scopeUrl` 与首轮一致 |

## 4. 测试矩阵（P0.5 / MVP 门禁）

| # | 操作 | 期望 scopeUrl | 状态 |
|---|------|---------------|------|
| T1 | 打开 `01-mixed-probe.docx` 两次（同路径） | 同 documentKey；instance **可**不同 | 未系统化 |
| T2 | 两个路径不同的 `report.docx` | 不同 documentKey | 设计 |
| T3 | 新建未保存 → 提问 → 保存 | 保存前 unsaved scope；保存后 **提示迁移会话** | 未做 |
| T4 | 另存为 | 新 documentKey；可选携带 session | 未做 |
| T5 | 重命名（资源管理器） | 路径变 → 新 key（或监听文件事件） | 未做 |
| T6 | 多窗口交替 Active | context 与 scope 随活动文档切换 | 部分（探针） |

## 5. 与 `page.url` / `context.url` 关系

- **必须相同字符串**（P0 已强调）：`wps://document/<documentKey>?instance=<uuid>`  
- `page.title` = `Document.Name`（展示用，不参与 scope）

## 6. MVP 最小实现切片

1. 路径规范 + SHA256 `documentKey`（替换 PoC `simpleHash`）  
2. 每文档 per-window `instanceId` in PluginStorage  
3. Task Pane 标题栏展示 `scopeUrl` 摘要，便于支持排错  
4. 「未保存」显式 UI，避免 silent scope 漂移  

## 7. 不在 MVP 范围

- 跨设备云同步 identity  
- 段落级稳定锚点（书签 / content fingerprint）→ P1