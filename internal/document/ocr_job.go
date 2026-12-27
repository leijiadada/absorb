// ocr_job.go 异步扫描件 OCR 编排器：
//   - 页级增量缓存（document_ocr_pages）：支持分批选页补扫与取消后断点续传；
//   - 混合型 PDF 按页分流：正常文字页直接走 pdftotext，仅空白/乱码页走 RapidOCR；
//   - 实时进度广播（SSE）与随时取消（立即终止子进程并保留已完成批次）；
//   - 拼回 \f 分页全文后复用现有 persist（document_contents + FTS5 + Embedding）。
package document

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	neturl "net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document/extract"
	"absorb-agent/pkg/document/fetchhttp"
)

const (
	currentOCRVersion = 2 // 排除 URL 水印，重新识别旧版误判为 text_layer 的页。
	defaultOCRBatch   = 8
	maxRetainedJobs   = 64
	retainedJobTTL    = 30 * time.Minute
)

// 异步 OCR 任务阶段枚举。
const (
	JobPhaseQueued    = "queued"
	JobPhaseProbing   = "probing"
	JobPhaseRendering = "rendering"
	JobPhaseOCR       = "ocr"
	JobPhaseIndexing  = "indexing"
	JobPhaseDone      = "done"
	JobPhaseFailed    = "failed"
	JobPhaseCanceled  = "canceled"
)

var (
	ErrOCRNotInstalled = errors.New("本地 OCR 组件尚未安装")
	ErrJobNotFound     = errors.New("OCR 任务不存在")
)

// OCRPageStore 页级 OCR 增量缓存可选存储接口（由 sqliteStore 实现）。
type OCRPageStore interface {
	SaveDocumentOCRPages(ctx context.Context, app, user, url string, pages []*storage.DocumentOCRPage) error
	LoadDocumentOCRPages(ctx context.Context, app, user, url string) ([]*storage.DocumentOCRPage, error)
}

// OCRRunConfig 单次 OCR 运行参数（每次任务从配置句柄实时读取）。
type OCRRunConfig struct {
	DPI       int
	MaxSidePx int
	Threads   int
	BatchSize int
}

// OCRDeps OCRRunner 外部依赖与可测试接缝。
type OCRDeps struct {
	BinResolver func() string
	ConfigFn    func() OCRRunConfig
	FetchBytes  func(ctx context.Context, rawURL string) ([]byte, error)

	// 以下为可选测试注入钩子，nil 时使用 extract 包生产实现。
	ProbeInfo   func(ctx context.Context, pdfPath string) (extract.PDFInfo, error)
	ExtractText func(ctx context.Context, pdfPath string, first, last int) (map[int]string, error)
	RenderBatch func(ctx context.Context, pdfPath string, dpi, first, last int, tmpDir string) ([]extract.RenderedPage, error)
	PageOCR     extract.PageOCR
}

// OCRJobRequest 提交异步 OCR 任务的入参。
type OCRJobRequest struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	PageRange string `json:"pageRange"` // 如 "1-20"、"1,3,17-19" 或 "all"
	ForceOCR  bool   `json:"forceOcr,omitempty"`
}

// OCRJobSnapshot 任务实时状态快照（供 GET 轮询与 SSE 事件帧共用）。
type OCRJobSnapshot struct {
	JobID            string         `json:"jobId"`
	URL              string         `json:"url"`
	Title            string         `json:"title,omitempty"`
	PageRange        string         `json:"pageRange"`
	Phase            string         `json:"phase"`
	TotalPDFPages    int            `json:"totalPdfPages,omitempty"`
	CurrentPage      int            `json:"currentPage,omitempty"`
	DonePages        int            `json:"donePages"`
	TotalTargetPages int            `json:"totalTargetPages"`
	CachedPages      int            `json:"cachedPages,omitempty"`
	Percent          int            `json:"percent"`
	ETASec           int            `json:"etaSec,omitempty"`
	Result           *PrepareResult `json:"result,omitempty"`
	Error            string         `json:"error,omitempty"`
}

