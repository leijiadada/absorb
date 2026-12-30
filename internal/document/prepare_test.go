package document

// Prepare 服务与 /api/page/prepare 端点测试：状态矩阵（ready/partial/失败态）、
// 落库语义（成功才落库、documentId=documents.id UUID、归属隔离）、SSRF 拦截、
// HTTP 协议行为。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document/extract"
	retriever "absorb-agent/tool/pageretriever"

	// 注册 sqlite 后端，storage.New("sqlite", …) 可用
	_ "absorb-agent/internal/store/sqlite"
)

// fakeExtractor 可编程替身：返回预置结果或错误，并可断言"未被调用"。
type fakeExtractor struct {
	res    *extract.Result
	err    error
	called int
}

func (f *fakeExtractor) Extract(ctx context.Context, url string) (*extract.Result, error) {
	f.called++
	return f.res, f.err
}

func newTestStore(t *testing.T) storage.Storage {
	t.Helper()
	st, err := storage.New("sqlite", filepath.Join(t.TempDir(), "document-test.db"))
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// 使用公网 IP 字面量避开本机 DNS 依赖（离线或代理环境均可稳定跑通）。
const testURL = "https://93.184.216.34/paper.pdf"

func TestPrepareReady(t *testing.T) {
	st := newTestStore(t)
	fx := &fakeExtractor{res: &extract.Result{
		Content: "第一段正文。\n第二段正文。", ContentType: "application/pdf", FinalURL: testURL,
	}}
	svc := NewService(st, fx, "app", "user")

	res, err := svc.Prepare(context.Background(), testURL, "研究论文")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if res.Status != extract.StatusReady || res.CharCount != len([]rune("第一段正文。\n第二段正文。")) {
		t.Fatalf("unexpected result: %+v", res)
	}
	// documentId = documents.id UUID（M0 统一身份）：非空且不再是 URL
	if res.DocumentID == "" || res.DocumentID == testURL || res.ContentType != "application/pdf" || res.Title != "研究论文" {
		t.Fatalf("metadata mismatch: %+v", res)
	}
	// 正文落库（完整正文，未注入截断）
	dc, err := st.LoadDocumentContent(context.Background(), "app", "user", testURL)
	if err != nil || dc == nil {
		t.Fatalf("load content: (%v, %v)", dc, err)
	}
	if dc.ContentText != "第一段正文。\n第二段正文。" || dc.ExtractionStatus != extract.StatusReady || dc.ContentHash == "" {
		t.Fatalf("stored content mismatch: %+v", dc)
	}
	// 按 UUID 读取（M0 新路径）与按 URL 读取同物
	dcByID, err := st.LoadDocumentContentByID(context.Background(), "app", "user", res.DocumentID)
	if err != nil || dcByID == nil || dcByID.URL != testURL || dcByID.ContentHash != dc.ContentHash {
		t.Fatalf("load by id mismatch: (%+v, %v)", dcByID, err)
	}
}

func TestPreparePartialOnlyOnFetchTruncation(t *testing.T) {
	st := newTestStore(t)
	// M0 语义修正：超 PageTextMaxLen 但获取侧未截断 → ready（全文完整落库，
	// 注入截断属上下文交付，不改变提取状态）
	long := strings.Repeat("字", retriever.PageTextMaxLen+100) // 超 30k rune
	fx := &fakeExtractor{res: &extract.Result{Content: long, ContentType: "application/pdf"}}
	svc := NewService(st, fx, "app", "user")

	res, err := svc.Prepare(context.Background(), testURL, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if res.Status != extract.StatusReady {
		t.Fatalf("long non-truncated status = %s, want ready", res.Status)
	}
	// 全文完整落库
	dc, _ := st.LoadDocumentContent(context.Background(), "app", "user", testURL)
	if dc == nil || dc.CharCount != retriever.PageTextMaxLen+100 || dc.ContentText != long {
		t.Fatalf("full text must be stored, got char_count=%d", dc.CharCount)
	}

	// 获取侧静默截断（HTML 达上限）→ partial
	fx2 := &fakeExtractor{res: &extract.Result{Content: "短文本", ContentType: "text/html", Truncated: true}}
	svc2 := NewService(st, fx2, "app", "user")
	res2, err := svc2.Prepare(context.Background(), "https://93.184.216.34/page.html", "")
	if err != nil {
		t.Fatalf("Prepare html: %v", err)
	}
	if res2.Status != extract.StatusPartial {
		t.Fatalf("truncated html status = %s, want partial", res2.Status)
	}
	dc2, _ := st.LoadDocumentContent(context.Background(), "app", "user", "https://93.184.216.34/page.html")
	if dc2 == nil || dc2.ExtractionStatus != extract.StatusPartial || !dc2.Truncated {
		t.Fatalf("partial stored mismatch: %+v", dc2)
	}
}

func TestPrepareFailureStatesNotPersisted(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	cases := []struct {
		name string
		fx   *fakeExtractor
		want string
	}{
		{"需要登录", &fakeExtractor{err: &extract.Error{Status: extract.StatusNeedsAuth, Message: "401"}}, extract.StatusNeedsAuth},
		{"超大小上限", &fakeExtractor{err: &extract.Error{Status: extract.StatusTooLarge, Message: "exceeds"}}, extract.StatusTooLarge},
		{"加密", &fakeExtractor{err: &extract.Error{Status: extract.StatusEncrypted, Message: "encrypt"}}, extract.StatusEncrypted},
		{"扫描件", &fakeExtractor{res: &extract.Result{Content: "   \n  "}}, extract.StatusNoText},
		{"未知错误归网络错误", &fakeExtractor{err: errors.New("dial tcp: timeout")}, extract.StatusNetworkError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewService(st, tc.fx, "app", "user")
			res, err := svc.Prepare(ctx, testURL, "")
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if res.Status != tc.want {
				t.Fatalf("status = %s, want %s", res.Status, tc.want)
			}
			// 失败状态不落库
			if dc, _ := st.LoadDocumentContent(ctx, "app", "user", testURL); dc != nil {
				t.Fatalf("failure state must not persist, got %+v", dc)
			}
		})
	}
}

func TestPrepareInvalidURLBlockedBeforeExtractor(t *testing.T) {
	st := newTestStore(t)
	fx := &fakeExtractor{res: &extract.Result{Content: "x"}}
	svc := NewService(st, fx, "app", "user")

	for _, u := range []string{
		"http://127.0.0.1:7788/secret",
		"http://169.254.169.254/latest/meta-data",
		"http://localhost/x",
		"file:///etc/passwd",
		"",
	} {
		res, err := svc.Prepare(context.Background(), u, "")
		if err != nil {
			t.Fatalf("Prepare(%q): %v", u, err)
		}
		if res.Status != extract.StatusInvalidURL {
			t.Fatalf("Prepare(%q) status = %s, want invalid_url", u, res.Status)
		}
	}
	if fx.called != 0 {
		t.Fatalf("extractor must not be called for blocked URLs, called=%d", fx.called)
	}
}

func TestPrepareReprepareOverwrites(t *testing.T) {
	st := newTestStore(t)
	fx := &fakeExtractor{res: &extract.Result{Content: "旧正文", ContentType: "application/pdf"}}
	svc := NewService(st, fx, "app", "user")
	if _, err := svc.Prepare(context.Background(), testURL, "标题1"); err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	fx.res = &extract.Result{Content: "新正文（重新读取）", ContentType: "application/pdf"}
	res, err := svc.Prepare(context.Background(), testURL, "标题2")
	if err != nil {
		t.Fatalf("re-prepare: %v", err)
	}
	if res.CharCount != len([]rune("新正文（重新读取）")) {
		t.Fatalf("char count = %d", res.CharCount)
	}
	dc, _ := st.LoadDocumentContent(context.Background(), "app", "user", testURL)
	if dc == nil || !strings.Contains(dc.ContentText, "重新读取") {
		t.Fatalf("content not refreshed: %+v", dc)
	}
	// 归属隔离：其他 user 查无
	if dc2, _ := st.LoadDocumentContent(context.Background(), "app", "user-b", testURL); dc2 != nil {
		t.Fatal("user isolation broken")
	}
}

func TestPagePrepareHTTP(t *testing.T) {
	st := newTestStore(t)
	fx := &fakeExtractor{res: &extract.Result{
		Content: "正文内容", ContentType: "application/pdf", FinalURL: testURL,
	}}
	svc := NewService(st, fx, "app", "user")

	mux := http.NewServeMux()
	NewAPI(svc).Register(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	do := func(method, body string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+"/api/page/prepare", strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, body, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		var buf bytes.Buffer
		buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.String()
	}

	// 正常准备：200 + 状态与 documentId（=documents.id UUID，非 URL），响应不含正文
	code, body := do("POST", `{"url":"`+testURL+`","title":"论文"}`)
	if code != 200 {
		t.Fatalf("prepare status = %d, body=%s", code, body)
	}
	if !strings.Contains(body, `"status":"ready"`) {
		t.Fatalf("response missing status: %s", body)
	}
	var prep struct {
		DocumentID string `json:"documentId"`
	}
	if err := json.Unmarshal([]byte(body), &prep); err != nil {
		t.Fatalf("parse prepare response: %v", err)
	}
	if prep.DocumentID == "" || prep.DocumentID == testURL {
		t.Fatalf("documentId should be UUID, got %q", prep.DocumentID)
	}
	if strings.Contains(body, "正文内容") {
		t.Fatal("response must not contain content text")
	}

	// 内网 URL：200 + invalid_url（产品语义而非协议错误）
	code, body = do("POST", `{"url":"http://127.0.0.1:1/x"}`)
	if code != 200 || !strings.Contains(body, `"status":"invalid_url"`) {
		t.Fatalf("ssrf case: code=%d body=%s", code, body)
	}

	// 请求体坏 JSON：400
	if code, _ := do("POST", `{bad`); code != 400 {
		t.Fatalf("bad json status = %d, want 400", code)
	}

	// OPTIONS 预检：204
	req, _ := http.NewRequest("OPTIONS", ts.URL+"/api/page/prepare", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("OPTIONS status = %d, want 204", resp.StatusCode)
	}
}

func TestPrepareRemoteNoTextAttachesScanMeta(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	// 使用公网 IP 字面量绕过离线 DNS 依赖，同时真实走过公网 SSRF 校验链路
	const remoteScanURL = "https://93.184.216.34/scan.pdf"
	rawPDF := []byte("%PDF-1.4\n%remote-scan-sample\n")
	sum := sha256.Sum256(rawPDF)
	fileHash := "sha256:" + hex.EncodeToString(sum[:])

	ps := st.(OCRPageStore)
	if err := ps.SaveDocumentOCRPages(ctx, "app", "user", remoteScanURL, []*storage.DocumentOCRPage{
		{URL: remoteScanURL, PageNo: 1, FileHash: fileHash, OCRVersion: currentOCRVersion, Text: "p1"},
		{URL: remoteScanURL, PageNo: 2, FileHash: fileHash, OCRVersion: currentOCRVersion, Text: "p2"},
		{URL: remoteScanURL, PageNo: 3, FileHash: "sha256:stale", OCRVersion: currentOCRVersion, Text: "stale"},
	}); err != nil {
		t.Fatalf("SaveDocumentOCRPages: %v", err)
	}

	fx := &fakeExtractor{err: &extract.Error{Status: extract.StatusNoText, Message: "扫描件"}}
	svc := NewService(st, fx, "app", "user").
		WithOCRInstalledFunc(func() bool { return false }).
		WithFetchBytesFunc(func(_ context.Context, _ string) ([]byte, error) { return rawPDF, nil })
	svc.probeInfo = func(_ context.Context, _ string) (extract.PDFInfo, error) {
		return extract.PDFInfo{Pages: 100}, nil
	}

	res, err := svc.Prepare(ctx, remoteScanURL, "远程扫描书")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if res.Status != extract.StatusNoText {
		t.Fatalf("status = %s, want no_text", res.Status)
	}
	if res.TotalPages != 100 {
		t.Fatalf("totalPages = %d, want 100", res.TotalPages)
	}
	if res.OCRInstalled == nil || *res.OCRInstalled {
		t.Fatalf("ocrInstalled = %v, want false", res.OCRInstalled)
	}
	if res.RecognizedPages != "1-2" {
		t.Fatalf("recognizedPages = %q, want 1-2", res.RecognizedPages)
	}

	// 空文本经 persist 兜底判为 no_text 时同样补全扫描元信息
	fxEmpty := &fakeExtractor{res: &extract.Result{Content: "   \n  ", ContentType: "application/pdf"}}
	svcEmpty := NewService(st, fxEmpty, "app", "user").
		WithOCRInstalledFunc(func() bool { return false }).
		WithFetchBytesFunc(func(_ context.Context, _ string) ([]byte, error) { return rawPDF, nil })
	svcEmpty.probeInfo = func(_ context.Context, _ string) (extract.PDFInfo, error) {
		return extract.PDFInfo{Pages: 100}, nil
	}
	resEmpty, err := svcEmpty.Prepare(ctx, remoteScanURL, "远程扫描书")
	if err != nil {
		t.Fatalf("Prepare empty: %v", err)
	}
	if resEmpty.Status != extract.StatusNoText || resEmpty.TotalPages != 100 || resEmpty.RecognizedPages != "1-2" {
		t.Fatalf("empty no_text scan meta mismatch: %+v", resEmpty)
	}

	// 下载探测失败时仍安全返回 no_text 与 ocrInstalled，不报错不匹配旧缓存
	svcFail := NewService(st, fx, "app", "user").
		WithOCRInstalledFunc(func() bool { return true }).
		WithFetchBytesFunc(func(_ context.Context, _ string) ([]byte, error) { return nil, errors.New("network") })
	res2, err := svcFail.Prepare(ctx, remoteScanURL, "远程扫描书")
	if err != nil {
		t.Fatalf("Prepare fail-probe: %v", err)
	}
	if res2.Status != extract.StatusNoText || res2.TotalPages != 0 || res2.RecognizedPages != "" {
		t.Fatalf("unexpected fallback result: %+v", res2)
	}
	if res2.OCRInstalled == nil || !*res2.OCRInstalled {
		t.Fatalf("ocrInstalled = %v, want true", res2.OCRInstalled)
	}
}
