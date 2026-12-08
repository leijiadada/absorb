package extract

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtractLocalSizeGate 本地读取闸门：超限拒绝并落到 too_large 状态，
// 不触发 ReadFile。
func TestExtractLocalSizeGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.pdf")
	if err := os.WriteFile(path, []byte("%PDF-oversize"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := maxLocalPDFBytes
	maxLocalPDFBytes = 4 // 临时收紧
	defer func() { maxLocalPDFBytes = orig }()

	_, err := NewPDFExtractor(nil).ExtractLocal(context.Background(), "file:///"+filepath.ToSlash(path))
	var pe *Error
	if err == nil || !errors.As(err, &pe) || pe.Status != StatusTooLarge {
		t.Fatalf("err = %v, want extract.Error(Status=too_large)", err)
	}
}

// minimalFixturePath 仓库根向上探测 testdata/minimal.pdf。
func minimalFixturePath(t *testing.T) string {
	t.Helper()
	return filepath.Join("testdata", "minimal.pdf")
}

// TestMinimalFixtureExists fixture 静态自检：合法 PDF 头 + ASCII 正文占位。
// 真提取验证在 TestPopplerTextMinimal（依赖 pdftotext）。
func TestMinimalFixtureExists(t *testing.T) {
	data, err := os.ReadFile(minimalFixturePath(t))
	if err != nil {
		t.Fatalf("fixture missing: %v", err)
	}
	if !strings.HasPrefix(string(data), "%PDF-1.4") {
		t.Fatal("not a PDF 1.4 header")
	}
	if !strings.Contains(string(data), "minimal fixture text") {
		t.Fatal("fixture content marker missing")
	}
}
