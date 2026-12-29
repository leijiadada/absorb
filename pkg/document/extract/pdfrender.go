// pdfrender.go 封装 poppler 的 pdfinfo / pdftoppm / 按页 pdftotext 能力与页范围工具，
// 为扫描件与混合型 PDF 提供元信息探测、动态 DPI 封顶渲染与逐页分流判定。
package extract

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	pdfInfoTimeout   = 30 * time.Second
	pdfRenderTimeout = 120 * time.Second
	// DefaultOCRDPI 默认渲染目标 DPI（经三书实测锁定，受 DefaultOCRMaxSidePx 自动封顶）。
	DefaultOCRDPI = 180
	// DefaultOCRMaxSidePx 渲染图片长边像素上限（防虚大纸张或工程图 OOM/过慢）。
	DefaultOCRMaxSidePx = 2200
)

// PDFInfo 由 pdfinfo 探测出的基础元信息。
type PDFInfo struct {
	Pages     int
	Encrypted bool // 仅当存在打开密码导致无法读取时为 true
	Title     string
	WidthPt   float64
	HeightPt  float64
}

// RenderedPage 单页渲染结果。
type RenderedPage struct {
	Page int
	Path string
}

// PdfinfoBin 解析 pdfinfo 可执行文件路径（ABSORB_PDFINFO → runtime/poppler → PATH）。
func PdfinfoBin() string {
	return popplerToolBin(bundledBases(), "ABSORB_PDFINFO", "pdfinfo")
}

// PdftoppmBin 解析 pdftoppm 可执行文件路径（ABSORB_PDFTOPPM → runtime/poppler → PATH）。
func PdftoppmBin() string {
	return popplerToolBin(bundledBases(), "ABSORB_PDFTOPPM", "pdftoppm")
}

