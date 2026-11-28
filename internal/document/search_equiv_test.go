package document

// search_equiv_test.go —— 库检索编排（pkg/document Pipeline 公共接缝）与宿主
// 参考实现（internal/retrieval）的等价性：同一候选输入下输出序逐位一致，锁
// 编排迁移零行为变更（design/document-lib-design.md §13.1）。
//
// 嵌套 module 后库私有编排（fuseRRF/rerankPool）不可白盒触达，等价性改经
// Search 全管线验证：假词法/向量源喂固定候选（Query.Recall 显式传 50 与参考
// 实现 FuseRRF 第三参对齐；TopK 不在库内截断输出）；精排 applied 标记经
// Hit.Reranked 全置位观测（池生效时主榜与缀尾全部置位，降级路径全部清零，
// 与 rerankPool 返回的 applied 布尔一一对应）。精排分数取 1/16 的整数倍——
// float32 精确可表示，两端比较无舍入漂移。

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"testing"

	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store/storage"
	pkgdoc "absorb-agent/pkg/document"
)

func eqRand(seed int64) *rand.Rand { return rand.New(rand.NewSource(seed)) }

// eqHits 生成 n 条候选（5 文档循环编号），文档内 index 唯一保证融合键不塌缩。
func eqHits(r *rand.Rand, n int) []storage.DocumentChunkHit {
	out := make([]storage.DocumentChunkHit, n)
	for i := range out {
		d, idx := i%5, i/5
		out[i] = storage.DocumentChunkHit{
			DocumentID: fmt.Sprintf("doc%d", d),
			ChunkIndex: idx,
			Title:      fmt.Sprintf("标题%d", d),
			Content:    fmt.Sprintf("内容%d-%d", d, idx),
			Score:      -float64(r.Intn(65)) / 16.0,
		}
	}
	return out
}

// eqToScored storage 命中 → 库候选（与 docadapter 同构映射）。
func eqToScored(hits []storage.DocumentChunkHit) []pkgdoc.Scored {
	out := make([]pkgdoc.Scored, len(hits))
	for i, h := range hits {
		out[i] = pkgdoc.Scored{
			Chunk: pkgdoc.Chunk{
				DocID: h.DocumentID,
				ID:    h.DocumentID + "#" + strconv.Itoa(h.ChunkIndex),
				Index: h.ChunkIndex,
				Text:  h.Content,
				Title: h.Title,
			},
			Score: h.Score,
		}
	}
	return out
}

func eqKey(h storage.DocumentChunkHit) string {
	return h.DocumentID + "#" + strconv.Itoa(h.ChunkIndex)
}

// eqRerankAll 全有效分：query+content 哈希 → 1/16 步进分数。
type eqRerankAll struct{}

func (eqRerankAll) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	out := make([]float64, len(docs))
	for i, d := range docs {
		h := eqHash(query + "\x00" + d)
		out[i] = -float64(h%64) / 16.0
	}
	return out, nil
}

func eqHash(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

// eqRerankDecorated 可编程替身：按位次决定哨兵填充 / 长度截断 / 报错。
type eqRerankDecorated struct {
	missingEvery int   // 每 n 条填一个哨兵（0 = 不填）
	truncate     int   // 返回条数截断（0 = 不截断）
	err          error // 非 nil = 直接报错
}

func (e eqRerankDecorated) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if e.err != nil {
		return nil, e.err
	}
	n := len(docs)
	if e.truncate > 0 && e.truncate < n {
		n = e.truncate
	}
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		if e.missingEvery > 0 && i%e.missingEvery == 0 {
			out[i] = -1e9
			continue
		}
		h := eqHash(query + "\x00" + docs[i])
		out[i] = -float64(h%64) / 16.0
	}
	return out, nil
}

// eqFloat32 精排分数收敛 float32（与 docadapter 同构）。
type eqFloat32 struct {
	inner interface {
		Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
	}
}

func (e eqFloat32) Rerank(ctx context.Context, query string, texts []string) ([]float32, error) {
	scores, err := e.inner.Rerank(ctx, query, texts)
	if err != nil {
		return nil, err
	}
	out := make([]float32, len(scores))
	for i, s := range scores {
		out[i] = float32(s)
	}
	return out, nil
}

