package sqlite

import (
	"context"
	"database/sql"
)

// InitSchema 创建所有表（存在则跳过）并把 schema 推进到当前版本。
// 顺序：已有库先校验版本不得高于当前构建，并在任何 DDL 改动前完成升级前备份 →
// 执行 DDL（补全新表/索引）→ 跑前向迁移并写账本。全新库跳过备份，直接建表并记账。
func (ss *sqliteStore) InitSchema(ctx context.Context) error {
	fresh := !ss.tableExists(ctx, "sessions")
	backedUp := false
	if !fresh {
		var err error
		backedUp, err = ss.preflightMigrate(ctx)
		if err != nil {
			return err
		}
	}
	if _, err := ss.db.ExecContext(ctx, schemaDDL); err != nil {
		return err
	}
	return ss.migrate(ctx, fresh, backedUp)
}

const baseSchemaDDL = `
CREATE TABLE IF NOT EXISTS sessions (
	app_name   TEXT NOT NULL,
	user_id    TEXT NOT NULL,
	session_id TEXT NOT NULL,
	state      TEXT NOT NULL DEFAULT '{}',
	tracks     TEXT NOT NULL DEFAULT '{}',
	summaries  TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, session_id)
);
CREATE TABLE IF NOT EXISTS session_events (
	app_name   TEXT NOT NULL,
	user_id    TEXT NOT NULL,
	session_id TEXT NOT NULL,
	seq        INTEGER NOT NULL,
	event      TEXT NOT NULL,
	PRIMARY KEY (app_name, user_id, session_id, seq)
);
CREATE TABLE IF NOT EXISTS app_states (
	app_name TEXT NOT NULL,
	key      TEXT NOT NULL,
	value    TEXT NOT NULL,
	PRIMARY KEY (app_name, key)
);
CREATE TABLE IF NOT EXISTS user_states (
	app_name TEXT NOT NULL,
	user_id  TEXT NOT NULL,
	key      TEXT NOT NULL,
	value    TEXT NOT NULL,
	PRIMARY KEY (app_name, user_id, key)
);
CREATE TABLE IF NOT EXISTS page_texts (
	app_name   TEXT NOT NULL,
	user_id    TEXT NOT NULL,
	session_id TEXT NOT NULL,
	scope_id   TEXT NOT NULL DEFAULT '',
	page_title TEXT NOT NULL DEFAULT '',
	page_text  TEXT NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, session_id, scope_id)
);
CREATE TABLE IF NOT EXISTS scope_urls (
	app_name   TEXT NOT NULL,
	user_id    TEXT NOT NULL,
	session_id TEXT NOT NULL,
	scope_id   TEXT NOT NULL,
	url        TEXT NOT NULL,
	last_seen  INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, session_id, scope_id)
);
CREATE TABLE IF NOT EXISTS model_configs (
	id           TEXT PRIMARY KEY,
	provider     TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL DEFAULT '',
	model_id     TEXT NOT NULL,
	api_format   TEXT NOT NULL DEFAULT 'openai_chat',
	base_url     TEXT NOT NULL,
	full_url     INTEGER NOT NULL DEFAULT 0,
	api_key      TEXT NOT NULL DEFAULT '',
	temperature  REAL,
	max_tokens   INTEGER,
	thinking     INTEGER NOT NULL DEFAULT 0,
	tool_rounds  INTEGER,
	image_support INTEGER NOT NULL DEFAULT 1,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(app_name, user_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_events_session ON session_events(app_name, user_id, session_id, seq);
`

// knowledgeTablesDDL 知识持久化两表与索引（schemaDDL 与 0002 迁移共用）。
// uq_knowledge_dedup 保证幂等保存，uq_knowledge_source_quote 防止同条目重复引用同一原文；
// 无 FOREIGN KEY，引用完整性由事务保证。
const knowledgeTablesDDL = `
CREATE TABLE IF NOT EXISTS knowledge_items (
	id                 TEXT PRIMARY KEY,
	app_name           TEXT NOT NULL,
	user_id            TEXT NOT NULL,
	title              TEXT NOT NULL,
	ai_summary         TEXT NOT NULL DEFAULT '',
	user_understanding TEXT NOT NULL DEFAULT '',
	status             TEXT NOT NULL DEFAULT 'active',
	origin_session_id  TEXT NOT NULL,
	origin_event_id    TEXT NOT NULL,
	dedup_key          TEXT NOT NULL,
	recall_count       INTEGER NOT NULL DEFAULT 0,
	compare_count      INTEGER NOT NULL DEFAULT 0,
	last_recalled_at   INTEGER NOT NULL DEFAULT 0,
	created_at         INTEGER NOT NULL,
	updated_at         INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS knowledge_sources (
	id                TEXT PRIMARY KEY,
	item_id           TEXT NOT NULL,
	app_name          TEXT NOT NULL,
	user_id           TEXT NOT NULL,
	source_type       TEXT NOT NULL DEFAULT 'quote',
	source_title      TEXT NOT NULL DEFAULT '',
	source_url        TEXT NOT NULL DEFAULT '',
	quote_text        TEXT NOT NULL,
	source_session_id TEXT NOT NULL DEFAULT '',
	source_event_id   TEXT NOT NULL DEFAULT '',
	source_document_id TEXT NOT NULL DEFAULT '',
	created_at        INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_knowledge_dedup ON knowledge_items(app_name, user_id, dedup_key);
CREATE INDEX IF NOT EXISTS idx_knowledge_user ON knowledge_items(app_name, user_id, status, updated_at);
CREATE INDEX IF NOT EXISTS idx_knowledge_sources_item ON knowledge_sources(item_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_knowledge_source_quote ON knowledge_sources(item_id, source_type, source_url, quote_text);
`

