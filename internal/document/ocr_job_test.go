package document

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "absorb-agent/internal/store/sqlite"
	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document/extract"
)

func boolPtr(b bool) *bool { return &b }

type fakePageOCR struct {
	calls   atomic.Int32
	delay   time.Duration
	fn      func(imagePath string) ([]extract.OCRBlock, error)
	mu      sync.Mutex
	threads []int
	order   []string
}

func (f *fakePageOCR) SetThreads(n int) {
	f.mu.Lock()
	f.threads = append(f.threads, n)
	f.mu.Unlock()
}

func (f *fakePageOCR) Recognize(ctx context.Context, imagePath string) ([]extract.OCRBlock, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.order = append(f.order, filepath.Base(imagePath))
	f.mu.Unlock()
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	if f.fn != nil {
		return f.fn(imagePath)
	}
	return []extract.OCRBlock{{
		Box:   [][2]float64{{40, 40}, {500, 40}, {500, 70}, {40, 70}},
		Text:  "扫描识别正文内容 " + filepath.Base(imagePath),
		Score: 0.95,
	}}, nil
}

func (f *fakePageOCR) Close() error { return nil }

func newTestSQLiteStore(t *testing.T) Store {
	t.Helper()
	st, err := storage.New("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.InitSchema(context.Background()); err != nil {
		t.Fatalf("InitSchema: %v", err)
	}
	return st
}

func makeFakeLocalPDF(t *testing.T) (string, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "scan.pdf")
	if err := os.WriteFile(p, []byte("%PDF-1.4\n%fake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Windows 路径为 "C:/..."，file URL 须三斜杠 "file:///C:/..."；Linux 为 "/tmp/..."，去前导斜杠同样得 "file:///tmp/..."
	return p, "file:///" + strings.TrimPrefix(filepath.ToSlash(p), "/")
}

func TestOCRRunnerIncrementalMergeAndSSE(t *testing.T) {
	st := newTestSQLiteStore(t)
	svc := NewService(st, nil, "app", "u1")
	_, fileURL := makeFakeLocalPDF(t)

	ocrEngine := &fakePageOCR{}
	runner := NewOCRRunner(svc, OCRDeps{
		PageOCR: ocrEngine,
		ProbeInfo: func(_ context.Context, _ string) (extract.PDFInfo, error) {
			return extract.PDFInfo{Pages: 10, Title: "扫描样书"}, nil
		},
		ExtractText: func(_ context.Context, _ string, first, last int) (map[int]string, error) {
			out := make(map[int]string)
			for p := first; p <= last; p++ {
				if p == 2 {
					// 第 2 页是正常文字页（验证混合型 PDF 分流跳过 OCR）
					out[p] = "第二页拥有完整的原生文字层内容，字符数超过三十个字不需要走本地OCR识别。"
				} else {
					out[p] = ""
				}
			}
			return out, nil
		},
		RenderBatch: func(_ context.Context, _ string, _ int, first, last int, tmpDir string) ([]extract.RenderedPage, error) {
			var res []extract.RenderedPage
			for p := first; p <= last; p++ {
				img := filepath.Join(tmpDir, fmt.Sprintf("p-%d.jpg", p))
				_ = os.WriteFile(img, []byte("jpg"), 0o600)
				res = append(res, extract.RenderedPage{Page: p, Path: img})
			}
			return res, nil
		},
	})
	defer runner.Close()

	mux := http.NewServeMux()
	NewAPI(svc).WithOCRRunner(runner).Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. 第一次识别 1-3 页（autoContinue=false 验证单段混合型 PDF 分流与手动增量补扫）
	submit := func(pageRange string) OCRJobSnapshot {
		body, _ := json.Marshal(OCRJobRequest{URL: fileURL, Title: "扫描样书", PageRange: pageRange, AutoContinue: boolPtr(false)})
		resp, err := http.Post(ts.URL+"/api/page/prepare/ocr", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("POST /api/page/prepare/ocr: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", resp.StatusCode)
		}
		var snap OCRJobSnapshot
		if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}

	waitSSE := func(jobID string) OCRJobSnapshot {
		resp, err := http.Get(ts.URL + "/api/page/prepare/jobs/" + jobID + "/events")
		if err != nil {
			t.Fatalf("GET events: %v", err)
		}
		defer resp.Body.Close()
		var last OCRJobSnapshot
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &last); err != nil {
					t.Fatalf("bad sse json %q: %v", line, err)
				}
			}
		}
		return last
	}

	snap1 := submit("1-3")
	done1 := waitSSE(snap1.JobID)
	if done1.Phase != JobPhaseDone || done1.Result == nil {
		t.Fatalf("job1 not done: %+v", done1)
	}
	if done1.Result.Status != extract.StatusPartial || done1.Result.RecognizedPages != "1-3" || done1.Result.TotalPages != 10 {
		t.Fatalf("job1 result unexpected: %+v", done1.Result)
	}
	if ocrEngine.calls.Load() != 2 {
		t.Fatalf("job1 OCR calls = %d, want 2 (page 2 should use text_layer)", ocrEngine.calls.Load())
	}

	// 2. 第二次增量补扫 2-5 页：第 2、3 页必须命中缓存不重扫，仅 4、5 页走 OCR；最终合并覆盖 1-5 页
	snap2 := submit("2-5")
	done2 := waitSSE(snap2.JobID)
	if done2.Phase != JobPhaseDone || done2.Result == nil {
		t.Fatalf("job2 not done: %+v", done2)
	}
	if done2.CachedPages != 2 {
		t.Fatalf("job2 CachedPages = %d, want 2", done2.CachedPages)
	}
	if ocrEngine.calls.Load() != 4 {
		t.Fatalf("total OCR calls = %d, want 4 (pages 1,3,4,5)", ocrEngine.calls.Load())
	}
	if done2.Result.RecognizedPages != "1-5" {
		t.Fatalf("merged RecognizedPages = %q, want 1-5", done2.Result.RecognizedPages)
	}
}

