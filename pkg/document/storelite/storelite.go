// Package storelite 基于纯 Go SQLite（modernc.org/sqlite，无 CGO）实现库的
// 存储端口：SaveBundle 落库 + LexicalSource/VectorSource/ChunkStore 三视图。
// 定位是外部接入方的开箱即用默认实现（宿主检索存储的单租户简化形态）；
// 核心库仍只声明端口，本包整体可选，不用即不参与构建。
//
// 检索配方取自宿主生产形态（internal/store/sqlite/schema.go）：
//   - FTS5 虚表 + unicode61 tokenizer——中文经 gse 预分词进 search_text 列
//     （分词文本仅供 FTS 索引，原文另存，换分词器无需动原文即可重建）；
//   - bm25 按列加权 (chunk_id=0, title=4, section_path=2, search_text=1)，
//     标题与章节面包屑命中在词法路天然加成；
//   - 向量为 float32 LE 打包 BLOB，检索时逐行校验 dims；
//   - 词法排序按 (bm25 升序, chunk_id 升序)——并列按 ChunkID 决胜，满足端口
//     的确定性契约（RRF 融合可复现）。
//
// 规模边界：向量路为全表暴力扫描（纯 Go 无法加载 sqlite-vec 等 C 扩展），
// 10k 块 × 2560 维单查询约 30~50ms，中小语料（≤10 万块）可用；更大规模
// 属 VectorSource 端口换实现（pgvector 等）的范畴，不影响库编排。
package storelite

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"

	// 纯 Go SQLite 驱动：init 内注册 database/sql 的 "sqlite" 驱动名
	_ "modernc.org/sqlite"

	"absorb-agent/pkg/document"
)

// Store SQLite 存储实现：SaveBundle 写入，Lexical/Vectors/Chunks 三个视图
// 分别实现库的检索端口（两端口 Search 方法签名不同，单类型无法同时实现，
// 经视图对象拆分——同 basic 示例的 memLexSource 模式）。
type Store struct {
	db       *sql.DB
	vecModel string // 向量路过滤模型；空=不过滤（仅 dims 校验兜底）
}

// Option Store 配置项（只增不改）。
type Option func(*Store)

// WithVectorModel 向量路过滤模型：与库内向量行的 model 匹配（跨模型向量
// 不可比）；未配置时不过滤 model，靠 dims 校验兜底（维度不符的行跳过）。
func WithVectorModel(m string) Option { return func(s *Store) { s.vecModel = m } }

// schemaDDL 全量建表（CREATE IF NOT EXISTS 幂等，重开安全）。scope 冗余进
// chunks 行（检索过滤免 join）：来源 Bundle.Doc.Meta["scope"]，空=不限。
const schemaDDL = `
CREATE TABLE IF NOT EXISTS documents (
	doc_id      TEXT PRIMARY KEY,
	title       TEXT NOT NULL DEFAULT '',
	scope       TEXT NOT NULL DEFAULT '',
	mime        TEXT NOT NULL DEFAULT '',
	final_url   TEXT NOT NULL DEFAULT '',
	char_count  INTEGER NOT NULL DEFAULT 0,
	content_sha TEXT NOT NULL DEFAULT '',
	embed_model TEXT NOT NULL DEFAULT '',
	chunk_count INTEGER NOT NULL DEFAULT 0,
	fetched_at  INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS chunks (
	chunk_id      TEXT PRIMARY KEY,
	doc_id        TEXT NOT NULL,
	chunk_index   INTEGER NOT NULL,
	scope         TEXT NOT NULL DEFAULT '',
	title         TEXT NOT NULL DEFAULT '',
	section_path  TEXT NOT NULL DEFAULT '',
	content       TEXT NOT NULL,
	search_text   TEXT NOT NULL DEFAULT '',
	start_offset  INTEGER NOT NULL DEFAULT 0,
	end_offset    INTEGER NOT NULL DEFAULT 0,
	page          INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_chunks_doc
ON chunks(doc_id, chunk_index);
CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(
	chunk_id UNINDEXED,
	title,
	section_path,
	search_text,
	tokenize = 'unicode61'
);
CREATE TABLE IF NOT EXISTS chunk_vectors (
	chunk_id     TEXT NOT NULL,
	doc_id       TEXT NOT NULL,
	chunk_index  INTEGER NOT NULL,
	dims         INTEGER NOT NULL,
	model        TEXT NOT NULL,
	vector       BLOB NOT NULL,
	PRIMARY KEY (chunk_id, model)
);
CREATE INDEX IF NOT EXISTS idx_chunk_vectors_doc
ON chunk_vectors(doc_id, model);
`

// Open 打开（必要时创建）存储。WAL 提升并发读、busy_timeout 缓解写竞争；
// 嵌套事务与迁移无需——storelite 语义是 SaveBundle 整体替换，无版本迁移。
func Open(dsn string, opts ...Option) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("storelite: open %s: %w", dsn, err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, fmt.Errorf("storelite: pragma: %w", err)
	}
	if _, err := db.Exec(schemaDDL); err != nil {
		db.Close()
		return nil, fmt.Errorf("storelite: schema: %w", err)
	}
	s := &Store{db: db}
	for _, o := range opts {
		o(s)
	}
	return s, nil
}

// Close 关闭底层连接池。
func (s *Store) Close() error { return s.db.Close() }

// Lexical 返回词法源视图（doc.WithLexicalSource(store.Lexical())）。
func (s *Store) Lexical() document.LexicalSource { return lexicalView{s} }

// Vectors 返回向量源视图（doc.WithVectorSource(store.Vectors())）。
func (s *Store) Vectors() document.VectorSource { return vectorView{s} }

