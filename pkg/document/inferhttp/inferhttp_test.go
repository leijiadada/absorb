package inferhttp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"absorb-agent/pkg/document"
	"absorb-agent/pkg/document/storelite"
)

// newEmbedServer 假 /v1/embeddings：记录每批 input，按请求序回显维度=2 的
// 确定性向量（值=文本长度），可选乱序/缺失/错误模式注入。
func newEmbedServer(t *testing.T, batches *[][]string, mode string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
			return
		}
		*batches = append(*batches, req.Input)
		if mode == "error" {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"boom"}`)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(req.Input))
		for i, txt := range req.Input {
			data[i] = item{Index: i, Embedding: []float32{float32(len([]rune(txt))), 1}}
		}
		if mode == "shuffle" { // 乱序返回：客户端须按 index 还原
			data[0], data[len(data)-1] = data[len(data)-1], data[0]
		}
		if mode == "missing" { // 漏掉最后一个 index
			data = data[:len(data)-1]
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
}

// TestEmbedBatchOrdering 分批串行 + 顺序还原：5 条 batch=2 → 三批 2/2/1，
// 结果顺序与输入一致。
func TestEmbedBatchOrdering(t *testing.T) {
	var batches [][]string
	srv := newEmbedServer(t, &batches, "")
	defer srv.Close()

	e := NewEmbedder(Config{BaseURL: srv.URL, BatchSize: 2})
	in := []string{"甲", "乙丙", "丁戊己", "庚辛壬癸", "子"}
	out, err := e.Embed(context.Background(), in)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(batches) != 3 || len(batches[0]) != 2 || len(batches[1]) != 2 || len(batches[2]) != 1 {
		t.Fatalf("batches = %v, want sizes [2 2 1]", batches)
	}
	for i, v := range out {
		want := float32(len([]rune(in[i])))
		if v[0] != want {
			t.Fatalf("out[%d][0] = %v, want %v (order mismatch)", i, v[0], want)
		}
	}
}

// TestEmbedShuffleRestore 服务端乱序返回时按 index 还原输入序。样本必须
// 不等长：向量值=文本长度，等长样本还原对错不可区分（恒通过假测试）。
func TestEmbedShuffleRestore(t *testing.T) {
	var batches [][]string
	srv := newEmbedServer(t, &batches, "shuffle")
	defer srv.Close()
	e := NewEmbedder(Config{BaseURL: srv.URL})
	in := []string{"甲", "乙丙"} // 维度 1 vs 2，可区分
	out, err := e.Embed(context.Background(), in)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if out[0][0] != 1 || out[1][0] != 2 {
		t.Fatalf("restore failed: dims = [%v %v], want [1 2]（按 index 各归其位）", out[0][0], out[1][0])
	}
}

// TestEmbedMissingIndex 响应缺 index → 报错（宁缺勿错）。
func TestEmbedMissingIndex(t *testing.T) {
	var batches [][]string
	srv := newEmbedServer(t, &batches, "missing")
	defer srv.Close()
	e := NewEmbedder(Config{BaseURL: srv.URL})
	if _, err := e.Embed(context.Background(), []string{"甲", "乙"}); err == nil {
		t.Fatal("missing index should fail")
	}
}

// TestEmbedRetryMaxRetries 429/5xx 退避重试：首败 500 次轮成功；重试耗尽上抛。
func TestEmbedRetryMaxRetries(t *testing.T) {
	var batches [][]string
	srv := newEmbedServer(t, &batches, "error")
	defer srv.Close()
	e := NewEmbedder(Config{BaseURL: srv.URL, MaxRetries: 1})
	if _, err := e.Embed(context.Background(), []string{"甲"}); err == nil {
		t.Fatal("retries exhausted should fail")
	}
	if len(batches) != 2 { // 首次 + 1 次重试
		t.Fatalf("requests = %d, want 2", len(batches))
	}
}

// TestEmbedDefaults 缺省值：BaseURL/Model/BatchSize。
func TestEmbedDefaults(t *testing.T) {
	e := NewEmbedder(Config{})
	if e.model != defaultEmbedModel || e.batch != defaultBatchSize {
		t.Fatalf("defaults: model=%s batch=%d", e.model, e.batch)
	}
	if e.baseURL != defaultBaseURL {
		t.Fatalf("baseURL = %s", e.baseURL)
	}
}

// newRerankServer 假 /v1/rerank：按分数降序回 results（真实服务端形态），
// index 指回输入位置。
func newRerankServer(t *testing.T, results int, scores []float64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string   `json:"model"`
			Query     string   `json:"query"`
			Documents []string `json:"documents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
			return
		}
		type item struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		}
		out := make([]item, 0, results)
		for i := 0; i < results && i < len(scores); i++ {
			out = append(out, item{Index: i, RelevanceScore: scores[i]})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": out})
	}))
}

