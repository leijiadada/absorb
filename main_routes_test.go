package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"absorb-agent/internal/bridge"
	"absorb-agent/internal/chat"
	"absorb-agent/internal/conf"
	"absorb-agent/internal/store"
)

func newTestBridgeRuntime(t *testing.T) *coreRuntime {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	sessionSvc, err := store.New("sqlite", dbPath)
	if err != nil {
		t.Fatalf("store.New failed: %v", err)
	}
	t.Cleanup(func() { _ = sessionSvc.Close() })

	cfg := conf.Config{}
	cfg.Store.SQLite.Path = dbPath
	cfg.Log.Dir = filepath.Join(dir, "logs")
	cfgH := conf.NewHandle(cfg)

	prompt := chat.NewPromptBuilder("glm")
	dm := chat.NewDynamicModel(sessionSvc, nil)

	br, token, reg, ksvc, absorber, ocrMgr, ocrRunner, err := buildBridge(cfgH, nil, prompt, sessionSvc, dm, nil)
	if err != nil {
		t.Fatalf("buildBridge failed: %v", err)
	}
	t.Cleanup(func() { _ = ocrRunner.Close() })
	return &coreRuntime{
		cfg:        cfg,
		cfgH:       cfgH,
		sessionSvc: sessionSvc,
		prompt:     prompt,
		dm:         dm,
		reg:        reg,
		bridge:     br,
		ksvc:       ksvc,
		autoAbsorb: absorber,
		ocrMgr:     ocrMgr,
		ocrRunner:  ocrRunner,
		token:      token,
	}
}

