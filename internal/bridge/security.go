package bridge

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const (
	// HeaderToken 浏览器 / WPS / 扩展共用的桥鉴权头（亦可 Authorization: Bearer）。
	HeaderToken = "X-Absorb-Bridge-Token"
	// MaxBodyBytes 普通写请求 JSON 上限（4MiB），防本机滥用撑爆内存。
	MaxBodyBytes int64 = 4 << 20
	// MaxAskBodyBytes POST /api/ask 请求体上限（48MiB）：覆盖多模态 32MiB 解码图预算
	// 经 base64 编码后的 ~43MiB 体积与页面文本字段。
	MaxAskBodyBytes int64 = 48 << 20
	// TokenFileName 与 bridge.port / cli.port 同目录旁路文件。
	TokenFileName = "bridge.token"
)

// GenerateToken 生成 32 字节随机 token（hex）。
func GenerateToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// TokenPath 数据根下的 bridge.token 路径。
func TokenPath(dir string) string {
	return filepath.Join(dir, TokenFileName)
}

// WriteTokenFile 写入 token（0600）；失败返回 error。
func WriteTokenFile(dir, token string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(TokenPath(dir), []byte(token), 0o600)
}

// RemoveTokenFile 删除 token 文件（退出清理；不存在忽略）。
func RemoveTokenFile(dir string) {
	_ = os.Remove(TokenPath(dir))
}

// ReadTokenFile 读取并 trim；缺失或空返回 ""。
func ReadTokenFile(dir string) string {
	b, err := os.ReadFile(TokenPath(dir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// OriginAllowed 允许扩展 chrome-extension://，以及严格匹配本机 loopback 的 http(s)。
// 使用 url.Parse 精确校验 Hostname，拒绝 https://localhost.evil.com、
// http://127.0.0.1.attacker.com、http://localhost@evil.com 等前缀绕过。
func OriginAllowed(origin string) bool {
	o := strings.TrimSpace(origin)
	if o == "" {
		return true // 非浏览器 / 同源工具（curl、nativehost）
	}
	u, err := url.Parse(o)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "chrome-extension":
		return u.Hostname() != ""
	case "http", "https":
		h := strings.ToLower(u.Hostname())
		return h == "127.0.0.1" || h == "localhost" || h == "::1"
	default:
		return false
	}
}

func pathNeedsAuth(path string) bool {
	if path == "/health" || strings.HasPrefix(path, "/health/") {
		return false
	}
	if strings.HasPrefix(path, "/ext/") {
		return false
	}
	return true
}

func extractToken(r *http.Request) string {
	if t := strings.TrimSpace(r.Header.Get(HeaderToken)); t != "" {
		return t
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func tokenOK(expected, got string) bool {
	if expected == "" {
		return true // 未启用鉴权（测试）
	}
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(got)) == 1
}

// applyCORS 写入允许的 Origin 反射头；拒绝时不写 ACAO（浏览器拦截读响应）。
func applyCORS(w http.ResponseWriter, origin string) bool {
	if origin == "" {
		return true
	}
	if !OriginAllowed(origin) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, "+HeaderToken)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	return true
}

// Protect 包装整棵 mux：CORS 白名单 +（可选）token 鉴权 + POST body 上限。
// token 为空时跳过鉴权（单测）；生产必须传入 GenerateToken 结果。
func Protect(next http.Handler, token string, maxBody int64) http.Handler {
	if maxBody <= 0 {
		maxBody = MaxBodyBytes
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		corsOK := applyCORS(w, origin)

		if r.Method == http.MethodOptions {
			if !corsOK {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if origin != "" && !corsOK {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}

		if pathNeedsAuth(r.URL.Path) && !tokenOK(token, extractToken(r)) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) {
			limit := maxBody
			// /api/ask 承载多模态图片 base64，在默认 4MiB 档位下放宽至 MaxAskBodyBytes
			if r.Method == http.MethodPost && r.URL.Path == "/api/ask" && maxBody == MaxBodyBytes {
				limit = MaxAskBodyBytes
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// CorsPreflight 保留给未走 Protect 的 OPTIONS 注册点；行为与白名单一致。
func CorsPreflight(w http.ResponseWriter, req *http.Request) {
	origin := req.Header.Get("Origin")
	if !applyCORS(w, origin) && origin != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
