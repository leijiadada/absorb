package netproxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// TestProxyResolver_Invalid 代理地址非法时请求期降级为直连（返回 nil URL）
func TestProxyResolver_Invalid(t *testing.T) {
	pf := ProxyResolver(func() string { return "://bad" })
	req := newTestRequest()
	u, err := pf(req)
	if err != nil || u != nil {
		t.Fatalf("非法代理应降级直连, got url=%v err=%v", u, err)
	}
}

// TestProxyResolver_Valid 有效代理按 getter 当前值生效，值变更即时跟随
func TestProxyResolver_Valid(t *testing.T) {
	addr := "http://127.0.0.1:7897"
	pf := ProxyResolver(func() string { return addr })
	req := newTestRequest()
	u, err := pf(req)
	if err != nil || u == nil || u.String() != addr {
		t.Fatalf("应返回当前代理地址, got url=%v err=%v", u, err)
	}
	addr = "http://127.0.0.1:7890"
	u, err = pf(req)
	if err != nil || u == nil || u.String() != addr {
		t.Fatalf("getter 变更后应跟随新地址, got url=%v err=%v", u, err)
	}
}

// ===== 系统代理：ProxyServer 解析 / 例外地址匹配 / 优先级 =====

func TestParseProxyServer(t *testing.T) {
	cases := []struct{ in, want string }{
		{"127.0.0.1:7897", "http://127.0.0.1:7897"},
		{"", ""},
		{"http://p:8080", "http://p:8080"},
		{"http=1.1.1.1:80;https=2.2.2.2:443;ftp=3.3.3.3:21", "http://2.2.2.2:443"},
		{"http=1.1.1.1:80", "http://1.1.1.1:80"},
		{"socks=127.0.0.1:1080", "socks5://127.0.0.1:1080"},
		{"ftp=1.1.1.1:21", ""},
	}
	for _, c := range cases {
		if got := parseProxyServer(c.in); got != c.want {
			t.Errorf("parseProxyServer(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHostBypassed(t *testing.T) {
	cases := []struct {
		host, override string
		want           bool
	}{
		{"localhost", "localhost;127.*", true},
		{"127.0.0.1", "localhost;127.*", true},
		{"192.168.1.5", "localhost;192.168.*;<local>", true},
		{"mypc", "<local>", true},
		{"mypc.local", "<local>", false},
		{"a.example.com", "*.example.com", true},
		{"b.example.com", "example.com", false},
		{"localhost:8080", "localhost", true},
		{"example.com", "", false},
		{"example.com", "localhost;127.*", false},
	}
	for _, c := range cases {
		if got := hostBypassed(c.host, c.override); got != c.want {
			t.Errorf("hostBypassed(%q, %q) = %v, want %v", c.host, c.override, got, c.want)
		}
	}
}

// TestProxyResolver_SystemProxy 优先级：手动配置 > 系统代理（含例外直连）> 环境变量回退
func TestProxyResolver_SystemProxy(t *testing.T) {
	orig := systemProxyLookup
	t.Cleanup(func() { systemProxyLookup = orig })
	sysURL, _ := url.Parse("http://sys-proxy:7897")
	req := newTestRequest()

	// 手动配置优先，不触发系统代理探测
	called := false
	systemProxyLookup = func(*url.URL) (*url.URL, bool) { called = true; return sysURL, true }
	pf := ProxyResolver(func() string { return "http://manual:1" })
	u, err := pf(req)
	if err != nil || u == nil || u.Host != "manual:1" || called {
		t.Fatalf("手动配置应优先: url=%v err=%v called=%v", u, err, called)
	}

	// 手动为空 → 系统代理生效
	systemProxyLookup = func(*url.URL) (*url.URL, bool) { return sysURL, true }
	pf = ProxyResolver(func() string { return "" })
	u, err = pf(req)
	if err != nil || u == nil || u.Host != "sys-proxy:7897" {
		t.Fatalf("应使用系统代理: url=%v err=%v", u, err)
	}

	// 命中例外地址 → 直连
	systemProxyLookup = func(*url.URL) (*url.URL, bool) { return nil, true }
	u, err = pf(req)
	if err != nil || u != nil {
		t.Fatalf("例外地址应直连: url=%v err=%v", u, err)
	}

	// 未检测到系统代理 → 回退环境变量（不做 URL 断言：net/http 对环境变量进程内一次性缓存）
	systemProxyLookup = func(*url.URL) (*url.URL, bool) { return nil, false }
	if _, err = pf(req); err != nil {
		t.Fatalf("回退环境变量不应报错: %v", err)
	}
}

func newTestRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
}
