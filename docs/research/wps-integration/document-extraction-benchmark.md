# 文档提取基准（P0.5）

> **注意**：下表 **COM 行** 标注 `surface=windows-com`，**不等于** Task Pane JS API。Task Pane 数值来自侧栏探针 / `reader.js`（同机 WPS 12.1.0.29690）。

## 1. 测试集现状

| 文件 | 覆盖 | 备注 |
|------|------|------|
| `01-mixed-probe.docx` | 正文、多段、表格、中英混排 | COM + Task Pane 已测 |
| `wpsDemo.docx` | 模板 demo | COM 已测 |
| 页眉页脚 / 脚注 / 公式 / 修订 / 长篇 | — | **缺失**；MVP 前需补 docx |

见 [`integrations/wps-poc/test-documents/TEST_CASES.md`](../../../integrations/wps-poc/test-documents/TEST_CASES.md)。

## 2. COM 基准（`com-extract-benchmark.ps1`）

原始 JSON：[`artifacts/document-extract-benchmark-com.json`](./artifacts/document-extract-benchmark-com.json)

### `01-mixed-probe.docx`（Microsoft Word COM，本机 2026-12-14）

| 方法 | 字符/字节长 | 耗时 ms | 结构提示 |
|------|-------------|---------|----------|
| `Range().Text` | 172 | 281 | 表格格 `\u0007`；`\r` 分段 |
| `Document.WordOpenXML` | 51,127 | 8 | heading/table hints |
| `Selection.Range.WordOpenXML` | 17,490 | 122 | 选区片段 |
| **xml/text 比** | **≈297×** | — | — |

### `wpsDemo.docx`

见 JSON 数组第二条（脚本追加写入）。

## 3. Task Pane JS API（同文档）

来源：侧栏「Text vs OpenXML」/ `absorb_last_probe`（P0 + P0.5）

| 方法 | 结果 |
|------|------|
| `Range.Text` | `textLen≈172`，与 COM 同量级 |
| `Document.WordOpenXML` | `xmlLen≈51k–52k`，`hasTable`/`hasHeading` true |
| 选区 `readSelection` | `selLen=40`（段落 A/B） |

## 4. 结构损失（Text 路径）

| 能力 | Range.Text | WordOpenXML |
|------|------------|-------------|
| 标题层级 | 丢 | 保留 `pStyle` / outline |
| 表格 | `\u0007` 分隔 | 完整 `w:tbl` |
| 图片 | 丢 | `w:drawing` |
| 脚注/批注/修订 | 未测 | 预期保留于 XML |

**MVP 建议**：默认 `pageMd` 由 Text 转宽松 Markdown；结构敏感场景 MVP1 上 OpenXML 转换器。

## 5. 体积与性能结论（限定样本）

- 仅 **172 字符** 探针文不可推断长篇；XML 体积 **两个数量级以上**。  
- 全文 OpenXML 读在 COM **&lt;10ms**（小文件）；Text **~数百 ms** 级（WPS JS 实测 `readFullText.elapsedMs` 同类）。  
- 超长文需：**分块**、**章节索引**、**上限截断**（对齐 `TruncatePageText`）。

## 6. 复现

```powershell
cd integrations/wps-poc
powershell -File .\scripts\com-extract-benchmark.ps1
powershell -File .\scripts\com-extract-benchmark.ps1 -DocPath .\test-documents\wpsDemo.docx
```

Task Pane：WPS 内打开文档 → 侧栏「Text vs OpenXML」→ §5 探针区 JSON。