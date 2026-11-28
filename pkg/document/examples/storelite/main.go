// storelite 示例：持久化存储的完整接入回路——摄入落库（SaveBundle）→
// 三端口检索（词法 + 向量源 + 邻块补全）。与 basic 示例的差异：块与向量
// 落 SQLite，检索经 storelite 端口视图供给候选。
//
//	go run ./examples/storelite
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	doc "absorb-agent/pkg/document"
	"absorb-agent/pkg/document/storelite"
)

const sampleText = `# 文档库入门

这是一段用于演示摄入编排的正文。切块器按标题分区与窗口断点把长文切成
可检索片段，中点规则为每块补齐章节面包屑。

## 检索回路

检索走词法/向量双路召回与 RRF 融合。本示例演示持久化：块落 SQLite，
词法源由 FTS5 供给，邻块补全按行号寻址。
`

func main() {
	ctx := context.Background()
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		log.Fatalf("mkdir: %v", err)
	}
	dbPath := filepath.Join("testdata", "demo.db") // 演示库路径，重跑整体替换

	// 摄入：Bytes 主路径；未注 Embedder 则 Bundle.Vectors 为 nil，
	// 落库后向量路自动空转，检索降级纯词法（降级矩阵）
	b, err := doc.New().Process(ctx, doc.Input{Bytes: []byte(sampleText), MIME: "text/markdown"})
	if err != nil {
		log.Fatalf("Process: %v", err)
	}
	fmt.Printf("摄入完成：%d chunks / %d 字符\n", len(b.Chunks), b.Doc.CharCount)

	// 落库：DocID 缺失时按 ContentSHA 兜底生成；同 docID 重存整体替换
	store, err := storelite.Open(dbPath)
	if err != nil {
		log.Fatalf("Open: %v", err)
	}
	defer store.Close()
	docID, err := store.SaveBundle(ctx, b)
	if err != nil {
		log.Fatalf("SaveBundle: %v", err)
	}
	fmt.Printf("落库完成：doc=%s (%d 字符 SHA 前缀)\n", docID[:12], b.Doc.CharCount)

	// 检索：三个端口视图全部由 storelite 供给；本例无 Embedder，
	// WithVectorSource 拿到空候选即静默跳过（不报错）
	p := doc.New(
		doc.WithLexicalSource(store.Lexical()),
		doc.WithVectorSource(store.Vectors()),
		doc.WithChunkStore(store.Chunks()),
	)
	res, err := p.SearchWithStats(ctx, doc.Query{Text: "检索回路", TopK: 3})
	if err != nil {
		log.Fatalf("Search: %v", err)
	}
	fmt.Printf("检索完成：词法候选 %d / 向量候选 %d\n", res.LexicalCount, res.VectorCount)
	for _, h := range res.Hits {
		mark := ""
		if h.Expanded {
			mark = " [邻块]"
		}
		fmt.Printf("  %s [%s] %s%s\n", h.ChunkID, h.SectionPath, abbreviate(h.Text, 20), mark)
	}
}

func abbreviate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}
