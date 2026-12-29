package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// PDFInfo 由 pdfinfo 解析出的基础元信息。
type PDFInfo struct {
	Pages     int
	Encrypted bool
	Title     string
	WidthPt   float64 // 页面宽度（PDF point，72pt = 1 inch）
	HeightPt  float64 // 页面高度（PDF point）
}

// findPopplerTool 按「环境变量 → 捆绑 runtime/poppler → PATH」顺序查找 poppler 工具。
func findPopplerTool(envKey, tool string) string {
	if p := strings.TrimSpace(os.Getenv(envKey)); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	name := tool
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, base := range candidateBases() {
		p := filepath.Join(base, "runtime", "poppler", name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if path, err := exec.LookPath(tool); err == nil {
		return path
	}
	return ""
}

func candidateBases() []string {
	var bases []string
	if exe, err := os.Executable(); err == nil {
		bases = append(bases, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		bases = append(bases, wd)
	}
	return bases
}

func attachPopplerEnv(cmd *exec.Cmd, bin string) {
	cand := filepath.Join(filepath.Dir(bin), "share", "poppler")
	if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
		cmd.Env = append(os.Environ(), "POPPLER_DATADIR="+cand)
	}
}

// probePDFInfo 调用 pdfinfo 获取总页数与加密状态。
func probePDFInfo(ctx context.Context, bin, pdfPath string) (PDFInfo, error) {
	if bin == "" {
		return PDFInfo{}, errors.New("未找到 pdfinfo（请确认 runtime/poppler 或 PATH 可用）")
	}
	cmd := exec.CommandContext(ctx, bin, pdfPath)
	hideConsole(cmd)
	attachPopplerEnv(cmd, bin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		lower := strings.ToLower(string(out))
		if strings.Contains(lower, "incorrect password") || strings.Contains(lower, "encrypted") {
			return PDFInfo{Encrypted: true}, nil
		}
		return PDFInfo{}, fmt.Errorf("pdfinfo 执行失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return parsePDFInfoOutput(string(out))
}

// parsePDFInfoOutput 解析 pdfinfo 文本输出（兼容 LF / CRLF）。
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
				return info, fmt.Errorf("pdfinfo Pages 字段非法: %q", val)
			}
			info.Pages = n
		case "Encrypted":
			// poppler 输出 "no" 或 "yes (print:yes copy:no ...)"
			// 注意：仅权限限制（无打开密码）时 pdfinfo 仍可正常输出 Pages，
			// 真正的打开密码加密在 pdfinfo 退出码非 0 且含 "incorrect password" 时捕获。
			info.Encrypted = false
		case "Page size":
			// 形如 "743.8 x 1103.7 pts" 或 "595.28 x 841.89 pts (A4)"
			w, h := parsePageSizePts(val)
			info.WidthPt, info.HeightPt = w, h
		case "Title":
			info.Title = val
		}
	}
	if info.Pages <= 0 {
		return info, errors.New("pdfinfo 未返回有效 Pages")
	}
	return info, nil
}

// parsePageSizePts 解析 pdfinfo 的 "Page size: 595.3 x 878.8 pts ..."。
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

// effectiveDPI 根据页面物理尺寸与长边像素上限（maxSidePx）动态收敛 DPI，
// 防止虚大纸张尺寸（如 15.33in）或工程图纸按固定 DPI 渲染出巨图拖慢速度/爆内存。
func effectiveDPI(requestedDPI int, widthPt, heightPt float64, maxSidePx int) int {
	if maxSidePx <= 0 || (widthPt <= 0 && heightPt <= 0) {
		return requestedDPI
	}
	longSideIn := widthPt / 72.0
	if hIn := heightPt / 72.0; hIn > longSideIn {
		longSideIn = hIn
	}
	if longSideIn <= 0 {
		return requestedDPI
	}
	capped := int(float64(maxSidePx) / longSideIn)
	if capped < 72 {
		capped = 72
	}
	if capped < requestedDPI {
		return capped
	}
	return requestedDPI
}

