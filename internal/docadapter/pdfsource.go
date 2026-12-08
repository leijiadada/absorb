// pdfsource.go 主路获取端口适配：把宿主 fetch_page 抓取链适配成 document
// 库 extract 包的 PrimaryFetch 接缝。fetch_page 的错误分类（产品状态映射）
// 与原始字节下载是宿主抓取语义，随适配器留在宿主侧，库不感知抓取实现。
package docadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"absorb-agent/internal/netproxy"
	"absorb-agent/pkg/document/extract"
	"absorb-agent/pkg/document/fetchhttp"
	fetch_page "absorb-agent/tool/fetch_page"
)

// pdfFetch PrimaryFetch 实现：主路文本取自 FetchPageService（文本层提取与
// 主内容聚焦），错误经 classify 映射为 extract.Error 产品状态；FetchBytes
// 下载原始字节（poppler 双跑/结构叠加），与主路共用代理解析链与内容上限。
type pdfFetch struct {
	svc        *fetch_page.FetchPageService
	proxyFn    func() string
	maxBytesFn func() int64
}

// NewPDFFetch 构建主路获取端口。svc 为 nil 时 Fetch 返回网络错误（同旧
// extract.PDFExtractor.Fetch==nil 语义）；proxyFn/maxBytesFn 为字节下载
// 参数，可为 nil（走系统代理解析链与默认上限）。
func NewPDFFetch(svc *fetch_page.FetchPageService, proxyFn func() string, maxBytesFn func() int64) extract.PrimaryFetch {
	return pdfFetch{svc: svc, proxyFn: proxyFn, maxBytesFn: maxBytesFn}
}

func (f pdfFetch) Fetch(ctx context.Context, u string) (*extract.PrimaryDoc, error) {
	if f.svc == nil {
		return nil, &extract.Error{Status: extract.StatusNetworkError, Message: "获取服务未初始化"}
	}
	doc, err := f.svc.Fetch(ctx, u)
	if err != nil {
		return nil, classify(err)
	}
	return &extract.PrimaryDoc{
		Content:     doc.Content,
		ContentType: doc.ContentType,
		FinalURL:    doc.FinalURL,
		Truncated:   doc.Truncated,
	}, nil
}

// FetchBytes 下载原始 PDF 字节：与主路共用代理解析链与内容上限（超限按
// 失败处理保持主路结果，与 httpfetch 的 PDF 超限报错语义对齐）。
func (f pdfFetch) FetchBytes(ctx context.Context, u string) ([]byte, error) {
	maxBytes := int64(0)
	if f.maxBytesFn != nil {
		maxBytes = f.maxBytesFn()
	}
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	// 字节下载路与主路（svc.Fetch）同防线：入口公网校验 + 重定向逐跳复审
	if err := fetchhttp.ValidatePublicURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	client := netproxy.NewOutboundClient(120*time.Second,
		netproxy.WithProxy(f.proxyFn),
		netproxy.WithURLGuard(fetchhttp.ValidatePublicURL))
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("poppler: 下载失败 status=%d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("poppler: 原始字节超内容上限")
	}
	return data, nil
}

// classify 把 FetchError 映射为产品状态（httpfetch 错误语义，见其 fetch.go：
// PDF 超限 "pdf response body exceeds per-url content limit"；加密走
// "read pdf: ..." 解析错误；扫描件提取出空文本）。
func classify(err error) error {
	var fe *fetch_page.FetchError
	if !errors.As(err, &fe) {
		return &extract.Error{Status: extract.StatusNetworkError, Message: err.Error()}
	}
	msg := fe.Message
	lower := strings.ToLower(msg)
	switch {
	case fe.StatusCode == 401 || fe.StatusCode == 403:
		return &extract.Error{Status: extract.StatusNeedsAuth, Message: "文档需要登录或访问权限（桌面端不会继承浏览器 Cookie）: " + msg}
	case strings.Contains(lower, "exceeds per-url content limit"):
		return &extract.Error{Status: extract.StatusTooLarge, Message: "文档超过当前内容大小上限，可在设置中调大 fetch 内容上限后重试"}
	case strings.Contains(lower, "encrypt") || strings.Contains(lower, "password"):
		return &extract.Error{Status: extract.StatusEncrypted, Message: "文档受密码保护或已加密，暂不支持提取"}
	case strings.Contains(msg, "未包含可读文本"):
		return &extract.Error{Status: extract.StatusNoText, Message: "未提取到文本内容（可能是扫描件或图片型 PDF）"}
	default:
		return &extract.Error{Status: extract.StatusNetworkError, Message: msg}
	}
}
