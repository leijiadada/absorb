// 黑盒评测包（非 document 包内测试）：harness 经 storelite 建全链，而
// storelite import 根包——包内测试（package document）引 storelite 会构成
// import cycle，评测只能放外部测试包。harness 只用公共 API，无私有依赖。
package document_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	doc "absorb-agent/pkg/document"
	"absorb-agent/pkg/document/storelite"
)

// 库自评测 harness（离线确定性）：真实全链（摄入 → storelite 落库 → 词法
// FTS + 向量双路 → RRF 融合）+ 词袋假 embedder。定位是回归守卫——同输入
// 永远同水位，任何削弱检索编排的代码改动都会让指标下降破线；绝对数字与
// 云模型语义质量无关（那是宿主云评测台架的职责）。

// evalDoc 语料文档：testdata/eval/corpus.md 的 %%%docID title 行分隔。
type evalDoc struct {
	ID    string
	Title string
	Text  string
}

func loadCorpus(t *testing.T) []evalDoc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "eval", "corpus.md"))
	if err != nil {
		t.Fatal(err)
	}
	var docs []evalDoc
	var cur *evalDoc
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "%%%") {
			rest := strings.TrimPrefix(line, "%%%")
			id, title, _ := strings.Cut(rest, " ")
			docs = append(docs, evalDoc{ID: id, Title: title})
			cur = &docs[len(docs)-1]
			continue
		}
		if cur != nil {
			cur.Text += line + "\n"
		}
	}
	return docs
}

// evalQuery 评测问题：want 为期望命中的章节标题（SectionPath 子串判定）。
type evalQuery struct {
	ID   string   `json:"id"`
	Text string   `json:"text"`
	Want []string `json:"want"`
}

func loadQueries(t *testing.T) []evalQuery {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "eval", "queries.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []evalQuery
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var q evalQuery
		if err := json.Unmarshal([]byte(line), &q); err != nil {
			t.Fatalf("queries.jsonl: %v", err)
		}
		out = append(out, q)
	}
	return out
}

// evalVocab 词袋词表：覆盖语料主题的特征词（写死保证词表稳定——维度漂移
// 会让新旧向量不可比）。改述类问题不含词表词，词向量近零，由词法路兜底
// 命中——这正是双路融合要覆盖的真实形态。
var evalVocab = []string{
	"悬垂指针", "缓冲区溢出", "内存安全", "数据竞争", "上下文切换", "协程", "线程",
	"倒排索引", "向量检索", "暴力扫描", "分词器", "越界", "垃圾回收", "同步原语",
	"竞争检测", "近似最近邻", "互斥锁", "原子操作", "边界检查", "语义空间",
}

// bagEmbedder 词袋假 embedder：文本向量 = 各词表词的 TF 计数。共享关键词的
// 文本向量相近（向量路有真实区分度），确定性映射保证评测可复现。
type bagEmbedder struct{}

func (bagEmbedder) Model() string { return "bag-of-words" }

func (bagEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, txt := range texts {
		v := make([]float32, len(evalVocab))
		for j, w := range evalVocab {
			v[j] = float32(strings.Count(txt, w))
		}
		out[i] = v
	}
	return out, nil
}

// hitRank 返回查询在前 limit 命中里首个满足锚点的名次（1 起；0 = 未命中）。
// 锚点判定：命中块的 SectionPath 含期望章节标题（面包屑子串），或正文含
// 锚点词（无面包屑块的兜底路径）。
func hitRank(hits []doc.Hit, want []string, limit int) int {
	for i, h := range hits {
		if i >= limit {
			break
		}
		for _, w := range want {
			if strings.Contains(h.SectionPath, w) || strings.Contains(h.Text, w) {
				return i + 1
			}
		}
	}
	return 0
}

// TestOfflineRetrievalQuality 离线全链评测：15 题 × (R@5 / R@10 / MRR@10)，
// 阈值断言守卫检索编排质量（阈值取首轮实测值下浮，防数字噪声化锁定）。
func TestOfflineRetrievalQuality(t *testing.T) {
	docs := loadCorpus(t)
	queries := loadQueries(t)
	if len(docs) != 3 || len(queries) != 15 {
		t.Fatalf("eval assets changed: docs=%d queries=%d (update thresholds consciously)",
			len(docs), len(queries))
	}

	// 真实摄入管线 + storelite 落库：发布形态的最短全链
	store, err := storelite.Open(filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, d := range docs {
		b, err := doc.New(doc.WithEmbedder(bagEmbedder{})).Process(ctx, doc.Input{
			Title: d.Title, Bytes: []byte(d.Text), MIME: "text/markdown",
		})
		if err != nil {
			t.Fatalf("Process %s: %v", d.ID, err)
		}
		if _, err = store.SaveBundle(ctx, b); err != nil {
			t.Fatalf("SaveBundle %s: %v", d.ID, err)
		}
	}

	p := doc.New(
		doc.WithEmbedder(bagEmbedder{}),
		doc.WithLexicalSource(store.Lexical()),
		doc.WithVectorSource(store.Vectors()),
	)

	const topK = 10
	var hitAt5, hitAt10 int
	var rrSum float64
	for _, q := range queries {
		hits, err := p.Search(ctx, doc.Query{Text: q.Text, TopK: topK})
		if err != nil {
			t.Fatalf("%s: Search: %v", q.ID, err)
		}
		if r := hitRank(hits, q.Want, 5); r > 0 {
			hitAt5++
			rrSum += 1 / float64(r)
		}
		if r := hitRank(hits, q.Want, 10); r > 0 {
			hitAt10++
		} else {
			t.Errorf("%s: want %v not found in top10 (hits=%d)", q.ID, q.Want, len(hits))
		}
	}
	n := float64(len(queries))
	r5 := float64(hitAt5) / n
	r10 := float64(hitAt10) / n
	mrr := rrSum / n
	t.Logf("离线评测：R@5=%.0f%% R@10=%.0f%% MRR@10=%.3f（%d 题，词袋向量+真实 FTS）",
		r5*100, r10*100, mrr, len(queries))

	// 回归守卫线：跌破即检索编排质量回归。首轮实测 R@5=100% R@10=100%
	// MRR=0.967（小语料+对齐词表，绝对值偏高属预期）；守卫线取实测下浮
	// 容 1 题滑落。主动抬升需评审语料/问题集是否同样演进。
	if r5 < 0.93 {
		t.Errorf("R@5 = %.0f%% < 93%% 守卫线", r5*100)
	}
	if r10 < 0.93 {
		t.Errorf("R@10 = %.0f%% < 93%% 守卫线", r10*100)
	}
	if mrr < 0.85 {
		t.Errorf("MRR@10 = %.3f < 0.85 守卫线", mrr)
	}
}
