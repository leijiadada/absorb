// 索引构建：将已落库正文分块、分词并在事务内整体替换索引表。
// 索引属于派生数据，构建失败只标记 failed，不阻塞 prepare 主流程。
package document

import (
	pkgdoc "absorb-agent/pkg/document"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document/extract"
)

// WithEmbedder 注入语义向量化客户端；nil 表示仅使用词法索引。
func (s *Service) WithEmbedder(e retrieval.Embedder) *Service {
	s.embedder = e
	return s
}

// BuildIndex 为已落库正文构建检索索引并整体替换，失败时保留旧索引并标记 failed。
// 词法域与向量域独立判定幂等：词法已就绪时仅原地刷新 section_path，
// 并在向量缺失、失败或切换模型时复用现有 chunks 仅补建向量。
func (s *Service) BuildIndex(ctx context.Context, documentID string, dc *storage.DocumentContent) {
	s.buildIndex(ctx, documentID, dc, false)
}

// BuildLexicalIndex 仅构建/更新 FTS5 词法索引并跳过云端向量化（用于后台 OCR
// 增量检查点落库，避免大书续扫期间对已有内容反复调用 Embedding API）。
func (s *Service) BuildLexicalIndex(ctx context.Context, documentID string, dc *storage.DocumentContent) {
	s.buildIndex(ctx, documentID, dc, true)
}

func (s *Service) buildIndex(ctx context.Context, documentID string, dc *storage.DocumentContent, skipEmbed bool) {
	if documentID == "" || dc == nil || strings.TrimSpace(dc.ContentText) == "" {
		return
	}
	if st, err := s.st.LoadDocumentIndexState(ctx, s.app, s.user, documentID); err == nil && st != nil &&
		st.IndexStatus == storage.IndexStatusReady &&
		st.IndexedContentHash == dc.ContentHash &&
		st.ChunkerVersion == pkgdoc.ChunkerVersion &&
		st.TokenizerVersion == pkgdoc.TokenizerVersion {
		// 词法已就绪：若新落了 heading_marks，原地刷新 section_path，不重建 chunk 或向量。
		s.refreshSectionPaths(ctx, documentID, dc)
		// 是否需要补向量只由向量域决定
		if skipEmbed || s.embedder == nil {
			return
		}
		if st.VectorStatus == storage.VectorStatusReady &&
			st.VectorModel == s.embedder.Model() &&
			st.VectorCount == st.ChunkCount {
			return
		}
		slog.Info("[Absorb] document index lexical ready, vectors stale/missing — re-embed only",
			"doc", documentID, "vector_status", st.VectorStatus, "model", st.VectorModel)
		s.embedChunks(ctx, documentID, nil)
		return
	}
	start := time.Now()
	state := &storage.DocumentIndexState{
		DocumentID:         documentID,
		IndexedContentHash: dc.ContentHash,
		ChunkerVersion:     pkgdoc.ChunkerVersion,
		TokenizerVersion:   pkgdoc.TokenizerVersion,
	}
	chunks, err := s.buildChunks(dc.ContentText, parseHeadingMarks(dc.HeadingMarks))
	if err == nil {
		state.ChunkCount = len(chunks)
		state.IndexStatus = storage.IndexStatusReady
		state.IndexedAt = time.Now()
		err = s.st.ReplaceDocumentIndex(ctx, s.app, s.user, documentID, chunks, state)
	}
	if err != nil {
		// 失败标记走同一事务接口（chunks=nil 不触碰既有索引），记原因待重建
		state.IndexStatus = storage.IndexStatusFailed
		state.ErrorMessage = err.Error()
		state.ChunkCount = 0
		state.IndexedAt = time.Now()
		if markErr := s.st.ReplaceDocumentIndex(ctx, s.app, s.user, documentID, nil, state); markErr != nil {
			slog.Warn("[Absorb] document index mark-failed also failed", "doc", documentID, "err", markErr)
		}
		slog.Warn("[Absorb] document index build failed, marked pending-rebuild", "doc", documentID, "err", err)
		return
	}
	slog.Info("[Absorb] document index built",
		"doc", documentID, "chunks", len(chunks), "chars", dc.CharCount, "dur", time.Since(start).Round(time.Millisecond))
	if !skipEmbed {
		s.embedChunks(ctx, documentID, chunks)
	}
}

