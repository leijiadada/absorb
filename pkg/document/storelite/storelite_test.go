package storelite

import (
	"context"
	"path/filepath"
	"testing"

	"absorb-agent/pkg/document"
)

// openTestStore 临时库 + 选项注入。
func openTestStore(t *testing.T, opts ...Option) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"), opts...)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// mustSave 落库并断言成功，返回 docID。
func mustSave(t *testing.T, s *Store, b *document.Bundle) string {
	t.Helper()
	id, err := s.SaveBundle(context.Background(), b)
	if err != nil {
		t.Fatalf("SaveBundle: %v", err)
	}
	return id
}

// makeBundle 构造 n 块的手工 Bundle（不经管线——测试只关注存储行为）；
// 文本带公共词 "术语" 供词法命中。向量可选。
func makeBundle(docID, scope string, texts []string, vecs [][]float32) *document.Bundle {
	b := &document.Bundle{Vectors: vecs}
	b.Doc.DocID = docID
	b.Doc.Title = "测试文档"
	b.Doc.EmbedModel = "test-model"
	b.Doc.Meta = map[string]string{"scope": scope}
	for i, txt := range texts {
		b.Chunks = append(b.Chunks, document.Chunk{
			Index: i, Text: txt, SectionPath: "第一章",
			CharFrom: i * 10, CharTo: i*10 + len([]rune(txt)),
		})
	}
	return b
}

// TestSaveBundleIDBackfill 验证派生键回填：Chunk.ID 按 docID#index 生成并写回。
func TestSaveBundleIDBackfill(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"术语 内容甲", "术语 内容乙"}, nil)
	if id := mustSave(t, s, b); id != "doc1" {
		t.Fatalf("docID = %q, want doc1", id)
	}
	for i, c := range b.Chunks {
		want := "doc1#" + string(rune('0'+i))
		if c.ID != want {
			t.Fatalf("chunk[%d].ID = %q, want %q", i, c.ID, want)
		}
	}
}

