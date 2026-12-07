package document

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// 假源三件套：词法/向量源与端口同签名，错误与候选注入可控；
// embedder 返回固定向量（查询向量化成功与否独立于源行为）。
type fakeLex struct {
	hits []Scored
	err  error
}

func (f fakeLex) Search(ctx context.Context, q string, fl Filter, topK int) ([]Scored, error) {
	return f.hits, f.err
}

type fakeVec struct {
	hits []Scored
	err  error
}

func (f fakeVec) Search(ctx context.Context, v []float32, fl Filter, topK int) ([]Scored, error) {
	return f.hits, f.err
}

type fakeEmb struct{}

func (fakeEmb) Model() string { return "fake" }
func (fakeEmb) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = []float32{1, 0, 0}
	}
	return out, nil
}

// brokenEmb 向量化失败注入（语义路静默降级的触发器）。
type brokenEmb struct{ fakeEmb }

func (brokenEmb) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return nil, errors.New("embed api down")
}

type fakeRR struct {
	scores []float32
	err    error
}

func (f fakeRR) Rerank(ctx context.Context, q string, docs []string) ([]float32, error) {
	return f.scores, f.err
}

// hitIDs 提取命中块 ID 序列便于断言。
func hitIDs(hits []Hit) []string {
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ChunkID
	}
	return ids
}

// TestSearchNoSource 无任何检索源：ErrNoRetrievalSource（errors.Is 判定）。
func TestSearchNoSource(t *testing.T) {
	_, err := New().Search(context.Background(), Query{Text: "内存安全"})
	if !errors.Is(err, ErrNoRetrievalSource) {
		t.Fatalf("err = %v, want ErrNoRetrievalSource", err)
	}
}

// TestSearchInvalidQuery 查询预处理后无有效词项（全停用词）：短路 ErrInvalidInput。
func TestSearchInvalidQuery(t *testing.T) {
	p := New(WithLexicalSource(fakeLex{hits: []Scored{mkScored("a")}}))
	_, err := p.Search(context.Background(), Query{Text: "的了是"})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("err = %v, want ErrInvalidInput", err)
	}
}

// TestSearchLexicalError 词法路错误上抛（该路必须完整可用——端口契约）。
func TestSearchLexicalError(t *testing.T) {
	p := New(
		WithLexicalSource(fakeLex{err: errors.New("fts broken")}),
		WithVectorSource(fakeVec{}),
		WithEmbedder(fakeEmb{}),
	)
	_, err := p.Search(context.Background(), Query{Text: "内存安全"})
	if err == nil || !strings.Contains(err.Error(), "fts broken") {
		t.Fatalf("err = %v, want lexical source error propagated", err)
	}
}

// TestSearchVectorEmbedFailure 查询向量化失败：语义路静默降级，词法路完整返回。
func TestSearchVectorEmbedFailure(t *testing.T) {
	p := New(
		WithLexicalSource(fakeLex{hits: []Scored{mkScored("a"), mkScored("b")}}),
		WithVectorSource(fakeVec{}),
		WithEmbedder(brokenEmb{}),
	)
	res, err := p.SearchWithStats(context.Background(), Query{Text: "内存安全"})
	if err != nil {
		t.Fatalf("embed failure must degrade silently, got %v", err)
	}
	if res.LexicalCount != 2 || res.VectorCount != 0 {
		t.Fatalf("counts = lex:%d vec:%d, want 2/0", res.LexicalCount, res.VectorCount)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("hits = %d, want lexical-only 2", len(res.Hits))
	}
}

// TestSearchVectorSourceFailure 向量源失败：同样静默降级词法路。
func TestSearchVectorSourceFailure(t *testing.T) {
	p := New(
		WithLexicalSource(fakeLex{hits: []Scored{mkScored("a")}}),
		WithVectorSource(fakeVec{err: errors.New("vector store down")}),
		WithEmbedder(fakeEmb{}),
	)
	res, err := p.SearchWithStats(context.Background(), Query{Text: "内存安全"})
	if err != nil {
		t.Fatalf("vector source failure must degrade silently, got %v", err)
	}
	if res.VectorCount != 0 || len(res.Hits) != 1 {
		t.Fatalf("counts = lex:%d vec:%d hits:%d", res.LexicalCount, res.VectorCount, len(res.Hits))
	}
}

// TestSearchRerankFallback 精排失败（错误/长度不匹配/全哨兵）：降级融合序，
// Reranked=false——观测口径不被污染。
func TestSearchRerankFallback(t *testing.T) {
	lex := []Scored{mkScored("a"), mkScored("b")}
	for name, rr := range map[string]fakeRR{
		"error":       {err: errors.New("rerank down")},
		"count-bad":   {scores: []float32{1}}, // 长度不匹配
		"all-missing": {scores: []float32{RerankMissingScore, RerankMissingScore}},
	} {
		p := New(
			WithLexicalSource(fakeLex{hits: lex}),
			WithReranker(rr),
		)
		hits, err := p.Search(context.Background(), Query{Text: "内存安全"})
		if err != nil {
			t.Fatalf("%s: unexpected err %v", name, err)
		}
		if len(hits) != 2 || hits[0].Reranked {
			t.Fatalf("%s: fallback broken: hits=%d reranked=%v", name, len(hits), hits[0].Reranked)
		}
	}
}

