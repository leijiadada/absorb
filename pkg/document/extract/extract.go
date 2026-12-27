// Package extract 提供文档正文提取、PDF 文本择优、章节结构元数据与目录剥离能力。
package extract

import (
	"context"
	"fmt"
	"os"
	"strings"

	"log/slog"
)

// 产品状态枚举（prepare 链路对外语义，document_contents.extraction_status 同值域）。
// 失败状态不落库，由扩展端渲染对应文案并决定重试。
const (
	StatusReady        = "ready"         // 完整提取（全文已落库；注入是否截断属上下文交付，不影响本状态）
	StatusPartial      = "partial"       // 获取侧静默截断（提取不完整）；注入长度限制属上下文交付，不改变本状态
	StatusTooLarge     = "too_large"     // 文件超内容大小上限
	StatusNeedsAuth    = "needs_auth"    // 401/403：需要登录或访问权限
	StatusNoText       = "no_text"       // 无可提取文本（扫描件/图片型 PDF）
	StatusEncrypted    = "encrypted"     // 加密/密码保护
	StatusInvalidURL   = "invalid_url"   // URL 非法或指向内网（SSRF 拦截）
	StatusNetworkError = "network_error" // 网络/服务端/解析失败
)

// Injectable 状态是否可注入问答上下文（只有拿到了正文的两种状态）。
func Injectable(status string) bool {
	return status == StatusReady || status == StatusPartial
}