// IsTerminal 是否已进入终态（done / failed / canceled）。
func (s OCRJobSnapshot) IsTerminal() bool {
	return s.Phase == JobPhaseDone || s.Phase == JobPhaseFailed || s.Phase == JobPhaseCanceled
}

type ocrJob struct {
	mu       sync.Mutex
	snap     OCRJobSnapshot
	cancel   context.CancelFunc
	finished time.Time
	subs     map[chan OCRJobSnapshot]struct{}
}

func (j *ocrJob) snapshot() OCRJobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snap
}

func (j *ocrJob) update(fn func(*OCRJobSnapshot)) {
	j.mu.Lock()
	fn(&j.snap)
	snap := j.snap
	terminal := snap.IsTerminal()
	if terminal && j.finished.IsZero() {
		j.finished = time.Now()
	}
	subs := make([]chan OCRJobSnapshot, 0, len(j.subs))
	for ch := range j.subs {
		subs = append(subs, ch)
	}
	j.mu.Unlock()

	for _, ch := range subs {
		// 非阻塞投递最新快照：缓冲满时丢旧保新，避免慢消费者拖慢 OCR 主循环
		select {
		case ch <- snap:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
}

func (j *ocrJob) subscribe() (OCRJobSnapshot, chan OCRJobSnapshot, func()) {
	ch := make(chan OCRJobSnapshot, 8)
	j.mu.Lock()
	snap := j.snap
	if j.subs == nil {
		j.subs = make(map[chan OCRJobSnapshot]struct{})
	}
	j.subs[ch] = struct{}{}
	j.mu.Unlock()

	unsub := func() {
		j.mu.Lock()
		delete(j.subs, ch)
		j.mu.Unlock()
	}
	return snap, ch, unsub
}

// OCRRunner 管理扫描件 PDF 异步 OCR 任务队列与常驻 RapidOCR 子进程池。
type OCRRunner struct {
	svc       *Service
	deps      OCRDeps
	ownedPool *extract.RapidOCRPool
	engine    extract.PageOCR

	mu   sync.Mutex
	jobs map[string]*ocrJob
}

// NewOCRRunner 构建异步 OCR 编排器。
func NewOCRRunner(svc *Service, deps OCRDeps) *OCRRunner {
	r := &OCRRunner{
		svc:  svc,
		deps: deps,
		jobs: make(map[string]*ocrJob),
	}
	if deps.PageOCR != nil {
		r.engine = deps.PageOCR
	} else {
		threads := 0
		if deps.ConfigFn != nil {
			threads = deps.ConfigFn().Threads
		}
		r.ownedPool = extract.NewRapidOCRPool(extract.RapidOCRPoolConfig{
			BinResolver: deps.BinResolver,
			NumThreads:  threads,
		})
		r.engine = r.ownedPool
	}
	return r
}

// Close 取消所有运行中任务并关闭常驻 RapidOCR 子进程池（服务停机时调用）。
func (r *OCRRunner) Close() error {
	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.jobs))
	for _, j := range r.jobs {
		j.mu.Lock()
		if !j.snap.IsTerminal() && j.cancel != nil {
			cancels = append(cancels, j.cancel)
		}
		j.mu.Unlock()
	}
	r.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	if r.ownedPool != nil {
		return r.ownedPool.Close()
	}
	return nil
}

