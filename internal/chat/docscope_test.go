package chat

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"absorb-agent/internal/kind"
	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
	searchdoc "absorb-agent/tool/search_document"
)

func TestResolveDocScopeByURL_AndReadPagesRecovery(t *testing.T) {
	svc, err := store.NewSessionService(filepath.Join(t.TempDir(), "session.db"))
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()

	const pdfURL = "https://example.com/guide.pdf"
	doc, err := svc.Storage().UpsertDocument(ctx, AppName, UserID, pdfURL, "Guide PDF")
	if err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}
	if err := svc.Storage().SaveDocumentContent(ctx, AppName, UserID, &storage.DocumentContent{
		URL:              pdfURL,
		ContentText:      "第一页正文内容\f第二页正文内容",
		CharCount:        15,
		ContentType:      "application/pdf",
		ExtractionStatus: "ready",
	}); err != nil {
		t.Fatalf("SaveDocumentContent: %v", err)
	}

	// 普通网页与空 URL 返回 nil
	if got := resolveDocScopeByURL(ctx, svc, AppName, UserID, ""); got != nil {
		t.Fatalf("empty url should return nil, got %v", got)
	}
	if got := resolveDocScopeByURL(ctx, svc, AppName, UserID, "https://example.com/blog"); got != nil {
		t.Fatalf("non-document url should return nil, got %v", got)
	}

	// 已入库 PDF URL 恢复单文档锚定
	scope := resolveDocScopeByURL(ctx, svc, AppName, UserID, pdfURL)
	if len(scope) != 1 || scope[0] != doc.ID {
		t.Fatalf("resolveDocScopeByURL = %v, want [%s]", scope, doc.ID)
	}

	// 验证恢复后的 docScope 可支持 search_document 读页模式（未恢复传 nil 时会报错）
	sdTool := searchdoc.NewSearchDocumentTool()
	args := []byte(`{"start_page":1,"page_count":1}`)

	nilCtx := injectToolState(ctx, svc, AppName, UserID, "s1", kind.ScopeGeneral, "", nil)
	resNil, err := sdTool.Call(nilCtx, args)
	if err != nil {
		t.Fatalf("Call(nil scope): %v", err)
	}
	bNil, _ := json.Marshal(resNil)
	if !strings.Contains(string(bNil), "读页需要先锚定文档") {
		t.Fatalf("nil docScope should fail read_pages, got %s", bNil)
	}

	okCtx := injectToolState(ctx, svc, AppName, UserID, "s1", kind.ScopeGeneral, "", scope)
	resOK, err := sdTool.Call(okCtx, args)
	if err != nil {
		t.Fatalf("Call(recovered scope): %v", err)
	}
	bOK, _ := json.Marshal(resOK)
	if !strings.Contains(string(bOK), "第一页正文内容") {
		t.Fatalf("recovered docScope should read page 1, got %s", bOK)
	}
}
