package kind

import "strings"

// Variant 标识 OpenAI 协议下的 API 方言（影响思考字段格式等厂商差异）。
// 空串 "" 表示由框架按 base_url 自动推断。
type Variant string

const (
	VariantGLM      Variant = "glm"
	VariantDeepSeek Variant = "deepseek"
	VariantKimi     Variant = "kimi"
	VariantMiniMax  Variant = "minimax"
	VariantQwen     Variant = "qwen"
)

// Valid 报告 v 是否为已知方言（空串 "" 代表自动推断，也视为合法）。
func (v Variant) Valid() bool {
	switch v {
	case "", VariantGLM, VariantDeepSeek, VariantKimi, VariantMiniMax, VariantQwen:
		return true
	default:
		return false
	}
}

// VariantFor 按服务商与模型名解析 API 方言：有固定方言的厂商直接沿用；
// 无固定方言的聚合渠道（siliconflow/custom 等，一家挂多家模型）按模型名
// 补推——Qwen 系混合推理模型映射 deepseek 方言（嵌套 thinking 对象）。
// 实测（2026-12，tokenplus.cn）：通用 thinking_enabled 被端点忽略，思考照常
// 开启，输出 token 被思考过程耗尽；enable_thinking 直接 400 拒绝
// （"use thinking, reasoning_effort, or thinking_budget"）；嵌套 thinking
// 对象可正常关思考。非 Qwen 模型不映射，维持框架自动推断的原状。
func VariantFor(p Provider, modelID string) Variant {
	if v := p.Variant(); v != "" {
		return v
	}
	if strings.Contains(strings.ToLower(modelID), "qwen") {
		return VariantDeepSeek
	}
	return ""
}