func TestOCRRunnerCancelAndNotInstalled(t *testing.T) {
	st := newTestSQLiteStore(t)
	svc := NewService(st, nil, "app", "u1")
	_, fileURL := makeFakeLocalPDF(t)

	// 1. 未安装 OCR 组件时拒绝提交（ErrOCRNotInstalled）
	uninstalled := NewOCRRunner(svc, OCRDeps{BinResolver: func() string { return "" }})
	defer uninstalled.Close()
	if _, err := uninstalled.Submit(OCRJobRequest{URL: fileURL, PageRange: "1-2"}); !errors.Is(err, ErrOCRNotInstalled) {
		t.Fatalf("want ErrOCRNotInstalled, got %v", err)
	}

	// 2. 运行中取消任务
	slowOCR := &fakePageOCR{delay: 500 * time.Millisecond}
	runner := NewOCRRunner(svc, OCRDeps{
		PageOCR: slowOCR,
		ProbeInfo: func(_ context.Context, _ string) (extract.PDFInfo, error) {
			return extract.PDFInfo{Pages: 10}, nil
		},
		ExtractText: func(_ context.Context, _ string, first, last int) (map[int]string, error) {
			return map[int]string{}, nil
		},
		RenderBatch: func(_ context.Context, _ string, _ int, first, last int, tmpDir string) ([]extract.RenderedPage, error) {
			var res []extract.RenderedPage
			for p := first; p <= last; p++ {
				img := filepath.Join(tmpDir, fmt.Sprintf("p-%d.jpg", p))
				_ = os.WriteFile(img, []byte("jpg"), 0o600)
				res = append(res, extract.RenderedPage{Page: p, Path: img})
			}
			return res, nil
		},
	})
	defer runner.Close()

	snap, err := runner.Submit(OCRJobRequest{URL: fileURL, PageRange: "1-8"})
	if err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	canceled, ok := runner.Cancel(snap.JobID)
	if !ok || canceled.Phase != JobPhaseCanceled {
		t.Fatalf("Cancel = (%+v, %v), want canceled", canceled, ok)
	}
}