// TestSaveBundleReplace 整体替换语义：同 docID 重存后旧行清除、行数恒定。
func TestSaveBundleReplace(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"术语 甲", "术语 乙", "术语 丙"}, nil)
	mustSave(t, s, b)
	b.Chunks = b.Chunks[:1] // 重存只剩 1 块
	mustSave(t, s, b)

	var nDocs, nChunks, nVecs int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM documents`).Scan(&nDocs); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM chunks`).Scan(&nChunks); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM chunks_fts`).Scan(&nVecs); err != nil {
		t.Fatal(err)
	}
	if nDocs != 1 || nChunks != 1 || nVecs != 1 {
		t.Fatalf("after replace: docs=%d chunks=%d fts=%d, want 1/1/1", nDocs, nChunks, nVecs)
	}
}

// TestSaveBundleVectorValidation 向量契约：数量不匹配、EmbedModel 缺空均拒绝。
func TestSaveBundleVectorValidation(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"术语 甲", "术语 乙"}, [][]float32{{1, 0}})
	if _, err := s.SaveBundle(context.Background(), b); err == nil {
		t.Fatal("vectors/chunks count mismatch should fail")
	}
	b.Vectors = [][]float32{{1, 0}, {0, 1}}
	b.Doc.EmbedModel = ""
	if _, err := s.SaveBundle(context.Background(), b); err == nil {
		t.Fatal("missing EmbedModel should fail")
	}
}

// TestLexicalViewSearch 词法路：命中 + Score 降序 + 同分并列按 chunk_id 决胜
// （两块文本同词同长 → bm25 同分）。
func TestLexicalViewSearch(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"术语 内容易", "术语 内容乙", "无关 内容"}, nil)
	mustSave(t, s, b)

	hits, err := s.Lexical().Search(context.Background(), "术语", document.Filter{}, 10)
	if err != nil {
		t.Fatalf("lexical search: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(hits))
	}
	if hits[0].Score < hits[1].Score {
		t.Fatalf("score not descending: %v > %v", hits[0].Score, hits[1].Score)
	}
	if hits[0].Score != hits[1].Score {
		t.Fatalf("same text should tie, got %v vs %v", hits[0].Score, hits[1].Score)
	}
	if hits[0].ID != "doc1#0" {
		t.Fatalf("tie broken by chunk_id: hits[0].ID = %q, want doc1#0", hits[0].ID)
	}
}

// TestPipelineEndToEnd 端到端最小回路：落库后经库编排检索（查询侧 prepQuery
// 分词口径与索引侧一致），命中块 + 邻块 Expanded 展开。
func TestPipelineEndToEnd(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"术语 内容甲", "术语 内容乙", "术语 内容丙"}, nil)
	mustSave(t, s, b)

	p := document.New(
		document.WithLexicalSource(s.Lexical()),
		document.WithChunkStore(s.Chunks()),
	)
	// 查询词取正文多字词——gse 对孤立双字词会切成单字（宿主同款行为），
	// 长查询词保证两侧分词口径对齐
	hits, err := p.Search(context.Background(), document.Query{Text: "术语 内容甲", TopK: 1})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	// 库不按 TopK 截断（完整融合榜交接入端裁剪）：3 块全命中 + 邻块展开
	if len(hits) == 0 {
		t.Fatal("no hits")
	}
	if hits[0].ChunkID == "" || hits[0].Title != "测试文档" {
		t.Fatalf("hit not hydrated: %+v", hits[0])
	}
	expanded := 0
	for _, h := range hits {
		if h.Expanded {
			expanded++
		}
	}
	if expanded == 0 {
		t.Fatal("no expanded neighbor hits")
	}
}

// TestVectorViewCosine 向量路：余弦排序正确；dims 不符的行（旧模型向量）跳过。
func TestVectorViewCosine(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"甲", "乙", "丙"},
		[][]float32{{1, 0}, {0, 1}, {1, 1}})
	mustSave(t, s, b)

	hits, err := s.Vectors().Search(context.Background(), []float32{1, 0}, document.Filter{}, 10)
	if err != nil {
		t.Fatalf("vector search: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d, want 3", len(hits))
	}
	// cos 与 [1,0]：甲=1、丙≈0.707、乙=0 —— 甲、丙在前且甲居首
	if hits[0].ID != "doc1#0" {
		t.Fatalf("top hit = %q, want doc1#0", hits[0].ID)
	}
	if hits[1].ID != "doc1#2" {
		t.Fatalf("second hit = %q, want doc1#2", hits[1].ID)
	}

	// 3 维查询对 2 维向量：全跳过，返回空
	empty, err := s.Vectors().Search(context.Background(), []float32{1, 0, 0}, document.Filter{}, 10)
	if err != nil {
		t.Fatalf("dim-mismatch search: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("dim-mismatch should return empty, got %d", len(empty))
	}
}

// TestNeighborsBounds 邻块边界：中块取前后两邻；首块只有后邻；不含命中块自身。
func TestNeighborsBounds(t *testing.T) {
	s := openTestStore(t)
	b := makeBundle("doc1", "", []string{"甲", "乙", "丙"}, nil)
	mustSave(t, s, b)
	ctx := context.Background()

	mid, err := s.Chunks().Neighbors(ctx, "doc1", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(mid) != 2 || mid[0].Index != 0 || mid[1].Index != 2 {
		t.Fatalf("mid neighbors = %+v, want [0, 2]", mid)
	}
	head, err := s.Chunks().Neighbors(ctx, "doc1", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(head) != 1 || head[0].Index != 1 {
		t.Fatalf("head neighbors = %+v, want [1]", head)
	}
}

// TestScopeFilter Scope 过滤：跨文档存两个 scope，Filter.Scope 只命中匹配域。
func TestScopeFilter(t *testing.T) {
	s := openTestStore(t)
	mustSave(t, s, makeBundle("docA", "kb1", []string{"术语 甲"}, nil))
	mustSave(t, s, makeBundle("docB", "kb2", []string{"术语 乙"}, nil))
	ctx := context.Background()

	hits, err := s.Lexical().Search(ctx, "术语", document.Filter{Scope: "kb1"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].DocID != "docA" {
		t.Fatalf("scope kb1 hits = %+v, want docA only", hits)
	}
	none, err := s.Lexical().Search(ctx, "术语", document.Filter{Scope: "kb3"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(none) != 0 {
		t.Fatalf("unknown scope should be empty, got %d", len(none))
	}
}