// Submit 校验请求并启动后台 OCR 任务，立即返回初始快照。
func (r *OCRRunner) Submit(req OCRJobRequest) (*OCRJobSnapshot, error) {
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		return nil, errors.New("URL 不能为空")
	}
	if err := r.validateURL(rawURL); err != nil {
		return nil, err
	}
	if r.deps.PageOCR == nil {
		if r.deps.BinResolver == nil || strings.TrimSpace(r.deps.BinResolver()) == "" {
			return nil, ErrOCRNotInstalled
		}
	}
	pageRange := strings.TrimSpace(req.PageRange)
	if pageRange == "" {
		pageRange = "1-20"
	}

	ctx, cancel := context.WithCancel(context.Background())
	id := uuid.NewString()
	job := &ocrJob{
		cancel: cancel,
		snap: OCRJobSnapshot{
			JobID:     id,
			URL:       rawURL,
			Title:     strings.TrimSpace(req.Title),
			PageRange: pageRange,
			Phase:     JobPhaseQueued,
		},
	}

	r.mu.Lock()
	r.pruneJobsLocked()
	r.jobs[id] = job
	r.mu.Unlock()

	req.URL = rawURL
	req.Title = strings.TrimSpace(req.Title)
	req.PageRange = pageRange
	go func() {
		defer cancel()
		r.runJob(ctx, job, req)
	}()

	snap := job.snapshot()
	return &snap, nil
}

// Get 返回指定任务最新快照。
func (r *OCRRunner) Get(jobID string) (*OCRJobSnapshot, bool) {
	r.mu.Lock()
	job, ok := r.jobs[jobID]
	r.mu.Unlock()
	if !ok {
		return nil, false
	}
	snap := job.snapshot()
	return &snap, true
}

// Subscribe 订阅任务进度更新（用于 SSE 推送）。
func (r *OCRRunner) Subscribe(jobID string) (OCRJobSnapshot, chan OCRJobSnapshot, func(), bool) {
	r.mu.Lock()
	job, ok := r.jobs[jobID]
	r.mu.Unlock()
	if !ok {
		return OCRJobSnapshot{}, nil, nil, false
	}
	snap, ch, unsub := job.subscribe()
	return snap, ch, unsub, true
}

// Cancel 取消指定任务（若已终态则返回当前快照）。
func (r *OCRRunner) Cancel(jobID string) (*OCRJobSnapshot, bool) {
	r.mu.Lock()
	job, ok := r.jobs[jobID]
	r.mu.Unlock()
	if !ok {
		return nil, false
	}
	job.mu.Lock()
	cancel := job.cancel
	terminal := job.snap.IsTerminal()
	job.mu.Unlock()
	if !terminal && cancel != nil {
		cancel()
		job.update(func(s *OCRJobSnapshot) {
			if !s.IsTerminal() {
				s.Phase = JobPhaseCanceled
				s.ETASec = 0
			}
		})
	}
	snap := job.snapshot()
	return &snap, true
}

func (r *OCRRunner) validateURL(rawURL string) error {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return errors.New("URL 格式无效")
	}
	if u.Scheme == "file" {
		return validateFileURL(rawURL)
	}
	return fetchhttp.ValidatePublicURL(rawURL)
}

