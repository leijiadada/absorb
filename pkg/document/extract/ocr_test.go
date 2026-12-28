package extract

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseAndFormatPageRanges(t *testing.T) {
	got, err := ParsePageRange("1-3, 17-19, 2, 999", 50)
	if err != nil {
		t.Fatalf("ParsePageRange err: %v", err)
	}
	want := []int{1, 2, 3, 17, 18, 19}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if formatted := FormatPageRanges([]int{19, 17, 18, 1, 3, 2, 10}); formatted != "1-3,10,17-19" {
		t.Fatalf("FormatPageRanges = %q, want 1-3,10,17-19", formatted)
	}
}

func TestWatermarkTextNeedsOCR(t *testing.T) {
	for _, text := range []string{
		"PDF电子书下载 http://downloads.example.com/very-long-book-download-address",
		"我的博客 https://book.example.com/some-long-path-for-the-reader",
		"PDF下载 www.example.com/a-long-download-path-for-the-book",
	} {
		if !PageNeedsOCR(text) {
			t.Fatalf("URL watermark treated as body text: %q", text)
		}
		if !sparseWatermarkText(strings.Repeat(text+"\f", 20)) {
			t.Fatal("watermark-only scanned book not detected")
		}
	}
	body := "网络通信使用协议约定数据的格式和顺序，传输层负责端到端的数据传输与确认，以及错误恢复。"
	if PageNeedsOCR(body + " https://example.com") {
		t.Fatal("real text containing a URL should use its text layer")
	}
	if PageNeedsOCR("参考https://example.com/doc的说明，" + body) {
		t.Fatal("URL followed directly by CJK prose without space should not swallow body text")
	}
	for _, text := range []string{"short native text", "https://example.com", "a\fb\fc", "https://example.com\f" + body + "\f"} {
		if sparseWatermarkText(text) {
			t.Fatalf("valid or short native document rejected: %q", text)
		}
	}

	// 远程 PDF 路径（Extract）同样拒绝仅含逐页 URL 水印的文字层，返回 no_text 以触发扫描件引导。
	watermarkPDF := strings.Repeat("PDF电子书下载 https://book.example.com/download-book\f", 5)
	ext := NewPDFExtractor(stubPrimaryFetch{
		doc: &PrimaryDoc{
			Content:     watermarkPDF,
			ContentType: "application/pdf",
			FinalURL:    "https://example.com/scan.pdf",
		},
	})
	_, err := ext.Extract(context.Background(), "https://example.com/scan.pdf")
	var ee *Error
	if err == nil || !errors.As(err, &ee) || ee.Status != StatusNoText {
		t.Fatalf("remote watermark PDF Extract err = %v, want StatusNoText", err)
	}
}

type stubPrimaryFetch struct {
	doc *PrimaryDoc
}

func (s stubPrimaryFetch) Fetch(context.Context, string) (*PrimaryDoc, error) { return s.doc, nil }
func (s stubPrimaryFetch) FetchBytes(context.Context, string) ([]byte, error) { return nil, nil }

func TestEffectiveDPI(t *testing.T) {
	// 15.33in 虚大页在 maxSide=2200 下收敛到 143 DPI
	if got := EffectiveDPI(180, 743.8, 1103.7, 2200); got != 143 {
		t.Fatalf("EffectiveDPI = %d, want 143", got)
	}
	// 标准 A4 保持 180 DPI
	if got := EffectiveDPI(180, 595.3, 841.9, 2200); got != 180 {
		t.Fatalf("EffectiveDPI A4 = %d, want 180", got)
	}
}

