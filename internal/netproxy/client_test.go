package netproxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestNewOutboundClient_Bare 无选项 = 裸客户端：默认 Transport、默认重定向。
func TestNewOutboundClient_Bare(t *testing.T) {
	c := NewOutboundClient(30 * time.Second)
	if c.Timeout != 30*time.Second {
		t.Fatalf("超时应按参数生效: %v", c.Timeout)
	}
	if c.Transport != nil {
		t.Fatal("未启用 WithProxy 时不应设置自定义 Transport")
	}
	if c.CheckRedirect != nil {
		t.Fatal("未设置重定向策略时不应覆盖默认行为")
	}
}

// TestNewOutboundClient_ProxyTransport WithProxy 设置代理解析 Transport，
// getter 当前值生效。
func TestNewOutboundClient_ProxyTransport(t *testing.T) {
	c := NewOutboundClient(0, WithProxy(func() string { return "http://manual:1" }))
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("应设置克隆的代理解析 Transport, got %T", c.Transport)
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	u, err := tr.Proxy(req)
	if err != nil || u == nil || u.Host != "manual:1" {
		t.Fatalf("代理解析不符: url=%v err=%v", u, err)
	}
}

// TestNewOutboundClient_URLGuard guard 拒绝时重定向中止、错误上抛。
func TestNewOutboundClient_URLGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer srv.Close()

	guardErr := errors.New("deny")
	c := NewOutboundClient(5*time.Second, WithURLGuard(func(string) error { return guardErr }))
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	_, err := c.Do(req)
	if err == nil || !errors.Is(err, guardErr) {
		t.Fatalf("guard 应中止重定向并上抛: %v", err)
	}
}
