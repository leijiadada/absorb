// Package inferhttp 库 Embedder/Reranker 端口的云推理 HTTP 实现（可选子包，
// fetchhttp/storelite 同模式）。协议走两个事实标准：OpenAI 兼容
// /v1/embeddings（硅基流动等）与 /v1/rerank（Jina/Cohere 风格——llama-server
// local sidecar 与云端共用，差别只在 baseURL/鉴权），覆盖主流供应商与本地
// 推理，不做多供应商抽象。
package inferhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"absorb-agent/pkg/document"
)

// Config 客户端配置：两个客户端共用同一结构（BaseURL/APIKey/Timeout/Proxy/
// MaxRetries 通用，Model/RerankModel/BatchSize 按客户端取用）。
type Config struct {
	BaseURL     string                                // 缺省 https://api.siliconflow.cn/v1；local sidecar 形如 http://127.0.0.1:8937/v1
	APIKey      string                                // 空=不带鉴权头（local llama-server 无鉴权）
	Model       string                                // Embedder 模型；空=Qwen/Qwen3-Embedding-4B
	RerankModel string                                // Reranker 模型；必填（无合理缺省，空则构造报错）
	BatchSize   int                                   // Embedder 单批条数上限；0=32
	Timeout     time.Duration                         // 单请求超时；0=Embedder 60s / Reranker 120s（CPU 精排一批可达数十秒）
	MaxRetries  int                                   // 429/5xx 退避重试次数；0=不重试（宿主同语义：失败快速上抛，降级策略归编排层）
	Proxy       func(*http.Request) (*url.URL, error) // nil=跟随环境变量（HTTP(S)_PROXY）
}

// 缺省值（与宿主生产配置一致）。
const (
	defaultBaseURL    = "https://api.siliconflow.cn/v1"
	defaultEmbedModel = "Qwen/Qwen3-Embedding-4B"
	defaultBatchSize  = 32
	embedTimeout      = 60 * time.Second
	rerankTimeout     = 120 * time.Second
	maxResponseBody   = 64 << 20 // 响应体上限：嵌入批量可达数 MB，防御性截断
)

// client 公共 HTTP 客户端：传输层 Clone 自默认（连接池/TLS 复用），代理与
// 超时按 Config 注入。
type client struct {
	hc      *http.Client
	baseURL string
	apiKey  string
	retries int
}

func newClient(cfg Config, timeout time.Duration) client {
	hc := &http.Client{Timeout: timeout}
	// Clone 默认传输层以注入代理并复用连接池；DefaultTransport 被替换为
	// 自定义 RoundTripper 时不可断言/克隆，原样使用（Proxy 配置不生效，
	// 极端场景不炸）
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = tr.Clone()
		if cfg.Proxy != nil {
			tr.Proxy = cfg.Proxy
		}
		hc.Transport = tr
	}
	return client{
		hc:      hc,
		baseURL: strings.TrimSuffix(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		retries: cfg.MaxRetries,
	}
}

// post JSON POST + 状态码校验 + 可选退避重试。重试仅对 429 与 5xx（请求体
// 不变可安全重发）；4xx 语义错误立即上抛。
func (c client) post(ctx context.Context, path string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("inferhttp: marshal: %w", err)
	}
	var lastErr error
	for attempt := 0; attempt <= c.retries; attempt++ {
		if attempt > 0 {
			// 线性退避：限流场景短等待即可，指数增益无必要
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("inferhttp: request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if c.apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.apiKey)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("inferhttp: do: %w", err)
			continue // 网络错误同样计入重试次数
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
		resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("inferhttp: read body: %w", err)
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return data, nil
		}
		err = fmt.Errorf("inferhttp: api %d: %s", resp.StatusCode, truncStr(string(data), 200))
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = err
			continue
		}
		return nil, err
	}
	return nil, lastErr
}

// Embedder OpenAI 兼容 /v1/embeddings 客户端，实现 document.Embedder 端口。
type Embedder struct {
	client
	model string
	batch int
}

// NewEmbedder 构建向量化客户端。
func NewEmbedder(cfg Config) *Embedder {
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	if cfg.Model == "" {
		cfg.Model = defaultEmbedModel
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultBatchSize
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = embedTimeout
	}
	return &Embedder{client: newClient(cfg, timeout), model: cfg.Model, batch: cfg.BatchSize}
}

// Model 模型标识：进入 DocMeta.EmbedModel（storelite 落库与向量路过滤按此匹配）。
func (e *Embedder) Model() string { return e.model }

// Embed 批量向量化：分批串行调用（批间失败快速上抛——降级策略归编排层），
// 逐批按序拼接保证返回顺序与输入一致（端口契约）。
func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += e.batch {
		end := start + e.batch
		if end > len(texts) {
			end = len(texts)
		}
		vecs, err := e.embed(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// embed 单批请求：响应 data[].index 还原输入序（服务端可能乱序返回），
// 缺失位报错（宁缺勿错，不让静默缺向量污染检索）。
func (e *Embedder) embed(ctx context.Context, texts []string) ([][]float32, error) {
	data, err := e.post(ctx, "/embeddings", map[string]any{
		"model":           e.model,
		"input":           texts,
		"encoding_format": "float",
		// 超模型上下文时右侧截断（防御；Qwen3-Embedding-4B 上限 32K token，
		// 正常 chunk 远低于此）
		"truncate": "right",
	})
	if err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	out := make([][]float32, len(texts))
	for _, d := range parsed.Data {
		if d.Index >= 0 && d.Index < len(out) {
			out[d.Index] = d.Embedding
		}
	}
	for i, v := range out {
		if v == nil {
			return nil, fmt.Errorf("embeddings: response missing index %d", i)
		}
	}
	return out, nil
}

// Reranker /v1/rerank 客户端，实现 document.Reranker 端口。
type Reranker struct {
	client
	model string
}

// NewReranker 构建精排客户端；RerankModel 必填。
func NewReranker(cfg Config) (*Reranker, error) {
	if cfg.RerankModel == "" {
		return nil, fmt.Errorf("inferhttp: Config.RerankModel 必填")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = rerankTimeout
	}
	return &Reranker{client: newClient(cfg, timeout), model: cfg.RerankModel}, nil
}

// Rerank 按输入顺序返回每条文档与 query 的相关分（float32 对齐库端口契约）。
// 云端点异常可能返回空 results 或全部越界 index——若放行会成为全哨兵分数，
// 编排侧按"全部缺失"降级但客户端先报错，让失败原因更可诊断。
func (r *Reranker) Rerank(ctx context.Context, query string, texts []string) ([]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	data, err := r.post(ctx, "/rerank", map[string]any{
		"model":     r.model,
		"query":     query,
		"documents": texts,
	})
	if err != nil {
		return nil, fmt.Errorf("rerank: %w", err)
	}
	var parsed struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("rerank: %w", err)
	}
	out := make([]float32, len(texts))
	for i := range out {
		out[i] = document.RerankMissingScore
	}
	filled := 0
	for _, res := range parsed.Results {
		if res.Index >= 0 && res.Index < len(out) {
			out[res.Index] = float32(res.RelevanceScore)
			filled++
		}
	}
	if filled == 0 {
		return nil, fmt.Errorf("rerank: no usable scores (model=%s, docs=%d, results=%d)",
			r.model, len(texts), len(parsed.Results))
	}
	return out, nil
}

// truncStr 错误信息截断（rune 口径，防多字节字符切半）。
func truncStr(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