// documentsDDL 原始资料聚合表，按 (app_name, user_id, url) 唯一锚定文档。
const documentsDDL = `
CREATE TABLE IF NOT EXISTS documents (
	id                 TEXT PRIMARY KEY,
	app_name           TEXT NOT NULL,
	user_id            TEXT NOT NULL,
	url                TEXT NOT NULL,
	title              TEXT NOT NULL DEFAULT '',
	summary_text       TEXT NOT NULL DEFAULT '',
	summary_session_id TEXT NOT NULL DEFAULT '',
	summary_event_id   TEXT NOT NULL DEFAULT '',
	created_at         INTEGER NOT NULL,
	updated_at         INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_documents_url ON documents(app_name, user_id, url);
`

// TraceTablesDDL 链路追踪表（schemaDDL、0004 迁移与 obs exporter 共用）。
// root span 的 parent_span_id 为空串，attributes 存脱敏后的 JSON 属性。
const TraceTablesDDL = `
CREATE TABLE IF NOT EXISTS request_traces (
	trace_id       TEXT NOT NULL,
	span_id        TEXT NOT NULL,
	parent_span_id TEXT NOT NULL DEFAULT '',
	name           TEXT NOT NULL,
	start_us       INTEGER NOT NULL,
	end_us         INTEGER NOT NULL,
	duration_us    INTEGER NOT NULL,
	status         TEXT NOT NULL DEFAULT 'unset',
	attributes     TEXT NOT NULL DEFAULT '{}',
	app_name       TEXT NOT NULL DEFAULT '',
	user_id        TEXT NOT NULL DEFAULT '',
	session_id     TEXT NOT NULL DEFAULT '',
	request_id     TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (trace_id, span_id)
);
CREATE INDEX IF NOT EXISTS idx_traces_root ON request_traces(parent_span_id, start_us DESC);
CREATE INDEX IF NOT EXISTS idx_traces_session ON request_traces(session_id, start_us);
`

// extMirrorDDL 扩展端会话镜像表（旁路镜像，title/msg_count 提升为列便于列表查询）。
const extMirrorDDL = `
CREATE TABLE IF NOT EXISTS ext_session_mirror (
	app_name   TEXT NOT NULL,
	user_id    TEXT NOT NULL,
	session_id TEXT NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	msg_count  INTEGER NOT NULL DEFAULT 0,
	data       TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, session_id)
);
CREATE INDEX IF NOT EXISTS idx_ext_mirror_user ON ext_session_mirror(app_name, user_id, updated_at);
`

// tokenUsageDDL LLM token 用量流水表（只增不改，ts 为 Unix 秒）。
const tokenUsageDDL = `
CREATE TABLE IF NOT EXISTS token_usage (
	ts                INTEGER NOT NULL,
	kind              TEXT NOT NULL DEFAULT '',
	model             TEXT NOT NULL DEFAULT '',
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	reasoning_tokens  INTEGER NOT NULL DEFAULT 0,
	total_tokens      INTEGER NOT NULL DEFAULT 0,
	cached_tokens     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_token_usage_ts ON token_usage(ts);
`

// documentContentsDDL 文档提取正文缓存表，主键 (app_name, user_id, url)。
// byte_size 为提取正文的 UTF-8 字节数（非原始文件大小）；仅缓存可复用正文。
const documentContentsDDL = `
CREATE TABLE IF NOT EXISTS document_contents (
	app_name            TEXT NOT NULL,
	user_id             TEXT NOT NULL,
	url                 TEXT NOT NULL,
	content_text        TEXT NOT NULL,
	char_count          INTEGER NOT NULL DEFAULT 0,
	content_type        TEXT NOT NULL DEFAULT '',
	byte_size           INTEGER NOT NULL DEFAULT 0,
	content_hash        TEXT NOT NULL DEFAULT '',
	extraction_status   TEXT NOT NULL DEFAULT '',
	extraction_version  INTEGER NOT NULL DEFAULT 1,
	truncated           INTEGER NOT NULL DEFAULT 0,
	heading_marks       TEXT NOT NULL DEFAULT '',
	fetched_at          INTEGER NOT NULL,
	updated_at          INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, url)
);
`

