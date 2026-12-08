package docadapter

import (
	"context"
	"testing"

	"absorb-agent/pkg/document"
)

// fakeReranker 返回预设分数，模拟 retrieval 客户端（含缺失哨兵位）。
type fakeReranker struct{ scores []float64 }

func (f fakeReranker) Rerank(ctx context.Context, query string, texts []string) ([]float64, error) {
	return f.scores, nil
}

// TestRerankerAdapterSentinelContract 契约锁定：retrieval 侧缺失哨兵经 float32
// 转换后必须精确等于 pkg/document 端口哨兵 RerankMissingScore——两侧任一侧改值
// 而不同步时，此测试失败（沉底语义与"全哨兵降级"判断静默失配的防线）。
func TestRerankerAdapterSentinelContract(t *testing.T) {
	rr := rerankerAdapter{inner: fakeReranker{scores: []float64{-1e9, 0.5}}}
	out, err := rr.Rerank(context.Background(), "q", []string{"a", "b"})
	if err != nil {
		t.Fatalf("Rerank: %v", err)
	}
	if out[0] != document.RerankMissingScore {
		t.Fatalf("retrieval 哨兵 %v 转换后应精确等于端口哨兵 %v, got %v",
			-1e9, document.RerankMissingScore, out[0])
	}
	if out[1] != float32(0.5) {
		t.Fatalf("真实分数应原值收敛: %v", out[1])
	}
}