func TestOCRScanMetaIgnoresStaleCache(t *testing.T) {
	st := newTestSQLiteStore(t)
	path, url := makeFakeLocalPDF(t)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("local:%d:%d", fi.Size(), fi.ModTime().UnixNano())
	ps := st.(OCRPageStore)
	err = ps.SaveDocumentOCRPages(context.Background(), "app", "u1", url, []*storage.DocumentOCRPage{
		{URL: url, PageNo: 1, FileHash: hash, OCRVersion: currentOCRVersion - 1, Text: "old"},
		{URL: url, PageNo: 2, FileHash: "different-file", OCRVersion: currentOCRVersion, Text: "stale"},
		{URL: url, PageNo: 3, FileHash: hash, OCRVersion: currentOCRVersion, Text: "valid"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res := &PrepareResult{}
	NewService(st, nil, "app", "u1").attachScanMeta(context.Background(), url, res)
	if res.RecognizedPages != "3" {
		t.Fatalf("recognized pages = %q, want 3", res.RecognizedPages)
	}
}

func TestOCRRunnerNonContiguousPageAlignment(t *testing.T) {
	st := newTestSQLiteStore(t)
	svc := NewService(st, nil, "app", "u1")
	_, fileURL := makeFakeLocalPDF(t)

	ocrEngine := &fakePageOCR{
		fn: func(imagePath string) ([]extract.OCRBlock, error) {
			return []extract.OCRBlock{{
				Box:   [][2]float64{{40, 40}, {500, 40}, {500, 70}, {40, 70}},
				Text:  "物理页内容:" + filepath.Base(imagePath),
				Score: 0.96,
			}}, nil
		},
	}
	runner := NewOCRRunner(svc, OCRDeps{
		PageOCR: ocrEngine,
		ProbeInfo: func(_ context.Context, _ string) (extract.PDFInfo, error) {
			return extract.PDFInfo{Pages: 10, Title: "跳页样书"}, nil
		},
		ExtractText: func(_ context.Context, _ string, first, last int) (map[int]string, error) {
			return map[int]string{}, nil
		},
		RenderBatch: func(_ context.Context, _ string, _ int, first, last int, tmpDir string) ([]extract.RenderedPage, error) {
			var res []extract.RenderedPage
			for p := first; p <= last; p++ {
				img := filepath.Join(tmpDir, fmt.Sprintf("p-%d.jpg", p))
				_ = os.WriteFile(img, []byte("jpg"), 0o600)
				res = append(res, extract.RenderedPage{Page: p, Path: img})
			}
			return res, nil
		},
	})
	defer runner.Close()

	runRange := func(rng string) OCRJobSnapshot {
		snap, err := runner.Submit(OCRJobRequest{URL: fileURL, Title: "跳页样书", PageRange: rng, AutoContinue: boolPtr(false)})
		if err != nil {
			t.Fatalf("Submit(%s): %v", rng, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			cur, ok := runner.Get(snap.JobID)
			if ok && cur.IsTerminal() {
				return *cur
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("job %s (%s) timed out", snap.JobID, rng)
		return OCRJobSnapshot{}
	}

	// 先跳扫 5-6 页，再补扫第 9 页
	done1 := runRange("5-6")
	if done1.Phase != JobPhaseDone || done1.Result == nil || done1.Result.RecognizedPages != "5-6" {
		t.Fatalf("first scan unexpected: %+v", done1)
	}
	done2 := runRange("9")
	if done2.Phase != JobPhaseDone || done2.Result == nil || done2.Result.RecognizedPages != "5-6,9" {
		t.Fatalf("second scan unexpected: %+v", done2)
	}

	dc, err := st.(storage.Storage).LoadDocumentContent(context.Background(), "app", "u1", fileURL)
	if err != nil || dc == nil {
		t.Fatalf("LoadDocumentContent: (%v, %v)", dc, err)
	}
	pages := strings.Split(dc.ContentText, "\f")
	if len(pages) != 10 {
		t.Fatalf("len(pages) = %d, want 10 (physical PDF page count)", len(pages))
	}
	for _, emptyIdx := range []int{0, 1, 2, 3, 6, 7, 9} {
		if strings.TrimSpace(pages[emptyIdx]) != "" {
			t.Fatalf("unscanned page %d should be empty, got %q", emptyIdx+1, pages[emptyIdx])
		}
	}
	if !strings.Contains(pages[4], "p-5.jpg") || !strings.Contains(pages[5], "p-6.jpg") || !strings.Contains(pages[8], "p-9.jpg") {
		t.Fatalf("aligned pages mismatch: p5=%q p6=%q p9=%q", pages[4], pages[5], pages[8])
	}
}

type countingEmbedder struct {
	calls atomic.Int32
}

func (c *countingEmbedder) Model() string { return "test-embed" }
func (c *countingEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	c.calls.Add(1)
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{0.1, 0.2}
	}
	return out, nil
}
func (c *countingEmbedder) EmbedQuery(_ context.Context, _ string) ([]float32, error) {
	return []float32{0.1, 0.2}, nil
}

func TestOCRRunnerAutoContinueThreadsCheckpointsAndPreemption(t *testing.T) {
	st := newTestSQLiteStore(t)
	emb := &countingEmbedder{}
	svc := NewService(st, nil, "app", "u1").WithEmbedder(emb)
	_, fileURL := makeFakeLocalPDF(t)

	ocrEngine := &fakePageOCR{
		fn: func(imagePath string) ([]extract.OCRBlock, error) {
			return []extract.OCRBlock{{
				Box:   [][2]float64{{40, 40}, {500, 40}, {500, 70}, {40, 70}},
				Text:  "正文 " + filepath.Base(imagePath),
				Score: 0.95,
			}}, nil
		},
	}
	runner := NewOCRRunner(svc, OCRDeps{
		PageOCR:         ocrEngine,
		CheckpointPages: 2, // 每 2 页做一次词法检查点，验证不触发额外 Embedding
		ConfigFn: func() OCRRunConfig {
			return OCRRunConfig{Threads: 4, BatchSize: 2}
		},
		ProbeInfo: func(_ context.Context, _ string) (extract.PDFInfo, error) {
			return extract.PDFInfo{Pages: 8, Title: "自动续扫样书"}, nil
		},
		ExtractText: func(_ context.Context, _ string, first, last int) (map[int]string, error) {
			return map[int]string{}, nil
		},
		RenderBatch: func(_ context.Context, _ string, _ int, first, last int, tmpDir string) ([]extract.RenderedPage, error) {
			var res []extract.RenderedPage
			for p := first; p <= last; p++ {
				img := filepath.Join(tmpDir, fmt.Sprintf("p-%d.jpg", p))
				_ = os.WriteFile(img, []byte("jpg"), 0o600)
				res = append(res, extract.RenderedPage{Page: p, Path: img})
			}
			return res, nil
		},
	})
	defer runner.Close()

	mux := http.NewServeMux()
	NewAPI(svc).WithOCRRunner(runner).Register(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 提交优先段 4-5（默认 autoContinue=true）：应按 4,5 → 6,7,8 → 1,2,3 顺序扫完全本
	body, _ := json.Marshal(OCRJobRequest{URL: fileURL, Title: "自动续扫样书", PageRange: "4-5"})
	resp, err := http.Post(ts.URL+"/api/page/prepare/ocr", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST submit: %v", err)
	}
	var initSnap OCRJobSnapshot
	_ = json.NewDecoder(resp.Body).Decode(&initSnap)
	resp.Body.Close()

	sseResp, err := http.Get(ts.URL + "/api/page/prepare/jobs/" + initSnap.JobID + "/events")
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer sseResp.Body.Close()

	var sawContinuingWithDoc bool
	var last OCRJobSnapshot
	sc := bufio.NewScanner(sseResp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var snap OCRJobSnapshot
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snap); err != nil {
			t.Fatalf("bad sse: %v", err)
		}
		if snap.Phase == JobPhaseContinuing && snap.Background && snap.Result != nil && snap.Result.DocumentID != "" {
			sawContinuingWithDoc = true
		}
		last = snap
	}

	if !sawContinuingWithDoc {
		t.Fatalf("expected continuing snapshot with ready documentId before job done")
	}
	if last.Phase != JobPhaseDone || last.Result == nil || last.Result.Status != extract.StatusReady || last.Result.RecognizedPages != "1-8" {
		t.Fatalf("final snapshot mismatch: %+v (result=%+v)", last, last.Result)
	}

	wantOrder := []string{"p-4.jpg", "p-5.jpg", "p-6.jpg", "p-7.jpg", "p-8.jpg", "p-1.jpg", "p-2.jpg", "p-3.jpg"}
	if !reflect.DeepEqual(ocrEngine.order, wantOrder) {
		t.Fatalf("scan order = %v, want %v", ocrEngine.order, wantOrder)
	}
	wantThreads := []int{4, 2}
	if !reflect.DeepEqual(ocrEngine.threads, wantThreads) {
		t.Fatalf("thread transitions = %v, want %v (fg=4 -> bg=2)", ocrEngine.threads, wantThreads)
	}
	// Embedding 只应在优先段完成(1) + 全本终态(1) 共调用 2 次，中间 2 页检查点不得触发云端向量化
	if emb.calls.Load() != 2 {
		t.Fatalf("embedder calls = %d, want 2 (priority + final only)", emb.calls.Load())
	}

	// 验证同文档插队抢占 + GET /api/page/prepare/jobs?url=...
	slowEngine := &fakePageOCR{delay: 80 * time.Millisecond}
	_, fileURL2 := makeFakeLocalPDF(t)
	runner2 := NewOCRRunner(svc, OCRDeps{
		PageOCR: slowEngine,
		ConfigFn: func() OCRRunConfig {
			return OCRRunConfig{Threads: 4, BatchSize: 2}
		},
		ProbeInfo: func(_ context.Context, _ string) (extract.PDFInfo, error) {
			return extract.PDFInfo{Pages: 6, Title: "插队样书"}, nil
		},
		ExtractText: func(_ context.Context, _ string, first, last int) (map[int]string, error) {
			return map[int]string{}, nil
		},
		RenderBatch: func(_ context.Context, _ string, _ int, first, last int, tmpDir string) ([]extract.RenderedPage, error) {
			var res []extract.RenderedPage
			for p := first; p <= last; p++ {
				img := filepath.Join(tmpDir, fmt.Sprintf("p-%d.jpg", p))
				_ = os.WriteFile(img, []byte("jpg"), 0o600)
				res = append(res, extract.RenderedPage{Page: p, Path: img})
			}
			return res, nil
		},
	})
	defer runner2.Close()

	mux2 := http.NewServeMux()
	NewAPI(svc).WithOCRRunner(runner2).Register(mux2)
	ts2 := httptest.NewServer(mux2)
	defer ts2.Close()

	j1, err := runner2.Submit(OCRJobRequest{URL: fileURL2, Title: "插队样书", PageRange: "1-2"})
	if err != nil {
		t.Fatalf("Submit j1: %v", err)
	}
	// 查活跃接口应返回 j1
	activeResp, err := http.Get(ts2.URL + "/api/page/prepare/jobs?url=" + fileURL2)
	if err != nil {
		t.Fatalf("GET active job: %v", err)
	}
	var activePayload struct {
		Active bool            `json:"active"`
		Job    *OCRJobSnapshot `json:"job"`
	}
	_ = json.NewDecoder(activeResp.Body).Decode(&activePayload)
	activeResp.Body.Close()
	if !activePayload.Active || activePayload.Job == nil || activePayload.Job.JobID != j1.JobID {
		t.Fatalf("active lookup mismatch: %+v", activePayload)
	}

	// 插队提交 5-6：旧任务 j1 应被取消，j2 最终扫完全本 1-6
	j2, err := runner2.Submit(OCRJobRequest{URL: fileURL2, Title: "插队样书", PageRange: "5-6"})
	if err != nil {
		t.Fatalf("Submit j2: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := runner2.Get(j2.JobID)
		if ok && cur.IsTerminal() {
			if cur.Phase != JobPhaseDone || cur.Result == nil || cur.Result.RecognizedPages != "1-6" {
				t.Fatalf("preempting job j2 unexpected: %+v", cur)
			}
			prev, _ := runner2.Get(j1.JobID)
			if prev == nil || prev.Phase != JobPhaseCanceled {
				t.Fatalf("old job j1 should be canceled, got: %+v", prev)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("j2 timed out")
}