// documentIndexDDL 文档检索索引三表：
//   - document_chunks：派生切块（content 原文与 search_text 分词文本分离，offset 为正文 rune 偏移）；
//   - document_chunks_fts：FTS5 倒排表（unicode61，bm25 列权 chunk_id=0, title=4, section_path=2, search_text=1）；
//   - document_index_state：词法域与向量域解耦的索引生命周期状态。
const documentIndexDDL = `
CREATE TABLE IF NOT EXISTS document_chunks (
	id                 TEXT PRIMARY KEY,
	app_name           TEXT NOT NULL,
	user_id            TEXT NOT NULL,
	document_id        TEXT NOT NULL,
	chunk_index        INTEGER NOT NULL,
	section_path       TEXT NOT NULL DEFAULT '',
	content            TEXT NOT NULL,
	search_text        TEXT NOT NULL DEFAULT '',
	start_offset       INTEGER NOT NULL DEFAULT 0,
	end_offset         INTEGER NOT NULL DEFAULT 0,
	token_count        INTEGER NOT NULL DEFAULT 0,
	content_hash       TEXT NOT NULL DEFAULT '',
	chunker_version    INTEGER NOT NULL DEFAULT 1,
	tokenizer_version  TEXT NOT NULL DEFAULT '',
	created_at         INTEGER NOT NULL,
	UNIQUE(document_id, chunk_index)
);
CREATE INDEX IF NOT EXISTS idx_document_chunks_doc
ON document_chunks(app_name, user_id, document_id, chunk_index);
CREATE VIRTUAL TABLE IF NOT EXISTS document_chunks_fts USING fts5(
	chunk_id UNINDEXED,
	title,
	section_path,
	search_text,
	tokenize = 'unicode61'
);
CREATE TABLE IF NOT EXISTS document_index_state (
	app_name             TEXT NOT NULL,
	user_id              TEXT NOT NULL,
	document_id          TEXT NOT NULL,
	indexed_content_hash TEXT NOT NULL DEFAULT '',
	index_status         TEXT NOT NULL DEFAULT 'pending',
	chunker_version      INTEGER NOT NULL DEFAULT 0,
	tokenizer_version    TEXT NOT NULL DEFAULT '',
	chunk_count          INTEGER NOT NULL DEFAULT 0,
	indexed_at           INTEGER NOT NULL DEFAULT 0,
	error_message        TEXT NOT NULL DEFAULT '',
	vector_model         TEXT NOT NULL DEFAULT '',
	vector_status        TEXT NOT NULL DEFAULT '',
	vector_count         INTEGER NOT NULL DEFAULT 0,
	vector_error         TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (app_name, user_id, document_id)
);
`

// schemaDDL 全新库的完整建库 DDL。
const schemaDDL = baseSchemaDDL + knowledgeTablesDDL + documentsDDL + TraceTablesDDL + extMirrorDDL + tokenUsageDDL + documentContentsDDL + documentOCRPagesDDL + documentIndexDDL + chunkVectorsDDL + autoAbsorbCursorsDDL + autoAbsorbLogsDDL

// autoAbsorbLogsDDL 自动知识沉淀决策账本表（只增不改）：记录每次门控的 skip/create/merge/error 依据与开销。
const autoAbsorbLogsDDL = `
CREATE TABLE IF NOT EXISTS auto_absorb_logs (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	app_name      TEXT NOT NULL,
	user_id       TEXT NOT NULL,
	session_id    TEXT NOT NULL,
	scope_id      TEXT NOT NULL,
	page_url      TEXT NOT NULL DEFAULT '',
	page_title    TEXT NOT NULL DEFAULT '',
	seq_from      INTEGER NOT NULL DEFAULT 0,
	seq_to        INTEGER NOT NULL DEFAULT 0,
	round_count   INTEGER NOT NULL DEFAULT 0,
	decision      TEXT NOT NULL,
	item_id       TEXT NOT NULL DEFAULT '',
	item_title    TEXT NOT NULL DEFAULT '',
	reason        TEXT NOT NULL DEFAULT '',
	error_msg     TEXT NOT NULL DEFAULT '',
	model         TEXT NOT NULL DEFAULT '',
	latency_ms    INTEGER NOT NULL DEFAULT 0,
	prompt_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0,
	created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_auto_absorb_logs_ts
ON auto_absorb_logs(app_name, user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_auto_absorb_logs_decision
ON auto_absorb_logs(app_name, user_id, decision, created_at);
`

