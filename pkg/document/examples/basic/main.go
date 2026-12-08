// basic 示例：不走宿主抓取链，直接用 Input.Bytes 喂一篇短文，跑完整摄入
// 编排（提取→切块→Bundle），再以内存词法源搭建最小检索回路。
//
//	go run ./examples/basic
package main

import (
	"context"
	"fmt"
	"log"
	"strings"

	doc "absorb-agent/pkg/document"
)

const sampleText = `# 文档库入门

这是一段用于演示摄入编排的正文。切块器按标题分区与窗口断点把长文切成
可检索片段，中点规则为每块补齐章节面包屑。

## 检索回路

检索走词法/向量双路召回与 RRF 融合。本示例只实现词法源：对 chunk 文本做
包含匹配，命中即返回，足以演示 Pipeline.Search 的编排与融合产物。
`

// memLexSource 极简词法源：bundle 的切块产物常驻内存，按包含匹配召回。
type memLexSource struct{ chunks []doc.Chunk }

func (s memLexSource) Search(ctx context.Context, q string, f doc.Filter, topK int) ([]doc.Scored, error) {
	var out []doc.Scored
	for _, c := range s.chunks {
		if strings.Contains(c.Text, q) || strings.ContainsAny(c.Text, q) {
			out = append(out, doc.Scored{Chunk: c, Score: -float64(strings.Index(c.Text, q))})
		}
	}
	return out, nil
}

func main() {
	ctx := context.Background()

	// 摄入：Bytes 主路径（无 Extractor 时 URL 不代抓）；不注 Embedder 则
	// Bundle.Vectors 为 nil，检索自动降级为纯词法
	b, err := doc.New().Process(ctx, doc.Input{Bytes: []byte(sampleText), MIME: "text/markdown"})
	if err != nil {
		log.Fatalf("Process: %v", err)
	}
	fmt.Printf("摄入完成：%d chunks / %d 字符 / 正文 SHA=%s\n",
		len(b.Chunks), b.Doc.CharCount, b.Doc.ContentSHA[:12]+"...")
	// Chunk.ID/DocID 是接入端职责（库不赋值），检索前自行赋好
	for i := range b.Chunks {
		b.Chunks[i].DocID = "demo"
		b.Chunks[i].ID = fmt.Sprintf("demo#%d", i)
	}
	for _, c := range b.Chunks {
		fmt.Printf("  chunk#%d [%s] %d chars\n", c.Index, c.SectionPath, len([]rune(c.Text)))
	}

	// 检索：切块产物常驻内存作词法源，跑一次编排查询
	hits, err := doc.New(
		doc.WithLexicalSource(memLexSource{chunks: b.Chunks}),
	).Search(ctx, doc.Query{Text: "检索回路", TopK: 3})
	if err != nil {
		log.Fatalf("Search: %v", err)
	}
	fmt.Println("检索结果：")
	for _, h := range hits {
		fmt.Printf("  %s [matched=%s] %s\n", h.ChunkID, h.Matched, truncate(h.Text, 24))
	}
}

func truncate(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}