// ProbePDFInfoFile 调用 pdfinfo 探测本地 PDF 页数、尺寸与是否密码加密（不整文件读入内存）。
func ProbePDFInfoFile(ctx context.Context, pdfPath string) (PDFInfo, error) {
	bin := PdfinfoBin()
	if bin == "" {
		return PDFInfo{}, errors.New("poppler: pdfinfo 不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, pdfInfoTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, pdfPath)
	hideConsole(cmd)
	if dataDir := popplerDataDir(bin); dataDir != "" {
		cmd.Env = append(os.Environ(), "POPPLER_DATADIR="+dataDir)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		lower := strings.ToLower(string(out))
		if strings.Contains(lower, "incorrect password") || strings.Contains(lower, "encrypted") {
			return PDFInfo{Encrypted: true}, nil
		}
		return PDFInfo{}, fmt.Errorf("poppler: pdfinfo 执行失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return parsePDFInfoOutput(string(out))
}

func parsePDFInfoOutput(raw string) (PDFInfo, error) {
	var info PDFInfo
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "Pages":
			n, err := strconv.Atoi(val)
			if err != nil {
				return info, fmt.Errorf("poppler: pdfinfo Pages 非法: %q", val)
			}
			info.Pages = n
		case "Page size":
			info.WidthPt, info.HeightPt = parsePageSizePts(val)
		case "Title":
			info.Title = val
		}
	}
	if info.Pages <= 0 {
		return info, errors.New("poppler: pdfinfo 未返回有效页数")
	}
	return info, nil
}

func parsePageSizePts(val string) (float64, float64) {
	fields := strings.Fields(val)
	if len(fields) < 3 || strings.ToLower(fields[1]) != "x" {
		return 0, 0
	}
	w, err1 := strconv.ParseFloat(fields[0], 64)
	h, err2 := strconv.ParseFloat(fields[2], 64)
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return 0, 0
	}
	return w, h
}

// EffectiveDPI 按页面物理尺寸与长边像素上限自动收敛渲染 DPI。
func EffectiveDPI(requestedDPI int, widthPt, heightPt float64, maxSidePx int) int {
	if requestedDPI <= 0 {
		requestedDPI = DefaultOCRDPI
	}
	if maxSidePx <= 0 || (widthPt <= 0 && heightPt <= 0) {
		return requestedDPI
	}
	longIn := widthPt / 72.0
	if hIn := heightPt / 72.0; hIn > longIn {
		longIn = hIn
	}
	if longIn <= 0 {
		return requestedDPI
	}
	capped := int(float64(maxSidePx) / longIn)
	if capped < 72 {
		capped = 72
	}
	if capped < requestedDPI {
		return capped
	}
	return requestedDPI
}

// ExtractTextPagesFile 用 pdftotext 直接从本地文件路径提取 [first, last]（1-based）各页文本层。
func ExtractTextPagesFile(ctx context.Context, pdfPath string, first, last int) (map[int]string, error) {
	bin := pdftotextBin()
	if bin == "" {
		return nil, errors.New("poppler: pdftotext 不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, popplerTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, "-enc", "UTF-8",
		"-f", strconv.Itoa(first), "-l", strconv.Itoa(last), pdfPath, "-")
	hideConsole(cmd)
	if dataDir := popplerDataDir(bin); dataDir != "" {
		cmd.Env = append(os.Environ(), "POPPLER_DATADIR="+dataDir)
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("poppler: pdftotext 第 %d-%d 页失败: %w", first, last, err)
	}
	parts := strings.Split(CollapsePDFSpacing(string(out)), "\f")
	if len(parts) > last-first+1 && strings.TrimSpace(parts[len(parts)-1]) == "" {
		parts = parts[:len(parts)-1]
	}
	res := make(map[int]string, last-first+1)
	for i := 0; i <= last-first; i++ {
		if i < len(parts) {
			res[first+i] = strings.TrimSpace(parts[i])
		} else {
			res[first+i] = ""
		}
	}
	return res, nil
}

// 仅匹配 ASCII URL 字符，避免中文文档中网址后紧邻无空格正文时误吞整段中文。
var pdfTextURL = regexp.MustCompile(`(?i)(?:https?://|www\.)[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+`)

// PageNeedsOCR 排除下载地址等 URL 后判定正文是否不足或乱码。
func PageNeedsOCR(text string) bool {
	text = pdfTextURL.ReplaceAllString(text, "")
	var nonSpace int
	for _, r := range text {
		if !unicode.IsSpace(r) {
			nonSpace++
		}
	}
	if nonSpace < 30 {
		return true
	}
	return garbledRatio(text) > 0.05
}

// sparseWatermarkText 识别整本只有短水印/下载地址的扫描件文字层。
// 保留短原生文档与含有效正文的混合 PDF，不因封面或空白页拒绝整本。
func sparseWatermarkText(text string) bool {
	if !pdfTextURL.MatchString(text) {
		return false
	}
	pages := strings.Split(strings.TrimRight(text, "\f\r\n "), "\f")
	if len(pages) < 3 {
		return false
	}
	for _, page := range pages {
		if !PageNeedsOCR(page) {
			return false
		}
	}
	return true
}

// RenderPageBatch 调用 pdftoppm -jpeg（保留 RGB 彩色通道）渲染 [first, last] 页到 tmpDir。
func RenderPageBatch(ctx context.Context, pdfPath string, dpi, first, last int, tmpDir string) ([]RenderedPage, error) {
	bin := PdftoppmBin()
	if bin == "" {
		return nil, errors.New("poppler: pdftoppm 不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if dpi <= 0 {
		dpi = DefaultOCRDPI
	}
	runCtx, cancel := context.WithTimeout(ctx, pdfRenderTimeout)
	defer cancel()

	prefix := filepath.Join(tmpDir, fmt.Sprintf("p_%d_%d", first, last))
	cmd := exec.CommandContext(runCtx, bin,
		"-jpeg",
		"-r", strconv.Itoa(dpi),
		"-f", strconv.Itoa(first),
		"-l", strconv.Itoa(last),
		pdfPath,
		prefix,
	)
	hideConsole(cmd)
	if dataDir := popplerDataDir(bin); dataDir != "" {
		cmd.Env = append(os.Environ(), "POPPLER_DATADIR="+dataDir)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("poppler: pdftoppm 渲染第 %d-%d 页失败: %w (%s)", first, last, err, strings.TrimSpace(string(out)))
	}
	matches, err := filepath.Glob(prefix + "-*.jpg")
	if err != nil {
		return nil, err
	}
	pages := make([]RenderedPage, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		idx := strings.LastIndex(base, "-")
		if idx < 0 {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(base[idx+1:], ".jpg"))
		if err != nil {
			continue
		}
		pages = append(pages, RenderedPage{Page: n, Path: m})
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Page < pages[j].Page })
	if len(pages) == 0 {
		return nil, fmt.Errorf("poppler: pdftoppm 未产出第 %d-%d 页图片", first, last)
	}
	return pages, nil
}

// ParsePageRange 解析页范围表达式（如 "1-20"、"1,3,17-19"、"all"），按 maxPages 裁剪并去重升序返回。
func ParsePageRange(spec string, maxPages int) ([]int, error) {
	if maxPages <= 0 {
		return nil, errors.New("文档总页数无效")
	}
	spec = strings.TrimSpace(strings.ToLower(spec))
	if spec == "" || spec == "all" {
		out := make([]int, maxPages)
		for i := range out {
			out[i] = i + 1
		}
		return out, nil
	}
	seen := make(map[int]bool)
	for _, token := range strings.Split(spec, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		if a, b, ok := strings.Cut(token, "-"); ok {
			start, err1 := strconv.Atoi(strings.TrimSpace(a))
			end, err2 := strconv.Atoi(strings.TrimSpace(b))
			if err1 != nil || err2 != nil || start <= 0 || end < start {
				return nil, fmt.Errorf("非法页范围: %q", token)
			}
			if start > maxPages {
				continue
			}
			if end > maxPages {
				end = maxPages
			}
			for p := start; p <= end; p++ {
				seen[p] = true
			}
		} else {
			p, err := strconv.Atoi(token)
			if err != nil || p <= 0 {
				return nil, fmt.Errorf("非法页码: %q", token)
			}
			if p <= maxPages {
				seen[p] = true
			}
		}
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("页范围 %q 超出总页数 %d", spec, maxPages)
	}
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out, nil
}

// GroupContiguousPages 将升序页码聚合成连续闭区间 [start, end]。
func GroupContiguousPages(pages []int) [][2]int {
	if len(pages) == 0 {
		return nil
	}
	var spans [][2]int
	start, prev := pages[0], pages[0]
	for _, p := range pages[1:] {
		if p == prev+1 {
			prev = p
			continue
		}
		spans = append(spans, [2]int{start, prev})
		start, prev = p, p
	}
	spans = append(spans, [2]int{start, prev})
	return spans
}

// SplitPageBatches 按 batchSize 切分连续页区间，控制单批临时图片占用。
func SplitPageBatches(spans [][2]int, batchSize int) [][2]int {
	if batchSize <= 0 {
		batchSize = 8
	}
	var out [][2]int
	for _, sp := range spans {
		for s := sp[0]; s <= sp[1]; s += batchSize {
			e := s + batchSize - 1
			if e > sp[1] {
				e = sp[1]
			}
			out = append(out, [2]int{s, e})
		}
	}
	return out
}

// FormatPageRanges 将页码集合压缩为人类可读的范围串（如 [1,2,3,17,18] → "1-3,17-18"）。
func FormatPageRanges(pages []int) string {
	if len(pages) == 0 {
		return ""
	}
	cp := append([]int(nil), pages...)
	sort.Ints(cp)
	uniq := cp[:0]
	for _, p := range cp {
		if len(uniq) == 0 || uniq[len(uniq)-1] != p {
			uniq = append(uniq, p)
		}
	}
	spans := GroupContiguousPages(uniq)
	parts := make([]string, 0, len(spans))
	for _, sp := range spans {
		if sp[0] == sp[1] {
			parts = append(parts, strconv.Itoa(sp[0]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", sp[0], sp[1]))
		}
	}
	return strings.Join(parts, ",")
}
