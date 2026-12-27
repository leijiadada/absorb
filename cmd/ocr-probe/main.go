// ocr-probe：本地 RapidOCR（C++ 常驻子进程 + poppler 渲染）PoC 预研探针。
// 用途：在不改动主业务的前提下，实测真实扫描件/混合 PDF 的渲染耗时、OCR 耗时、
// 置信度、双栏排版效果以及与现有 pkg/document 切块链路的兼容性。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	pkgdoc "absorb-agent/pkg/document"
)

type pageReport struct {
	Page             int     `json:"page"`
	Source           string  `json:"source"` // text_layer / rapidocr / error
	Reason           string  `json:"reason,omitempty"`
	RenderMs         int64   `json:"renderMs,omitempty"`
	OCRMs            int64   `json:"ocrMs,omitempty"`
	Chars            int     `json:"chars"`
	Blocks           int     `json:"blocks,omitempty"`
	DroppedNoise     int     `json:"droppedNoise,omitempty"`
	DroppedMarginNum int     `json:"droppedMarginNum,omitempty"`
	AvgScore         float64 `json:"avgScore,omitempty"`
	LayoutMode       string  `json:"layoutMode,omitempty"`
	DoubleColumn     bool    `json:"doubleColumn,omitempty"`
	Error            string  `json:"error,omitempty"`
}

type probeReport struct {
	PDF              string       `json:"pdf"`
	TotalPDFPages    int          `json:"totalPdfPages"`
	PageWidthPt      float64      `json:"pageWidthPt,omitempty"`
	PageHeightPt     float64      `json:"pageHeightPt,omitempty"`
	Encrypted        bool         `json:"encrypted"`
	SelectedPages    []int        `json:"selectedPages"`
	RequestedDPI     int          `json:"requestedDpi"`
	EffectiveDPI     int          `json:"dpi"`
	MaxSidePx        int          `json:"maxSidePx"`
	Format           string       `json:"format"`
	DisableAngle     bool         `json:"disableAngle,omitempty"`
	Threads          int          `json:"threads"`
	ForceOCR         bool         `json:"forceOcr"`
	WorkerInitMs     int64        `json:"workerInitMs"`
	WorkerPeakMemMB  float64      `json:"workerPeakMemMb,omitempty"`
	TotalRenderMs    int64        `json:"totalRenderMs"`
	TotalOCRMs       int64        `json:"totalOcrMs"`
	TotalWallMs      int64        `json:"totalWallMs"`
	OCRPagesCount    int          `json:"ocrPagesCount"`
	AvgOCRMsPerPage  float64      `json:"avgOcrMsPerPage"`
	TotalChars       int          `json:"totalChars"`
	DownstreamChunks int          `json:"downstreamChunks,omitempty"`
	Pages            []pageReport `json:"pages"`
}

