package document

// search_equiv_test.go —— 库内融合/精排编排与宿主参考实现（internal/retrieval）
// 的等价性：同一候选输入下输出序逐位一致，锁编排迁移零行为变更
// （design/document-lib-design.md §13.1）。精排分数取 1/16 的整数倍——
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
func eqToScored(hits []storage.DocumentChunkHit) []Scored {
	out := make([]Scored, len(hits))
	for i, h := range hits {
		out[i] = Scored{
			Chunk: Chunk{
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

func eqPipeline(r interface {
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
}) *Pipeline {
	return &Pipeline{
		reranker: eqFloat32{inner: r},
		pool:     RerankPoolConfig{TopN: 16, VectorSeed: 40, LexicalSeed: 25},
	}
}

func eqCheckOrders(t *testing.T, stage string, ref []storage.DocumentChunkHit, lib []Hit) {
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
	for _, seed := range []int64{1, 20261128, 42} {
		r := eqRand(seed)
		lex, vec := eqHits(r, 50), eqHits(r, 45)
		r.Shuffle(len(lex), func(i, j int) { lex[i], lex[j] = lex[j], lex[i] })
		r.Shuffle(len(vec), func(i, j int) { vec[i], vec[j] = vec[j], vec[i] })

		ref := retrieval.FuseRRF(lex, vec, 50)
		lib := fuseRRF(eqToScored(lex), eqToScored(vec), 50)
		eqCheckOrders(t, fmt.Sprintf("fuse seed=%d", seed), ref, hitsFromFused(lib, false))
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
		libLex, libVec := eqToScored(lex), eqToScored(vec)
		libFused := fuseRRF(libLex, libVec, 50)

		for _, tc := range cases {
			refFused := retrieval.FuseRRF(lex, vec, 50)
			refPool, refApplied := retrieval.RerankPoolCandidates(ctx, refFused, vec, lex, query, tc.rr, retrieval.RerankPoolSpec{
				TopN: 16, VecSeed: 40, LexSeed: 25,
			})
			libPool, libApplied := eqPipeline(tc.rr).rerankPool(ctx, query, libFused, libLex, libVec)
			if refApplied != libApplied {
				t.Fatalf("seed=%d %s: applied 不一致 ref=%t lib=%t", seed, tc.name, refApplied, libApplied)
			}
			eqCheckOrders(t, fmt.Sprintf("rerank seed=%d %s", seed, tc.name), refPool, libPool)
		}
	}
}

func TestSearchEquivalenceRerankNil(t *testing.T) {
	ctx := context.Background()
	r := eqRand(11)
	lex, vec := eqHits(r, 20), eqHits(r, 10)
	libFused := fuseRRF(eqToScored(lex), eqToScored(vec), 50)
	expect := hitsFromFused(libFused, false)
	got, applied := (&Pipeline{pool: RerankPoolConfig{TopN: 16, VectorSeed: 40, LexicalSeed: 25}}).
		rerankPool(ctx, "q", libFused, eqToScored(lex), eqToScored(vec))
	if applied {
		t.Fatal("nil 精排器不应标记 applied")
	}
	eqCheckOrders(t, "nil-rerank", retrieval.FuseRRF(lex, vec, 50), got)
	_ = expect
}

func TestFuseMatchedMarking(t *testing.T) {
	lex := []Scored{
		{Chunk: Chunk{DocID: "d1", ID: "d1#0", Index: 0, Text: "A"}, Score: -1},
		{Chunk: Chunk{DocID: "d1", ID: "d1#1", Index: 1, Text: "B"}, Score: -2},
	}
	vec := []Scored{
		{Chunk: Chunk{DocID: "d1", ID: "d1#1", Index: 1, Text: "B"}, Score: 0},
		{Chunk: Chunk{DocID: "d1", ID: "d1#2", Index: 2, Text: "C"}, Score: 0},
	}
	hits := hitsFromFused(fuseRRF(lex, vec, 10), false)
	// B 双路命中分叠加居首；A/C 各单路，并列分按插入序（词法先于向量）
	want := []struct {
		id      string
		matched string
	}{{"d1#1", MatchedBoth}, {"d1#0", MatchedLexical}, {"d1#2", MatchedVector}}
	for i, w := range want {
		if hits[i].ChunkID != w.id || hits[i].Matched != w.matched {
			t.Fatalf("位次 %d: got (%s,%s) want (%s,%s)", i, hits[i].ChunkID, hits[i].Matched, w.id, w.matched)
		}
	}
}
