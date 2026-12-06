package fetch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"trpc.group/trpc-go/trpc-agent-go/tool"
	"trpc.group/trpc-go/trpc-agent-go/tool/webfetch/httpfetch"

	"absorb-agent/internal/netproxy"
	"absorb-agent/pkg/document/fetchhttp"
)

// defaultMaxContentBytes 单 URL 内容上限默认值（10MB）。
// maxBytesFn 返回 ≤0 时兜底使用；生产配置见 internal/conf FetchConfig.MaxContentMB。
const defaultMaxContentBytes = 10 << 20

// FetchedDocument 公共获取服务的返回：完整正文（无模型侧截断）。
// 供 Agent fetch_page 工具与扩展端文档准备（/api/page/prepare）共用，
// Content 之外的元信息（重定向后地址、状态码）供调用方做登录页误判、
// 错误分类等产品语义判断。
type FetchedDocument struct {
	URL         string // 请求的原始 URL
	FinalURL    string // 重定向后最终地址（httpfetch retrieved_url）
	ContentType string
	StatusCode  int
	ByteSize    int64 // 提取后正文的 UTF-8 字节数
	Content     string
	Truncated   bool // 正文达到内容上限被 httpfetch 截断（PDF 超限直接报错，不走此标记）
}

// FetchError 获取层可分类错误：StatusCode>0 表示服务端非 2xx（401/403 可映射
// "需要登录"等产品状态）；StatusCode=0 表示网络失败、解析失败、内容为空等。
type FetchError struct {
	StatusCode int
	Message    string
}

func (e *FetchError) Error() string { return e.Message }

// FetchPageService 公共 HTTP 获取服务：复用 httpfetch 的正文提取（HTML 主内容
// 聚焦、PDF 文本层解析）与代理解析能力，不做面向模型的截断/语义包装。
// 并发安全；内容上限经 maxBytesFn 每次请求动态读取，变更后下次请求生效
// （与代理地址、超时的热生效约定一致）。
type FetchPageService struct {
	proxyFn    func() string
	maxBytesFn func() int64
	validate   func(string) error // URL 安全校验器（默认公网校验，测试可注入放行）

	mu       sync.Mutex
	inner    tool.CallableTool // httpfetch 底层工具（内容上限变更时重建）
	innerMax int64
}

// FetchOption 构造可选参数。
type FetchOption func(*FetchPageService)

// WithURLValidator 覆盖 URL 安全校验器：默认 fetchhttp.ValidatePublicURL
// （仅公网 http/https）。测试注入放行函数以使用 httptest 的 127.0.0.1 夹具。
func WithURLValidator(fn func(string) error) FetchOption {
	return func(s *FetchPageService) { s.validate = fn }
}

// NewFetchPageService 构建公共获取服务。maxBytesFn 为 nil 时使用默认 10MB 上限。
func NewFetchPageService(proxyFn func() string, maxBytesFn func() int64, opts ...FetchOption) *FetchPageService {
	if maxBytesFn == nil {
		maxBytesFn = func() int64 { return defaultMaxContentBytes }
	}
	s := &FetchPageService{proxyFn: proxyFn, maxBytesFn: maxBytesFn, validate: fetchhttp.ValidatePublicURL}
	for _, o := range opts {
		o(s)
	}
	return s
}

// httpTool 返回底层 httpfetch 工具及其生效的内容上限；上限变化时按新值重建
// （构造期选项，无法原地更新）。代理地址经 ProxyResolver 每次请求动态解析，
// 重建只为上限生效。
func (s *FetchPageService) httpTool() (inner tool.CallableTool, maxBytes int64, err error) {
	maxBytes = s.maxBytesFn()
	if maxBytes <= 0 {
		maxBytes = defaultMaxContentBytes
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inner == nil || s.innerMax != maxBytes {
		inner := httpfetch.NewTool(
			httpfetch.WithMainContentExtraction(true),
			httpfetch.WithMaxContentLength(int(maxBytes)),
			// Timeout=0：超时由工具层 per-request context 控制；重定向逐跳复用
			// 同一校验器，公网页面 302 跳内网/环回直接拒绝。
			httpfetch.WithHTTPClient(netproxy.NewOutboundClient(0,
				netproxy.WithProxy(s.proxyFn),
				netproxy.WithURLGuard(s.validate))),
		)
		s.inner, s.innerMax = inner, maxBytes
	}
	return s.inner, maxBytes, nil
}

// Fetch 获取指定 URL 并返回提取后的完整正文。
// 错误统一为 *FetchError，调用方按 StatusCode 分类处理（提示词降级 / 产品状态映射）。
func (s *FetchPageService) Fetch(ctx context.Context, url string) (*FetchedDocument, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return nil, &FetchError{Message: "URL 不能为空"}
	}
	// SSRF 防线（P1-02）：fetch_page 是对模型开放的工具入口，阅读不可信网页时
	// 页面可诱导模型抓取本机桥/内网/云元数据。入口拒绝非公网目标，重定向经
	// CheckRedirect 逐跳复审；DNS rebinding TOCTOU 与 fetchhttp 策略同口径暂不处理。
	if err := s.validate(url); err != nil {
		return nil, &FetchError{Message: "拒绝访问该地址: " + err.Error()}
	}

	inner, maxBytes, err := s.httpTool()
	if err != nil {
		return nil, &FetchError{Message: "构建获取客户端失败: " + err.Error()}
	}

	args, err := json.Marshal(map[string][]string{"urls": {url}})
	if err != nil {
		return nil, &FetchError{Message: "构造请求失败: " + err.Error()}
	}

	raw, err := inner.Call(ctx, args)
	if err != nil {
		return nil, &FetchError{Message: "请求失败: " + err.Error()}
	}

	// httpfetch 返回类型化结构体，序列化后解析通用结构
	bts, err := json.Marshal(raw)
	if err != nil {
		return nil, &FetchError{Message: "解析返回结果失败: " + err.Error()}
	}
	var data struct {
		Results []struct {
			RetrievedURL string `json:"retrieved_url"`
			StatusCode   int    `json:"status_code"`
			ContentType  string `json:"content_type"`
			Content      string `json:"content"`
			Error        string `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(bts, &data); err != nil {
		return nil, &FetchError{Message: "解析返回结果失败: " + err.Error()}
	}
	if len(data.Results) == 0 {
		return nil, &FetchError{Message: "无返回结果"}
	}
	first := data.Results[0]

	if first.StatusCode != 0 && first.StatusCode != 200 {
		msg := first.Error
		if msg == "" {
			msg = fmt.Sprintf("服务端返回状态码: %d", first.StatusCode)
		}
		return nil, &FetchError{StatusCode: first.StatusCode, Message: msg}
	}
	if first.Error != "" {
		return nil, &FetchError{StatusCode: first.StatusCode, Message: first.Error}
	}
	if strings.TrimSpace(first.Content) == "" {
		return nil, &FetchError{Message: "页面未包含可读文本内容"}
	}

	return &FetchedDocument{
		URL:         url,
		FinalURL:    first.RetrievedURL,
		ContentType: first.ContentType,
		StatusCode:  first.StatusCode,
		ByteSize:    int64(len(first.Content)),
		Content:     first.Content,
		Truncated:   maxBytes > 0 && int64(len(first.Content)) >= maxBytes,
	}, nil
}
