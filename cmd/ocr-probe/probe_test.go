package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParsePageRange(t *testing.T) {
	tests := []struct {
		spec    string
		max     int
		want    []int
		wantErr bool
	}{
		{"1-3", 10, []int{1, 2, 3}, false},
		{"1,3,7-9", 10, []int{1, 3, 7, 8, 9}, false},
		{"all", 4, []int{1, 2, 3, 4}, false},
		{"8-15", 10, []int{8, 9, 10}, false},
		{"3,1,2-3", 5, []int{1, 2, 3}, false},
		{"5-2", 10, nil, true},
		{"0", 10, nil, true},
		{"20-25", 10, nil, true},
	}
	for _, tc := range tests {
		got, err := parsePageRange(tc.spec, tc.max)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parsePageRange(%q, %d) = %v, want error", tc.spec, tc.max, got)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parsePageRange(%q, %d) = (%v, %v), want %v", tc.spec, tc.max, got, err, tc.want)
		}
	}
}

func TestSplitBatches(t *testing.T) {
	spans := groupContiguous([]int{1, 2, 3, 4, 5, 10, 11})
	got := splitBatches(spans, 2)
	want := [][2]int{{1, 2}, {3, 4}, {5, 5}, {10, 11}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("splitBatches = %v, want %v", got, want)
	}
}

func TestParsePDFInfoOutput(t *testing.T) {
	raw := "Title:          现代操作系统\r\nPages:          420\r\nEncrypted:      no\r\n"
	info, err := parsePDFInfoOutput(raw)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if info.Pages != 420 || info.Encrypted || info.Title != "现代操作系统" {
		t.Fatalf("got %+v", info)
	}

	encRaw := "Pages: 12\nEncrypted: yes (print:yes copy:no)\n"
	encInfo, err := parsePDFInfoOutput(encRaw)
	if err != nil || !encInfo.Encrypted || encInfo.Pages != 12 {
		t.Fatalf("encrypted parse failed: %+v, err=%v", encInfo, err)
	}
}

func TestEncodeImagePathRequestASCII(t *testing.T) {
	req := encodeImagePathRequest(`D:\电子书\test 1.png`)
	// 确认输出严格纯 ASCII（避免 Windows 代码页乱码）
	for i := 0; i < len(req); i++ {
		if req[i] > 0x7E {
			t.Fatalf("request contains non-ASCII byte at %d: %q", i, req)
		}
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(req), &m); err != nil {
		t.Fatalf("invalid JSON %q: %v", req, err)
	}
	if !strings.Contains(m["image_path"], "电子书") {
		t.Fatalf("decoded path lost CJK: %q", m["image_path"])
	}
}

func TestParseRapidOCRLine(t *testing.T) {
	okLine := `{"code":100,"data":[{"box":[[10,20],[100,20],[100,40],[10,40]],"score":0.98,"text":"\u64cd\u4f5c\u7cfb\u7edf"}]}`
	blocks, err := parseRapidOCRLine(okLine)
	if err != nil || len(blocks) != 1 || blocks[0].Text != "操作系统" {
		t.Fatalf("code=100 got (%+v, %v)", blocks, err)
	}

	blankLine := `{"code":101,"data":"No text found in image."}`
	blocks, err = parseRapidOCRLine(blankLine)
	if err != nil || len(blocks) != 0 {
		t.Fatalf("code=101 should return empty without err, got (%+v, %v)", blocks, err)
	}

	errLine := `{"code":200,"data":"Image path does not exist."}`
	if _, err := parseRapidOCRLine(errLine); err == nil {
		t.Fatalf("code=200 want error")
	}
}

func TestAssemblePageLayoutDoubleColumn(t *testing.T) {
	// 构造通栏标题 + 上半双栏 + 中部通栏小节标题 + 下半双栏，故意打乱输入顺序
	mkBox := func(x1, y1, x2, y2 float64, txt string) OCRBlock {
		return OCRBlock{
			Box:   [][2]float64{{x1, y1}, {x2, y1}, {x2, y2}, {x1, y2}},
			Text:  txt,
			Score: 0.95,
		}
	}
	blocks := []OCRBlock{
		mkBox(560, 200, 960, 224, "Right column paragraph line one"),
		mkBox(40, 200, 440, 224, "Left column paragraph line one"),
		mkBox(200, 80, 800, 110, "Paper Title Across Columns"),
		mkBox(560, 240, 960, 264, "Right column paragraph line two"),
		mkBox(40, 240, 440, 264, "Left column paragraph line two"),
		mkBox(560, 280, 960, 304, "Right column paragraph line three"),
		mkBox(40, 280, 440, 304, "Left column paragraph line three"),
		// 中部跨栏标题：必须留在中段，不能被挪到页尾
		mkBox(180, 340, 820, 368, "Section 2 Mid-Page Spanning Heading"),
		mkBox(560, 400, 960, 424, "Lower right line one text"),
		mkBox(40, 400, 440, 424, "Lower left line one text"),
		mkBox(560, 440, 960, 464, "Lower right line two text"),
		mkBox(40, 440, 440, 464, "Lower left line two text"),
		// 低置信度单字噪点应被过滤
		{Box: [][2]float64{{5, 5}, {15, 5}, {15, 15}, {5, 15}}, Text: ".", Score: 0.2},
	}
	res := assemblePageLayout(blocks)
	if !res.DoubleColumn {
		t.Fatalf("expected DoubleColumn=true, got false; text=%q", res.Text)
	}
	if res.DroppedNoise != 1 {
		t.Fatalf("DroppedNoise=%d, want 1", res.DroppedNoise)
	}
	// 验证阅读序：顶标题 -> 上左 -> 上右 -> 中部跨栏标题 -> 下左 -> 下右
	order := []string{
		"Paper Title Across Columns",
		"Left column paragraph line three",
		"Right column paragraph line one",
		"Section 2 Mid-Page Spanning Heading",
		"Lower left line two text",
		"Lower right line one text",
	}
	prev := -1
	for _, s := range order {
		idx := strings.Index(res.Text, s)
		if idx <= prev {
			t.Fatalf("wrong double-column reading order at %q (idx=%d prev=%d):\n%s", s, idx, prev, res.Text)
		}
		prev = idx
	}
}