func main() {
	var (
		pdfPath         = flag.String("pdf", "", "目标 PDF 文件路径（必填）")
		pagesSpec       = flag.String("pages", "1-5", "页范围，如 1-5、1,3,17-19 或 all")
		dpi             = flag.Int("dpi", 180, "pdftoppm 目标渲染 DPI（受 -max-side 自动封顶保护）")
		maxSidePx       = flag.Int("max-side", 2200, "渲染图片长边像素上限（0=不限制，防止虚大纸张/工程图渲染过慢）")
		format          = flag.String("format", "jpeg", "渲染格式：jpeg（默认彩色JPEG）/ jpeg-gray / png")
		noAngle         = flag.Bool("no-angle", true, "关闭 RapidOCR 方向分类（--doAngle=0 --mostAngle=0，避免示意图页整页误翻）")
		ocrBinFlag      = flag.String("ocr-bin", "", "RapidOCR-json.exe 路径（默认查 ABSORB_RAPIDOCR_BIN / runtime/rapidocr）")
		modelsDir       = flag.String("models", "", "模型目录路径（默认使用二进制旁 models 目录）")
		threads         = flag.Int("threads", defaultOCRThreads(), "RapidOCR 推理线程数")
		batchSize       = flag.Int("batch", 8, "pdftoppm 单批渲染页数（识别完即删临时图）")
		forceOCR        = flag.Bool("force", false, "强制对所选页全部跑 OCR（不跳过已有文字层页）")
		outPath         = flag.String("out", "", "可选：导出提取文本（按 \\f 分页）用于人工核对质量")
		reportPath      = flag.String("json-report", "", "可选：导出结构化 JSON 评测报告")
		checkDownstream = flag.Bool("check-downstream", true, "验证结果喂入 pkg/document.ChunkText 切块统计")
	)
	flag.Parse()

	if strings.TrimSpace(*pdfPath) == "" {
		fmt.Fprintln(os.Stderr, "用法: ocr-probe -pdf <文件路径> [-pages 1-10] [-dpi 180] [-ocr-bin <RapidOCR-json.exe>]")
		flag.PrintDefaults()
		os.Exit(2)
	}
	if *dpi < 72 || *dpi > 400 {
		exitErr(fmt.Errorf("dpi=%d 超出合理范围 [72, 400]", *dpi))
	}
	if *batchSize < 1 {
		*batchSize = 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	wallStart := time.Now()
	pdfinfoBin := findPopplerTool("ABSORB_PDFINFO", "pdfinfo")
	pdftotextBin := findPopplerTool("ABSORB_PDFTOTEXT", "pdftotext")
	pdftoppmBin := findPopplerTool("ABSORB_PDFTOPPM", "pdftoppm")

	fmt.Printf("[probe] pdf=%s\n", *pdfPath)
	fmt.Printf("[probe] poppler: pdfinfo=%q pdftotext=%q pdftoppm=%q\n", pdfinfoBin, pdftotextBin, pdftoppmBin)

	info, err := probePDFInfo(ctx, pdfinfoBin, *pdfPath)
	if err != nil {
		exitErr(err)
	}
	effDPI := effectiveDPI(*dpi, info.WidthPt, info.HeightPt, *maxSidePx)
	fmt.Printf("[probe] totalPages=%d size=%.1fx%.1fpt encrypted=%t title=%q\n",
		info.Pages, info.WidthPt, info.HeightPt, info.Encrypted, info.Title)
	if info.Encrypted {
		exitErr(errors.New("PDF 已加密/受密码保护，终止识别（验证加密拦截生效）"))
	}

	pages, err := parsePageRange(*pagesSpec, info.Pages)
	if err != nil {
		exitErr(err)
	}
	fmt.Printf("[probe] selected=%d pages %v reqDpi=%d effDpi=%d maxSide=%d format=%s threads=%d noAngle=%t force=%t\n",
		len(pages), pages, *dpi, effDPI, *maxSidePx, *format, *threads, *noAngle, *forceOCR)

	// 1. 混合页分流：非 force 模式下先按连续段抽文本层
	textLayer := make(map[int]string, len(pages))
	var ocrTargets []int
	pageReason := make(map[int]string, len(pages))

	if *forceOCR || pdftotextBin == "" {
		for _, p := range pages {
			ocrTargets = append(ocrTargets, p)
			pageReason[p] = "forced"
		}
	} else {
		for _, span := range groupContiguous(pages) {
			got, err := extractTextRange(ctx, pdftotextBin, *pdfPath, span[0], span[1])
			if err != nil {
				fmt.Fprintf(os.Stderr, "[warn] pdftotext 第 %d-%d 页失败，改走 OCR: %v\n", span[0], span[1], err)
				for p := span[0]; p <= span[1]; p++ {
					ocrTargets = append(ocrTargets, p)
					pageReason[p] = "pdftotext_failed"
				}
				continue
			}
			for p := span[0]; p <= span[1]; p++ {
				need, reason := pageNeedsOCR(got[p])
				pageReason[p] = reason
				if need {
					ocrTargets = append(ocrTargets, p)
				} else {
					textLayer[p] = got[p]
				}
			}
		}
	}
	fmt.Printf("[probe] split: textLayer=%d pages, needOCR=%d pages\n", len(textLayer), len(ocrTargets))

	// 2. 启动常驻 RapidOCR 子进程（仅在有 OCR 页时启动）
	var worker *RapidOCRWorker
	if len(ocrTargets) > 0 {
		ocrBin := findRapidOCRBin(*ocrBinFlag)
		worker, err = StartRapidOCRWorker(ctx, WorkerConfig{
			BinPath:      ocrBin,
			ModelsDir:    *modelsDir,
			NumThreads:   *threads,
			DisableAngle: *noAngle,
		})
		if err != nil {
			exitErr(err)
		}
		defer worker.Close()
		fmt.Printf("[probe] RapidOCR ready pid=%d init=%s bin=%s\n",
			worker.PID(), worker.InitDuration().Round(time.Millisecond), ocrBin)
	}

	// 3. 分批渲染 + 逐页识别 + 及时清理临时 PNG
	tmpDir, err := os.MkdirTemp("", "absorb-ocr-probe-*")
	if err != nil {
		exitErr(err)
	}
	defer os.RemoveAll(tmpDir)

	ocrTexts := make(map[int]string, len(ocrTargets))
	ocrStats := make(map[int]pageReport, len(ocrTargets))
	var totalRenderMs, totalOCRMs int64

	if len(ocrTargets) > 0 {
		for _, span := range splitBatches(groupContiguous(ocrTargets), *batchSize) {
			if ctx.Err() != nil {
				exitErr(ctx.Err())
			}
			rStart := time.Now()
			rendered, err := renderPageRange(ctx, pdftoppmBin, *pdfPath, effDPI, *format, span[0], span[1], tmpDir)
			rDur := time.Since(rStart)
			if err != nil {
				exitErr(err)
			}
			perPageRenderMs := rDur.Milliseconds() / int64(len(rendered))
			totalRenderMs += rDur.Milliseconds()

			for _, rp := range rendered {
				oStart := time.Now()
				blocks, oErr := worker.Recognize(ctx, rp.Path)
				oDur := time.Since(oStart)
				_ = os.Remove(rp.Path) // 识别完立刻删图，控制临时磁盘占用

				pr := pageReport{
					Page:     rp.Page,
					Source:   "rapidocr",
					Reason:   pageReason[rp.Page],
					RenderMs: perPageRenderMs,
					OCRMs:    oDur.Milliseconds(),
				}
				if oErr != nil {
					pr.Source = "error"
					pr.Error = oErr.Error()
					fmt.Fprintf(os.Stderr, "[page %d] ERROR: %v\n", rp.Page, oErr)
				} else {
					totalOCRMs += oDur.Milliseconds()
					layout := assemblePageLayout(blocks)
					ocrTexts[rp.Page] = layout.Text
					pr.Chars = len([]rune(layout.Text))
					pr.Blocks = layout.KeptBlocks
					pr.DroppedNoise = layout.DroppedNoise
					pr.DroppedMarginNum = layout.DroppedMarginNum
					pr.AvgScore = round3(layout.AvgScore)
					pr.LayoutMode = layout.LayoutMode
					pr.DoubleColumn = layout.DoubleColumn
					fmt.Printf("[page %d] source=rapidocr render=%dms ocr=%dms chars=%d blocks=%d score=%.3f layout=%s marginDrop=%d\n",
						rp.Page, pr.RenderMs, pr.OCRMs, pr.Chars, pr.Blocks, pr.AvgScore, pr.LayoutMode, pr.DroppedMarginNum)
				}
				ocrStats[rp.Page] = pr
			}
		}
	}

	// 4. 按页序拼回 \f 分页全文并汇总报告
	report := probeReport{
		PDF:           *pdfPath,
		TotalPDFPages: info.Pages,
		PageWidthPt:   info.WidthPt,
		PageHeightPt:  info.HeightPt,
		Encrypted:     info.Encrypted,
		SelectedPages: pages,
		RequestedDPI:  *dpi,
		EffectiveDPI:  effDPI,
		MaxSidePx:     *maxSidePx,
		Format:        *format,
		DisableAngle:  *noAngle,
		Threads:       *threads,
		ForceOCR:      *forceOCR,
		TotalRenderMs: totalRenderMs,
		TotalOCRMs:    totalOCRMs,
		TotalWallMs:   time.Since(wallStart).Milliseconds(),
	}
	if worker != nil {
		report.WorkerInitMs = worker.InitDuration().Milliseconds()
		report.WorkerPeakMemMB = processPeakMemoryMB(worker.PID())
	}

	var pageTexts []string
	for _, p := range pages {
		if txt, ok := textLayer[p]; ok {
			chars := len([]rune(txt))
			report.TotalChars += chars
			report.Pages = append(report.Pages, pageReport{
				Page:   p,
				Source: "text_layer",
				Reason: pageReason[p],
				Chars:  chars,
			})
			pageTexts = append(pageTexts, txt)
			fmt.Printf("[page %d] source=text_layer chars=%d\n", p, chars)
			continue
		}
		pr := ocrStats[p]
		if pr.Source == "rapidocr" {
			report.OCRPagesCount++
		}
		report.TotalChars += pr.Chars
		report.Pages = append(report.Pages, pr)
		pageTexts = append(pageTexts, ocrTexts[p])
	}
	if report.OCRPagesCount > 0 {
		report.AvgOCRMsPerPage = round1(float64(report.TotalOCRMs) / float64(report.OCRPagesCount))
	}

	fullText := strings.Join(pageTexts, "\f")
	if *checkDownstream && strings.TrimSpace(fullText) != "" {
		chunks := pkgdoc.ChunkText(fullText)
		report.DownstreamChunks = len(chunks)
	}

	fmt.Println("----------------------------------------")
	fmt.Printf("[summary] pages=%d (ocr=%d, text=%d) totalChars=%d chunks=%d\n",
		len(pages), report.OCRPagesCount, len(textLayer), report.TotalChars, report.DownstreamChunks)
	fmt.Printf("[timing]  wall=%dms init=%dms render=%dms ocr=%dms avgOcrPerPage=%.1fms peakMem=%.1fMB\n",
		report.TotalWallMs, report.WorkerInitMs, report.TotalRenderMs, report.TotalOCRMs, report.AvgOCRMsPerPage, report.WorkerPeakMemMB)

	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err == nil {
			if err := os.WriteFile(*outPath, []byte(fullText), 0o644); err != nil {
				exitErr(fmt.Errorf("写入输出文本失败: %w", err))
			}
			fmt.Printf("[output] text saved -> %s\n", *outPath)
		}
	}
	if *reportPath != "" {
		b, _ := json.MarshalIndent(report, "", "  ")
		if err := os.MkdirAll(filepath.Dir(*reportPath), 0o755); err == nil {
			if err := os.WriteFile(*reportPath, b, 0o644); err != nil {
				exitErr(fmt.Errorf("写入 JSON 报告失败: %w", err))
			}
			fmt.Printf("[output] report saved -> %s\n", *reportPath)
		}
	}
}

// parsePageRange 解析 "1-5,10,12-15" 或 "all"，按 maxPages 裁剪并去重升序返回。
func parsePageRange(spec string, maxPages int) ([]int, error) {
	spec = strings.TrimSpace(strings.ToLower(spec))
	if maxPages <= 0 {
		return nil, errors.New("文档总页数无效")
	}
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
				return nil, fmt.Errorf("非法页范围片段: %q", token)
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

// groupContiguous 将升序页码聚合成连续闭区间 [start, end]。
func groupContiguous(pages []int) [][2]int {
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

// splitBatches 将连续闭区间按 batchSize 切成子批，控制 pdftoppm 临时磁盘占用。
func splitBatches(spans [][2]int, batchSize int) [][2]int {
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

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }
func round3(v float64) float64 { return float64(int(v*1000+0.5)) / 1000 }

func exitErr(err error) {
	fmt.Fprintf(os.Stderr, "[probe] FAILED: %v\n", err)
	os.Exit(1)
}