func (r *OCRRunner) runJob(ctx context.Context, job *ocrJob, req OCRJobRequest) {
	start := time.Now()
	fail := func(err error) {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			job.update(func(s *OCRJobSnapshot) {
				s.Phase = JobPhaseCanceled
				s.ETASec = 0
			})
			return
		}
		slog.Warn("[Absorb] ocr job failed", "job", job.snap.JobID, "url", req.URL, "err", err)
		job.update(func(s *OCRJobSnapshot) {
			s.Phase = JobPhaseFailed
			s.Error = err.Error()
			s.ETASec = 0
		})
	}

	job.update(func(s *OCRJobSnapshot) { s.Phase = JobPhaseProbing })

	tmpDir, err := os.MkdirTemp("", "absorb-ocr-job-*")
	if err != nil {
		fail(fmt.Errorf("创建临时目录失败: %w", err))
		return
	}
	defer os.RemoveAll(tmpDir)

	// 1. 解析 PDF 本地路径与源指纹（本地文件直传路径不吃堆内存；远程下载落盘临时文件）
	pdfPath, fileHash, err := r.preparePDFFile(ctx, req.URL, tmpDir)
	if err != nil {
		fail(err)
		return
	}

	// 2. 探测页数、尺寸与打开密码状态
	info, err := r.probeInfo(ctx, pdfPath)
	if err != nil {
		fail(err)
		return
	}
	if info.Encrypted {
		fail(errors.New("文档受密码保护或已加密，暂不支持 OCR 提取"))
		return
	}
	targetPages, err := extract.ParsePageRange(req.PageRange, info.Pages)
	if err != nil {
		fail(err)
		return
	}

	// 3. 加载页级增量缓存（源指纹一致且版本匹配的页直接复用）
	cachedMap := make(map[int]*storage.DocumentOCRPage)
	pageStore, hasPageStore := r.svc.st.(OCRPageStore)
	if hasPageStore {
		if rows, lerr := pageStore.LoadDocumentOCRPages(ctx, r.svc.app, r.svc.user, req.URL); lerr == nil {
			for _, row := range rows {
				if row.FileHash == fileHash && row.OCRVersion == currentOCRVersion {
					cachedMap[row.PageNo] = row
				}
			}
		}
	}

	var todoPages []int
	cachedHit := 0
	for _, p := range targetPages {
		if !req.ForceOCR {
			if _, ok := cachedMap[p]; ok {
				cachedHit++
				continue
			}
		}
		todoPages = append(todoPages, p)
	}

	doneCount := cachedHit
	job.update(func(s *OCRJobSnapshot) {
		s.TotalPDFPages = info.Pages
		s.TotalTargetPages = len(targetPages)
		s.CachedPages = cachedHit
		s.DonePages = doneCount
		s.Percent = calcPercent(doneCount, len(targetPages))
	})

	// 4. 混合型 PDF 按页分流：先抽文本层，仅对空白/乱码页走 OCR
	var ocrTargets []int
	if req.ForceOCR {
		ocrTargets = todoPages
	} else if len(todoPages) > 0 {
		var textLayerBatch []*storage.DocumentOCRPage
		for _, span := range extract.GroupContiguousPages(todoPages) {
			if ctx.Err() != nil {
				fail(ctx.Err())
				return
			}
			got, terr := r.extractText(ctx, pdfPath, span[0], span[1])
			if terr != nil {
				for p := span[0]; p <= span[1]; p++ {
					ocrTargets = append(ocrTargets, p)
				}
				continue
			}
			for p := span[0]; p <= span[1]; p++ {
				txt := got[p]
				if extract.PageNeedsOCR(txt) {
					ocrTargets = append(ocrTargets, p)
					continue
				}
				row := &storage.DocumentOCRPage{
					URL:        req.URL,
					PageNo:     p,
					FileHash:   fileHash,
					Source:     "text_layer",
					Text:       txt,
					AvgScore:   1.0,
					OCRVersion: currentOCRVersion,
				}
				cachedMap[p] = row
				textLayerBatch = append(textLayerBatch, row)
				doneCount++
			}
		}
		if hasPageStore && len(textLayerBatch) > 0 {
			_ = pageStore.SaveDocumentOCRPages(ctx, r.svc.app, r.svc.user, req.URL, textLayerBatch)
		}
		job.update(func(s *OCRJobSnapshot) {
			s.DonePages = doneCount
			s.Percent = calcPercent(doneCount, len(targetPages))
		})
	}

	// 5. 分批渲染 + RapidOCR 逐页识别 + 每批即时落缓存（取消/中断可断点续传）
	cfg := r.runConfig()
	effDPI := extract.EffectiveDPI(cfg.DPI, info.WidthPt, info.HeightPt, cfg.MaxSidePx)
	ocrStart := time.Now()
	ocrCompleted := 0

	if len(ocrTargets) > 0 {
		batches := extract.SplitPageBatches(extract.GroupContiguousPages(ocrTargets), cfg.BatchSize)
		for _, span := range batches {
			if ctx.Err() != nil {
				fail(ctx.Err())
				return
			}
			job.update(func(s *OCRJobSnapshot) {
				s.Phase = JobPhaseRendering
				s.CurrentPage = span[0]
			})
			rendered, rerr := r.renderBatch(ctx, pdfPath, effDPI, span[0], span[1], tmpDir)
			if rerr != nil {
				fail(rerr)
				return
			}

			var batchRows []*storage.DocumentOCRPage
			for _, rp := range rendered {
				if ctx.Err() != nil {
					if hasPageStore && len(batchRows) > 0 {
						_ = pageStore.SaveDocumentOCRPages(context.Background(), r.svc.app, r.svc.user, req.URL, batchRows)
					}
					fail(ctx.Err())
					return
				}
				job.update(func(s *OCRJobSnapshot) {
					s.Phase = JobPhaseOCR
					s.CurrentPage = rp.Page
				})
				blocks, oerr := r.engine.Recognize(ctx, rp.Path)
				_ = os.Remove(rp.Path) // 识别完立刻删临时图
				if oerr != nil {
					if hasPageStore && len(batchRows) > 0 {
						_ = pageStore.SaveDocumentOCRPages(context.Background(), r.svc.app, r.svc.user, req.URL, batchRows)
					}
					fail(oerr)
					return
				}
				layout := extract.AssembleOCRLayout(blocks)
				row := &storage.DocumentOCRPage{
					URL:        req.URL,
					PageNo:     rp.Page,
					FileHash:   fileHash,
					Source:     "rapidocr",
					Text:       layout.Text,
					AvgScore:   layout.AvgScore,
					OCRVersion: currentOCRVersion,
				}
				cachedMap[rp.Page] = row
				batchRows = append(batchRows, row)
				doneCount++
				ocrCompleted++

				eta := 0
				remainingOCR := len(ocrTargets) - ocrCompleted
				if ocrCompleted > 0 && remainingOCR > 0 {
					avgPerPage := time.Since(ocrStart) / time.Duration(ocrCompleted)
					eta = int((avgPerPage * time.Duration(remainingOCR)).Seconds())
					if eta < 1 {
						eta = 1
					}
				}
				job.update(func(s *OCRJobSnapshot) {
					s.DonePages = doneCount
					s.Percent = calcPercent(doneCount, len(targetPages))
					s.ETASec = eta
				})
			}
			// 每批结束立刻写 SQLite 页缓存
			if hasPageStore && len(batchRows) > 0 {
				if serr := pageStore.SaveDocumentOCRPages(ctx, r.svc.app, r.svc.user, req.URL, batchRows); serr != nil {
					slog.Warn("[Absorb] save ocr page cache failed", "url", req.URL, "err", serr)
				}
			}
		}
	}

	// 6. 合并该文档全部已识别页（含历史补扫页）→ 后处理 → 落库 + FTS5 + Embedding
	job.update(func(s *OCRJobSnapshot) {
		s.Phase = JobPhaseIndexing
		s.ETASec = 0
	})

	allPageNos := make([]int, 0, len(cachedMap))
	for p := range cachedMap {
		allPageNos = append(allPageNos, p)
	}
	sort.Ints(allPageNos)

	pageTexts := make([]string, 0, len(allPageNos))
	for _, p := range allPageNos {
		pageTexts = append(pageTexts, cachedMap[p].Text)
	}
	joined := strings.Join(pageTexts, "\f")
	if strings.TrimSpace(joined) == "" {
		fail(errors.New("所选页范围未识别出有效文字（可能是纯空白页或纯图片无文字页）"))
		return
	}

	truncated := len(allPageNos) < info.Pages
	res := extract.FinishOCRText(ctx, req.URL, joined, nil, truncated)
	title := req.Title
	if title == "" {
		title = info.Title
	}
	base := PrepareResult{
		DocumentID: req.URL,
		URL:        req.URL,
		Title:      title,
	}
	prepRes, err := r.svc.persist(ctx, res.Content, res.ContentType, res.FinalURL, res.Truncated,
		res.Marks, res.Diagnostics, req.URL, title, start, base)
	if err != nil {
		fail(err)
		return
	}
	prepRes.TotalPages = info.Pages
	prepRes.RecognizedPages = extract.FormatPageRanges(allPageNos)
	prepRes.OCRUsed = true

	job.update(func(s *OCRJobSnapshot) {
		s.Phase = JobPhaseDone
		s.Percent = 100
		s.ETASec = 0
		s.Result = prepRes
	})
}

