package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/model/openai"

	"absorb-agent/internal/netproxy"

	"absorb-agent/internal/errs"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/log"
	"absorb-agent/internal/store"
)

// errNoModel 尚未配置任何模型时的统一错误（问答/蒸馏均会收到）。
var errNoModel = errors.New("还没有可用模型，请先在桌面端“模型”页添加并设为默认")

// providerVariant 查服务商+模型名对应的 openai 协议变体（空=由框架按 base_url
// 自动推断）。映射集中维护在 kind.VariantFor，避免散落多份真相源。变体影响
// 思考字段格式等厂商差异（GLM 的嵌套 thinking 结构、Qwen 系的 enable_thinking）。
func providerVariant(provider, modelID string) string {
	return string(kind.VariantFor(kind.Provider(provider), modelID))
}

// effectiveBaseURL 计算传给 openai 客户端的 base URL：
// 完整 URL 模式剥掉尾部 /chat/completions（客户端会自动补回），统一去尾斜杠。
func effectiveBaseURL(mc *store.ModelConfig) string {
	base := strings.TrimRight(strings.TrimSpace(mc.BaseURL), "/")
	if mc.FullURL {
		base = strings.TrimSuffix(base, "/chat/completions")
	}
	return base
}

// buildOpenAIModel 按模型配置构建 openai 兼容客户端。
// proxyFn 每次请求实时返回全局代理地址（空表示跟随系统代理），支持配置热切换。
func buildOpenAIModel(mc *store.ModelConfig, proxyFn func() string) model.Model {
	opts := []openai.Option{
		openai.WithBaseURL(effectiveBaseURL(mc)),
		openai.WithAPIKey(mc.APIKey),
		// 按模型视觉能力决定是否强制字符串 content：ImageSupport=false 时剥离图片 part。
		// GLM 默认被标为支持图片（元数据未修正），此处放行，由端点返回 1210 报错。
		openai.WithTextOnlyMessageContent(!mc.ImageSupport),
		// 模型窗口最终防线：请求超窗口预算时自动裁剪（保留 system 与最后一轮，中段轮次优先删），
		// 按中文约 1.6 rune/token 估算。
		openai.WithEnableTokenTailoring(true),
		openai.WithTailoringStrategy(model.NewMiddleOutStrategy(
			model.NewSimpleTokenCounter(model.WithApproxRunesPerToken(1.6)),
		)),
		openai.WithChatRequestJSONCallback(func(ctx context.Context, body []byte, err error) {
			if err != nil {
				log.Errorf("[Absorb] request serialization error: %v", err)
				return
			}
			log.Debugf("[Absorb] request body sent to model:\n%s", string(body))
		}),
	}
	v := providerVariant(mc.Provider, mc.ModelID)
	if v != "" {
		opts = append(opts, openai.WithVariant(openai.Variant(v)))
		opts = append(opts, variantOptions(kind.Variant(v))...)
	}
	if proxyFn != nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = netproxy.ProxyResolver(proxyFn)
		opts = append(opts, openai.WithHTTPClientOptions(openai.WithHTTPClientTransport(tr)))
	}
	return openai.New(mc.ModelID, opts...)
}

// DynamicModel 按默认模型配置动态选择底层模型的包装器：
// 每次调用读取 default_model_id → 缓存命中直接复用，未命中构建并缓存；
// cacheKey 覆盖 model_id/base_url/key/变体，切换默认或编辑配置自动走新客户端，无需重启。
// 问答 runner、会话摘要、画像蒸馏、知识草稿共用同一实例（main.go 装配）。
type DynamicModel struct {
	sess    *store.SessionService
	proxyFn func() string
	mu      sync.Mutex
	cache   map[string]model.Model
}

func NewDynamicModel(sess *store.SessionService, proxyFn func() string) *DynamicModel {
	return &DynamicModel{sess: sess, proxyFn: proxyFn, cache: map[string]model.Model{}}
}

func (d *DynamicModel) Info() model.Info {
	m, _, err := d.Current(context.Background())
	if err != nil || m == nil {
		return model.Info{Name: ""}
	}
	return m.Info()
}

func (d *DynamicModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	m, mc, err := d.Current(ctx)
	if err != nil {
		return nil, err
	}
	applyModelGenConfig(req, mc)
	return m.GenerateContent(ctx, req)
}

// maxCachedModels DynamicModel 缓存上限，避免频繁编辑模型配置导致 map 无限增长。
const maxCachedModels = 16

