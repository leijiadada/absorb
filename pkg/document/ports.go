package document

import "context"

// 稳定面④查询数据源端口：接口签名不改，扩展走新增小接口，旧实现永远可用。
// 各端口实现的并发安全与限流由实现方负责并在注释声明。

// Fetcher 抓取管线端口：整体替换点。默认实现为 fetchhttp.DefaultFetcher
// （Phase 1 随目录迁移；核心库零网络依赖）。
type Fetcher interface {
	Fetch(ctx context.Context, req FetchRequest) (*FetchResult, error)
}

// FetchPolicy 抓取安全策略：目标 URL 终审（SSRF/白名单），返回非 nil 错误即
// 拒绝。宿主可整体替换后自行终审。
type FetchPolicy interface {
	Check(ctx context.Context, rawURL string) error
}

// Embedder 语义向量化：摄入与检索共用；nil=纯词法。
// 实现方负责批量分片与并发限流。
type Embedder interface {
	// Model 产生向量的模型标识，进入 DocMeta.EmbedModel（换模型后旧向量可识别）。
	Model() string
	// Embed 批量向量化，返回顺序与输入一致。
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// LexicalSource 词法候选端口（宿主全文索引，FTS/倒排等）。
// 契约：按相关度降序返回；路内排序必须确定——并列按 ChunkID 决胜，
// 保证 RRF 融合可复现。
type LexicalSource interface {
	Search(ctx context.Context, q string, f Filter, topK int) ([]Scored, error)
}

// VectorSource 向量候选端口（宿主向量存储）。契约同 LexicalSource；
// 向量缺失返回空候选而非报错（该路静默跳过，与降级矩阵一致）。
type VectorSource interface {
	Search(ctx context.Context, vec []float32, f Filter, topK int) ([]Scored, error)
}

// RerankMissingScore 精排分数哨兵：未返回分数的文档位置由实现方填充此值
// （排序时必然沉底）；全部位置均为哨兵时编排按失败降级融合序。
// 宿主侧实现（internal/retrieval）填充同值，经 docadapter float32 转换后
// 依赖与本值相等，改动任一侧须同步。
const RerankMissingScore = -1e9

// Reranker 可选精排端口：按与 query 的相关度对 texts 打分（分数越高越相关），
// 返回值与输入一一对应。失败返回错误，编排降级融合序（保持原序）。
type Reranker interface {
	Rerank(ctx context.Context, query string, texts []string) ([]float32, error)
}

// ChunkStore 可选邻块补全端口：按行号寻址取相邻块，内容哈希只做幂等键。
type ChunkStore interface {
	Neighbors(ctx context.Context, docID string, index, n int) ([]Chunk, error)
}

// Rewriter 可选查询重写端口（LLM 多查询扩展）：返回改写后的查询集；
// 未注入时原查询直查。
type Rewriter interface {
	Rewrite(ctx context.Context, query string) ([]string, error)
}
