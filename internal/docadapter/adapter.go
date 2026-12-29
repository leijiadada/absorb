// Package docadapter 宿主接入层：把 storage.Storage 与 retrieval 客户端适配成
// document 库的检索端口。租户维度（app/user）与向量模型在适配器构造时锚定，
// 查询范围经 document.Filter 逐请求传递；Pipeline 本身无状态。
package docadapter

import (
	"context"
	"strconv"

	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document"
)

// ChunkSearcher 词法候选依赖：storage.Storage 方法子集（测试可替身）。
type ChunkSearcher interface {
	SearchDocumentChunks(ctx context.Context, app, user, query string, documentIDs []string, limit int) ([]storage.DocumentChunkHit, error)
}

// VectorLoader 向量候选依赖：storage.Storage 方法子集。
type VectorLoader interface {
	LoadVectorHits(ctx context.Context, app, user, model string, documentIDs []string) ([]storage.DocumentChunkHit, []storage.ChunkVectorRow, error)
}

// lexicalSource FTS5 bm25 词法端口：SQL 层按 bm25 升序 + 并列决胜（路内确定
// 序）。命名范围（Scope）宿主暂未落库，仅透传保留。
type lexicalSource struct {
	st        ChunkSearcher
	app, user string
}

func (s lexicalSource) Search(ctx context.Context, q string, f document.Filter, topK int) ([]document.Scored, error) {
	hits, err := s.st.SearchDocumentChunks(ctx, s.app, s.user, q, f.DocIDs, topK)
	if err != nil {
		return nil, err
	}
	return hitsToScored(hits), nil
}

// vectorSource 语义向量端口：按锚定模型加载有效向量并做余弦 TopK。
type vectorSource struct {
	st        VectorLoader
	app, user string
	model     string // 向量按 model 分桶，构造时锚定
}

func (s vectorSource) Search(ctx context.Context, vec []float32, f document.Filter, topK int) ([]document.Scored, error) {
	hits, rows, err := s.st.LoadVectorHits(ctx, s.app, s.user, s.model, f.DocIDs)
	if err != nil {
		return nil, err
	}
	return hitsToScored(retrieval.TopKByCosine(hits, rows, vec, topK)), nil
}

// hitsToScored storage 命中 → 库候选：Chunk.ID = "docID#index"（融合定位键），
// 标题/章节/字符范围原样搬运。
func hitsToScored(hits []storage.DocumentChunkHit) []document.Scored {
	out := make([]document.Scored, len(hits))
	for i, h := range hits {
		out[i] = document.Scored{
			Chunk: document.Chunk{
				DocID:       h.DocumentID,
				ID:          h.DocumentID + "#" + strconv.Itoa(h.ChunkIndex),
				Index:       h.ChunkIndex,
				Text:        h.Content,
				SectionPath: h.SectionPath,
				Title:       h.Title,
				CharFrom:    h.StartOffset,
				CharTo:      h.EndOffset,
			},
			Score: h.Score,
		}
	}
	return out
}

// embedderAdapter 语义向量化端口：批量入口 EmbedDocuments 与单文本 EmbedQuery
// 请求形态一致（input=[text]），统一走批量。
type embedderAdapter struct{ inner retrieval.Embedder }

func (e embedderAdapter) Model() string { return e.inner.Model() }

func (e embedderAdapter) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return e.inner.EmbedDocuments(ctx, texts)
}

// rerankerAdapter 精排端口：分数收敛到 float32（哨兵 -1e9 精确可表示）；
// 哨兵填充与 filled==0 报错语义留在 retrieval 客户端内。
type rerankerAdapter struct{ inner retrieval.Reranker }

func (r rerankerAdapter) Rerank(ctx context.Context, query string, texts []string) ([]float32, error) {
	scores, err := r.inner.Rerank(ctx, query, texts)
	if err != nil {
		return nil, err
	}
	out := make([]float32, len(scores))
	for i, s := range scores {
		out[i] = float32(s)
	}
	return out, nil
}

// NewSearchPipeline 组装检索管线（词法 + 可选语义向量 + 可选精排）。
// emb 与 loader 均非空时启用语义路；rr 非空时启用精排，池参数取自 retrieval 共享配置。
func NewSearchPipeline(searcher ChunkSearcher, loader VectorLoader, app, user string, emb retrieval.Embedder, rr retrieval.Reranker) *document.Pipeline {
	opts := []document.Option{
		document.WithLexicalSource(lexicalSource{st: searcher, app: app, user: user}),
	}
	if emb != nil && loader != nil {
		opts = append(opts,
			document.WithEmbedder(embedderAdapter{inner: emb}),
			document.WithVectorSource(vectorSource{st: loader, app: app, user: user, model: emb.Model()}),
		)
	}
	if rr != nil {
		opts = append(opts,
			document.WithReranker(rerankerAdapter{inner: rr}),
			document.WithRerankPool(document.RerankPoolConfig{
				TopN:        retrieval.SharedRerankTopN(),
				VectorSeed:  retrieval.RerankSeedTopN,
				LexicalSeed: retrieval.SharedRerankLexSeed(),
			}),
		)
	}
	return document.New(opts...)
}
