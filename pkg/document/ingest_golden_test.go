package document

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 摄入黄金快照：固定输入 → Process 全管线（提取→marks→切块）→ 确定性输出
// 子集逐字节锁定。库演进的零漂移防线——任何影响块边界/面包屑/marks 的改动
// 都会在 diff 里显形。UPDATE_GOLDEN=1 go test 显式重写（diff 进 commit review）。
//
// 只序列化确定性字段：DocMeta 的时间戳/FetchedAt/Meta 是运行时产物，不进
// golden；Chunk.DocID/ID 由接入端赋值（摄入产物为零值），天然确定。

// goldenChunk 快照视图的块（剔除非确定字段后的 Chunk 本体）。
type goldenChunk struct {
	Index       int
	Text        string
	SectionPath string
	Page        int
	CharFrom    int
	CharTo      int
	Overlap     int
}

// goldenBundle 快照视图：摄入输出的确定性全貌。
type goldenBundle struct {
	DocTitle    string
	MIME        string
	Pages       int
	CharCount   int
	ByteSize    int64
	Truncated   bool
	ContentSHA  string
	FinalURL    string
	Text        string
	Sections    []Section
	Chunks      []goldenChunk
	Marks       []HeadingMark
	Diagnostics string
}

// toGolden 从 Bundle 提取确定性子集。
func toGolden(b *Bundle) *goldenBundle {
	out := &goldenBundle{
		DocTitle:    b.Doc.Title,
		MIME:        b.Doc.MIME,
		Pages:       b.Doc.Pages,
		CharCount:   b.Doc.CharCount,
		ByteSize:    b.Doc.ByteSize,
		Truncated:   b.Doc.Truncated,
		ContentSHA:  b.Doc.ContentSHA,
		FinalURL:    b.Doc.FinalURL,
		Text:        b.Text,
		Sections:    b.Sections,
		Diagnostics: b.Diagnostics,
	}
	for _, c := range b.Chunks {
		out.Chunks = append(out.Chunks, goldenChunk{
			Index: c.Index, Text: c.Text, SectionPath: c.SectionPath,
			Page: c.Page, CharFrom: c.CharFrom, CharTo: c.CharTo, Overlap: c.Overlap,
		})
	}
	out.Marks = b.Marks
	return out
}

// goldenCases 固定输入集：无标题短文 / 标题层级与切块 / 代码围栏保护。
// 各案例文本带足够长度触发多块，覆盖中点赋值与围栏不切分语义。
func goldenCases() map[string]string {
	const para = "这是一段用于验证切块行为的正文内容，长度接近四百个汉字，用来把每个标题分区撑到窗口量级。检索质量取决于块边界的稳定性，任何断点偏好的变化都必须显式评审后更新快照。切块器按标题分区与窗口断点切分长文，中点规则为块补齐章节面包屑，围栏内的注释行不参与标题识别。"
	return map[string]string{
		// 无标题文本：marks 空、SectionPath 空，纯窗口切块
		"ingest_basic": para + "\n\n" + para,
		// 三级标题层级：marks 抽取 + 多块中点赋值面包屑
		"ingest_marks": "# 一级标题\n\n" + para + "\n\n## 二级标题甲\n\n" + para +
			"\n\n## 二级标题乙\n\n" + para + "\n\n### 三级标题\n\n" + para,
		// 代码围栏：围栏内 # 行不是标题；围栏本体是切块断点候选
		"ingest_fence": "# 配置示例\n\n" + para + "\n\n```go\n# 这不是标题\nfunc main() {\nprintln(\"围栏保护验证\")\n}\n```\n\n尾段正文与代码块相邻，验证围栏闭合后的断点恢复。" + para,
		// 超窗口长文：触发多块切分 + 重叠回退（Overlap 字段语义锁定）
		"ingest_window": strings.Repeat(para+"\n\n", 10),
	}
}

// TestIngestGolden 黄金快照对比：JSON MarshalIndent 逐字节一致。
func TestIngestGolden(t *testing.T) {
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	for name, input := range goldenCases() {
		t.Run(name, func(t *testing.T) {
			b, err := New().Process(context.Background(), Input{Bytes: []byte(input), MIME: "text/markdown"})
			if err != nil {
				t.Fatalf("Process: %v", err)
			}
			// 非转义编码：> 等符号保持原形，golden diff 可读
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			if err := enc.Encode(toGolden(b)); err != nil {
				t.Fatal(err)
			}
			data := buf.Bytes()

			path := filepath.Join("testdata", "golden", name+".json")
			if update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("golden missing (%v) — run UPDATE_GOLDEN=1 go -C pkg/document test .", err)
			}
			if string(want) != string(data) {
				t.Fatalf("golden drift in %s — inspect diff, re-run with UPDATE_GOLDEN=1 only if intentional", path)
			}
		})
	}
}
