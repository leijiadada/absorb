package extract

// pdftotextBin 捆绑运行时探测的单测：runtime/poppler 目录形态、候选顺序、
// 环境变量清场。PATH 兜底分支依赖测试机环境，不做断言（仅保证不 panic）。

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPdftotextBinBundledLookup(t *testing.T) {
	t.Setenv("ABSORB_PDFTOTEXT", "") // 清除环境变量，专测捆绑探测
	name := "pdftotext"
	if runtime.GOOS == "windows" {
		name = "pdftotext.exe"
	}
	missDir := t.TempDir()
	hitDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(hitDir, "runtime", "poppler"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(hitDir, "runtime", "poppler", name)
	if err := os.WriteFile(bin, []byte(""), 0o755); err != nil {
		t.Fatal(err)
	}
	// 命中顺序：exe 目录 → 工作目录；第一个候选落空、第二个命中
	if got := pdftotextBinIn([]string{missDir, hitDir}); got != bin {
		t.Fatalf("got %q want %q", got, bin)
	}
	if got := pdftotextBinIn([]string{missDir}); got != "" && got == bin {
		t.Fatalf("落空候选不应命中捆绑路径: %q", got)
	}
	_ = pdftotextBinIn([]string{t.TempDir()}) // PATH 兜底分支仅执行不断言
}

// TestLocalFilePath file:// URL → 本地路径转换的全分支：合法盘符/percent
// 解码、UNC 拒绝、非 file scheme 拒绝、缺路径拒绝。
func TestLocalFilePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		for raw, want := range map[string]string{
			"file:///D:/lj/x.pdf":                             `D:\lj\x.pdf`,
			"file:///D:/lj/%E7%94%B5%E5%AD%90%E4%B9%A6/x.pdf": `D:\lj\电子书\x.pdf`, // percent 解码
			"  file:///D:/lj/x.pdf  ":                         `D:\lj\x.pdf`,     // 首尾空白容忍
		} {
			got, err := LocalFilePath(raw)
			if err != nil || got != want {
				t.Fatalf("LocalFilePath(%q) = (%q, %v), want %q", raw, got, err, want)
			}
		}
		// Windows 下 /relative 剥前导斜杠后非绝对，拒绝
		if _, err := LocalFilePath("file:///relative/x.pdf"); err == nil {
			t.Fatal("windows relative path should fail")
		}
	} else {
		got, err := LocalFilePath("file:///tmp/x.pdf")
		if err != nil || got != "/tmp/x.pdf" {
			t.Fatalf("unix abs = (%q, %v)", got, err)
		}
	}
	for raw, why := range map[string]string{
		"file://server/share/x.pdf": "UNC",    // 网络共享语义
		"http://example.com/x.pdf":  "scheme", // 非 file
		"file:///":                  "空路径",
		"":                          "空串",
	} {
		if _, err := LocalFilePath(raw); err == nil {
			t.Fatalf("%q 应拒绝（%s）", raw, why)
		}
	}
}

// TestLocalFilePathWindowsUNCBypass 跨平台验证 Windows 语义下的 UNC/SMB 绕过防护：
// file://///host/share、file:///%5C%5Chost/share、设备路径等必须全部拒绝。
func TestLocalFilePathWindowsUNCBypass(t *testing.T) {
	got, err := localFilePathForOS("file:///D:/lj/book.pdf", "windows")
	if err != nil || got != `D:\lj\book.pdf` {
		t.Fatalf("valid windows file URL = (%q, %v), want D:\\lj\\book.pdf", got, err)
	}
	for raw, why := range map[string]string{
		"file://///host/share/a.pdf":         "multi-slash UNC",
		"file:////host/share/a.pdf":          "quad-slash UNC",
		"file:///%5C%5Chost/share/a.pdf":     "encoded backslash UNC",
		"file:///%5C%5C%3F%5CC:/a.pdf":       "device path",
		"file:///C:/dir/%5Csub/a.pdf":        "embedded backslash",
		"file:///relative/a.pdf":             "missing drive letter",
		"file:///1:/bad/a.pdf":               "non-alpha drive",
		"file://server/share/a.pdf":          "host UNC",
	} {
		if p, err := localFilePathForOS(raw, "windows"); err == nil {
			t.Fatalf("windows should reject %q (%s), got %q", raw, why, p)
		}
	}
}
