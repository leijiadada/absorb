// Reranker 精排接口与 /v1/rerank 客户端实现，对召回候选按查询相关性重排。
package retrieval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"absorb-agent/internal/log"
	"absorb-agent/internal/netproxy"
	"absorb-agent/internal/store/storage"
)

// Reranker 精排接缝：对候选文档按与 query 的相关度打分（分数越高越相关）。
// 返回值与 docs 一一对应；失败由调用方决定降级策略（保持原序）。
type Reranker interface {
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
}

// defaultRerankTopN 默认精排候选数（config 未显式配置 rerank_top_n 时采用）。
const defaultRerankTopN = 16

// defaultRerankLexSeed 精排池默认词法种子数（0 视为未配置，采用此默认值）。
const defaultRerankLexSeed = 25

// rerankMissingScore 未返回分数的文档位置的哨兵值（排序时必然沉底）。
// 契约：须与 pkg/document 端口哨兵 RerankMissingScore 同值——docadapter 的
// float32 转换依赖该等价性，改动须两侧同步（adapter_test 有契约锁定测试）。
const rerankMissingScore = -1e9

var (
	sharedRerankMu      sync.RWMutex
	sharedReranker      Reranker
	sharedRerankTopN    = defaultRerankTopN
	sharedRerankLexSeed = defaultRerankLexSeed
)

// SetSharedReranker 装配层注入共享精排器；candidates 指定精排候选数（<=0 取默认 16）。
func SetSharedReranker(r Reranker, candidates int) {
	sharedRerankMu.Lock()
	defer sharedRerankMu.Unlock()
	sharedReranker = r
	if candidates > 0 {
		sharedRerankTopN = candidates
	}
}

// SharedReranker 取共享精排器；未设置返回 nil（检索链路自动跳过精排）。
// SharedRerankTopN 返回精排候选数。
func SharedReranker() Reranker {
	sharedRerankMu.RLock()
	defer sharedRerankMu.RUnlock()
	return sharedReranker
}

func SharedRerankTopN() int {
	sharedRerankMu.RLock()
	defer sharedRerankMu.RUnlock()
	return sharedRerankTopN
}

// SetSharedRerankLexSeed 装配层注入精排池词法种子数（>0 生效，<=0 保持默认）。
func SetSharedRerankLexSeed(n int) {
	sharedRerankMu.Lock()
	defer sharedRerankMu.Unlock()
	if n > 0 {
		sharedRerankLexSeed = n
	}
}

// SharedRerankLexSeed 返回精排池词法种子数（0 表示不并入词法种子）。
func SharedRerankLexSeed() int {
	sharedRerankMu.RLock()
	defer sharedRerankMu.RUnlock()
	return sharedRerankLexSeed
}

// LlamaRerankClient 兼容 /v1/rerank（Jina/Cohere 风格）的精排 HTTP 客户端。
type LlamaRerankClient struct {
	baseURL string
	model   string
	apiKey  string
	proxyFn func() string
	hc      *http.Client
}

// NewLlamaRerankClient 构建 /v1/rerank 客户端；apiKey 为空时不附带 Authorization 头。
func NewLlamaRerankClient(baseURL, model, apiKey string, proxyFn func() string) *LlamaRerankClient {
	return &LlamaRerankClient{
		baseURL: trimSlash(baseURL),
		model:   model,
		apiKey:  apiKey,
		proxyFn: proxyFn,
		hc:      netproxy.NewOutboundClient(120*time.Second, netproxy.WithProxy(proxyFn)),
	}
}

// Rerank 调 /v1/rerank（Jina/Cohere 风格）：按输入顺序返回每条文档的相关分。
func (c *LlamaRerankClient) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(map[string]any{
		"model":     c.model,
		"query":     query,
		"documents": docs,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/rerank", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rerank api %d: %s", resp.StatusCode, truncStr(string(body), 200))
	}
	var parsed struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	// 响应按分数降序，还原回输入顺序；未返回的位置视为最低分
	out := make([]float64, len(docs))
	for i := range out {
		out[i] = rerankMissingScore
	}
	filled := 0
	for _, r := range parsed.Results {
		if r.Index >= 0 && r.Index < len(out) {
			out[r.Index] = r.RelevanceScore
			filled++
		}
	}
	// 云端点异常（限流/模型故障）可能返回空 results 或全部越界 index：若被当作
	// 成功，全哨兵分数经稳定排序后保持融合序，但 span 会误记 rerank=applied，
	// 让评测口径与告警失真。视为失败，交给 RerankCandidates 降级融合序。
	if filled == 0 {
		return nil, fmt.Errorf("rerank api returned no usable scores (model=%s, docs=%d, results=%d)",
			c.model, len(docs), len(parsed.Results))
	}
	return out, nil
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

