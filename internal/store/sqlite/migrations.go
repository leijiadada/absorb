package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"absorb-agent/internal/store/storage"
)

// ---------- schema 迁移引擎 ----------
// 约束：
//   - 版本权威是 schema_migrations 账本（单调递增整数）；
//   - 每条迁移在单事务内完成 DDL 与账本写入，崩溃自动回滚；
//   - 有 pending 迁移时先以 VACUUM INTO 自动备份；
//   - 库版本高于代码版本时拒绝启动（降级保护）。

// schemaVersion 本版本代码所支持的数据库 schema 版本。
// 每次增改表结构或数据语义：migrations 追加一条，并把此常量 +1。
const schemaVersion = 15

// migration 一条前向迁移。Up 在单个事务内执行。
type migration struct {
	Version int
	Name    string
	Up      func(ctx context.Context, tx *sql.Tx) error
}

// migrations 前向迁移清单（按 Version 升序）。
// 规则：只许追加到末尾且 Version = 上一条 + 1；禁止修改已发布条目——已应用过的库
// 不会重跑，改动会让不同用户的库停留在不一致状态。
var migrations = []migration{
	{
		Version: 1,
		Name:    "model_configs_tri_state",
		Up:      migrateModelConfigs,
	},
	{
		Version: 2,
		Name:    "knowledge_tables",
		Up:      migrateKnowledgeTables,
	},
	{
		Version: 3,
		Name:    "documents_and_source_doc_id",
		Up:      migrateDocuments,
	},
	{
		Version: 4,
		Name:    "request_traces",
		Up:      migrateTraceTable,
	},
	{
		Version: 5,
		Name:    "ext_session_mirror",
		Up:      migrateExtMirror,
	},
	{
		Version: 6,
		Name:    "token_usage",
		Up:      migrateTokenUsage,
	},
	{
		Version: 7,
		Name:    "document_contents",
		Up:      migrateDocumentContents,
	},
	{
		Version: 8,
		Name:    "document_index",
		Up:      migrateDocumentIndex,
	},
	{
		Version: 9,
		Name:    "document_chunk_vectors",
		Up:      migrateChunkVectors,
	},
	{
		Version: 10,
		Name:    "document_vector_state",
		Up:      migrateDocumentVectorState,
	},
	{
		Version: 11,
		Name:    "document_content_heading_marks",
		Up:      migrateDocumentHeadingMarks,
	},
	{
		Version: 12,
		Name:    "auto_absorb_cursors",
		Up:      migrateAutoAbsorbCursors,
	},
	{
		Version: 13,
		Name:    "auto_absorb_telemetry",
		Up:      migrateAutoAbsorbTelemetry,
	},
	{
		Version: 14,
		Name:    "knowledge_source_unique_with_url",
		Up:      migrateKnowledgeSourceUniqueWithURL,
	},
	{
		Version: 15,
		Name:    "document_ocr_pages",
		Up:      migrateDocumentOCRPages,
	},
}

// migrateKnowledgeSourceUniqueWithURL 0014：把 knowledge_sources 唯一索引补齐 source_url，
// 修复跨文章 conversation 来源（quote_text 均为空串）合并时的假唯一键冲突。
func migrateKnowledgeSourceUniqueWithURL(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS uq_knowledge_source_quote`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_knowledge_source_quote ON knowledge_sources(item_id, source_type, source_url, quote_text)`)
	return err
}

// migrateDocumentHeadingMarks 0011：为 document_contents 增加可空的 heading_marks 列（章节标题元数据 JSON）。
func migrateDocumentHeadingMarks(ctx context.Context, tx *sql.Tx) error {
	var cols int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('document_contents') WHERE name='heading_marks'`).Scan(&cols); err != nil {
		return err
	}
	if cols > 0 {
		return nil // 新库：DDL 已含该列
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE document_contents ADD COLUMN heading_marks TEXT`)
	return err
}