// embedChunks 批量生成 chunk 向量并落库；chunks 为 nil 时复用库内现有 chunks。
// 失败仅记录 vector_status=failed 并告警，不影响词法索引。
func (s *Service) embedChunks(ctx context.Context, documentID string, chunks []*storage.DocumentChunk) {
	if s.embedder == nil {
		return
	}
	if chunks == nil {
		var err error
		chunks, err = s.st.LoadDocumentChunks(ctx, s.app, s.user, documentID)
		if err != nil {
			slog.Warn("[Absorb] chunk vectors: load chunks failed", "doc", documentID, "err", err)
			return
		}
		if len(chunks) == 0 {
			slog.Warn("[Absorb] chunk vectors: no chunks to embed", "doc", documentID)
			return
		}
	}
	start := time.Now()
	model := s.embedder.Model()
	texts := make([]string, len(chunks))
	rows := make([]*storage.ChunkVectorRow, len(chunks))
	for i, c := range chunks {
		texts[i] = embeddingInput(c)
		rows[i] = &storage.ChunkVectorRow{ChunkIndex: c.ChunkIndex}
	}
	vecs, err := s.embedder.EmbedDocuments(ctx, texts)
	if err != nil {
		slog.Warn("[Absorb] chunk embedding failed, lexical-only until next prepare", "doc", documentID, "err", err)
		s.markVectorState(ctx, documentID, storage.DocumentVectorState{
			Model: model, Status: storage.VectorStatusFailed, Error: err.Error(),
		})
		return
	}
	for i, v := range vecs {
		rows[i].ChunkID = chunks[i].ID
		rows[i].DocumentID = documentID
		rows[i].Dims = len(v)
		rows[i].Model = model
		rows[i].Vector = v
	}
	if err := s.st.ReplaceDocumentVectors(ctx, s.app, s.user, documentID, model, rows); err != nil {
		slog.Warn("[Absorb] chunk vector persist failed", "doc", documentID, "err", err)
		s.markVectorState(ctx, documentID, storage.DocumentVectorState{
			Model: model, Status: storage.VectorStatusFailed, Error: err.Error(),
		})
		return
	}
	s.markVectorState(ctx, documentID, storage.DocumentVectorState{
		Model: model, Status: storage.VectorStatusReady, Count: len(rows),
	})
	slog.Info("[Absorb] chunk vectors built",
		"doc", documentID, "count", len(rows), "model", model, "dur", time.Since(start).Round(time.Millisecond))
}

// markVectorState 向量域状态落库（失败仅告警——状态记录本身不中断主流程）。
func (s *Service) markVectorState(ctx context.Context, documentID string, vs storage.DocumentVectorState) {
	if err := s.st.UpdateDocumentVectorState(ctx, s.app, s.user, documentID, vs); err != nil {
		slog.Warn("[Absorb] vector state update failed", "doc", documentID, "err", err)
	}
}

// embeddingInput 返回向量化输入（纯正文）。
// 不拼接章节面包屑前缀：前缀会稀释正文语义导致向量召回下降，结构信息仅由 FTS section_path 承担。
func embeddingInput(c *storage.DocumentChunk) string {
	return c.Content
}

// buildChunks 对正文分块、分词并按 heading_marks 赋 SectionPath。
// search_text 与 content 分离，便于更换分词器时无需改动原文即可重建索引。
func (s *Service) buildChunks(text string, marks []extract.HeadingMark) ([]*storage.DocumentChunk, error) {
	a := pkgdoc.SharedAnalyzer()
	pieces := pkgdoc.ChunkText(text)
	pkgdoc.AssignSectionPaths(pieces, marks)
	out := make([]*storage.DocumentChunk, 0, len(pieces))
	for i, p := range pieces {
		trimmed := strings.TrimSpace(p.Text)
		if trimmed == "" {
			continue
		}
		sum := sha256.Sum256([]byte(trimmed))
		out = append(out, &storage.DocumentChunk{
			DocumentID:       "",
			ChunkIndex:       i,
			SectionPath:      p.SectionPath,
			Content:          p.Text,
			SearchText:       a.SearchText(trimmed),
			StartOffset:      p.CharFrom,
			EndOffset:        p.CharTo,
			TokenCount:       utf8.RuneCountInString(trimmed),
			ContentHash:      hex.EncodeToString(sum[:]),
			ChunkerVersion:   pkgdoc.ChunkerVersion,
			TokenizerVersion: pkgdoc.TokenizerVersion,
		})
	}
	return out, nil
}

// parseHeadingMarks 解析 heading_marks JSON 并按 Offset 升序排序；空串或解析失败返回 nil。
func parseHeadingMarks(s string) []extract.HeadingMark {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var marks []extract.HeadingMark
	if err := json.Unmarshal([]byte(s), &marks); err != nil {
		slog.Warn("[Absorb] heading_marks parse failed, ignored", "err", err)
		return nil
	}
	sort.SliceStable(marks, func(i, j int) bool { return marks[i].Offset < marks[j].Offset })
	return marks
}

// refreshSectionPaths 用最新 heading_marks 重算已有 chunk 的 section_path 并原地更新，
// 不重建 chunk 或重新向量化。marks 为空时跳过，避免覆盖 HTML 文档自带的面包屑。
func (s *Service) refreshSectionPaths(ctx context.Context, documentID string, dc *storage.DocumentContent) {
	marks := parseHeadingMarks(dc.HeadingMarks)
	if len(marks) == 0 {
		return
	}
	chunks, err := s.st.LoadDocumentChunks(ctx, s.app, s.user, documentID)
	if err != nil || len(chunks) == 0 {
		return
	}
	pieces := make([]pkgdoc.Chunk, len(chunks))
	for i, c := range chunks {
		pieces[i] = pkgdoc.Chunk{Text: c.Content, CharFrom: c.StartOffset, CharTo: c.EndOffset}
	}
	pkgdoc.AssignSectionPaths(pieces, marks)
	updates := make(map[string]string)
	for i, c := range chunks {
		if pieces[i].SectionPath != c.SectionPath {
			updates[c.ID] = pieces[i].SectionPath
		}
	}
	if len(updates) == 0 {
		return
	}
	if err := s.st.UpdateSectionPaths(ctx, s.app, s.user, documentID, updates); err != nil {
		slog.Warn("[Absorb] section_path refresh failed", "doc", documentID, "err", err)
		return
	}
	slog.Info("[Absorb] section_path refreshed in place, no re-embed", "doc", documentID, "chunks", len(updates))
}
