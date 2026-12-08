package kind

import "testing"

// TestProviderVariant 锁定“厂商 → 方言”映射，防止误改后静默破坏。
func TestProviderVariant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		p    Provider
		want Variant
	}{
		{"bigmodel→glm", ProviderBigModel, VariantGLM},
		{"deepseek", ProviderDeepSeek, VariantDeepSeek},
		{"kimi", ProviderKimi, VariantKimi},
		{"minimax", ProviderMiniMax, VariantMiniMax},
		{"dashscope 无方言（按模型名推断）", ProviderDashScope, ""},
		{"siliconflow 无方言（按模型名推断）", ProviderSiliconFlow, ""},
		{"volces 无方言", ProviderVolces, ""},
		{"hunyuan 无方言", ProviderHunyuan, ""},
		{"openrouter 无方言", ProviderOpenRouter, ""},
		{"custom 无方言", ProviderCustom, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.p.Variant(); got != c.want {
				t.Errorf("Provider(%q).Variant() = %q, want %q", c.p, got, c.want)
			}
		})
	}
}

// TestVariantFor 锁定「厂商+模型名 → 方言」解析：固定方言厂商优先，
// 聚合渠道按模型名推断 Qwen 系，非 Qwen 模型不映射。
func TestVariantFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		p       Provider
		modelID string
		want    Variant
	}{
		{"固定方言厂商不受模型名影响", ProviderBigModel, "qwen/qwen-3.7-flash", VariantGLM},
		{"siliconflow qwen 系", ProviderSiliconFlow, "qwen/qwen-3.7-flash", VariantDeepSeek},
		{"siliconflow qwen 大小写", ProviderSiliconFlow, "Qwen/Qwen3-32B", VariantDeepSeek},
		{"siliconflow 非 qwen 模型不映射", ProviderSiliconFlow, "deepseek-ai/DeepSeek-V3.2", ""},
		{"dashscope qwen 系", ProviderDashScope, "qwen-max", VariantDeepSeek},
		{"custom qwen 系", ProviderCustom, "qwen3-235b", VariantDeepSeek},
		{"custom 非 qwen 模型不映射", ProviderCustom, "glm-4.6", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := VariantFor(c.p, c.modelID); got != c.want {
				t.Errorf("VariantFor(%q, %q) = %q, want %q", c.p, c.modelID, got, c.want)
			}
		})
	}
}

// TestProviderValid 确认已知厂商合法、未知厂商非法。
func TestProviderValid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		p    Provider
		want bool
	}{
		{"bigmodel", ProviderBigModel, true},
		{"deepseek", ProviderDeepSeek, true},
		{"kimi", ProviderKimi, true},
		{"dashscope", ProviderDashScope, true},
		{"siliconflow", ProviderSiliconFlow, true},
		{"volces", ProviderVolces, true},
		{"hunyuan", ProviderHunyuan, true},
		{"minimax", ProviderMiniMax, true},
		{"openrouter", ProviderOpenRouter, true},
		{"custom", ProviderCustom, true},
		{"未知厂商非法", Provider("bogus"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.p.Valid(); got != c.want {
				t.Errorf("Provider(%q).Valid() = %v, want %v", c.p, got, c.want)
			}
		})
	}
}

// TestVariantValid 确认已知方言（含空串=自动推断）合法、未知方言非法。
func TestVariantValid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		v    Variant
		want bool
	}{
		{"空串-自动推断", "", true},
		{"glm", VariantGLM, true},
		{"deepseek", VariantDeepSeek, true},
		{"kimi", VariantKimi, true},
		{"minimax", VariantMiniMax, true},
		{"qwen", VariantQwen, true},
		{"未知方言非法", Variant("bogus"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.v.Valid(); got != c.want {
				t.Errorf("Variant(%q).Valid() = %v, want %v", c.v, got, c.want)
			}
		})
	}
}