// migrateDocumentVectorState 0010：为 document_index_state 增加向量状态四列，
// 并将 document_chunk_vectors 主键从 chunk_id 重建为 (chunk_id, model)（SQLite 无原地改主键 ALTER）。
func migrateDocumentVectorState(ctx context.Context, tx *sql.Tx) error {
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"vector_model", `ALTER TABLE document_index_state ADD COLUMN vector_model TEXT NOT NULL DEFAULT ''`},
		{"vector_status", `ALTER TABLE document_index_state ADD COLUMN vector_status TEXT NOT NULL DEFAULT ''`},
		{"vector_count", `ALTER TABLE document_index_state ADD COLUMN vector_count INTEGER NOT NULL DEFAULT 0`},
		{"vector_error", `ALTER TABLE document_index_state ADD COLUMN vector_error TEXT NOT NULL DEFAULT ''`},
	} {
		var cols int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info('document_index_state') WHERE name='`+col.name+`'`).Scan(&cols); err != nil {
			return err
		}
		if cols > 0 {
			continue // 新库：DDL 已含该列
		}
		if _, err := tx.ExecContext(ctx, col.ddl); err != nil {
			return err
		}
	}
	// 向量表复合主键重建：model 不在主键中 = 旧结构
	var modelPK int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('document_chunk_vectors') WHERE name='model' AND pk>0`).Scan(&modelPK); err != nil {
		return err
	}
	if modelPK > 0 {
		return nil // 新库：DDL 已是 (chunk_id, model) 复合主键
	}
	_, err := tx.ExecContext(ctx, `
	CREATE TABLE document_chunk_vectors_new (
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
	INSERT INTO document_chunk_vectors_new
		SELECT chunk_id, app_name, user_id, document_id, chunk_index, dims, model, vector, created_at
		FROM document_chunk_vectors;
	DROP TABLE document_chunk_vectors;
	ALTER TABLE document_chunk_vectors_new RENAME TO document_chunk_vectors;
	CREATE INDEX IF NOT EXISTS idx_chunk_vectors_doc
	ON document_chunk_vectors(app_name, user_id, document_id, model);
	`)
	return err
}

// migrateChunkVectors 0009：建文档 chunk 向量表。
func migrateChunkVectors(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, chunkVectorsDDL)
	return err
}

// migrateDocumentIndex 0008：建文档检索索引三表（document_chunks / FTS5 / index_state）。
func migrateDocumentIndex(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, documentIndexDDL)
	return err
}

// migrateModelConfigs 0001：补 model_configs 新列并将 thinking 转为三态（0=跟随默认 1=开 2=关）。
func migrateModelConfigs(ctx context.Context, tx *sql.Tx) error {
	var cols int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('model_configs') WHERE name='image_support'`).Scan(&cols); err != nil {
		return err
	}
	if cols > 0 {
		return nil // 新库：DDL 已含新列
	}
	for _, ddl := range []string{
		`ALTER TABLE model_configs ADD COLUMN tool_rounds INTEGER`,
		`ALTER TABLE model_configs ADD COLUMN image_support INTEGER NOT NULL DEFAULT 1`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE model_configs SET thinking = CASE WHEN thinking = 1 THEN 1 ELSE 2 END`)
	return err
}

// migrateKnowledgeTables 0002：建知识持久化两表与索引。
func migrateKnowledgeTables(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, knowledgeTablesDDL)
	return err
}

// migrateDocuments 0003：建 documents 表，并为 knowledge_sources 补 source_document_id 列。
func migrateDocuments(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, documentsDDL); err != nil {
		return err
	}
	var cols int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('knowledge_sources') WHERE name='source_document_id'`).Scan(&cols); err != nil {
		return err
	}
	if cols > 0 {
		return nil // 新库：DDL 已含新列
	}
	_, err := tx.ExecContext(ctx,
		`ALTER TABLE knowledge_sources ADD COLUMN source_document_id TEXT NOT NULL DEFAULT ''`)
	return err
}

const migrationsTableDDL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	applied_at INTEGER NOT NULL
)`

// backupKeep 迁移前自动备份的保留份数（按备份名倒序保留，超出删除）。
const backupKeep = 3

