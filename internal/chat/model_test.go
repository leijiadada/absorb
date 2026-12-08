package chat

// TestModelConn 错误归一化回归：假端点模拟典型故障，断言 TestResult.Code
// 携带 errs 稳定码——前端据此映射中文文案，缺码会导致用户看到英文兜底。
// 成功路径的连通性验证（max_tokens=1 真实请求语义）一并对齐。

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"absorb-agent/internal/store"
)

func testModelConfig(baseURL string) *store.ModelConfig {
	return &store.ModelConfig{
		Provider:  "custom",
		ModelID:   "test-model",
		APIFormat: "openai_chat",
		BaseURL:   baseURL,
		APIKey:    "test",
	}
}

// fakeModelServer 起一个按状态码/响应体回包的假 OpenAI 兼容端点。
func fakeModelServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestModelConnErrorCodes(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantCode string
		wantOK   bool
	}{
		{
			name:     "密钥无效归为 auth_invalid",
			status:   http.StatusUnauthorized,
			body:     `{"error":{"message":"invalid api key","type":"authentication_error"}}`,
			wantCode: "model.auth_invalid",
		},
		{
			name:     "HTTP 200 内嵌模型不存在归为 not_found",
			status:   http.StatusOK,
			body:     `{"error":{"message":"model not found","code":"model_not_found"}}`,
			wantCode: "model.not_found",
		},
		{
			name:     "限流归为 rate_limited",
			status:   http.StatusTooManyRequests,
			body:     `{"error":{"message":"rate limit exceeded","code":"rate_limit_exceeded"}}`,
			wantCode: "model.rate_limited",
		},
		{
			name:     "无法识别的错误仍有兜底码与文案",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"something odd happened"}}`,
			wantCode: "agent.internal",
		},
		{
			name:   "连通成功",
			status: http.StatusOK,
			body:   `{"id":"x","object":"chat.completion","created":1,"model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeModelServer(t, tc.status, tc.body)
			res := TestModelConn(testModelConfig(srv.URL), nil)
			if tc.wantOK {
				if !res.OK {
					t.Fatalf("want ok, got code=%s error=%s", res.Code, res.Error)
				}
				if res.Code != "" {
					t.Fatalf("成功路径不应携带错误码, got %s", res.Code)
				}
				return
			}
			if res.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q (error=%s)", res.Code, tc.wantCode, res.Error)
			}
			if res.Error == "" {
				t.Fatal("错误路径必须携带非空 Error（进日志留痕）")
			}
			if res.OK {
				t.Fatal("错误路径 ok 必须为 false")
			}
		})
	}
}

// TestModelConnNetworkError 拨号失败（无服务监听）归为 network 码。
func TestModelConnNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close() // 先起后关：拿到一个确定无人监听的地址
	res := TestModelConn(testModelConfig(srv.URL), nil)
	if res.Code != "model.network" {
		t.Fatalf("code = %q, want model.network (error=%s)", res.Code, res.Error)
	}
}