// RerankCandidates 检索链路精排步骤：融合候选前 topN 条按相关度降序重排，
// 其余保持融合序缀后。rerank 失败降级融合序（宁可用融合排名也不丢结果），
// 返回 applied=false 供调用方观测（span 属性 / 评测口径）；r == nil 视为
// 未配置精排。检索链路入口统一取 SharedReranker。
func RerankCandidates(ctx context.Context, fused []storage.DocumentChunkHit, query string, r Reranker, topN int) ([]storage.DocumentChunkHit, bool) {
	if r == nil || len(fused) == 0 {
		return fused, false
	}
	if topN <= 0 || topN > len(fused) {
		topN = len(fused)
	}
	docs := make([]string, topN)
	for i := 0; i < topN; i++ {
		docs[i] = fused[i].Content
	}
	scores, err := r.Rerank(ctx, query, docs)
	if err != nil {
		log.Warnf("[Absorb] rerank failed, fallback to fusion order (q=%q): %v", query, err)
		return fused, false
	}
	if len(scores) != topN {
		log.Warnf("[Absorb] rerank score count mismatch (%d != %d), fallback to fusion order (q=%q)",
			len(scores), topN, query)
		return fused, false
	}
	// 全哨兵 = 没有任何文档拿到有效分（上游返回空 results 的兜底，覆盖所有
	// Reranker 实现）。此时稳定排序保持原序却标记 applied=true，会污染观测与
	// 评测口径，按失败降级。
	allMissing := true
	for _, s := range scores {
		if s != rerankMissingScore {
			allMissing = false
			break
		}
	}
	if allMissing {
		log.Warnf("[Absorb] rerank returned all-missing scores, fallback to fusion order (q=%q)", query)
		return fused, false
	}
	ord := make([]int, topN)
	for i := range ord {
		ord[i] = i
	}
	sort.SliceStable(ord, func(a, b int) bool { return scores[ord[a]] > scores[ord[b]] })
	out := make([]storage.DocumentChunkHit, 0, len(fused))
	for _, id := range ord {
		out = append(out, fused[id])
	}
	return append(out, fused[topN:]...), true
}

// RerankSeedTopN 扩池精排默认并入的向量种子数。
const RerankSeedTopN = 40

// RerankPoolSpec 精排池三路种子配置：融合榜 topN ∪ 向量种子 ∪ 词法种子，按块去重。
type RerankPoolSpec struct {
	TopN    int // 融合榜 head 宽度（<=0 取融合榜全长）
	VecSeed int // 向量种子数（0 表示不并入）
	LexSeed int // 词法种子数（0 表示不并入）
}

// RerankPoolCandidates 合并融合榜 topN、向量种子与词法种子（按块去重）后整池精排，
// 池外融合尾部保持原序缀后；精排未配置或失败时降级返回原融合榜。
func RerankPoolCandidates(ctx context.Context, fused, vecSeeds, lexSeeds []storage.DocumentChunkHit, query string, r Reranker, spec RerankPoolSpec) ([]storage.DocumentChunkHit, bool) {
	if r == nil || len(fused) == 0 {
		return fused, false
	}
	topN := spec.TopN
	if topN <= 0 || topN > len(fused) {
		topN = len(fused)
	}
	pool := make([]storage.DocumentChunkHit, 0, topN+spec.VecSeed+spec.LexSeed)
	keys := make(map[string]struct{}, topN+spec.VecSeed+spec.LexSeed)
	add := func(list []storage.DocumentChunkHit) {
		for _, h := range list {
			k := h.DocumentID + "#" + strconv.Itoa(h.ChunkIndex)
			if _, ok := keys[k]; ok {
				continue
			}
			keys[k] = struct{}{}
			pool = append(pool, h)
		}
	}
	add(fused[:topN])
	if spec.VecSeed > 0 {
		vs := spec.VecSeed
		if vs > len(vecSeeds) {
			vs = len(vecSeeds)
		}
		add(vecSeeds[:vs])
	}
	if spec.LexSeed > 0 {
		ls := spec.LexSeed
		if ls > len(lexSeeds) {
			ls = len(lexSeeds)
		}
		add(lexSeeds[:ls])
	}
	rr, applied := RerankCandidates(ctx, pool, query, r, len(pool))
	if !applied {
		return fused, false
	}
	tail := make([]storage.DocumentChunkHit, 0, len(fused))
	for _, h := range fused[topN:] {
		if _, ok := keys[h.DocumentID+"#"+strconv.Itoa(h.ChunkIndex)]; !ok {
			tail = append(tail, h)
		}
	}
	return append(rr, tail...), true
}
