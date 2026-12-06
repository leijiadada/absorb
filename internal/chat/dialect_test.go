package chat

// 验证「厂商+模型名 → 方言」解析落进实际请求体：
//   - 聚合渠道的 Qwen 系模型须以嵌套 thinking 对象下发思考开关（deepseek
//     方言，实测网关只认 thinking/reasoning_effort/thinking_budget）。
//     若发成通用 thinking_enabled，端点不认直接忽略，混合推理模型照常开
//     思考，输出 token 被思考过程耗尽后正文为空；enable_thinking 则直接 400。
//   - 同渠道的非 Qwen 模型不映射方言，不发出嵌套 thinking 对象。
//
// 用 httptest 假端点捕获请求 body，不依赖 API Key 与网络。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/store"
)

func TestQwenDialectThinkingField(t *testing.T) {
	cases := []struct {
		name         string
		provider     string
		modelID      string
		wantThinking bool // true=须有 thinking={"type":"disabled"}；false=不得有嵌套 thinking 对象
	}{
		{"siliconflow qwen 系", "siliconflow", "qwen/qwen-3.7-flash", true},
		{"dashscope qwen 系", "dashscope", "qwen-max", true},
		{"siliconflow 非 qwen 模型不发思考方言字段", "siliconflow", "deepseek-ai/DeepSeek-V3.2", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{
					"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"test",
					"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
					"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
				}`)
			}))
			defer srv.Close()

			mc := store.ModelConfig{
				Provider:  tc.provider,
				ModelID:   tc.modelID,
				APIFormat: "openai_chat",
				BaseURL:   srv.URL,
				APIKey:    "test",
			}
			m := buildOpenAIModel(&mc, nil)

			off := false
			ch, err := m.GenerateContent(context.Background(), &model.Request{
				Messages: []model.Message{model.NewUserMessage("ping")},
				GenerationConfig: model.GenerationConfig{
					Stream:          false,
					ThinkingEnabled: &off,
				},
			})
			if err != nil {
				t.Fatalf("GenerateContent 返回错误: %v", err)
			}
			for range ch { // drain，避免 goroutine 泄漏
			}

			var body map[string]any
			if err := json.Unmarshal(captured, &body); err != nil {
				t.Fatalf("解析请求 body 失败: %v\nbody=%s", err, string(captured))
			}
			v, has := body["thinking"]
			_, hasEnable := body["enable_thinking"]
			if hasEnable {
				t.Fatalf("不应发出 enable_thinking（网关 400 拒绝）\nbody=%s", string(captured))
			}
			if tc.wantThinking {
				obj, ok := v.(map[string]any)
				if !has || !ok || obj["type"] != "disabled" {
					t.Fatalf("思考关闭须以 thinking={type:disabled} 下发，实际: %v\nbody=%s", v, string(captured))
				}
			} else if has {
				t.Fatalf("非 Qwen 模型不应发出嵌套 thinking 对象\nbody=%s", string(captured))
			}
		})
	}
}