func (r *OCRRunner) preparePDFFile(ctx context.Context, rawURL, tmpDir string) (pdfPath, fileHash string, err error) {
	u, perr := neturl.Parse(rawURL)
	if perr != nil {
		return "", "", errors.New("URL 格式无效")
	}
	if u.Scheme == "file" {
		p, err := extract.LocalFilePath(rawURL)
		if err != nil {
			return "", "", err
		}
		fi, err := os.Stat(p)
		if err != nil {
			return "", "", fmt.Errorf("本地 PDF 不可访问: %w", err)
		}
		return p, fmt.Sprintf("local:%d:%d", fi.Size(), fi.ModTime().UnixNano()), nil
	}
	if r.deps.FetchBytes == nil {
		return "", "", errors.New("未配置远程 PDF 字节下载器")
	}
	data, err := r.deps.FetchBytes(ctx, rawURL)
	if err != nil {
		return "", "", fmt.Errorf("下载远程 PDF 失败: %w", err)
	}
	sum := sha256.Sum256(data)
	dst := filepath.Join(tmpDir, "source.pdf")
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return "", "", err
	}
	return dst, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (r *OCRRunner) probeInfo(ctx context.Context, pdfPath string) (extract.PDFInfo, error) {
	if r.deps.ProbeInfo != nil {
		return r.deps.ProbeInfo(ctx, pdfPath)
	}
	return extract.ProbePDFInfoFile(ctx, pdfPath)
}

