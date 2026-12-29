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
		{"http://[::1]:3890", true},
		{"https://localhost.evil.com", false},
		{"http://127.0.0.1.attacker.com", false},
		{"http://localhost@evil.com", false},
		{"http://localhost:3901/path", false},
		{"chrome-extension://", false},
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
	allowMethods := rec.Header().Get("Access-Control-Allow-Methods")
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		if !strings.Contains(allowMethods, m) {
			t.Errorf("Access-Control-Allow-Methods=%q missing %s", allowMethods, m)
		}
	}
}

func TestProtectBodyLimitsForPutAndAsk(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/ext/sessions/1/mirror", func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 128)
		_, err := r.Body.Read(buf)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /api/ask", func(w http.ResponseWriter, r *http.Request) {
		n := 0
		buf := make([]byte, 32*1024)
		for {
			k, err := r.Body.Read(buf)
			n += k
			if err != nil {
				if err.Error() == "EOF" {
					break
				}
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})

	// PUT 必须受 MaxBytesReader 约束
	hSmall := Protect(mux, "secret", 16)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/ext/sessions/1/mirror", strings.NewReader(strings.Repeat("x", 64)))
	req.Header.Set(HeaderToken, "secret")
	hSmall.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT oversize code=%d want 413", rec.Code)
	}

	// 默认 MaxBodyBytes 下，POST /api/ask 允许超过 4MiB（多模态图片 base64）
	hDefault := Protect(mux, "secret", MaxBodyBytes)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ask", strings.NewReader(strings.Repeat("a", 5<<20)))
	req.Header.Set(HeaderToken, "secret")
	hDefault.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ask 5MiB code=%d want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}
