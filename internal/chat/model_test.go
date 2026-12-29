package chat

// TestModelConn 错误归一化回归：假端点模拟典型故障，断言 TestResult.Code
// 携带 errs 稳定码——前端据此映射中文文案，缺码会导致用户看到英文兜底。
// 成功路径的连通性验证（max_tokens=1 真实请求语义）一并对齐。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"
	summary "trpc.group/trpc-go/trpc-agent-go/session/summary"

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

func TestModelCacheKey_NoPlaintextAPIKeyAndBoundedCache(t *testing.T) {
	secret := "sk-super-secret-plaintext-key-999"
	mc := &store.ModelConfig{
		Provider: "openai",
		ModelID:  "gpt-4o",
		BaseURL:  "https://api.example.com/v1",
		APIKey:   secret,
	}
	k1 := modelCacheKey(mc)
	if strings.Contains(k1, secret) {
		t.Fatalf("cache key must not contain plaintext APIKey: %q", k1)
	}
	mc2 := *mc
	mc2.APIKey = "sk-other"
	if modelCacheKey(&mc2) == k1 {
		t.Fatalf("different APIKey must produce different cache key")
	}

	// 验证缓存条数受 maxCachedModels 限制，不无限增长
	svc, err := store.NewSessionService(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	dm := NewDynamicModel(svc, nil)
	ctx := context.Background()
	for i := 0; i < maxCachedModels+5; i++ {
		id := "m-" + strconv.Itoa(i)
		if err := svc.CreateModelConfig(ctx, &store.ModelConfig{
			ID: id, Provider: "custom", ModelID: "model-" + strconv.Itoa(i),
			BaseURL: "https://api.example.com/v1", APIKey: "k",
		}); err != nil {
			t.Fatalf("CreateModelConfig: %v", err)
		}
		if err := svc.UpdateAppState(ctx, AppName, session.StateMap{"default_model_id": []byte(id)}); err != nil {
			t.Fatalf("UpdateAppState: %v", err)
		}
		if _, _, err := dm.Current(ctx); err != nil {
			t.Fatalf("Current(%d): %v", i, err)
		}
	}
	dm.mu.Lock()
	n := len(dm.cache)
	dm.mu.Unlock()
	if n > maxCachedModels {
		t.Fatalf("cache size = %d, want <= %d", n, maxCachedModels)
	}
}

func TestDynamicModelBackground_DisablesThinkingAndPreservesCallerParams(t *testing.T) {
	srv := fakeModelServer(t, http.StatusOK, `{"id":"x","object":"chat.completion","created":1,"model":"chat-thinking-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	svc, err := store.NewSessionService(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	ctx := context.Background()
	chatTemp := 0.9
	chatMaxTokens := 8192
	if err := svc.CreateModelConfig(ctx, &store.ModelConfig{
		ID: "m1", Provider: "custom", ModelID: "chat-thinking-model",
		BaseURL: srv.URL, APIKey: "k",
		Temperature: &chatTemp, MaxTokens: &chatMaxTokens, Thinking: 1, // 主问答开启思考
	}); err != nil {
		t.Fatalf("CreateModelConfig: %v", err)
	}
	if err := svc.UpdateAppState(ctx, AppName, session.StateMap{"default_model_id": []byte("m1")}); err != nil {
		t.Fatalf("UpdateAppState: %v", err)
	}

	dm := NewDynamicModel(svc, nil)
	bg := dm.Background()

	callerTemp := 0.2
	callerMaxTokens := 600
	bgReq := &model.Request{
		Messages: []model.Message{{Role: model.RoleUser, Content: "summarize"}},
		GenerationConfig: model.GenerationConfig{
			Temperature: &callerTemp,
			MaxTokens:   &callerMaxTokens,
		},
	}
	ch, err := bg.GenerateContent(ctx, bgReq)
	if err != nil {
		t.Fatalf("bg.GenerateContent: %v", err)
	}
	for range ch {
	}

	if bgReq.ThinkingEnabled != nil {
		t.Fatalf("when chat model has Thinking=1, background model must clear ThinkingEnabled to nil (avoid 400 on strict/always-on endpoints), got %v", *bgReq.ThinkingEnabled)
	}
	if bgReq.Temperature == nil || *bgReq.Temperature != callerTemp {
		t.Fatalf("background model must preserve caller temperature=%v, got %v", callerTemp, bgReq.Temperature)
	}
	if bgReq.MaxTokens == nil || *bgReq.MaxTokens != callerMaxTokens {
		t.Fatalf("background model must preserve caller max_tokens=%v, got %v", callerMaxTokens, bgReq.MaxTokens)
	}

	// 当用户在模型配置中显式关闭思考（Thinking=2）时，后台任务应透传 ThinkingEnabled=false
	if err := svc.UpdateModelConfig(ctx, &store.ModelConfig{
		ID: "m1", Provider: "custom", ModelID: "chat-thinking-model",
		BaseURL: srv.URL, APIKey: "k",
		Temperature: &chatTemp, MaxTokens: &chatMaxTokens, Thinking: 2,
	}); err != nil {
		t.Fatalf("UpdateModelConfig: %v", err)
	}
	bgReq2 := &model.Request{Messages: []model.Message{{Role: model.RoleUser, Content: "summarize"}}}
	ch2, err := bg.GenerateContent(ctx, bgReq2)
	if err != nil {
		t.Fatalf("bg.GenerateContent(Thinking=2): %v", err)
	}
	for range ch2 {
	}
	if bgReq2.ThinkingEnabled == nil || *bgReq2.ThinkingEnabled {
		t.Fatalf("when model config explicitly sets Thinking=2, background model should set ThinkingEnabled=false, got %v", bgReq2.ThinkingEnabled)
	}

	// 验证 summaryReportHook 传入 bg 视图时仍能正确解析 ModelID 上报 tokentracker
	sinkCh := captureTokenSink(t)
	hook := summaryReportHook(bg)
	hook(ctx, summary.Report{Call: summary.Call{PromptTokens: 120, CachedTokens: 30}})
	select {
	case rec := <-sinkCh:
		if rec.Model != "chat-thinking-model" || rec.PromptTokens != 120 {
			t.Fatalf("unexpected summary token record: %+v", rec)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected summaryReportHook to track token usage with background model")
	}
}