// autoAbsorbCursorsDDL 自动知识沉淀双游标表：按 (app, user, session, scope) 持久追踪
// evaluated_seq（上次门控检查水位）与 absorbed_seq（上次真正沉淀/合并水位）。
const autoAbsorbCursorsDDL = `
CREATE TABLE IF NOT EXISTS auto_absorb_cursors (
	app_name      TEXT NOT NULL,
	user_id       TEXT NOT NULL,
	session_id    TEXT NOT NULL,
	scope_id      TEXT NOT NULL,
	evaluated_seq INTEGER NOT NULL DEFAULT 0,
	absorbed_seq  INTEGER NOT NULL DEFAULT 0,
	fail_count    INTEGER NOT NULL DEFAULT 0,
	updated_at    INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, session_id, scope_id)
);
CREATE INDEX IF NOT EXISTS idx_auto_absorb_cursors_updated
ON auto_absorb_cursors(app_name, user_id, updated_at);
`

// chunkVectorsDDL 文档 chunk 向量表：vector 为 float32 little-endian BLOB，
// 复合主键 (chunk_id, model) 允许不同 embedding 模型的向量共存而不冲突。
const chunkVectorsDDL = `
CREATE TABLE IF NOT EXISTS document_chunk_vectors (
	chunk_id     TEXT NOT NULL,
	app_name     TEXT NOT NULL,
	user_id      TEXT NOT NULL,
	document_id  TEXT NOT NULL,
	chunk_index  INTEGER NOT NULL,
	dims         INTEGER NOT NULL,
	model        TEXT NOT NULL,
	vector       BLOB NOT NULL,
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (chunk_id, model)
);
CREATE INDEX IF NOT EXISTS idx_chunk_vectors_doc
ON document_chunk_vectors(app_name, user_id, document_id, model);
`

// documentOCRPagesDDL 扫描件/混合 PDF 页级 OCR 增量缓存表，主键 (app_name, user_id, url, page_no)。
const documentOCRPagesDDL = `
CREATE TABLE IF NOT EXISTS document_ocr_pages (
	app_name    TEXT NOT NULL,
	user_id     TEXT NOT NULL,
	url         TEXT NOT NULL,
	page_no     INTEGER NOT NULL,
	file_hash   TEXT NOT NULL DEFAULT '',
	source      TEXT NOT NULL DEFAULT 'rapidocr',
	text        TEXT NOT NULL DEFAULT '',
	avg_score   REAL NOT NULL DEFAULT 0,
	ocr_version INTEGER NOT NULL DEFAULT 1,
	updated_at  INTEGER NOT NULL,
	PRIMARY KEY (app_name, user_id, url, page_no)
);
CREATE INDEX IF NOT EXISTS idx_document_ocr_pages_doc
ON document_ocr_pages(app_name, user_id, url);
`

// migrateDocumentOCRPages 0015：建 document_ocr_pages 页级 OCR 增量缓存表。
func migrateDocumentOCRPages(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, documentOCRPagesDDL)
	return err
}

// migrateTraceTable 0004：建 request_traces 表。
func migrateTraceTable(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, TraceTablesDDL)
	return err
}

// migrateTokenUsage 0006：建 token_usage 表。
func migrateTokenUsage(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, tokenUsageDDL)
	return err
}

// migrateExtMirror 0005：建 ext_session_mirror 表。
func migrateExtMirror(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, extMirrorDDL)
	return err
}

// migrateDocumentContents 0007：建 document_contents 表。
func migrateDocumentContents(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, documentContentsDDL)
	return err
}

// migrateAutoAbsorbCursors 0012：建 auto_absorb_cursors 表。
func migrateAutoAbsorbCursors(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, autoAbsorbCursorsDDL)
	return err
}

// migrateAutoAbsorbTelemetry 0013：建 auto_absorb_logs 决策账本表，并为 knowledge_items
// 增加 recall_count / compare_count / last_recalled_at 消费反馈三列。
func migrateAutoAbsorbTelemetry(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, autoAbsorbLogsDDL); err != nil {
		return err
	}
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"recall_count", `ALTER TABLE knowledge_items ADD COLUMN recall_count INTEGER NOT NULL DEFAULT 0`},
		{"compare_count", `ALTER TABLE knowledge_items ADD COLUMN compare_count INTEGER NOT NULL DEFAULT 0`},
		{"last_recalled_at", `ALTER TABLE knowledge_items ADD COLUMN last_recalled_at INTEGER NOT NULL DEFAULT 0`},
	} {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info('knowledge_items') WHERE name='`+col.name+`'`).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
			return err
		}
	}
	return nil
}
