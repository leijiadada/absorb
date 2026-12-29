package sqlite

import (
	"context"
	"testing"

	"absorb-agent/internal/store/storage"
)

func TestDocumentOCRPagesSaveAndLoad(t *testing.T) {
	st, _ := openStore(t, "ocr_pages.db")
	ctx := context.Background()
	if err := st.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema: %v", err)
	}
	url := "file:///D:/books/scan.pdf"

	// 初始为空
	got, err := st.LoadDocumentOCRPages(ctx, "app", "u1", url)
	if err != nil || len(got) != 0 {
		t.Fatalf("initial load = (%v, %v), want empty", got, err)
	}

	// 写入两批乱序页，验证按 page_no 升序回读及冲突覆盖
	err = st.SaveDocumentOCRPages(ctx, "app", "u1", url, []*storage.DocumentOCRPage{
		{PageNo: 18, FileHash: "h1", Source: "rapidocr", Text: "page 18 v1", AvgScore: 0.91, OCRVersion: 1},
		{PageNo: 2, FileHash: "h1", Source: "text_layer", Text: "page 2", AvgScore: 1.0, OCRVersion: 1},
	})
	if err != nil {
		t.Fatalf("SaveDocumentOCRPages batch 1: %v", err)
	}
	err = st.SaveDocumentOCRPages(ctx, "app", "u1", url, []*storage.DocumentOCRPage{
		{PageNo: 18, FileHash: "h1", Source: "rapidocr", Text: "page 18 v2", AvgScore: 0.95, OCRVersion: 2},
		{PageNo: 17, FileHash: "h1", Source: "rapidocr", Text: "page 17", AvgScore: 0.92, OCRVersion: 2},
	})
	if err != nil {
		t.Fatalf("SaveDocumentOCRPages batch 2: %v", err)
	}

	got, err = st.LoadDocumentOCRPages(ctx, "app", "u1", url)
	if err != nil {
		t.Fatalf("LoadDocumentOCRPages: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if got[0].PageNo != 2 || got[1].PageNo != 17 || got[2].PageNo != 18 || got[2].Text != "page 18 v2" {
		t.Fatalf("unexpected pages: %+v %+v %+v", got[0], got[1], got[2])
	}
}
