// Package document 提供文档准备服务：校验、提取、状态分类与正文落库。
package document

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	neturl "net/url"
	"os"
	"strings"
	"time"

	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store/storage"
	pkgdoc "absorb-agent/pkg/document"
	"absorb-agent/pkg/document/extract"
	"absorb-agent/pkg/document/fetchhttp"
)

// Store 文档准备与索引管线所需的最小存储契约（仅文档/索引/向量 9 个方法）。
type Store interface {
	UpsertDocument(ctx context.Context, app, user, url, title string) (*storage.Document, error)
	SaveDocumentContent(ctx context.Context, app, user string, dc *storage.DocumentContent) error
	ReplaceDocumentIndex(ctx context.Context, app, user, documentID string, chunks []*storage.DocumentChunk, state *storage.DocumentIndexState) error
	LoadDocumentIndexState(ctx context.Context, app, user, documentID string) (*storage.DocumentIndexState, error)
	LoadDocumentChunks(ctx context.Context, app, user, documentID string) ([]*storage.DocumentChunk, error)
	LoadDocumentSections(ctx context.Context, app, user, documentID string) ([]string, error)
	UpdateSectionPaths(ctx context.Context, app, user, documentID string, paths map[string]string) error
	UpdateDocumentVectorState(ctx context.Context, app, user, documentID string, vs storage.DocumentVectorState) error
	ReplaceDocumentVectors(ctx context.Context, app, user, documentID, model string, vectors []*storage.ChunkVectorRow) error
}

// Service 文档准备服务，负责校验、提取编排、状态分类、落库与索引构建。
type Service struct {
	app, user    string
	st           Store
	extractor    extract.Extractor
	embedder     retrieval.Embedder                                       // nil 时仅构建词法索引
	pipe         *pkgdoc.Pipeline                                         // 摄入管线（提取编排 + 公网策略终审）
	ocrInstalled func() bool                                              // 可选：检测本地 OCR 组件是否已安装（供 no_text 返回引导元信息）
	fetchBytes   func(ctx context.Context, rawURL string) ([]byte, error) // 可选：远程扫描件 no_text 时探测页数与缓存指纹
	probeInfo    func(ctx context.Context, pdfPath string) (extract.PDFInfo, error)
}

// NewService 构建文档准备服务。extractor 为 PDF 提取器（未来格式经同一接缝注入）。
func NewService(st Store, ex extract.Extractor, app, user string) *Service {
	var fetchBytes func(ctx context.Context, rawURL string) ([]byte, error)
	if pex, ok := ex.(*extract.PDFExtractor); ok && pex != nil && pex.Fetch != nil {
		fetchBytes = pex.Fetch.FetchBytes
	}
	return &Service{
		app: app, user: user, st: st, extractor: ex,
		pipe: pkgdoc.New(
			pkgdoc.WithExtractor(ex),
			pkgdoc.WithFetchPolicy(fetchhttp.DefaultFetchPolicy()),
		),
		fetchBytes: fetchBytes,
		probeInfo:  extract.ProbePDFInfoFile,
	}
}

// WithOCRInstalledFunc 注入 OCR 组件安装状态探测函数（用于 no_text 响应附带引导元信息）。
func (s *Service) WithOCRInstalledFunc(fn func() bool) *Service {
	s.ocrInstalled = fn
	return s
}

// WithFetchBytesFunc 注入远程 PDF 字节下载函数（供远程扫描件 no_text 探测页数与缓存指纹）。
func (s *Service) WithFetchBytesFunc(fn func(ctx context.Context, rawURL string) ([]byte, error)) *Service {
	s.fetchBytes = fn
	return s
}

// extractionVersion 提取器版本号，升级提取逻辑后递增，用于标识正文提取产物版本。
const extractionVersion = 10

