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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "absorb-agent/internal/store/sqlite"
	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document/extract"
)

type fakePageOCR struct {
	calls atomic.Int32
	delay time.Duration
	fn    func(imagePath string) ([]extract.OCRBlock, error)
}

func (f *fakePageOCR) Recognize(ctx context.Context, imagePath string) ([]extract.OCRBlock, error) {
	f.calls.Add(1)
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

	// 1. 第一次识别 1-3 页（其中第 2 页走文本层，仅 1、3 页走 OCR）
	submit := func(pageRange string) OCRJobSnapshot {
		body, _ := json.Marshal(OCRJobRequest{URL: fileURL, Title: "扫描样书", PageRange: pageRange})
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