// preflightMigrate 在执行任何 DDL 前检查已有库的版本并按需做升级前一致性备份：
//   - 若库版本高于当前构建（旧程序误开新库），立即拒绝，确保不执行任何 schemaDDL；
//   - 若存在待应用迁移，先对原始旧库执行 VACUUM INTO 备份，避免备份中混入新表结构。
func (ss *sqliteStore) preflightMigrate(ctx context.Context) (backedUp bool, err error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	applied := 0
	if ss.tableExists(ctx, "schema_migrations") {
		applied, err = ss.appliedVersion(ctx)
		if err != nil {
			return false, err
		}
	}
	if applied > schemaVersion {
		return false, fmt.Errorf("database schema v%d is newer than this build v%d; please upgrade Absorb (a backup of the old database is kept next to it)",
			applied, schemaVersion)
	}
	if len(pendingMigrations(applied)) == 0 {
		return false, nil
	}
	label := fmt.Sprintf("v%d-to-v%d", applied, schemaVersion)
	if _, err := ss.backup(ctx, label); err != nil {
		return false, err
	}
	return true, nil
}

// Migrate 把数据库推进到 schemaVersion：建账本 → 读已应用版本 → 有 pending 则先备份 →
// 顺序应用 → 同步 PRAGMA user_version。每次启动都调用；无 pending 时仅一次查询。
// fresh 表示本次调用前库里没有任何业务表（全新库）：跳过备份，避免首启产出空库备份。
func (ss *sqliteStore) Migrate(ctx context.Context, fresh bool) error {
	return ss.migrate(ctx, fresh, false)
}

func (ss *sqliteStore) migrate(ctx context.Context, fresh, alreadyBackedUp bool) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	if err := ss.ensureMigrationsTable(ctx); err != nil {
		return err
	}
	applied, err := ss.appliedVersion(ctx)
	if err != nil {
		return err
	}
	if applied > schemaVersion {
		// 库由更新的应用版本创建/迁移过：旧代码继续写可能损坏数据，拒绝启动。
		return fmt.Errorf("database schema v%d is newer than this build v%d; please upgrade Absorb (a backup of the old database is kept next to it)",
			applied, schemaVersion)
	}
	pending := pendingMigrations(applied)
	if len(pending) == 0 {
		return nil
	}
	if !fresh && !alreadyBackedUp {
		label := fmt.Sprintf("v%d-to-v%d", applied, schemaVersion)
		if _, err := ss.backup(ctx, label); err != nil {
			return err
		}
	}
	for _, m := range pending {
		if err := ss.applyMigration(ctx, m); err != nil {
			return fmt.Errorf("apply migration %04d %s: %w", m.Version, m.Name, err)
		}
	}
	if _, err := ss.db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return fmt.Errorf("set user_version: %w", err)
	}
	return nil
}

func (ss *sqliteStore) ensureMigrationsTable(ctx context.Context) error {
	_, err := ss.db.ExecContext(ctx, migrationsTableDDL)
	return err
}

// appliedVersion 账本中的最高已应用版本；空账本返回 0。
func (ss *sqliteStore) appliedVersion(ctx context.Context) (int, error) {
	var v sql.NullInt64
	if err := ss.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil {
		return 0, err
	}
	if !v.Valid {
		return 0, nil
	}
	return int(v.Int64), nil
}

