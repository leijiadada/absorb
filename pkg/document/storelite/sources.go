package storelite

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"

	"absorb-agent/pkg/document"
)

// 三个端口视图：实现薄、委托 Store 执行；拆分原因是 LexicalSource 与
// VectorSource 的 Search 方法参数类型不同，单类型无法同时实现两接口。

// lexicalView 词法源视图：Q 由库编排预处理（prepQuery 的 gse OR 表达式），
// 直接进 FTS5 MATCH——分词口径由库的 TextAnalyzer 统一保证，本视图不二次
// 分词。排序 (bm25 升序, chunk_id 升序) 与端口契约的"相关度降序 + ChunkID
// 决胜"逐位等价（bm25 负分越小越相关，Score 取负转为越大越相关）。
type lexicalView struct{ s *Store }

func (v lexicalView) Search(ctx context.Context, q string, f document.Filter, topK int) ([]document.Scored, error) {
	where := `chunks_fts MATCH ?`
	args := []any{q}
	where, args = appendFilter(where, args, f)
	query := `SELECT c.chunk_id, c.doc_id, c.chunk_index, c.section_path, c.content,
			c.start_offset, c.end_offset, c.page, c.title,
			bm25(chunks_fts, 0.0, 4.0, 2.0, 1.0) AS rank
		FROM chunks_fts
		JOIN chunks c ON c.chunk_id = chunks_fts.chunk_id
		WHERE ` + where + `
		ORDER BY rank ASC, c.chunk_id ASC LIMIT ?`
	args = append(args, topK)

	rows, err := v.s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("storelite: lexical query: %w", err)
	}
	defer rows.Close()
	return collectChunkRows(rows, true)
}

// vectorView 向量源视图：全表流式扫描（逐行解 BLOB 打分，内存只持标量结果），
// dims 与查询不符的行跳过（跨维度向量不可比——换模型后的旧向量天然失效）。
type vectorView struct{ s *Store }

func (v vectorView) Search(ctx context.Context, vec []float32, f document.Filter, topK int) ([]document.Scored, error) {
	where := `1=1`
	args := []any{}
	if v.s.vecModel != "" {
		where += ` AND v.model = ?`
		args = append(args, v.s.vecModel)
	}
	where, args = appendFilter(where, args, f)
	query := `SELECT c.chunk_id, c.doc_id, c.chunk_index, c.section_path, c.content,
			c.start_offset, c.end_offset, c.page, c.title, v.vector
		FROM chunk_vectors v
		JOIN chunks c ON c.chunk_id = v.chunk_id
		WHERE ` + where

	rows, err := v.s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("storelite: vector scan: %w", err)
	}
	defer rows.Close()

	// 查询向量模长只算一次；行向量解完即弃，结果集只留标量与行字段
	var qNorm float64
	for _, x := range vec {
		qNorm += float64(x) * float64(x)
	}
	qNorm = math.Sqrt(qNorm)

	cands := make([]document.Scored, 0, 64)
	for rows.Next() {
		c, blob, err := scanChunkRow(rows)
		if err != nil {
			return nil, fmt.Errorf("storelite: vector row: %w", err)
		}
		vv := decodeFloat32s(blob)
		if vv == nil || len(vv) != len(vec) {
			continue // 维度不符或损坏行：静默跳过（降级矩阵的向量缺失语义）
		}
		var dot, norm float64
		for i, x := range vv {
			fx := float64(x)
			dot += fx * float64(vec[i])
			norm += fx * fx
		}
		score := 0.0
		if n := math.Sqrt(norm); n > 0 && qNorm > 0 {
			score = dot / (n * qNorm)
		}
		cands = append(cands, document.Scored{Chunk: c, Score: score})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storelite: vector scan: %w", err)
	}
	// 降序取前 topK；并列按 ChunkID 决胜，保证融合可复现
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return cands[i].ID < cands[j].ID
	})
	if len(cands) > topK {
		cands = cands[:topK]
	}
	return cands, nil
}

// chunkView 邻块补全视图：按行号寻址返回 [index-n, index+n] 内的相邻块
// （不含命中块自身——编排层已持有命中内容，重复展开会撞范围重叠守卫）。
type chunkView struct{ s *Store }

func (v chunkView) Neighbors(ctx context.Context, docID string, index, n int) ([]document.Chunk, error) {
	rows, err := v.s.db.QueryContext(ctx, `SELECT chunk_id, doc_id, chunk_index, section_path, content,
			start_offset, end_offset, page, '' AS title, 0.0 AS rank
		FROM chunks
		WHERE doc_id = ? AND chunk_index >= ? AND chunk_index <= ? AND chunk_index != ?
		ORDER BY chunk_index`, docID, index-n, index+n, index)
	if err != nil {
		return nil, fmt.Errorf("storelite: neighbors: %w", err)
	}
	defer rows.Close()
	scored, err := collectChunkRows(rows, false)
	if err != nil {
		return nil, err
	}
	out := make([]document.Chunk, len(scored))
	for i, sc := range scored {
		out[i] = sc.Chunk
	}
	return out, nil
}

// appendFilter 把 Filter 的 Scope/DocIDs 条件追加到 WHERE（参数化拼接，
// 不拼接任何用户输入本身）。
func appendFilter(where string, args []any, f document.Filter) (string, []any) {
	if f.Scope != "" {
		where += ` AND c.scope = ?`
		args = append(args, f.Scope)
	}
	if len(f.DocIDs) > 0 {
		ph := make([]string, len(f.DocIDs))
		for i, d := range f.DocIDs {
			ph[i] = "?"
			args = append(args, d)
		}
		where += ` AND c.doc_id IN (` + strings.Join(ph, ",") + `)`
	}
	return where, args
}

// scanChunkRow 读一行 chunks 列（含可选向量 BLOB）；vector 无值时 blob 为 nil。
func scanChunkRow(rows *sql.Rows) (document.Chunk, []byte, error) {
	var c document.Chunk
	var blob []byte
	if err := rows.Scan(&c.ID, &c.DocID, &c.Index, &c.SectionPath, &c.Text,
		&c.CharFrom, &c.CharTo, &c.Page, &c.Title, &blob); err != nil {
		return c, nil, err
	}
	return c, blob, nil
}

// collectChunkRows 汇总词法/邻居行：scored=true 时 Score 取 -bm25rank（第五列
// 之后无向量 BLOB，第 10 列为 rank）。
func collectChunkRows(rows *sql.Rows, scored bool) ([]document.Scored, error) {
	var out []document.Scored
	for rows.Next() {
		var c document.Chunk
		var rank float64
		if err := rows.Scan(&c.ID, &c.DocID, &c.Index, &c.SectionPath, &c.Text,
			&c.CharFrom, &c.CharTo, &c.Page, &c.Title, &rank); err != nil {
			return nil, fmt.Errorf("storelite: scan: %w", err)
		}
		sc := document.Scored{Chunk: c}
		if scored {
			sc.Score = -rank
		}
		out = append(out, sc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storelite: rows: %w", err)
	}
	return out, nil
}
