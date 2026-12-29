# WPS PoC 测试文档说明

## 现成文件

- `wpsDemo.docx`：官方 wpsjs 自带示例文档，用于冒烟。

## 建议手工准备的复杂文档（放入本目录）

| 文件名建议 | 覆盖点 |
|---|---|
| `01-plain.docx` | 普通多段落中英文混排 |
| `02-headings.docx` | Heading 1/2/3 多级标题 |
| `03-table.docx` | 表格、跨单元格选区 |
| `04-header-footer.docx` | 页眉页脚 / 脚注尾注 |
| `05-textbox-image.docx` | 文本框、图片与题注 |
| `06-large.docx` | >50 页或 >100KB 纯文本，测耗时与体积 |

## PoC 操作清单

1. `wpsjs debug` 启动后，Ribbon 出现 **Absorb PoC**。
2. 打开「读取探针」→ Task Pane 查看 Text / OpenXML 对比。
3. 选中普通文字 →「解释选区」；确认选区预览正确且选区未被改动。
4. 「开始选区监听」→ 连续改选区 → 观察事件计数；确认**不会**自动请求 LLM。
5. 填写 Absorb 桥端口 →「理解全文 → Absorb」仅在主动点击后发送。
6. 打开两个文档窗口切换 → 确认 `documentId` / 名称隔离。