func (r *OCRRunner) extractText(ctx context.Context, pdfPath string, first, last int) (map[int]string, error) {
	if r.deps.ExtractText != nil {
		return r.deps.ExtractText(ctx, pdfPath, first, last)
	}
	return extract.ExtractTextPagesFile(ctx, pdfPath, first, last)
}

func (r *OCRRunner) renderBatch(ctx context.Context, pdfPath string, dpi, first, last int, tmpDir string) ([]extract.RenderedPage, error) {
	if r.deps.RenderBatch != nil {
		return r.deps.RenderBatch(ctx, pdfPath, dpi, first, last, tmpDir)
	}
	return extract.RenderPageBatch(ctx, pdfPath, dpi, first, last, tmpDir)
}

func (r *OCRRunner) runConfig() OCRRunConfig {
	var cfg OCRRunConfig
	if r.deps.ConfigFn != nil {
		cfg = r.deps.ConfigFn()
	}
	if cfg.DPI <= 0 {
		cfg.DPI = extract.DefaultOCRDPI
	}
	if cfg.MaxSidePx <= 0 {
		cfg.MaxSidePx = extract.DefaultOCRMaxSidePx
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultOCRBatch
	}
	return cfg
}

func (r *OCRRunner) pruneJobsLocked() {
	now := time.Now()
	for id, j := range r.jobs {
		j.mu.Lock()
		expired := !j.finished.IsZero() && now.Sub(j.finished) > retainedJobTTL
		j.mu.Unlock()
		if expired {
			delete(r.jobs, id)
		}
	}
	if len(r.jobs) < maxRetainedJobs {
		return
	}
	// 超容量时淘汰最老的已结束任务
	var oldestID string
	var oldestTime time.Time
	for id, j := range r.jobs {
		j.mu.Lock()
		fin := j.finished
		j.mu.Unlock()
		if !fin.IsZero() && (oldestID == "" || fin.Before(oldestTime)) {
			oldestID, oldestTime = id, fin
		}
	}
	if oldestID != "" {
		delete(r.jobs, oldestID)
	}
}

func calcPercent(done, total int) int {
	if total <= 0 {
		return 0
	}
	pct := done * 100 / total
	if pct > 100 {
		return 100
	}
	return pct
}
