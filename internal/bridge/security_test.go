package bridge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOriginAllowed(t *testing.T) {
	cases := []struct {
		o    string
		want bool
	}{
		{"", true},
		{"chrome-extension://abc", true},
		{"http://127.0.0.1:3890", true},
		{"http://localhost:3901", true},
		{"https://127.0.0.1", true},
		{"http://evil.local", false},
		{"https://example.com", false},
	}
	for _, c := range cases {
		if got := OriginAllowed(c.o); got != c.want {
			t.Errorf("OriginAllowed(%q)=%v want %v", c.o, got, c.want)
		}
	}
}

func TestProtectAuthAndCORS(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/ask", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	h := Protect(mux, "secret", MaxBodyBytes)

	// health 无需 token
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != 200 {
		t.Fatalf("health=%d", rec.Code)
	}

	// 无 token → 401
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/ask", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token=%d want 401", rec.Code)
	}

	// 正确 token → 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ask", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderToken, "secret")
	req.Header.Set("Origin", "http://127.0.0.1:3890")
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("with token=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://127.0.0.1:3890" {
		t.Fatalf("ACAO=%q", got)
	}

	// evil origin → 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ask", strings.NewReader(`{}`))
	req.Header.Set(HeaderToken, "secret")
	req.Header.Set("Origin", "http://evil.local")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil origin=%d want 403", rec.Code)
	}

	// evil OPTIONS → 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodOptions, "/api/ask", nil)
	req.Header.Set("Origin", "http://evil.local")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil OPTIONS=%d want 403", rec.Code)
	}
}

func TestCorsPreflightAllowlist(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/api/ask", nil)
	req.Header.Set("Origin", "chrome-extension://pgabpbnopahacdbfdmpgdmohbeppflgd")
	CorsPreflight(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code=%d", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Access-Control-Allow-Origin"), "chrome-extension://") {
		t.Fatalf("ACAO=%q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}