// eqLexSource/eqVecSource 固定候选假源：Query.Recall 经实参传入，本替身恒返
// 全量候选（Search 侧不截断，候选序 = 参考实现输入序）。
type eqLexSource struct{ cands []pkgdoc.Scored }

func (s eqLexSource) Search(ctx context.Context, q string, f pkgdoc.Filter, topK int) ([]pkgdoc.Scored, error) {
	return s.cands, nil
}

type eqVecSource struct{ cands []pkgdoc.Scored }

func (s eqVecSource) Search(ctx context.Context, vec []float32, f pkgdoc.Filter, topK int) ([]pkgdoc.Scored, error) {
	return s.cands, nil
}

// eqEmbedder 单查询单向量替身：仅为启用语义路（向量源只在 embedder 存在时被
// 调度），向量值本身不参与断言。
type eqEmbedder struct{}

func (eqEmbedder) Model() string { return "eq-embed" }

func (eqEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1}
	}
	return out, nil
}

// eqQuery 固定 recall=50（与参考实现 FuseRRF 第三参对齐）；查询词项经
// prepQuery 非空（与原白盒用词一致）。
func eqQuery(recall int) pkgdoc.Query {
	return pkgdoc.Query{Text: "等价性探针", TopK: 8, Recall: recall}
}

// eqSearchPipeline 装配库检索管线：假双路源 + 语义路启用（+可选精排池配置）。
func eqSearchPipeline(lex, vec []pkgdoc.Scored, rr pkgdoc.Reranker, pool pkgdoc.RerankPoolConfig) *pkgdoc.Pipeline {
	opts := []pkgdoc.Option{
		pkgdoc.WithLexicalSource(eqLexSource{cands: lex}),
		pkgdoc.WithVectorSource(eqVecSource{cands: vec}),
		pkgdoc.WithEmbedder(eqEmbedder{}),
	}
	if rr != nil {
		opts = append(opts, pkgdoc.WithReranker(rr))
	}
	if pool.TopN > 0 || pool.VectorSeed > 0 || pool.LexicalSeed > 0 {
		opts = append(opts, pkgdoc.WithRerankPool(pool))
	}
	return pkgdoc.New(opts...)
}

// eqAllReranked applied 观测：池生效时全部命中置位，降级/未配置全部清零。
func eqAllReranked(hits []pkgdoc.Hit) bool {
	for _, h := range hits {
		if !h.Reranked {
			return false
		}
	}
	return len(hits) > 0
}

func eqCheckOrders(t *testing.T, stage string, ref []storage.DocumentChunkHit, lib []pkgdoc.Hit) {
	t.Helper()
	if len(ref) != len(lib) {
		t.Fatalf("%s: 长度不一致 ref=%d lib=%d", stage, len(ref), len(lib))
	}
	for i := range ref {
		if ref[i].DocumentID+"#"+strconv.Itoa(ref[i].ChunkIndex) != lib[i].ChunkID {
			t.Fatalf("%s: 位次 %d 不一致 ref=%s lib=%s", stage, i, eqKey(ref[i]), lib[i].ChunkID)
		}
	}
}

func TestSearchEquivalenceFuseWithReference(t *testing.T) {
	ctx := context.Background()
	for _, seed := range []int64{1, 20261128, 42} {
		r := eqRand(seed)
		lex, vec := eqHits(r, 50), eqHits(r, 45)
		r.Shuffle(len(lex), func(i, j int) { lex[i], lex[j] = lex[j], lex[i] })
		r.Shuffle(len(vec), func(i, j int) { vec[i], vec[j] = vec[j], vec[i] })

		ref := retrieval.FuseRRF(lex, vec, 50)
		lib, err := eqSearchPipeline(eqToScored(lex), eqToScored(vec), nil, pkgdoc.RerankPoolConfig{}).
			Search(ctx, eqQuery(50))
		if err != nil {
			t.Fatalf("seed=%d Search: %v", seed, err)
		}
		eqCheckOrders(t, fmt.Sprintf("fuse seed=%d", seed), ref, lib)
	}
}