// TestSearchRerankApplied 精排生效：按分数降序重排 + Reranked=true。
func TestSearchRerankApplied(t *testing.T) {
	p := New(
		WithLexicalSource(fakeLex{hits: []Scored{mkScored("a"), mkScored("b")}}),
		WithReranker(fakeRR{scores: []float32{0.2, 0.9}}), // b 分更高 → b 提到首位
	)
	hits, err := p.Search(context.Background(), Query{Text: "内存安全"})
	if err != nil {
		t.Fatal(err)
	}
	if got := hitIDs(hits); got[0] != "b" || got[1] != "a" {
		t.Fatalf("order = %v, want [b a]", got)
	}
	if !hits[0].Reranked || !hits[1].Reranked {
		t.Fatal("applied rerank should mark all pool hits")
	}
}

// TestSearchRerankPoolSeeds 精排池三路种子：向量种子进池重排、池外融合尾
// 缀后（F4b 机制——词汇不匹配桶经种子通道获救）。融合榜构成：词法 a/b
// rank1/2、向量 c/d/e rank1/2/3 → RRF 分 a=c=1/61、b=d=1/62、e=1/63，
// 并列保持插入序 → 融合榜 [a c b d e]。池 = 融合 top2 [a c] ∪ 向量种子 2
// [c d]（c 去重）= [a c d]；池外尾 [b e] 缀后。
func TestSearchRerankPoolSeeds(t *testing.T) {
	lex := []Scored{mkScored("a"), mkScored("b")}
	vec := []Scored{mkScored("c"), mkScored("d"), mkScored("e")}
	p := New(
		WithLexicalSource(fakeLex{hits: lex}),
		WithVectorSource(fakeVec{hits: vec}),
		WithEmbedder(fakeEmb{}),
		WithReranker(fakeRR{scores: []float32{0.9, 0.8, 0.7}}), // 池 3 条全给分
		// LexicalSeed 必须显式配 1：零值 = 未配置 = 默认 25（无法关闭），
		// 会把 lexAll 全部拉进池导致池大小失算
		WithRerankPool(RerankPoolConfig{TopN: 2, VectorSeed: 2, LexicalSeed: 1}),
	)
	res, err := p.SearchWithStats(context.Background(), Query{Text: "内存安全"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 5 {
		t.Fatalf("hits = %d, want 5 (pool 3 + tail 2)", len(res.Hits))
	}
	// 池内整排后 = [a c d]（分数降序），池外尾 = [b e]（融合序缀后）
	if got := hitIDs(res.Hits); got[0] != "a" || got[1] != "c" || got[2] != "d" || got[3] != "b" || got[4] != "e" {
		t.Fatalf("order = %v, want [a c d b e]", got)
	}
	if !res.Hits[0].Reranked || !res.Hits[4].Reranked {
		t.Fatal("whole-pool applied should mark all hits reranked")
	}
	if res.Hits[3].ChunkID == "b" && res.Hits[3].Matched != MatchedLexical {
		t.Fatalf("tail matched flag = %s, want lexical", res.Hits[3].Matched)
	}
}

// TestSearchMatchedFlags 命中路标记：双中 both / 仅词法 lexical / 仅向量 vector。
func TestSearchMatchedFlags(t *testing.T) {
	p := New(
		WithLexicalSource(fakeLex{hits: []Scored{mkScored("both"), mkScored("lex-only")}}),
		WithVectorSource(fakeVec{hits: []Scored{mkScored("both"), mkScored("vec-only")}}),
		WithEmbedder(fakeEmb{}),
	)
	hits, err := p.Search(context.Background(), Query{Text: "内存安全"})
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]string{}
	for _, h := range hits {
		flags[h.ChunkID] = h.Matched
	}
	if flags["both"] != MatchedBoth || flags["lex-only"] != MatchedLexical || flags["vec-only"] != MatchedVector {
		t.Fatalf("flags = %v", flags)
	}
}

// fakeNeighbors 邻块源：返回固定邻居序列（模拟前块与命中重叠的场景）。
type fakeNeighbors struct {
	chunks []Chunk
}

func (f fakeNeighbors) Neighbors(ctx context.Context, docID string, index, n int) ([]Chunk, error) {
	return f.chunks, nil
}

// TestSearchNeighborOverlapGuard 邻块展开的范围重叠守卫：expandNeighbors 只
// 消费 Neighbors 返回的首条（前邻居或后邻居）——与命中正文重叠则跳过，
// 不重叠则展开并标记 Expanded。
func TestSearchNeighborOverlapGuard(t *testing.T) {
	hit := Hit{DocID: "d", ChunkID: "h", ChunkIndex: 1, Text: "命中正文", CharFrom: 10, CharTo: 30}
	for name, tc := range map[string]struct {
		neigh []Chunk
		want  int // 期望展开条数（0 或 1）
	}{
		"overlap-skip": {[]Chunk{{ID: "prev", Text: "前块", CharFrom: 20, CharTo: 40}}, 0},
		"expand-ok":    {[]Chunk{{ID: "next", Text: "后续", CharFrom: 30, CharTo: 50}}, 1},
	} {
		p := New(WithChunkStore(fakeNeighbors{chunks: tc.neigh}))
		out := p.expandNeighbors(context.Background(), []Hit{hit})
		if len(out) != 1+tc.want {
			t.Fatalf("%s: hits = %d, want %d", name, len(out), 1+tc.want)
		}
		if tc.want == 1 && (out[1].ChunkID != "next" || !out[1].Expanded) {
			t.Fatalf("%s: expanded = %+v", name, out[1])
		}
	}
}
