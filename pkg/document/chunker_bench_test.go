package document

import (
	"context"
	"strings"
	"testing"
)

// 摄入与切块性能锚点：数字本身随环境浮动，价值在改动前后的相对变化
// （回归对照），不是绝对性能声明。跑法：
//
//	go -C pkg/document test . -bench . -benchmem -run ZZZNONE

// benchText 合成长正文：三个标题区各撑 ~1400 汉字，触发多块切分与中点赋值。
func benchText() string {
	para := strings.Repeat("这是一段用于性能锚点的正文内容，覆盖切块窗口断点与段落优先的分裂路径。", 15)
	return "# 性能锚点标题甲\n\n" + para + "\n\n## 二级标题乙\n\n" + para + "\n\n## 二级标题丙\n\n" + para
}

// BenchmarkChunkText 切块吞吐（含标题分区与断点选择，不含分词）。
func BenchmarkChunkText(b *testing.B) {
	text := benchText()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ChunkText(text)
	}
}

// BenchmarkAssignSectionPaths marks 中点赋值（含二分定位与面包屑拼接）。
func BenchmarkAssignSectionPaths(b *testing.B) {
	pieces := ChunkText(benchText())
	marks := []HeadingMark{
		{Title: "性能锚点标题甲", Level: 1, Offset: 0, Path: []string{"性能锚点标题甲"}},
		{Title: "二级标题乙", Level: 2, Offset: 1500, Path: []string{"性能锚点标题甲", "二级标题乙"}},
		{Title: "二级标题丙", Level: 2, Offset: 3000, Path: []string{"性能锚点标题甲", "二级标题乙", "二级标题丙"}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		AssignSectionPaths(pieces, marks)
	}
}

// BenchmarkProcessIngest 端到端摄入（提取→分词→marks→切块；无 embedder）。
func BenchmarkProcessIngest(b *testing.B) {
	input := Input{Bytes: []byte(benchText()), MIME: "text/markdown"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := New().Process(context.Background(), input); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFuseRRF 双路融合：200 候选量级（recall 上限附近）。
func BenchmarkFuseRRF(b *testing.B) {
	lex := make([]Scored, 100)
	vec := make([]Scored, 100)
	for i := range lex {
		lex[i] = Scored{Chunk: Chunk{ID: string(rune('a' + i%26)) + string(rune('a'+i/26)), Text: "t"}, Score: float64(100 - i)}
	}
	for i := range vec {
		vec[i] = Scored{Chunk: Chunk{ID: string(rune('A' + i%26)) + string(rune('A'+i/26)), Text: "t"}, Score: float64(100 - i)}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fuseRRF(lex, vec, 40)
	}
}
