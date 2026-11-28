package document

import (
	"context"
	"errors"
	"testing"

	"absorb-agent/pkg/document/extract"
)

// TestIsPunctOnlyUnicode 字符分类边界：非中英文字表是有效词形不被滤，
// 纯符号仍滤。
func TestIsPunctOnlyUnicode(t *testing.T) {
	keep := []string{"内存", "memory", "メモリ", "메모리", "память", "μνήμη", "２０２４", "①②"}
	for _, s := range keep {
		if isPunctOnly(s) {
			t.Fatalf("%q 被误判为纯标点", s)
		}
	}
	filter := []string{"。", "！？", "·—…", " ", "***"} // IsNumber 口径含数字符号（①），纯标点/空白仍滤
	for _, s := range filter {
		if !isPunctOnly(s) {
			t.Fatalf("%q 未被过滤", s)
		}
	}
}

// TestTruncateRunesBoundaries 导出面边界：max<=0 不越界。
func TestTruncateRunesBoundaries(t *testing.T) {
	for _, tc := range []struct {
		max  int
		want string
	}{
		{0, ""},
		{-1, ""},
		{1, "…"},
		{3, "内存…"}, // 2 rune + 省略号占 1
	} {
		if got := TruncateRunes("内存安全", tc.max); got != tc.want {
			t.Fatalf("TruncateRunes(max=%d) = %q, want %q", tc.max, got, tc.want)
		}
	}
	if got := TruncateRunes("内存", 4); got != "内存" { // 短于上限原样
		t.Fatalf("short = %q", got)
	}
}

// countingLex 记录调用次数的词法源（改写集上限的观测口径）。
type countingLex struct{ calls int }

func (c *countingLex) Search(ctx context.Context, q string, f Filter, topK int) ([]Scored, error) {
	c.calls++
	return nil, nil
}

// fakeRewriteMany 返回固定条数改写集的改写器。
type fakeRewriteMany struct{ n int }

func (f fakeRewriteMany) Rewrite(ctx context.Context, q string) ([]string, error) {
	out := make([]string, f.n)
	for i := range out {
		out[i] = "改写" + string(rune('a'+i%26)) + string(rune('0'+i/26))
	}
	return out, nil
}

// TestSearchRewriteCap 改写集超限截断：100 条改写只执行 8 次词法调用。
func TestSearchRewriteCap(t *testing.T) {
	lex := &countingLex{}
	p := New(
		WithLexicalSource(lex),
		WithVectorSource(fakeVec{}),
		WithEmbedder(fakeEmb{}),
		WithRewriter(fakeRewriteMany{n: 100}),
	)
	if _, err := p.Search(context.Background(), Query{Text: "内存安全"}); err != nil {
		t.Fatal(err)
	}
	if lex.calls != maxRewriteQueries {
		t.Fatalf("lexical calls = %d, want %d（超限截断）", lex.calls, maxRewriteQueries)
	}
}

// TestSearchRerankedFlag 精排生效标记：applied/未配置/降级三态可观测。
func TestSearchRerankedFlag(t *testing.T) {
	lex := []Scored{mkScored("a"), mkScored("b")}
	for name, tc := range map[string]struct {
		rr   Reranker
		want bool
	}{
		"applied":  {fakeRR{scores: []float32{0.5, 0.9}}, true},
		"off":      {nil, false},
		"fallback": {fakeRR{err: errors.New("down")}, false},
	} {
		p := New(WithLexicalSource(fakeLex{hits: lex}), WithReranker(tc.rr))
		res, err := p.SearchWithStats(context.Background(), Query{Text: "内存安全"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Reranked != tc.want {
			t.Fatalf("%s: Reranked = %v, want %v", name, res.Reranked, tc.want)
		}
	}
}

// sentinelPolicy 返回哨兵错误的策略（错误链穿透测试）。
var errPolicyDenied = errors.New("policy: private network")

type sentinelPolicy struct{}

func (sentinelPolicy) Check(ctx context.Context, url string) error { return errPolicyDenied }

// TestPolicyErrorChain 策略拒绝的错误链：产品错误形态下原始错误可 errors.Is 检出。
func TestPolicyErrorChain(t *testing.T) {
	p := New(WithFetchPolicy(sentinelPolicy{}))
	_, err := p.Process(context.Background(), Input{URL: "http://10.0.0.1/x"})
	var pe *extract.Error
	if !errors.As(err, &pe) || pe.Status != extract.StatusInvalidURL {
		t.Fatalf("err = %v, want extract.Error(Status=invalid_url)", err)
	}
	if !errors.Is(err, errPolicyDenied) {
		t.Fatalf("original policy error not reachable via errors.Is: %v", err)
	}
}
