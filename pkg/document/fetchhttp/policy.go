package fetchhttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	pkgdoc "absorb-agent/pkg/document"
)

// SSRF 校验：/api/page/prepare 运行在本机桌面环境，URL 经浏览器扩展转发
// （源头是任意网页可诱导的输入）。必须拒绝环回/内网/链路本地/云元数据目标，
// 防止本地服务被网页当作 SSRF 跳板访问 localhost 服务或 169.254.169.254。
//
// 已知限制（如实声明）：FetchPageService 底层 httpfetch 自持 HTTP 客户端并
// 跟随重定向，无法注入每一跳的校验；本层校验入口 URL（含 DNS 解析结果的全部
// IP）。重定向跳向内网的防护依赖目标站点可信，后续如需严格闭环可改为自持
// 客户端逐跳校验后再交给提取器。

// lookupIP 域名解析接缝（测试注入替身；生产即 net.LookupIP）。
var lookupIP = net.LookupIP

// ValidatePublicURL 校验 URL 仅指向公网 http/https 资源：
//   - 仅接受 http/https（拒绝 file/ftp/data 等）；
//   - 主机名黑名单：localhost（含子域）、.local、.internal；
//   - IP 字面量与 DNS 解析结果逐 IP 判定：拒绝环回/私网/链路本地/组播/未指定
//     （覆盖 127.0.0.1、10/8、172.16/12、192.168/16、169.254/16 含云元数据地址）。
//
// DNS rebinding TOCTOU（校验后 httpfetch 重新解析到内网 IP）暂不处理，同上属
// 逐跳校验的后续增强范围。
func ValidatePublicURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("URL 格式无效")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("仅支持 http/https 链接（当前 %s:）", u.Scheme)
	}
	host := u.Hostname() // 去端口；IPv6 去方括号
	if host == "" {
		return errors.New("URL 缺少主机名")
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
		return fmt.Errorf("拒绝访问本机/内网地址: %s", host)
	}
	// IP 字面量直接判定（不依赖解析）；域名解析后逐 IP 判定
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return fmt.Errorf("拒绝访问非公网地址: %s", host)
		}
		return nil
	}
	ips, err := lookupIP(host)
	if err != nil {
		return fmt.Errorf("域名解析失败: %w", err)
	}
	for _, ip := range ips {
		// 域名经系统 DNS 解析出 198.18.0.0/15 通常是本机 TUN 代理（Clash/Mihomo/sing-box）
		// 分配的 Fake-IP；环回/私网/云元数据等高危地址仍严格拒绝，且直接填 IP 字面量不放行。
		if !isPublicIP(ip) && !isTunnelFakeIP(ip) {
			return fmt.Errorf("拒绝访问非公网地址: %s → %s", host, ip)
		}
	}
	return nil
}

// tunnelFakeIPCIDR 桌面 TUN 代理 Fake-IP 常用网段（RFC 2544 benchmarking，Clash/Mihomo/sing-box 默认池）。
var tunnelFakeIPCIDR = func() *net.IPNet {
	_, n, err := net.ParseCIDR("198.18.0.0/15")
	if err != nil {
		panic(err)
	}
	return n
}()

func isTunnelFakeIP(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return tunnelFakeIPCIDR.Contains(ip)
}

// extraNonPublicCIDRs 标准库 IsPrivate/IsLoopback 未覆盖的保留网段（CGNAT、当前网络、文档、基准、保留/广播等）。
var extraNonPublicCIDRs = func() []*net.IPNet {
	raws := []string{
		"0.0.0.0/8",       // RFC 1122 "this network"
		"100.64.0.0/10",   // RFC 6598 CGNAT / Tailscale
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // reserved / broadcast
		"100::/64",        // IPv6 discard-only
		"2001:db8::/32",   // IPv6 documentation
	}
	out := make([]*net.IPNet, 0, len(raws))
	for _, s := range raws {
		_, n, err := net.ParseCIDR(s)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// isPublicIP 判定是否公网 IP（环回/私网/链路本地/组播/未指定及保留网段均视为非公网）。
func isPublicIP(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, cidr := range extraNonPublicCIDRs {
		if cidr.Contains(ip) {
			return false
		}
	}
	return true
}

// ssrfPolicy FetchPolicy 默认实现：ValidatePublicURL 的端口适配。
// ctx 暂不参与校验——DNS 解析为同步调用；逐跳校验增强时再透传。
type ssrfPolicy struct{}

func (ssrfPolicy) Check(_ context.Context, rawURL string) error {
	return ValidatePublicURL(rawURL)
}

// DefaultFetchPolicy 返回默认抓取安全策略（宿主可整体替换后自行终审）。
func DefaultFetchPolicy() pkgdoc.FetchPolicy { return ssrfPolicy{} }
