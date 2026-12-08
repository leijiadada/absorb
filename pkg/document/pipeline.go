package document

import (
	"context"

	"absorb-agent/pkg/document/extract"
)

// Pipeline 三管线装配：抓取/摄入/检索共用端口实例。无会话态，可变配置只在
// New 注入；可被多 goroutine 同时使用，各端口实现的并发安全与限流由实现方
// 负责并在注释声明。
type Pipeline struct {
	fetcher    Fetcher
	policy     FetchPolicy
	extractor  extract.Extractor
	embedder   Embedder
	lexical    LexicalSource
	vector     VectorSource
	reranker   Reranker
	chunkStore ChunkStore
	rewriter   Rewriter
	pool       RerankPoolConfig
}

// New 按选项装配管线。
func New(opts ...Option) *Pipeline {
	p := &Pipeline{}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// Fetch 抓取管线独立入口（不入摄入）：Fetcher 端口调度。
// 未注入 Fetcher 返回 ErrNoFetcher；抓取策略由 Fetcher 实现或
// DefaultFetcher 的 FetchPolicy 阶段执行。
func (p *Pipeline) Fetch(ctx context.Context, req FetchRequest) (*FetchResult, error) {
	if p.fetcher == nil {
		return nil, ErrNoFetcher
	}
	return p.fetcher.Fetch(ctx, req)
}
