# pkg/document

文档摄入与检索编排库：提取 → 结构标记 → 切块 → 向量化 → 双路召回 → RRF 融合 → 精排池。

库只做编排，不持有存储与云客户端——接入端实现端口并注入。

## 接入

```go
// 最短摄入（零外部依赖）
b, err := doc.New().Process(ctx, doc.Input{Bytes: pdf, MIME: "application/pdf"})

// 发布形态全链（词法 + 向量 + 精排）
store, _ := storelite.Open("docs.db")
store.SaveBundle(ctx, b)
emb := inferhttp.NewEmbedder(inferhttp.Config{APIKey: key, Model: "Qwen/Qwen3-Embedding-4B"})
rr, _ := inferhttp.NewReranker(inferhttp.Config{APIKey: key, RerankModel: "Qwen/Qwen3-Reranker-8B"})
p := doc.New(
    doc.WithEmbedder(emb),
    doc.WithReranker(rr),
    doc.WithLexicalSource(store.Lexical()),
    doc.WithVectorSource(store.Vectors()),
)
res, _ := p.SearchWithStats(ctx, doc.Query{Text: "...", TopK: 8})
```

端口 8 个（Fetcher/FetchPolicy/Embedder/LexicalSource/VectorSource/Reranker/ChunkStore/Rewriter），全部可选注入，零值安全。降级矩阵：无向量源走纯词法、精排失败降融合序、改写失败降原查询。

## 子包

| 包 | 职责 |
|---|---|
| `extract` | PDF/文本提取与结构标记（poppler 管线、章节 marks） |
| `fetchhttp` | Fetcher 端口默认实现（SSRF 防护内建） |
| `storelite` | storelite 存储 + 三端口实现（SQLite FTS5 + 向量暴力扫描，≤10k 块适用） |
| `inferhttp` | Embedder/Reranker 云客户端（OpenAI 兼容 embeddings + /v1/rerank 协议） |

## 稳定面承诺

`New` / `Process` / `ProcessStream` / `Search` / `SearchWithStats` / `Fetch` 与全部 Option、数据契约（Bundle/Chunk/Hit/Query 等）为稳定面：

- 只加字段不改签名，新字段零值安全
- 新能力走新增 Option 或子包，核心面只收窄不膨胀
- `Chunk` 的 `DocID/ID/Title` 由接入端赋值，库不代填

## 自评测

```powershell
go -C pkg/document test ./... -count=1        # 全量（golden 快照 + 离线评测 + 组件单测）
$env:UPDATE_GOLDEN="1"; go -C pkg/document test . -run TestIngestGolden  # 快照重写（diff 进 review）
go -C pkg/document test . -bench . -benchmem -run ZZZNONE                 # 性能锚点
```

离线评测（`eval_test.go`，15 题守卫线 R@5/R@10 ≥ 93%、MRR ≥ 0.85）用词袋假向量，测编排回归不测语义质量；语义水位评测依赖真实云模型，在宿主台架。

## 行为口径

- 切块：900 rune 窗口 / 180 重叠 / 标题分区优先 / 代码围栏保护；`[CharFrom,CharTo)` 全覆盖正文
- 面包屑：marks 中点赋值（「标题后内容占块多数」归新章节），导语区空面包屑
- 向量输入：纯块正文，不含面包屑（结构只走 FTS section_path 元数据层）
- 并列名次保持插入序：词法先于向量，确定性排序锚定 ChunkID