func TestAssemblePageLayoutTOCNotDoubleColumn(t *testing.T) {
	// 模拟真实扫描书第 18 页目录：左侧目录条目 + 右侧对齐页码 + 少量超长目录条目跨过中线
	mkBox := func(x1, y1, x2, y2 float64, txt string) OCRBlock {
		return OCRBlock{
			Box:   [][2]float64{{x1, y1}, {x2, y1}, {x2, y2}, {x1, y2}},
			Text:  txt,
			Score: 0.93,
		}
	}
	blocks := []OCRBlock{
		mkBox(80, 100, 320, 124, "3.4 索引片段扫描"), mkBox(890, 100, 930, 124, "72"),
		mkBox(80, 140, 360, 164, "3.5 宽索引与仅索引扫描"), mkBox(890, 140, 930, 164, "76"),
		mkBox(80, 180, 680, 204, "3.6 一个特别长的跨过页面中线的目录条目示例说明"), mkBox(890, 180, 930, 204, "81"),
		mkBox(60, 230, 620, 256, "第4章 设计最佳索引的通用方法"), mkBox(890, 230, 930, 256, "85"),
		mkBox(80, 275, 340, 299, "4.1 三星索引定义"), mkBox(890, 275, 930, 299, "86"),
		mkBox(80, 315, 350, 339, "4.2 第一颗星：等值谓词"), mkBox(890, 315, 930, 339, "88"),
		mkBox(80, 355, 370, 379, "4.3 第二颗星：排序避免"), mkBox(890, 355, 930, 379, "92"),
		mkBox(80, 395, 360, 419, "4.4 第三颗星：覆盖索引"), mkBox(890, 395, 930, 419, "96"),
		mkBox(80, 435, 330, 459, "4.5 小结与练习"), mkBox(890, 435, 930, 459, "101"),
	}
	res := assemblePageLayout(blocks)
	if res.DoubleColumn {
		t.Fatalf("TOC page must NOT be detected as DoubleColumn, got true;\n%s", res.Text)
	}
	// 1. 标题与页码必须在同一行
	if !strings.Contains(res.Text, "第4章 设计最佳索引的通用方法 85") {
		t.Fatalf("chapter 4 title and page number were split:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "4.1 三星索引定义 86") {
		t.Fatalf("section 4.1 title and page number were split:\n%s", res.Text)
	}
	// 2. 长条目和第 4 章标题顺序必须严格保序，不能挪到末尾或子条目之后
	idx36 := strings.Index(res.Text, "3.6 一个特别长的")
	idxCh4 := strings.Index(res.Text, "第4章 设计最佳索引的通用方法")
	idx41 := strings.Index(res.Text, "4.1 三星索引定义")
	idx45 := strings.Index(res.Text, "4.5 小结与练习")
	if !(idx36 >= 0 && idx36 < idxCh4 && idxCh4 < idx41 && idx41 < idx45) {
		t.Fatalf("TOC ordering broken:\n%s", res.Text)
	}
}

// TestHelperMockRapidOCR 作为子进程桩被 TestRapidOCRWorkerPipe 调用，验证真实管道握手与收发。
func TestHelperMockRapidOCR(t *testing.T) {
	if os.Getenv("ABSORB_MOCK_RAPIDOCR") != "1" {
		return
	}
	fmt.Println("RapidOCR-json mock init")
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
		fmt.Println(`{"code":100,"data":[{"box":[[0,0],[100,0],[100,20],[0,20]],"score":0.99,"text":"\u6d4b\u8bd5\u6210\u529f"}]}`)
	}
	os.Exit(0)
}

func TestRapidOCRWorkerPipe(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ABSORB_MOCK_RAPIDOCR", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	w, err := StartRapidOCRWorker(ctx, WorkerConfig{
		BinPath:    exe,
		customArgs: []string{"-test.run=^TestHelperMockRapidOCR$"},
	})
	if err != nil {
		t.Fatalf("StartRapidOCRWorker failed: %v", err)
	}
	defer w.Close()

	blocks, err := w.Recognize(ctx, `D:\测试目录\page1.png`)
	if err != nil || len(blocks) != 1 || blocks[0].Text != "测试成功" {
		t.Fatalf("Recognize page1 = (%+v, %v), want 测试成功", blocks, err)
	}
	blankBlocks, err := w.Recognize(ctx, `D:\测试目录\blank.png`)
	if err != nil || len(blankBlocks) != 0 {
		t.Fatalf("Recognize blank = (%+v, %v), want empty nil err", blankBlocks, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}