func TestAssembleOCRLayoutTOCAndSidebar(t *testing.T) {
	mk := func(x1, y1, x2, y2 float64, txt string) OCRBlock {
		return OCRBlock{
			Box:   [][2]float64{{x1, y1}, {x2, y1}, {x2, y2}, {x1, y2}},
			Text:  txt,
			Score: 0.94,
		}
	}
	// 1. 目录页不误判双栏
	toc := []OCRBlock{
		mk(80, 100, 320, 124, "3.4 索引片段扫描"), mk(890, 100, 930, 124, "72"),
		mk(80, 140, 360, 164, "3.5 宽索引扫描"), mk(890, 140, 930, 164, "76"),
		mk(60, 190, 620, 216, "第4章 设计最佳索引"), mk(890, 190, 930, 216, "85"),
		mk(80, 235, 340, 259, "4.1 三星索引定义"), mk(890, 235, 930, 259, "86"),
		mk(80, 275, 350, 299, "4.2 第一颗星"), mk(890, 275, 930, 299, "88"),
		mk(80, 315, 360, 339, "4.3 第二颗星"), mk(890, 315, 930, 339, "92"),
	}
	res := AssembleOCRLayout(toc)
	if res.LayoutMode != "single" {
		t.Fatalf("TOC layout = %q, want single", res.LayoutMode)
	}
	if !strings.Contains(res.Text, "第4章 设计最佳索引 85") {
		t.Fatalf("TOC line split: %s", res.Text)
	}

	// 2. 左侧注释栏 + 右侧架构图与正文（图解TCP/IP 形态）
	sidebar := []OCRBlock{
		mk(90, 120, 210, 142, "图 1.24"),
		mk(90, 148, 220, 170, "会话层工作"),
		mk(90, 420, 210, 442, "▼指通信连接。"),
		mk(90, 740, 250, 762, "▼此处请注意，会话层负责决"),
		mk(340, 140, 410, 160, "应用层"), mk(680, 140, 750, 160, "应用层"),
		mk(340, 170, 410, 190, "表示层"), mk(680, 170, 750, 190, "表示层"),
		mk(340, 200, 410, 220, "会话层"), mk(680, 200, 750, 220, "会话层"),
		mk(275, 380, 910, 404, "下面我们来分析两端主机的会话层如何进行数据交互。"),
		mk(275, 420, 910, 444, "假定用户A新建了五封电子邮件准备发给用户B进行测试。"),
		mk(275, 460, 910, 484, "例如可以每发一封邮件时建立一次连接并随后断开连接。"),
		mk(275, 500, 910, 524, "会话层在其收到的数据前端附加首部信息以标识会话。"),
		mk(275, 740, 910, 764, "如上进行建立连接或断开连接的处理创建逻辑上的通信。"),
	}
	sres := AssembleOCRLayout(sidebar)
	if sres.LayoutMode != "left_sidebar" {
		t.Fatalf("sidebar layout = %q, want left_sidebar", sres.LayoutMode)
	}
	if strings.Index(sres.Text, "▼此处请注意") < strings.Index(sres.Text, "创建逻辑上的通信") {
		t.Fatalf("expected main body before sidebar:\n%s", sres.Text)
	}
	// 验证侧栏注释绝未横向撕裂右侧正文
	if strings.Contains(sres.Text, "▼指通信连接。 假定用户A") || strings.Contains(sres.Text, "负责决 如上") {
		t.Fatalf("sidebar leaked into body lines:\n%s", sres.Text)
	}

	// 3. 三栏排版（杂志/报纸，GapTree 递归两次垂直切分）
	threeCol := []OCRBlock{
		mk(20, 100, 260, 124, "第一栏第一行正文内容"), mk(20, 134, 260, 158, "第一栏第二行正文内容"), mk(20, 168, 260, 192, "第一栏第三行正文内容"),
		mk(320, 100, 560, 124, "第二栏第一行正文内容"), mk(320, 134, 560, 158, "第二栏第二行正文内容"), mk(320, 168, 560, 192, "第二栏第三行正文内容"),
		mk(620, 100, 860, 124, "第三栏第一行正文内容"), mk(620, 134, 860, 158, "第三栏第二行正文内容"), mk(620, 168, 860, 192, "第三栏第三行正文内容"),
	}
	tres := AssembleOCRLayout(threeCol)
	if tres.LayoutMode != "multi_column" {
		t.Fatalf("3-col layout = %q, want multi_column", tres.LayoutMode)
	}
	i1 := strings.Index(tres.Text, "第一栏第三行")
	i2 := strings.Index(tres.Text, "第二栏第一行")
	i3 := strings.Index(tres.Text, "第三栏第一行")
	if !(i1 >= 0 && i1 < i2 && i2 < i3) {
		t.Fatalf("3-col reading order broken:\n%s", tres.Text)
	}

	// 4. 顶部图文并排 + 下部通栏正文（大话数据结构第 42 页形态）
	wrapped := []OCRBlock{
		mk(60, 100, 420, 124, "像马里奥开始只有两种操作"),
		mk(60, 134, 420, 158, "走和跳后来发现需要打子弹"),
		mk(60, 168, 420, 192, "按住打子弹键前进就会跑"),
		mk(500, 100, 880, 124, "MARIO 000000 WORLD 1-1"),
		mk(500, 140, 880, 164, "TIME 913 STAGE DEMO"),
		mk(60, 260, 880, 284, "实际上抽象数据类型体现了问题分解和信息隐藏的特性。"),
		mk(60, 294, 880, 318, "把实际生活中的问题分解为多个规模小且容易处理的问题。"),
	}
	wres := AssembleOCRLayout(wrapped)
	if strings.Contains(wres.Text, "两种操作 MARIO") {
		t.Fatalf("top text and side image were interleaved:\n%s", wres.Text)
	}
	if strings.Index(wres.Text, "按住打子弹键") > strings.Index(wres.Text, "实际上抽象数据类型") {
		t.Fatalf("wrapped section order broken:\n%s", wres.Text)
	}
}

