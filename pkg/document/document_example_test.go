package document_test

// 稳定面用法示范（godoc Example，go test 校验输出）：最小装配只注入词法源，
// 演示纯词法检索与 Query.DocIDs 范围过滤。接入端的真实词法源（FTS5 全文
// 索引）按同一端口契约供给：路内降序、topK 有界、Filter 过滤生效、并列按
// ChunkID 决胜（保证 RRF 融合可复现）。

import (
	"context"
	"fmt"
	"sort"

	"absorb-agent/pkg/document"
)

// fakeLex 内存词法源：固定候选集，按 Filter.DocIDs 过滤后按 ID 序返回。
// 分数来自调用方（BM25/cosine 皆可），RRF 只消费路内排名。
type fakeLex struct{}

func (fakeLex) Search(_ context.Context, _ string, f document.Filter, topK int) ([]document.Scored, error) {
	cands := []document.Scored{
		{Chunk: document.Chunk{DocID: "docA", ID: "docA#0", Index: 0, Text: "网关部署在容器编排集群入口", SectionPath: "部署指南 > 网关"}, Score: 3.2},
		{Chunk: document.Chunk{DocID: "docA", ID: "docA#1", Index: 1, Text: "网关超时与上游服务保持一致", SectionPath: "部署指南 > 网关"}, Score: 1.8},
		{Chunk: document.Chunk{DocID: "docB", ID: "docB#0", Index: 0, Text: "对象存储桶命名规范", SectionPath: "运维手册 > 存储"}, Score: 2.5},
	}
	var out []document.Scored
	for _, c := range cands {
		if !docAllowed(f, c.DocID) {
			continue
		}
		out = append(out, c)
	}
	// 路内确定序：分数降序，并列按 ChunkID 决胜
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > topK {
		out = out[:topK]
	}
	return out, nil
}

// docAllowed 判定候选是否落在 Filter 范围内：DocIDs 为空 = 不限。
func docAllowed(f document.Filter, docID string) bool {
	if len(f.DocIDs) == 0 {
		return true
	}
	for _, d := range f.DocIDs {
		if d == docID {
			return true
		}
	}
	return false
}

// ExamplePipeline_Search 演示最小装配：只注入词法源即得纯词法检索
// （Embedder/VectorSource 未注入走降级矩阵），DocIDs 限定检索范围。
func ExamplePipeline_Search() {
	p := document.New(document.WithLexicalSource(fakeLex{}))
	hits, err := p.Search(context.Background(), document.Query{
		Text:   "网关 部署",
		TopK:   2,
		DocIDs: []string{"docA"},
	})
	if err != nil {
		fmt.Println("err:", err)
		return
	}
	for _, h := range hits {
		fmt.Printf("%s %s\n", h.ChunkID, h.Matched)
	}
	// Output:
	// docA#0 lexical
	// docA#1 lexical
}