func TestSearchEquivalenceRerankWithReference(t *testing.T) {
	ctx := context.Background()
	query := "等价性探针"
	cases := []struct {
		name string
		rr   interface {
			Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
		}
	}{
		{"applied", eqRerankAll{}},
		{"partial-missing", eqRerankDecorated{missingEvery: 3}},
		{"all-missing", eqRerankDecorated{missingEvery: 1}},
		{"length-mismatch", eqRerankDecorated{truncate: 5}},
		{"error", eqRerankDecorated{err: errors.New("boom")}},
	}
	for _, seed := range []int64{7, 99} {
		r := eqRand(seed)
		lex, vec := eqHits(r, 50), eqHits(r, 45)
		r.Shuffle(len(lex), func(i, j int) { lex[i], lex[j] = lex[j], lex[i] })
		r.Shuffle(len(vec), func(i, j int) { vec[i], vec[j] = vec[j], vec[i] })

		for _, tc := range cases {
			refFused := retrieval.FuseRRF(lex, vec, 50)
			refPool, refApplied := retrieval.RerankPoolCandidates(ctx, refFused, vec, lex, query, tc.rr, retrieval.RerankPoolSpec{
				TopN: 16, VecSeed: 40, LexSeed: 25,
			})
			libHits, err := eqSearchPipeline(eqToScored(lex), eqToScored(vec), eqFloat32{inner: tc.rr},
				pkgdoc.RerankPoolConfig{TopN: 16, VectorSeed: 40, LexicalSeed: 25}).Search(ctx, eqQuery(50))
			if err != nil {
				t.Fatalf("seed=%d %s: Search: %v", seed, tc.name, err)
			}
			if refApplied != eqAllReranked(libHits) {
				t.Fatalf("seed=%d %s: applied 不一致 ref=%t lib=%t", seed, tc.name, refApplied, eqAllReranked(libHits))
			}
			eqCheckOrders(t, fmt.Sprintf("rerank seed=%d %s", seed, tc.name), refPool, libHits)
		}
	}
}

func TestSearchEquivalenceRerankNil(t *testing.T) {
	ctx := context.Background()
	r := eqRand(11)
	lex, vec := eqHits(r, 20), eqHits(r, 10)
	libHits, err := eqSearchPipeline(eqToScored(lex), eqToScored(vec), nil,
		pkgdoc.RerankPoolConfig{TopN: 16, VectorSeed: 40, LexicalSeed: 25}).Search(ctx, eqQuery(50))
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if eqAllReranked(libHits) {
		t.Fatal("nil 精排器不应标记 applied")
	}
	eqCheckOrders(t, "nil-rerank", retrieval.FuseRRF(lex, vec, 50), libHits)
}

func TestFuseMatchedMarking(t *testing.T) {
	ctx := context.Background()
	lex := []pkgdoc.Scored{
		{Chunk: pkgdoc.Chunk{DocID: "d1", ID: "d1#0", Index: 0, Text: "A"}, Score: -1},
		{Chunk: pkgdoc.Chunk{DocID: "d1", ID: "d1#1", Index: 1, Text: "B"}, Score: -2},
	}
	vec := []pkgdoc.Scored{
		{Chunk: pkgdoc.Chunk{DocID: "d1", ID: "d1#1", Index: 1, Text: "B"}, Score: 0},
		{Chunk: pkgdoc.Chunk{DocID: "d1", ID: "d1#2", Index: 2, Text: "C"}, Score: 0},
	}
	hits, err := eqSearchPipeline(lex, vec, nil, pkgdoc.RerankPoolConfig{}).Search(ctx, eqQuery(10))
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	// B 双路命中分叠加居首；A/C 各单路，并列分按插入序（词法先于向量）
	want := []struct {
		id      string
		matched string
	}{{"d1#1", pkgdoc.MatchedBoth}, {"d1#0", pkgdoc.MatchedLexical}, {"d1#2", pkgdoc.MatchedVector}}
	for i, w := range want {
		if hits[i].ChunkID != w.id || hits[i].Matched != w.matched {
			t.Fatalf("位次 %d: got (%s,%s) want (%s,%s)", i, hits[i].ChunkID, hits[i].Matched, w.id, w.matched)
		}
	}
}