// TestHelperMockRapidOCRPool 供 TestRapidOCRPoolLifecycle 拉起的真实子进程桩。
func TestHelperMockRapidOCRPool(t *testing.T) {
	if os.Getenv("ABSORB_MOCK_RAPIDOCR_POOL") != "1" {
		return
	}
	fmt.Println("OCR init completed.")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "exit" {
			os.Exit(0)
		}
		var req map[string]string
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			fmt.Println(`{"code":200,"data":"bad json"}`)
			continue
		}
		if strings.Contains(req["image_path"], "blank") {
			fmt.Println(`{"code":101,"data":"No text found"}`)
			continue
		}
		fmt.Println(`{"code":100,"data":[{"box":[[0,0],[120,0],[120,24],[0,24]],"score":0.97,"text":"\u626b\u63cf\u9875\u6b63\u6587"}]}`)
	}
	os.Exit(0)
}

func TestRapidOCRPoolLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ABSORB_MOCK_RAPIDOCR_POOL", "1")
	pool := NewRapidOCRPool(RapidOCRPoolConfig{
		BinResolver:        func() string { return exe },
		IdleTimeout:        150 * time.Millisecond,
		MaxPagesPerProcess: 2, // 第 3 次调用触发主动回收重启
		customArgs:         []string{"-test.run=^TestHelperMockRapidOCRPool$"},
	})
	defer pool.Close()

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		blocks, err := pool.Recognize(ctx, fmt.Sprintf("D:/tmp/p%d.jpg", i))
		if err != nil || len(blocks) != 1 || blocks[0].Text != "扫描页正文" {
			t.Fatalf("call %d got (%+v, %v)", i, blocks, err)
		}
	}
	blank, err := pool.Recognize(ctx, "D:/tmp/blank.jpg")
	if err != nil || len(blank) != 0 {
		t.Fatalf("blank got (%+v, %v)", blank, err)
	}
	// 等待空闲自动回收生效
	time.Sleep(250 * time.Millisecond)
	pool.mu.Lock()
	reclaimed := pool.worker == nil
	pool.mu.Unlock()
	if !reclaimed {
		t.Fatalf("expected worker to be reclaimed after idle timeout")
	}
}

func TestRapidOCRPoolSetThreads(t *testing.T) {
	pool := NewRapidOCRPool(RapidOCRPoolConfig{NumThreads: 4})
	defer pool.Close()
	if got := pool.Threads(); got != 4 {
		t.Fatalf("initial threads = %d, want 4", got)
	}
	pool.SetThreads(2)
	if got := pool.Threads(); got != 2 {
		t.Fatalf("after SetThreads(2) = %d, want 2", got)
	}
	pool.SetThreads(0)
	if got := pool.Threads(); got < 1 {
		t.Fatalf("after SetThreads(0) = %d, want >= 1", got)
	}
}