// extractTextRange 用 pdftotext 提取 [first, last]（1-based 闭区间）各页文本层。
func extractTextRange(ctx context.Context, bin, pdfPath string, first, last int) (map[int]string, error) {
	if bin == "" {
		return nil, errors.New("未找到 pdftotext")
	}
	cmd := exec.CommandContext(ctx, bin, "-enc", "UTF-8", "-f", strconv.Itoa(first), "-l", strconv.Itoa(last), pdfPath, "-")
	hideConsole(cmd)
	attachPopplerEnv(cmd, bin)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("pdftotext 执行失败: %w", err)
	}
	parts := strings.Split(string(out), "\f")
	// pdftotext 往往在末尾多带一个 \f，造成最后一个空段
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

// pageNeedsOCR 评估单页文本层是否疑似扫描页/乱码页：
// 有效非空白字符 < 30，或替换符/私用区字符占比 > 5%。
func pageNeedsOCR(text string) (need bool, reason string) {
	var nonSpace, garbled int
	for _, r := range text {
		if unicode.IsSpace(r) {
			continue
		}
		nonSpace++
		if r == unicode.ReplacementChar || (r >= 0xE000 && r <= 0xF8FF) {
			garbled++
		}
	}
	if nonSpace < 30 {
		return true, fmt.Sprintf("low_text(%d)", nonSpace)
	}
	if float64(garbled)/float64(nonSpace) > 0.05 {
		return true, fmt.Sprintf("garbled(%.1f%%)", float64(garbled)*100/float64(nonSpace))
	}
	return false, "text_layer"
}

// renderedPage 单页渲染结果。
type renderedPage struct {
	Page int
	Path string
}

// renderPageRange 调用 pdftoppm 将 [first, last] 页渲染为图片到 tmpDir。
// format 支持 "png"（默认）与 "jpeg-gray"（灰度 JPEG，渲染更快且临时文件更小）。
func renderPageRange(ctx context.Context, bin, pdfPath string, dpi int, format string, first, last int, tmpDir string) ([]renderedPage, error) {
	if bin == "" {
		return nil, errors.New("未找到 pdftoppm（请确认 runtime/poppler 或 PATH 可用）")
	}
	prefix := filepath.Join(tmpDir, fmt.Sprintf("p_%d_%d", first, last))
	var args []string
	var ext string
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg-gray", "jpg-gray":
		args = []string{"-jpeg", "-gray"}
		ext = ".jpg"
	case "jpeg", "jpg":
		args = []string{"-jpeg"}
		ext = ".jpg"
	default:
		args = []string{"-png"}
		ext = ".png"
	}
	args = append(args,
		"-r", strconv.Itoa(dpi),
		"-f", strconv.Itoa(first),
		"-l", strconv.Itoa(last),
		pdfPath,
		prefix,
	)
	cmd := exec.CommandContext(ctx, bin, args...)
	hideConsole(cmd)
	attachPopplerEnv(cmd, bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pdftoppm 渲染第 %d-%d 页失败: %w (%s)", first, last, err, strings.TrimSpace(string(out)))
	}
	matches, err := filepath.Glob(prefix + "-*" + ext)
	if err != nil {
		return nil, err
	}
	var pages []renderedPage
	for _, m := range matches {
		base := filepath.Base(m)
		idx := strings.LastIndex(base, "-")
		if idx < 0 {
			continue
		}
		numStr := strings.TrimSuffix(base[idx+1:], ext)
		n, err := strconv.Atoi(numStr)
		if err != nil {
			continue
		}
		pages = append(pages, renderedPage{Page: n, Path: m})
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Page < pages[j].Page })
	if len(pages) == 0 {
		return nil, fmt.Errorf("pdftoppm 未产出第 %d-%d 页 %s", first, last, ext)
	}
	return pages, nil
}