// Error 提取层可分类错误：Status 为 Status* 产品状态，调用方按状态渲染文案。
type Error struct {
	Status  string
	Message string
	Err     error `json:"-"` // 原始错误链（策略拒绝/获取失败等），errors.Is/As 可穿透
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Unwrap() error { return e.Err }

// Result 提取产物：完整正文、获取元信息及可选的 PDF 章节标题元数据（Marks）。
type Result struct {
	Content     string
	ContentType string
	FinalURL    string        // 重定向后最终地址（登录页误判排查用）
	Truncated   bool          // 获取侧静默截断（HTML/text 达上限；PDF 超限直接报错不走此标记）
	Marks       []HeadingMark // 章节标题元数据（rune 偏移+层级+标题+面包屑链），见 structure.go
	Diagnostics string        // 提取决策摘要（择优切换/TOC 删除量/marks 数/引擎失败原因），供 prepare 日志打印
}

// PrimaryDoc 主路获取产物：宿主抓取链已完成文本层提取与主内容聚焦后的文档
// 形态。Content 为正文文本（PDF 文本层或 HTML 主内容），其余为获取元信息。
type PrimaryDoc struct {
	Content     string
	ContentType string
	FinalURL    string // 重定向后最终地址
	Truncated   bool   // 获取侧静默截断
}

// PrimaryFetch 主路获取端口：宿主抓取链的接缝。Fetch 返回已分类错误（失败
// 直接给出 *Error 产品状态），FetchBytes 供 poppler 双跑与结构叠加下载原始
// 字节（与主路共用代理链与内容上限）。
type PrimaryFetch interface {
	Fetch(ctx context.Context, url string) (*PrimaryDoc, error)
	FetchBytes(ctx context.Context, url string) ([]byte, error)
}

// Extractor 文档正文提取器（格式接缝）：获取 URL 并提取完整正文。
// 失败返回 *Error（Status 已分类），供 Service 透传为产品状态。
type Extractor interface {
	Extract(ctx context.Context, url string) (*Result, error)
}

// PDFExtractor 基于 PrimaryFetch 端口的提取器：主路文本由宿主抓取链供给，
// 本层负责 PDF 加工（择优/结构叠加/目录剥离）与本地文件提取。
type PDFExtractor struct {
	Fetch PrimaryFetch
}

// NewPDFExtractor 构建提取器。fetch 为 nil 时 Extract 返回网络错误。
func NewPDFExtractor(fetch PrimaryFetch) *PDFExtractor {
	return &PDFExtractor{Fetch: fetch}
}

// Extract 获取并提取正文。PDF 内容类型并行尝试 pdftotext 择优，质量分显著更优时切换；
// pdftotext 不可用或失败时保持主路结果。
func (p *PDFExtractor) Extract(ctx context.Context, url string) (*Result, error) {
	if p.Fetch == nil {
		return nil, &Error{Status: StatusNetworkError, Message: "获取服务未初始化"}
	}
	doc, err := p.Fetch.Fetch(ctx, url)
	if err != nil {
		// 主路失败已由端口实现分类为产品状态（*Error），原样透传
		return nil, err
	}
	content := CollapsePDFSpacing(doc.Content)
	// 乱码守卫：字体缺 ToUnicode cmap 时提取出替换符，按 no_text 拒绝（交 poppler 兜底）。
	currentBad := garbledRatio(content) > 0.05

	best, data, switched := p.betterPopplerText(ctx, url, doc.ContentType, content, currentBad)
	if switched {
		content = best
		currentBad = false
	}
	if strings.Contains(strings.ToLower(doc.ContentType), "pdf") && sparseWatermarkText(content) {
		return nil, &Error{Status: StatusNoText, Message: "文字层仅含少量水印或下载地址，需要识别扫描页正文"}
	}
	return p.finishPDF(ctx, url, content, data, doc.ContentType, doc.FinalURL, doc.Truncated, currentBad, switched)
}

// maxLocalPDFBytes 本地读取上限：远程路径有流式与截断门控，本地 ReadFile
// 一次性进内存，必须自设闸门防超大文件撑爆内存（测试可临时改写）。
var maxLocalPDFBytes = int64(256) << 20

// ExtractLocal 本地文件提取（file:// URL，仅 .pdf，由 document 层前置校验）：
// 读盘 → poppler 提取 → 与远程路径同一加工管线。主路 httpfetch 引擎只吃远程
// URL（且入口被 SSRF 校验挡在 file:// 之外），本地分支为 poppler 单引擎。
// 大小上限在本函数自设（纵深防御：前置校验层不管体积）。
func (p *PDFExtractor) ExtractLocal(ctx context.Context, rawURL string) (*Result, error) {
	path, err := LocalFilePath(rawURL)
	if err != nil {
		return nil, &Error{Status: StatusInvalidURL, Message: err.Error()}
	}
	if fi, statErr := os.Stat(path); statErr == nil && fi.Size() > maxLocalPDFBytes {
		return nil, &Error{
			Status:  StatusTooLarge,
			Message: fmt.Sprintf("本地文件 %dMB 超过 %dMB 上限", fi.Size()>>20, maxLocalPDFBytes>>20),
		}
	}
	// 优先识别带打开密码的加密 PDF，避免走到提取空文本误报为扫描件（no_text）。
	if info, ierr := ProbePDFInfoFile(ctx, path); ierr == nil && info.Encrypted {
		return nil, &Error{Status: StatusEncrypted, Message: "文档受密码保护或已加密，暂不支持提取"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &Error{Status: StatusNetworkError, Message: localReadMessage(err)}
	}
	return p.ExtractBytes(ctx, rawURL, data)
}

// ExtractBytes 从原始字节提取 PDF 正文（本地文件路径与摄入 Bytes 主路径共用）：
// poppler 单引擎提取 → 乱码守卫 → 与远程路径同一加工管线。pdftotext 缺失时
// 按可修复错误返回明确引导文案。
func (p *PDFExtractor) ExtractBytes(ctx context.Context, url string, data []byte) (*Result, error) {
	bin := pdftotextBin()
	if bin == "" {
		return nil, &Error{Status: StatusNetworkError, Message: "本地 PDF 提取依赖 pdftotext（poppler），当前环境不可用。请安装 poppler 并加入 PATH，或用环境变量 ABSORB_PDFTOTEXT 指定 pdftotext 路径"}
	}
	content, err := PopplerText(ctx, bin, data)
	if err != nil || strings.TrimSpace(content) == "" {
		return nil, &Error{Status: StatusNoText, Message: "未提取到文本内容（可能是扫描件或图片型 PDF）"}
	}
	// 乱码守卫：字体缺 ToUnicode 映射时拒绝入库。
	if garbledRatio(content) > 0.05 {
		return nil, &Error{Status: StatusNoText, Message: "文本无法解码（PDF 字体缺少 Unicode 映射，可能是扫描件或特殊编码）"}
	}
	if sparseWatermarkText(content) {
		return nil, &Error{Status: StatusNoText, Message: "文字层仅含少量水印或下载地址，需要识别扫描页正文"}
	}
	return p.finishPDF(ctx, url, content, data, "application/pdf", url, false, false, true)
}

// localReadMessage 读盘失败映射：按错误类别给可操作文案，系统错误原文随附
// 供排查（os.ReadFile 在 Windows 上对独占锁定/ACL 拒绝都返回底层 syscall 错误）。
func localReadMessage(err error) string {
	switch {
	case os.IsNotExist(err):
		return "本地文件不存在或已移动（浏览器标签页可能已过期）: " + err.Error()
	case os.IsPermission(err):
		return "无读取权限（文件或目录受系统保护）: " + err.Error()
	default:
		return "本地文件读取失败: " + err.Error()
	}
}

// FinishOCRText 对 OCR 拼出的分页文本（\f 分隔）执行与普通 PDF 相同的后处理：
// 页眉/页脚过滤 → 可选书签结构叠加（pdfBytes 非 nil 且含原生书签时）→ 目录页剥离。
func FinishOCRText(ctx context.Context, url, content string, pdfBytes []byte, truncated bool) *Result {
	var furnitureLines int
	if strings.Contains(content, "\f") {
		content, furnitureLines = stripPDFFurniture(content)
	}
	var marks []HeadingMark
	marksHit := 0
	if len(pdfBytes) > 0 {
		var outlineHit int
		marks, outlineHit = HybridOutlinePaths(ctx, nil, pdfBytes, content)
		if outlineHit > 0 {
			marksHit = len(marks)
		}
	}
	var tocPages, tocLines int
	content, marks, tocPages, tocLines = stripTOCWithStats(content, marks)
	diagnostics := fmt.Sprintf("ocr=true marks=%d tocPages=%d tocLines=%d furniture=%d",
		marksHit, tocPages, tocLines, furnitureLines)
	return &Result{
		Content:     content,
		ContentType: "application/pdf",
		FinalURL:    url,
		Truncated:   truncated,
		Marks:       marks,
		Diagnostics: diagnostics,
	}
}

// finishPDF PDF 正文加工段（远程双跑与本地 poppler 共用）：页眉/页脚过滤 →
// docling 章节结构叠加 → hybrid 书签修正 → 目录页剥离 → Result 组装。入参为
// 择优（或本地 poppler）确定后的最终文本；data 非 nil 时结构叠加可用（poppler
// 路径与本地路径都有原始字节）。currentBad 保留主路乱码判定的拒绝语义。
func (p *PDFExtractor) finishPDF(ctx context.Context, url string, content string, data []byte, contentType, finalURL string, truncated, currentBad, switched bool) (*Result, error) {
	// 页眉/页脚过滤：剔除分页文本中逐页重复的页首/页尾行。必须在 docling
	// 结构叠加之前，HeadingMark 偏移以过滤后文本为基准；\f 数量与位置不变。
	// 主路连续文本（无 \f）跳过。
	var furnitureLines int
	if strings.Contains(content, "\f") {
		content, furnitureLines = stripPDFFurniture(content)
	}
	// 章节结构元数据：docling 提取章节树并匹配为 HeadingMark（不改动正文）；
	// 随后用 PDF 原生书签修正 Path 或补建 marks。必须在 stripTOC 之前执行，
	// 否则页级删除会改变分页偏移。
	var marks []HeadingMark
	marksHit := 0
	if data != nil {
		secs, docPages := doclingSections(data)
		marks, marksHit = overlayMarks(content, secs, docPages)
		var outlineHit int
		marks, outlineHit = HybridOutlinePaths(ctx, marks, data, content)
		if outlineHit > 0 {
			slog.Info("[Absorb] outline hybrid", "url", url, "covered", outlineHit, "total_marks", len(marks))
			if len(marks) > marksHit {
				marksHit = len(marks)
			}
		}
	}
	if currentBad {
		return nil, &Error{Status: StatusNoText, Message: "文本无法解码（PDF 字体缺少 Unicode 映射，可能是扫描件或特殊编码）"}
	}
	// 目录页剥离（页级整删 + 行级条目行），同步丢弃被删区域内的 marks 并修正偏移。
	var tocPages, tocLines int
	content, marks, tocPages, tocLines = stripTOCWithStats(content, marks)
	diagnostics := fmt.Sprintf("marks=%d tocPages=%d tocLines=%d furniture=%d popplerSwitched=%t",
		marksHit, tocPages, tocLines, furnitureLines, switched)
	return &Result{
		Content:     content,
		ContentType: contentType,
		FinalURL:    finalURL,
		Truncated:   truncated,
		Marks:       marks,
		Diagnostics: diagnostics,
	}, nil
}

// betterPopplerText 跑 pdftotext 第二引擎并与主路文本择优。仅在确认 PDF
// 内容类型时执行——HTML 主路无需第二引擎，避免每次页面准备的二次下载。
// 端口缺失/下载/提取任一失败都静默保持主路结果（择优是增强不是依赖）。
// 返回择优文本、poppler 路使用的原始字节（供结构叠加复用，未跑 poppler 时
// 为 nil）与是否发生了切换。
func (p *PDFExtractor) betterPopplerText(ctx context.Context, url, contentType, current string, currentBad bool) (string, []byte, bool) {
	bin := pdftotextBin()
	if bin == "" || p.Fetch == nil || !strings.Contains(strings.ToLower(contentType), "pdf") {
		return "", nil, false
	}
	data, err := p.Fetch.FetchBytes(ctx, url)
	if err != nil || len(data) == 0 {
		return "", nil, false
	}
	alt, err := PopplerText(ctx, bin, data)
	if err != nil {
		if ctx.Err() == nil { // 请求取消是预期行为，不刷屏
			slog.Warn("[Absorb] poppler extract failed", "url", url, "err", err)
		}
		return "", data, false
	}
	best, switched := pickBetterText(current, currentBad, alt)
	return best, data, switched
}
