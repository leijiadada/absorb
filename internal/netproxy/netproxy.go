// Package netproxy 提供全应用出网代理的中立解析逻辑：手动配置 > Windows 系统代理
// （含例外地址直连）> 环境变量。供 fetch_page、模型 API 客户端、Embedder/Reranker、
// 升级链路等所有出网 HTTP 客户端复用，保证代理解析行为全局一致。
package netproxy

import (
	"net/http"
	"net/url"
	"strings"

	"absorb-agent/internal/log"
)

// ProxyResolver 把代理 getter 转成 transport 的 Proxy 函数：每次请求实时解析当前值。
// 优先级：手动配置 > Windows 系统代理（含例外地址直连）> 环境变量；
// 非空时经该 HTTP 代理出网（国内直连 GitHub 等站点会被阻断），地址非法时告警并本次直连。
func ProxyResolver(proxyFn func() string) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		// proxyFn 允许为 nil（如 local embedding 走 127.0.0.1 无需手动代理），
		// 视为未配置，走系统代理回退链路。
		p := ""
		if proxyFn != nil {
			p = strings.TrimSpace(proxyFn())
		}
		if p == "" {
			if u, decided := systemProxyLookup(req.URL); decided {
				return u, nil
			}
			return http.ProxyFromEnvironment(req)
		}
		u, err := url.Parse(p)
		if err != nil {
			log.Warnf("[Absorb] netproxy invalid proxy address (%s), connecting directly: %v", p, err)
			return nil, nil
		}
		return u, nil
	}
}