// TestBuildBridgeRoutesAndAuth 验证 CLI 与桌面端共用的 buildBridge 注册了全部
// 预期端点（含原 CLI 缺失的 /api/telemetry/visual、/ext/connect、/ext/disconnect），
// 且 Protect 中间件对鉴权与 CORS 预检生效。
func TestBuildBridgeRoutesAndAuth(t *testing.T) {
	rt := newTestBridgeRuntime(t)
	h := rt.bridge.Handler()

	// 1. 公开端点（免 token）：/health、/ext/connect、/ext/disconnect
	t.Run("public_endpoints", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /health = %d, want 200", rec.Code)
		}
		var health struct {
			Service string `json:"service"`
			OK      bool   `json:"ok"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
			t.Fatalf("unmarshal /health: %v", err)
		}
		if health.Service != "absorb-agent" || !health.OK {
			t.Errorf("unexpected /health payload: %+v", health)
		}

		for _, p := range []string{"/ext/connect", "/ext/disconnect"} {
			r := httptest.NewRecorder()
			h.ServeHTTP(r, httptest.NewRequest(http.MethodPost, p, strings.NewReader(`{"pid":1}`)))
			if r.Code != http.StatusNoContent {
				t.Errorf("POST %s = %d, want 204", p, r.Code)
			}
		}
	})

	// 2. 受保护端点：无 token 必 401，带 token 必非 401/404（证明路由已注册）
	protected := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/ask", "{bad"},
		{http.MethodPost, "/api/cancel", "{bad"},
		{http.MethodPost, "/api/ask/answer", "{bad"},
		{http.MethodGet, "/api/capabilities", ""},
		{http.MethodGet, "/api/knowledge", ""},
		{http.MethodPost, "/api/page/prepare", "{}"},
		{http.MethodPost, "/api/page/prepare/ocr", "{}"},
		{http.MethodGet, "/api/ocr/status", ""},
		{http.MethodGet, "/api/ext/sessions", ""},
		{http.MethodPost, "/api/telemetry/visual", "{}"},
	}
	for _, tc := range protected {
		t.Run("auth_"+tc.method+"_"+tc.path, func(t *testing.T) {
			// 未带 token → 401
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s without token = %d, want 401", tc.method, tc.path, rec.Code)
			}

			// 带正确 token → 已路由（非 401、非 404、非 405）
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set(bridge.HeaderToken, rt.token)
			rec2 := httptest.NewRecorder()
			h.ServeHTTP(rec2, req)
			if rec2.Code == http.StatusUnauthorized || rec2.Code == http.StatusNotFound || rec2.Code == http.StatusMethodNotAllowed {
				t.Fatalf("%s %s with token = %d, expected registered handler", tc.method, tc.path, rec2.Code)
			}
		})
	}

	// 3. OPTIONS 预检由 Protect 统一处理：白名单 204，外站 403
	for _, p := range []string{"/api/ask", "/api/cancel", "/api/ask/answer", "/api/telemetry/visual"} {
		req := httptest.NewRequest(http.MethodOptions, p, nil)
		req.Header.Set("Origin", "http://127.0.0.1:3890")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Errorf("OPTIONS %s allowed origin = %d, want 204", p, rec.Code)
		}

		badReq := httptest.NewRequest(http.MethodOptions, p, nil)
		badReq.Header.Set("Origin", "http://evil.example")
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusForbidden {
			t.Errorf("OPTIONS %s disallowed origin = %d, want 403", p, badRec.Code)
		}
	}
}

// TestRemovePortFile 验证端口文件安全清理：端口匹配时删除，已被新实例覆盖时保留。
func TestRemovePortFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.port")
	if err := os.WriteFile(path, []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	removePortFile(path, 99999)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("mismatched port should not delete file: %v", err)
	}
	removePortFile(path, 12345)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("matched port should delete file, err=%v", err)
	}
}

// TestResolveCLIPortDir 验证 CLI 端口目录优先取数据库目录，空值兜底日志目录。
func TestResolveCLIPortDir(t *testing.T) {
	var cfg conf.Config
	cfg.Store.SQLite.Path = filepath.Join("data", "absorb.db")
	cfg.Log.Dir = filepath.Join("logs", "app")
	if got := resolveCLIPortDir(cfg); got != "data" {
		t.Fatalf("resolveCLIPortDir = %q, want data", got)
	}
	cfg.Store.SQLite.Path = "absorb.db"
	if got := resolveCLIPortDir(cfg); got != "logs" {
		t.Fatalf("resolveCLIPortDir fallback = %q, want logs", got)
	}
}

// TestServeCLILifecycle 验证 CLI 模式完整生命周期：
// 启动桥 → 写 cli.port & bridge.token → 真实回环 HTTP 探测 → ctx 取消后优雅退出并清理文件。
func TestServeCLILifecycle(t *testing.T) {
	rt := newTestBridgeRuntime(t)
	portDir := resolveCLIPortDir(rt.cfg)
	portFile := filepath.Join(portDir, "cli.port")

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveCLI(ctx, "test-config.yaml", rt)
	}()

	// 等待端口文件与 token 文件就绪
	deadline := time.Now().Add(3 * time.Second)
	var portStr, tok string
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(portFile); err == nil && strings.TrimSpace(string(b)) != "" {
			portStr = strings.TrimSpace(string(b))
			tok = bridge.ReadTokenFile(portDir)
			if tok != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if portStr == "" || tok == "" {
		cancel()
		t.Fatalf("cli.port (%q) or bridge.token (%q) not written in time", portStr, tok)
	}

	// 探测 /health 与鉴权端点 /api/capabilities
	base := fmt.Sprintf("http://127.0.0.1:%s", portStr)
	resp, err := http.Get(base + "/health")
	if err != nil {
		cancel()
		t.Fatalf("GET /health failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("GET /health = %d, want 200", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/api/capabilities", nil)
	req.Header.Set(bridge.HeaderToken, tok)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET /api/capabilities failed: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("GET /api/capabilities = %d, want 200", resp2.StatusCode)
	}

	// 取消触发优雅停机
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serveCLI returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serveCLI did not stop in time")
	}

	// 退出后 cli.port 与 bridge.token 均应被清理
	if _, err := os.Stat(portFile); !os.IsNotExist(err) {
		t.Errorf("cli.port should be removed on graceful shutdown, err=%v", err)
	}
	if got := bridge.ReadTokenFile(portDir); got != "" {
		t.Errorf("bridge.token should be removed on graceful shutdown, got %q", got)
	}
}