// PrepareResult 准备结果：状态与元信息。不含正文——正文只落库，扩展端仅持
// documentId 与状态，避免大文本经扩展消息对象/chrome.storage 往返。
type PrepareResult struct {
	DocumentID  string `json:"documentId"`
	URL         string `json:"url"`
	FinalURL    string `json:"finalUrl,omitempty"`
	Title       string `json:"title,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Status      string `json:"status"`
	CharCount   int    `json:"charCount"`
	ByteSize    int64  `json:"byteSize"`
	Truncated   bool   `json:"truncated"`
	Message     string `json:"message,omitempty"`
	// Suggestions 基于文档章节结构生成的建议提问，仅 ready/partial 且有足够素材时返回。
	Suggestions []string `json:"suggestions,omitempty"`
	// 扫描件与按页 OCR 元信息（普通文字文档缺省不输出）。
	TotalPages      int    `json:"totalPages,omitempty"`
	RecognizedPages string `json:"recognizedPages,omitempty"`
	OCRInstalled    *bool  `json:"ocrInstalled,omitempty"`
	OCRUsed         bool   `json:"ocrUsed,omitempty"`
}

// Prepare 准备文档并在 ready/partial 时完整落库与建索引；失败状态不落库。
// 返回的 DocumentID 为 documents.id UUID。
func (s *Service) Prepare(ctx context.Context, rawURL, title string) (*PrepareResult, error) {
	url := strings.TrimSpace(rawURL)
	title = strings.TrimSpace(title)
	start := time.Now()
	base := PrepareResult{DocumentID: url, URL: url, Title: title}

	if url == "" {
		base.Status, base.Message = extract.StatusInvalidURL, "URL 不能为空"
		return &base, nil
	}
	// file:// 本地文档分流：本地文件不走公网 SSRF 校验（validateFileURL 是
	// 另一类信任边界，见 localfile.go），提取走 poppler 单引擎（ExtractLocal）。
	// 注意 ssrf.go 的 Host=="" 拒绝先于 scheme 判断，分流必须在 ValidatePublicURL
	// 之前。
	if u, perr := neturl.Parse(url); perr == nil && u.Scheme == "file" {
		return s.prepareLocalFile(ctx, url, title, start, base)
	}
	// 远程路径经库管线：策略终审 → Extractor 融合提取 → 切块 → Bundle。
	// 失败以错误返回，按分类映射产品状态（失败状态不落库）。
	bundle, err := s.pipe.Process(ctx, pkgdoc.Input{URL: url, Title: title})
	if err != nil {
		var ee *extract.Error
		if errors.As(err, &ee) {
			base.Status, base.Message = ee.Status, ee.Message
		} else {
			base.Status, base.Message = extract.StatusNetworkError, err.Error()
		}
		slog.Warn("[Absorb] document prepare failed",
			"url", url, "status", base.Status, "dur", time.Since(start).Round(time.Millisecond), "msg", base.Message)
		if base.Status == extract.StatusNoText {
			s.attachScanMeta(ctx, url, &base)
		}
		return &base, nil
	}
	d := bundle.Doc
	return s.persist(ctx, bundle.Text, d.MIME, d.FinalURL, d.Truncated,
		bundle.Marks, bundle.Diagnostics, url, title, start, base)
}

// localExtractor 本地文件提取接缝：extract.Extractor 的可选扩展能力，仅
// PDFExtractor 实现（ExtractLocal）。其他格式提取器接入时本地语义自行跟进。
type localExtractor interface {
	ExtractLocal(ctx context.Context, rawURL string) (*extract.Result, error)
}

// prepareLocalFile 本地文档准备：validateFileURL → ExtractLocal → 与远程
// 路径同一落库段（persist）。失败形态与远程一致——校验/提取失败返回带状态
// 的结果不落库，扩展端渲染文案并可重试。
func (s *Service) prepareLocalFile(ctx context.Context, url, title string, start time.Time, base PrepareResult) (*PrepareResult, error) {
	if err := validateFileURL(url); err != nil {
		base.Status, base.Message = extract.StatusInvalidURL, err.Error()
		slog.Warn("[Absorb] local document rejected",
			"url", url, "status", base.Status, "dur", time.Since(start).Round(time.Millisecond), "msg", base.Message)
		return &base, nil
	}
	lex, ok := s.extractor.(localExtractor)
	if !ok {
		base.Status, base.Message = extract.StatusInvalidURL, "当前提取器不支持本地文件"
		return &base, nil
	}
	res, err := lex.ExtractLocal(ctx, url)
	if err != nil {
		var ee *extract.Error
		if errors.As(err, &ee) {
			base.Status, base.Message = ee.Status, ee.Message
		} else {
			base.Status, base.Message = extract.StatusNetworkError, err.Error()
		}
		slog.Warn("[Absorb] local document prepare failed",
			"url", url, "status", base.Status, "dur", time.Since(start).Round(time.Millisecond), "msg", base.Message)
		if base.Status == extract.StatusNoText {
			s.attachScanMeta(ctx, url, &base)
		}
		return &base, nil
	}
	return s.persist(ctx, res.Content, res.ContentType, res.FinalURL, res.Truncated,
		res.Marks, res.Diagnostics, url, title, start, base)
}

// attachScanMeta 在 PDF 命中 no_text 时补充总页数、OCR 组件状态与已有缓存页范围，
// 便于扩展端直接渲染扫描件选页引导卡片（同时覆盖本地 file:// 与远程 http(s)://）。
func (s *Service) attachScanMeta(ctx context.Context, rawURL string, res *PrepareResult) {
	fileHash := ""
	probe := s.probeInfo
	if probe == nil {
		probe = extract.ProbePDFInfoFile
	}
	if u, perr := neturl.Parse(rawURL); perr == nil && u.Scheme == "file" {
		if path, err := extract.LocalFilePath(rawURL); err == nil {
			if fi, err := os.Stat(path); err == nil {
				fileHash = fmt.Sprintf("local:%d:%d", fi.Size(), fi.ModTime().UnixNano())
			}
			if info, ierr := probe(ctx, path); ierr == nil && info.Pages > 0 {
				res.TotalPages = info.Pages
			}
		}
	} else if perr == nil && (u.Scheme == "http" || u.Scheme == "https") && s.fetchBytes != nil {
		if data, derr := s.fetchBytes(ctx, rawURL); derr == nil && len(data) > 0 {
			sum := sha256.Sum256(data)
			fileHash = "sha256:" + hex.EncodeToString(sum[:])
			if tmpDir, terr := os.MkdirTemp("", "absorb-scan-meta-*"); terr == nil {
				defer os.RemoveAll(tmpDir)
				tmpPath := tmpDir + string(os.PathSeparator) + "source.pdf"
				if werr := os.WriteFile(tmpPath, data, 0o600); werr == nil {
					if info, ierr := probe(ctx, tmpPath); ierr == nil && info.Pages > 0 {
						res.TotalPages = info.Pages
					}
				}
			}
		}
	}
	if s.ocrInstalled != nil {
		installed := s.ocrInstalled()
		res.OCRInstalled = &installed
	}
	if ps, ok := s.st.(OCRPageStore); ok {
		if cached, err := ps.LoadDocumentOCRPages(ctx, s.app, s.user, rawURL); err == nil && len(cached) > 0 {
			pages := make([]int, 0, len(cached))
			for _, p := range cached {
				if fileHash != "" && p.FileHash == fileHash && p.OCRVersion == currentOCRVersion {
					pages = append(pages, p.PageNo)
				}
			}
			res.RecognizedPages = extract.FormatPageRanges(pages)
		}
	}
}

// persist 提取产物落库段（远程 Bundle 与本地 ExtractLocal 两路共用）：空文本
// 守卫 → 正文库 + documents 锚点 + 索引 → 组装 ready 结果（含动态建议提问）。
func (s *Service) persist(ctx context.Context, content, contentType, finalURL string, truncated bool,
	marks []extract.HeadingMark, diagnostics string, url, title string, start time.Time, base PrepareResult) (*PrepareResult, error) {
	return s.persistWithOptions(ctx, content, contentType, finalURL, truncated, marks, diagnostics, url, title, start, base, false)
}

// persistWithOptions 同 persist，支持 skipEmbed=true 仅刷正文与 FTS5 词法索引
// （供后台 OCR 增量检查点使用，避免频繁全量重算云端向量）。
func (s *Service) persistWithOptions(ctx context.Context, content, contentType, finalURL string, truncated bool,
	marks []extract.HeadingMark, diagnostics string, url, title string, start time.Time, base PrepareResult, skipEmbed bool) (*PrepareResult, error) {
	text := content
	if strings.TrimSpace(text) == "" {
		base.Status, base.Message = extract.StatusNoText, "未提取到文本内容（可能是扫描件或图片型 PDF）"
		slog.Warn("[Absorb] document prepare empty text",
			"url", url, "dur", time.Since(start).Round(time.Millisecond))
		s.attachScanMeta(ctx, url, &base)
		return &base, nil
	}

	charCount := len([]rune(text))
	// partial 仅表示获取侧发生截断，与上下文注入长度限制无关。
	status := extract.StatusReady
	if truncated {
		status = extract.StatusPartial
	}
	sum := sha256.Sum256([]byte(text))
	dc := &storage.DocumentContent{
		URL:               url,
		ContentText:       text,
		CharCount:         charCount,
		ContentType:       contentType,
		ByteSize:          int64(len(text)),
		ContentHash:       hex.EncodeToString(sum[:]),
		ExtractionStatus:  status,
		ExtractionVersion: extractionVersion,
		Truncated:         truncated,
		HeadingMarks:      encodeHeadingMarks(marks),
		FetchedAt:         time.Now(),
	}
	// 落库 documents 锚点与正文内容，DocumentID 使用锚点 UUID。
	doc, err := s.st.UpsertDocument(ctx, s.app, s.user, url, title)
	if err != nil {
		return nil, fmt.Errorf("保存文档锚点失败: %w", err)
	}
	base.DocumentID = doc.ID
	if err := s.st.SaveDocumentContent(ctx, s.app, s.user, dc); err != nil {
		return nil, fmt.Errorf("保存文档正文失败: %w", err)
	}
	// 构建检索索引（派生数据，失败仅标记 failed，不影响本次准备结果）。
	if skipEmbed {
		s.BuildLexicalIndex(ctx, base.DocumentID, dc)
	} else {
		s.BuildIndex(ctx, base.DocumentID, dc)
	}
	slog.Info("[Absorb] document prepared",
		"url", url, "status", status, "type", contentType, "chars", charCount,
		"bytes", dc.ByteSize, "dur", time.Since(start).Round(time.Millisecond), "extractor", diagnostics)

	base.FinalURL = finalURL
	base.ContentType = contentType
	base.Status = status
	base.CharCount = charCount
	base.ByteSize = dc.ByteSize
	base.Truncated = truncated
	// 基于已入库的章节结构生成动态建议提问。
	base.Suggestions = buildSuggestions(ctx, s.app, s.user, base.DocumentID, dc, s.st.LoadDocumentSections)
	return &base, nil
}

// encodeHeadingMarks 将 heading_marks 序列化为 JSON；空切片或序列化失败返回空串。
func encodeHeadingMarks(marks []extract.HeadingMark) string {
	if len(marks) == 0 {
		return ""
	}
	b, err := json.Marshal(marks)
	if err != nil {
		slog.Warn("[Absorb] heading_marks encode failed, ignored", "err", err)
		return ""
	}
	return string(b)
}