// TestRerankMissingSentinel results 数量少于输入时，未覆盖位为端口哨兵 RerankMissingScore
// （排序必然沉底），已覆盖位按输入序还原。
func TestRerankMissingSentinel(t *testing.T) {
	srv := newRerankServer(t, 2, []float64{0.9, 0.1}) // 只回前 2 条
	defer srv.Close()
	rr, err := NewReranker(Config{BaseURL: srv.URL, RerankModel: "test-reranker"})
	if err != nil {
		t.Fatalf("NewReranker: %v", err)
	}
	out, err := rr.Rerank(context.Background(), "q", []string{"甲", "乙", "丙"})
	if err != nil {
		t.Fatalf("Rerank: %v", err)
	}
	if len(out) != 3 || out[0] != 0.9 || out[1] != 0.1 || out[2] != document.RerankMissingScore {
		t.Fatalf("scores = %v, want [0.9 0.1 sentinel]", out)
	}
}

// TestRerankNoUsableScores 空 results → 报错（防全哨兵污染观测口径）。
func TestRerankNoUsableScores(t *testing.T) {
	srv := newRerankServer(t, 0, nil)
	defer srv.Close()
	rr, _ := NewReranker(Config{BaseURL: srv.URL, RerankModel: "m"})
	if _, err := rr.Rerank(context.Background(), "q", []string{"甲"}); err == nil {
		t.Fatal("empty results should fail")
	}
}

// TestRerankEmptyInput 空输入直接返回 nil（不发请求）。
func TestRerankEmptyInput(t *testing.T) {
	srv := newRerankServer(t, 0, nil)
	defer srv.Close()
	rr, _ := NewReranker(Config{BaseURL: srv.URL, RerankModel: "m"})
	out, err := rr.Rerank(context.Background(), "q", nil)
	if err != nil || out != nil {
		t.Fatalf("empty input = (%v, %v), want (nil, nil)", out, err)
	}
}

// TestRerankModelRequired RerankModel 缺失构造即报错。
func TestRerankModelRequired(t *testing.T) {
	if _, err := NewReranker(Config{}); err == nil {
		t.Fatal("missing RerankModel should fail")
	}
}

// TestCloudPipelineOffline 离线全链组合：inferhttp 假服务器当 Embedder +
// storelite 持久化 + 库编排（词法+向量+精排降级）——三子包接缝的集成验证。
func TestCloudPipelineOffline(t *testing.T) {
	var batches [][]string
	srv := newEmbedServer(t, &batches, "")
	defer srv.Close()
	emb := NewEmbedder(Config{BaseURL: srv.URL, Model: "test-emb"})

	// 摄入：真云客户端形状的 Embedder 注入管线 → Bundle 带向量
	b, err := document.New(document.WithEmbedder(emb)).
		Process(context.Background(), document.Input{
			Bytes: []byte("# 术语表\n\n内存安全是指程序在运行时不访问未分配内存的属性。\n\n## 章节\n\n并发安全与数据竞争是两类不同的问题。"),
			MIME:  "text/markdown",
		})
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(b.Vectors) != len(b.Chunks) {
		t.Fatalf("vectors %d != chunks %d", len(b.Vectors), len(b.Chunks))
	}

	// 落库 + 检索：向量经 storelite 落库、检索时同款客户端向量化查询
	store, err := storelite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err = store.SaveBundle(context.Background(), b); err != nil {
		t.Fatalf("SaveBundle: %v", err)
	}
	p := document.New(
		document.WithEmbedder(emb),
		document.WithLexicalSource(store.Lexical()),
		document.WithVectorSource(store.Vectors()),
	)
	res, err := p.SearchWithStats(context.Background(), document.Query{Text: "内存安全", TopK: 3})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if res.VectorCount == 0 {
		t.Fatal("vector path should have candidates")
	}
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Text, "内存安全") && res.Hits[0].Matched == document.MatchedVector {
		t.Fatalf("unexpected hits: %+v", res.Hits)
	}
}