// Chunks 返回邻块补全视图（doc.WithChunkStore(store.Chunks())）。
func (s *Store) Chunks() document.ChunkStore { return chunkView{s} }

// SaveBundle 整体替换式落库：同 docID 重存即先删后插（单事务），与宿主
// ReplaceDocumentIndex 同语义。落库前回填派生键并写回 Bundle——DocID 缺失
// 时以 ContentSHA 兜底（幂等键语义），Chunk.ID 缺失时按宿主形态 docID#index
// 生成；向量非空时要求 EmbedModel 非空（跨模型向量不可比，检索按模型过滤）。
// scope 取 Doc.Meta["scope"]（Meta 是库透传元数据，storelite 以此承载检索
// 命名空间）。Filter.Scope 与之匹配。
func (s *Store) SaveBundle(ctx context.Context, b *document.Bundle) (string, error) {
	if b == nil || len(b.Chunks) == 0 {
		return "", fmt.Errorf("storelite: empty bundle")
	}
	if b.Doc.DocID == "" {
		if b.Doc.ContentSHA == "" {
			return "", fmt.Errorf("storelite: bundle 缺 DocID 且缺 ContentSHA，无法生成文档键")
		}
		b.Doc.DocID = b.Doc.ContentSHA
	}
	scope := b.Doc.Meta["scope"]
	for i := range b.Chunks {
		if b.Chunks[i].DocID == "" {
			b.Chunks[i].DocID = b.Doc.DocID
		}
		if b.Chunks[i].ID == "" {
			b.Chunks[i].ID = fmt.Sprintf("%s#%d", b.Doc.DocID, b.Chunks[i].Index)
		}
	}
	if len(b.Vectors) > 0 {
		if len(b.Vectors) != len(b.Chunks) {
			return "", fmt.Errorf("storelite: vectors %d 与 chunks %d 数量不一致", len(b.Vectors), len(b.Chunks))
		}
		if b.Doc.EmbedModel == "" {
			return "", fmt.Errorf("storelite: bundle 含向量但 Doc.EmbedModel 为空")
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("storelite: begin: %w", err)
	}
	defer tx.Rollback()

	// 整体替换：FTS 行经 chunks 反查删除（FTS 无 doc_id 列，须在删 chunks 前）
	if _, err = tx.Exec(`DELETE FROM chunks_fts WHERE chunk_id IN (SELECT chunk_id FROM chunks WHERE doc_id = ?)`, b.Doc.DocID); err != nil {
		return "", fmt.Errorf("storelite: clear fts: %w", err)
	}
	for _, stmt := range []string{
		`DELETE FROM chunk_vectors WHERE doc_id = ?`,
		`DELETE FROM chunks WHERE doc_id = ?`,
		`DELETE FROM documents WHERE doc_id = ?`,
	} {
		if _, err = tx.Exec(stmt, b.Doc.DocID); err != nil {
			return "", fmt.Errorf("storelite: clear %T: %w", stmt, err)
		}
	}

	if _, err = tx.Exec(`INSERT INTO documents
		(doc_id, title, scope, mime, final_url, char_count, content_sha, embed_model, chunk_count, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.Doc.DocID, b.Doc.Title, scope, b.Doc.MIME, b.Doc.FinalURL,
		b.Doc.CharCount, b.Doc.ContentSHA, b.Doc.EmbedModel, len(b.Chunks),
		b.Doc.FetchedAt.UnixMilli()); err != nil {
		return "", fmt.Errorf("storelite: insert document: %w", err)
	}

	a := document.SharedAnalyzer()
	for i := range b.Chunks {
		c := b.Chunks[i]
		trimmed := strings.TrimSpace(c.Text)
		// 分词文本仅供 FTS 索引；原文不动，换分词器可按 chunk 重算重建
		searchText := a.SearchText(trimmed)
		if _, err = tx.Exec(`INSERT INTO chunks
			(chunk_id, doc_id, chunk_index, scope, title, section_path, content, search_text, start_offset, end_offset, page)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.DocID, c.Index, scope, b.Doc.Title, c.SectionPath,
			c.Text, searchText, c.CharFrom, c.CharTo, c.Page); err != nil {
			return "", fmt.Errorf("storelite: insert chunk %d: %w", i, err)
		}
		if _, err = tx.Exec(`INSERT INTO chunks_fts (chunk_id, title, section_path, search_text)
			VALUES (?, ?, ?, ?)`,
			c.ID, b.Doc.Title, c.SectionPath, searchText); err != nil {
			return "", fmt.Errorf("storelite: insert fts %d: %w", i, err)
		}
		if len(b.Vectors) > 0 {
			if _, err = tx.Exec(`INSERT INTO chunk_vectors
				(chunk_id, doc_id, chunk_index, dims, model, vector)
				VALUES (?, ?, ?, ?, ?, ?)`,
				c.ID, c.DocID, c.Index, len(b.Vectors[i]), b.Doc.EmbedModel,
				encodeFloat32s(b.Vectors[i])); err != nil {
				return "", fmt.Errorf("storelite: insert vector %d: %w", i, err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return "", fmt.Errorf("storelite: commit: %w", err)
	}
	return b.Doc.DocID, nil
}

// encodeFloat32s 向量 → float32 小端 BLOB（宿主同格式，dims 落库另存）。
func encodeFloat32s(v []float32) []byte {
	buf := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(x))
	}
	return buf
}

// decodeFloat32s BLOB → 向量；长度非 4 倍数视为损坏行，返回 nil 由调用方跳过。
func decodeFloat32s(blob []byte) []float32 {
	if len(blob)%4 != 0 {
		return nil
	}
	out := make([]float32, len(blob)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return out
}

// nowMilli 测试注入用的时间源（生产取当前）。
var nowMilli = func() int64 { return time.Now().UnixMilli() }
