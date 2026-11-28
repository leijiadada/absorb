package document

import "absorb-agent/pkg/document/extract"

// Option 管线可选项：可变配置只在 New 注入（Pipeline 并发安全的前提）。
// 只增不改；新能力走新增 Option。
type Option func(*Pipeline)

func WithFetcher(f Fetcher) Option     { return func(p *Pipeline) { p.fetcher = f } }
func WithFetchPolicy(pol FetchPolicy) Option {
	return func(p *Pipeline) { p.policy = pol }
}

// WithExtractor 注入提取器（摄入融合模式）：宿主抓取链一步完成获取+提取，
// URL 语义归提取器；未注入时 URL 走 Fetcher 代抓 + 库内字节提取。
func WithExtractor(e extract.Extractor) Option {
	return func(p *Pipeline) { p.extractor = e }
}
func WithEmbedder(e Embedder) Option   { return func(p *Pipeline) { p.embedder = e } }
func WithLexicalSource(s LexicalSource) Option {
	return func(p *Pipeline) { p.lexical = s }
}
func WithVectorSource(s VectorSource) Option {
	return func(p *Pipeline) { p.vector = s }
}
func WithReranker(r Reranker) Option   { return func(p *Pipeline) { p.reranker = r } }
func WithChunkStore(s ChunkStore) Option {
	return func(p *Pipeline) { p.chunkStore = s }
}
func WithRewriter(r Rewriter) Option   { return func(p *Pipeline) { p.rewriter = r } }

// WithRerankPool 精排池三路种子配置。池 = 融合榜 TopN ∪ 向量种子 VectorSeed ∪
// 词法种子 LexicalSeed，按块去重（融合序→向量序→词法序）；各值 <=0 视为未配置
// 取默认（16/40/25）。
func WithRerankPool(c RerankPoolConfig) Option {
	return func(p *Pipeline) { p.pool = c }
}

// RerankPoolConfig 精排池配置（值语义见 WithRerankPool）。
type RerankPoolConfig struct {
	TopN        int // 融合榜 head 宽度
	VectorSeed  int // 向量种子数
	LexicalSeed int // 词法种子数
}

// 精排池默认值：F4b/F11 验证口径（融合 top16 ∪ 向量 top40 ∪ 词法 top25）。
const (
	defaultRerankPoolTopN   = 16
	defaultRerankPoolVec    = 40
	defaultRerankPoolLex    = 25
)

// poolTopN 取池配置生效值（<=0 回默认）。
func (c RerankPoolConfig) poolTopN() int {
	if c.TopN > 0 {
		return c.TopN
	}
	return defaultRerankPoolTopN
}

func (c RerankPoolConfig) poolVecSeed() int {
	if c.VectorSeed > 0 {
		return c.VectorSeed
	}
	return defaultRerankPoolVec
}

func (c RerankPoolConfig) poolLexSeed() int {
	if c.LexicalSeed > 0 {
		return c.LexicalSeed
	}
	return defaultRerankPoolLex
}
