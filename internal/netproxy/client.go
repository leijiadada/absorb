package netproxy

import (
	"errors"
	"net/http"
	"time"
)

// ClientOption 定制出网客户端行为；未设置的选项保持 net/http 默认。
type ClientOption func(*outboundConfig)

type outboundConfig struct {
	useProxyTransport bool
	proxyFn           func() string
	checkRedirect     func(*http.Request, []*http.Request) error
}

// WithProxy 启用代理解析 Transport：DefaultTransport 克隆 + ProxyResolver 每请求
// 实时解析（proxyFn 为 nil 合法，走系统代理/环境变量回退链）。无需代理解析的
// 客户端不设置此选项，保持默认 Transport（仅环境变量代理）。
func WithProxy(proxyFn func() string) ClientOption {
	return func(c *outboundConfig) {
		c.useProxyTransport = true
		c.proxyFn = proxyFn
	}
}

// WithCheckRedirect 设置自定义重定向策略（如升级链路的 HTTPS-only 哨兵）。
func WithCheckRedirect(f func(*http.Request, []*http.Request) error) ClientOption {
	return func(c *outboundConfig) { c.checkRedirect = f }
}

// WithURLGuard 重定向逐跳校验目标 URL：guard 对每跳 req.URL.String() 调用，
// 返回错误即中止跳转，同时保留 Go 默认 10 跳上限，适用于 SSRF 公网校验类策略。
func WithURLGuard(guard func(url string) error) ClientOption {
	return func(c *outboundConfig) {
		c.checkRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return guard(req.URL.String())
		}
	}
}

// NewOutboundClient 出网 HTTP 客户端统一装配点：超时、代理解析、重定向策略集中
// 在此实现。超时由调用方按业务语义传入（0 = 不限——fetch_page 的超时走 per-request
// context，即传 0）；各端超时差异是业务语义，不由本函数抹平。
func NewOutboundClient(timeout time.Duration, opts ...ClientOption) *http.Client {
	cfg := outboundConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	c := &http.Client{Timeout: timeout}
	if cfg.useProxyTransport {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = ProxyResolver(cfg.proxyFn)
		c.Transport = tr
	}
	if cfg.checkRedirect != nil {
		c.CheckRedirect = cfg.checkRedirect
	}
	return c
}