// modelCacheKey 计算模型客户端缓存键（sha256 哈希，不在内存中保存明文 APIKey）。
func modelCacheKey(mc *store.ModelConfig) string {
	raw := mc.ModelID + "\x00" + mc.APIKey + "\x00" + providerVariant(mc.Provider, mc.ModelID) + "\x00" + effectiveBaseURL(mc) + "\x00" + strconv.FormatBool(mc.ImageSupport)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Current 解析当前默认模型：返回底层模型客户端（未经聊天参数包装，草稿等
// 特殊链路据此绕开 applyModelGenConfig）与其配置。
func (d *DynamicModel) Current(ctx context.Context) (model.Model, *store.ModelConfig, error) {
	mc, err := d.sess.GetDefaultModelConfig(ctx, AppName)
	if err != nil {
		return nil, nil, fmt.Errorf("读取默认模型配置失败: %w", err)
	}
	if mc == nil {
		return nil, nil, errNoModel
	}
	key := modelCacheKey(mc)
	d.mu.Lock()
	defer d.mu.Unlock()
	if m, ok := d.cache[key]; ok {
		return m, mc, nil
	}
	if len(d.cache) >= maxCachedModels {
		clear(d.cache)
	}
	m := buildOpenAIModel(mc, d.proxyFn)
	d.cache[key] = m
	return m, mc, nil
}

// Background 返回后台任务专用的模型视图（用于会话摘要、记忆提取、画像蒸馏）：
// 跟随当前默认模型与代理配置，但显式关闭深度思考且不覆写调用方自身的温度/输出上限，
// 避免主问答开启思考模式后拖慢后台队列并浪费推理 Token。
func (d *DynamicModel) Background() model.Model {
	return &backgroundModel{base: d}
}

type backgroundModel struct {
	base *DynamicModel
}

func (b *backgroundModel) Info() model.Info {
	return b.base.Info()
}

func (b *backgroundModel) Current(ctx context.Context) (model.Model, *store.ModelConfig, error) {
	return b.base.Current(ctx)
}

func (b *backgroundModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	m, mc, err := b.base.Current(ctx)
	if err != nil {
		return nil, err
	}
	applyBackgroundGenConfig(req, mc)
	return m.GenerateContent(ctx, req)
}

// backgroundModelFor 若 m 为 *DynamicModel 则返回其后台视图，否则原样返回（便于单测注入假模型）。
func backgroundModelFor(m model.Model) model.Model {
	if dm, ok := m.(*DynamicModel); ok && dm != nil {
		return dm.Background()
	}
	return m
}

// applyBackgroundGenConfig 后台任务生成参数约束：不继承主问答的温度/MaxTokens/开启思考配置；
// 默认置 ThinkingEnabled=nil（避免向不支持关闭思考的 OpenAI 官方或 GLM 新模型发禁用字段导致 400），
// 仅当用户在模型配置显式选定 Thinking=2（已确认支持关闭）时才下发 false。
func applyBackgroundGenConfig(req *model.Request, mc *store.ModelConfig) {
	if req == nil {
		return
	}
	if mc != nil && mc.Thinking == 2 {
		off := false
		req.ThinkingEnabled = &off
	} else {
		req.ThinkingEnabled = nil
	}
	req.ThinkingTokens = nil
}

// applyModelGenConfig 把 per-model 生成参数覆盖到请求上；
// nil 值清空对应字段（跟随模型侧默认）。思考模式三态：
// 0=跟随默认（清空 ThinkingEnabled，不向请求下发思考参数）、1=开启、2=关闭。
func applyModelGenConfig(req *model.Request, mc *store.ModelConfig) {
	if req == nil {
		return
	}
	req.Temperature = mc.Temperature
	req.MaxTokens = mc.MaxTokens
	switch mc.Thinking {
	case 1:
		on := true
		req.ThinkingEnabled = &on
	case 2:
		off := false
		req.ThinkingEnabled = &off
	default:
		req.ThinkingEnabled = nil
	}
	req.ThinkingTokens = nil
}

// TestResult 连通性测试结果（App 绑定层返回给前端）。
// Code 为 errs 稳定错误码（如 model.auth_invalid），前端按码映射中文文案；
// 消息文案本身保持英文兜底，仅进日志，不给用户。
type TestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs"`
	Code      string `json:"code,omitempty"`
	Error     string `json:"error"`
}

// TestModelConn 用表单当前值发一次真实请求（max_tokens=1、思考关闭、非流式），返回耗时或错误。
func TestModelConn(mc *store.ModelConfig, proxyFn func() string) TestResult {
	m := buildOpenAIModel(mc, proxyFn)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mcCtx := errs.ModelContext{Provider: mc.Provider, ModelID: mc.ModelID, DisplayName: mc.DisplayName}
	thinkingOff := false
	maxTokens := 1
	req := &model.Request{
		Messages: []model.Message{{Role: model.Role("user"), Content: "ping"}},
		GenerationConfig: model.GenerationConfig{
			Stream:          false,
			MaxTokens:       &maxTokens,
			ThinkingEnabled: &thinkingOff,
		},
	}
	start := time.Now()
	ch, err := m.GenerateContent(ctx, req)
	if err != nil {
		ne := errs.FromError(err, mcCtx)
		log.Errorf("[Absorb] model test failed | provider=%s model=%s base_url=%s code=%s cause=%v",
			mc.Provider, mc.ModelID, mc.BaseURL, ne.Code, ne.Cause)
		return TestResult{Code: string(ne.Code), Error: ne.Message}
	}
	done := false
	for resp := range ch {
		if resp == nil {
			continue
		}
		if resp.Error != nil {
			ne := errs.FromModel(resp.Error, mcCtx)
			log.Errorf("[Absorb] model test failed | provider=%s model=%s base_url=%s code=%s cause=%v",
				mc.Provider, mc.ModelID, mc.BaseURL, ne.Code, ne.Cause)
			return TestResult{LatencyMs: elapsedMs(start), Code: string(ne.Code), Error: ne.Message}
		}
		if resp.Done {
			done = true
			break
		}
	}
	// 通道关闭仍未见到 Done：ctx 超时或异常中断，不能当成功返回
	if !done {
		if ctx.Err() != nil {
			return TestResult{LatencyMs: elapsedMs(start), Error: "连接超时，请检查网络或代理后重试"}
		}
		return TestResult{LatencyMs: elapsedMs(start), Error: "服务未返回完整响应"}
	}
	return TestResult{OK: true, LatencyMs: elapsedMs(start)}
}

func elapsedMs(start time.Time) int64 {
	return time.Since(start).Round(time.Millisecond).Milliseconds()
}
