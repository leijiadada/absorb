package sqlite

import (
	"context"
	"path/filepath"
	"testing"
)

func TestFindDocumentByURL(t *testing.T) {
	st, err := newSQLite(filepath.Join(t.TempDir(), "docs.db"))
	if err != nil {
		t.Fatalf("newSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	// 未入库 URL 返回 (nil, nil) 且不写入行
	got, err := st.FindDocumentByURL(ctx, "app", "u1", "https://example.com/missing.pdf")
	if err != nil || got != nil {
		t.Fatalf("missing url = (%+v, %v), want (nil, nil)", got, err)
	}

	doc, err := st.UpsertDocument(ctx, "app", "u1", "https://example.com/paper.pdf", "Paper")
	if err != nil {
		t.Fatalf("UpsertDocument: %v", err)
	}

	got, err = st.FindDocumentByURL(ctx, "app", "u1", "https://example.com/paper.pdf")
	if err != nil || got == nil {
		t.Fatalf("FindDocumentByURL hit = (%+v, %v)", got, err)
	}
	if got.ID != doc.ID || got.Title != "Paper" {
		t.Fatalf("got = %+v, want id=%s title=Paper", got, doc.ID)
	}

	// 跨租户隔离
	other, err := st.FindDocumentByURL(ctx, "app", "u2", "https://example.com/paper.pdf")
	if err != nil || other != nil {
		t.Fatalf("other user = (%+v, %v), want (nil, nil)", other, err)
	}
}