// pendingMigrations 返回待应用迁移（version > applied，升序）。
func pendingMigrations(applied int) []migration {
	var out []migration
	for _, m := range migrations {
		if m.Version > applied {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out
}

// applyMigration 单条迁移：一个事务内执行 Up + 写账本，同事务提交（原子 + 幂等）。
func (ss *sqliteStore) applyMigration(ctx context.Context, m migration) error {
	tx, err := ss.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := m.Up(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations(version, name, applied_at) VALUES(?,?,?)`,
		m.Version, m.Name, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// tableExists 判断表是否存在（用于判定全新库）。
func (ss *sqliteStore) tableExists(ctx context.Context, name string) bool {
	var n int
	_ = ss.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0
}

// BackupNow 立即做一次一致性备份，返回备份文件路径（空串=非文件库，无需备份）。
// 升级模块的 PreApplyHook 调用它做升级前保全；不做任何 schema 变更。
func (ss *sqliteStore) BackupNow(ctx context.Context) (string, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.backup(ctx, "manual")
}

// SchemaInfo 数据层自描述：已应用 schema 版本 + 备份列表（新→旧）。
// 升级模块的 status 子命令与保全决策用；本方法会确保账本表存在（幂等）。
func (ss *sqliteStore) SchemaInfo(ctx context.Context) (storage.SchemaInfo, error) {
	if err := ss.ensureMigrationsTable(ctx); err != nil {
		return storage.SchemaInfo{}, err
	}
	version, err := ss.appliedVersion(ctx)
	if err != nil {
		return storage.SchemaInfo{}, err
	}
	return storage.SchemaInfo{Version: version, Backups: ss.backupNames()}, nil
}

// backup 一致性备份：VACUUM INTO 产出紧凑单文件快照，一致性由 SQLite 自身保证
// （无需停写、无需处理 -wal/-shm），失败即报错，不会静默产出坏副本。
// label 标注备份原因（迁移为 "v<from>-to-v<to>"，手动保全为 "manual"）。
func (ss *sqliteStore) backup(ctx context.Context, label string) (string, error) {
	if !ss.hasFileDB() {
		return "", nil // 内存库等无文件场景：跳过备份
	}
	dir := filepath.Dir(ss.dbPath)
	base := strings.TrimSuffix(filepath.Base(ss.dbPath), filepath.Ext(ss.dbPath))
	stamp := time.Now().Format("20060102-150405")
	dest := filepath.Join(dir, fmt.Sprintf("%s.%s.%s.bak", base, label, stamp))
	// 同名（同一秒内两次备份）时追加序号，避免 VACUUM INTO 因目标已存在而失败。
	for i := 2; ; i++ {
		if _, err := os.Stat(dest); os.IsNotExist(err) {
			break
		}
		dest = filepath.Join(dir, fmt.Sprintf("%s.%s.%s-%d.bak", base, label, stamp, i))
	}
	if _, err := ss.db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escapeSQLLiteral(dest))); err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	ss.pruneBackups(dir, base)
	return dest, nil
}

// backupNames 备份文件名（新→旧，按修改时间）。
func (ss *sqliteStore) backupNames() []string {
	if !ss.hasFileDB() {
		return nil
	}
	return listBackups(filepath.Dir(ss.dbPath),
		strings.TrimSuffix(filepath.Base(ss.dbPath), filepath.Ext(ss.dbPath)))
}

// listBackups 列出目录内某库的备份文件名，按修改时间倒序（新→旧）；
// 同一时刻创建的多个备份按文件名倒序稳定区分。不能依赖名字里的时间戳排序——
// 同一秒内的多次备份时间戳相同，字典序会给出错误的新旧关系。
func listBackups(dir, base string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type bak struct {
		name    string
		modTime time.Time
	}
	var baks []bak
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, base+".") || !strings.HasSuffix(name, ".bak") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		baks = append(baks, bak{name: name, modTime: info.ModTime()})
	}
	sort.Slice(baks, func(i, j int) bool {
		if !baks[i].modTime.Equal(baks[j].modTime) {
			return baks[i].modTime.After(baks[j].modTime)
		}
		return baks[i].name > baks[j].name
	})
	out := make([]string, 0, len(baks))
	for _, b := range baks {
		out = append(out, b.name)
	}
	return out
}

// pruneBackups 只保留最近 backupKeep 份备份，超出按新旧倒序删除。
func (ss *sqliteStore) pruneBackups(dir, base string) {
	names := listBackups(dir, base)
	if len(names) <= backupKeep {
		return
	}
	for _, name := range names[backupKeep:] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// escapeSQLLiteral 转义 SQL 字符串字面量中的单引号（VACUUM INTO 的目标路径）。
func escapeSQLLiteral(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}
