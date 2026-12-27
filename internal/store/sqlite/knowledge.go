package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"absorb-agent/internal/store/storage"
)

// 知识持久化：knowledge_items 与 knowledge_sources 两表。
// 无外键，引用完整性由单事务写/删保证；UpdateKnowledgeText 不触碰 sources。

// queryRower 统一 *sql.DB / *sql.Tx 的 QueryRowContext，供读行辅助函数复用。
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const knowledgeItemCols = `id, app_name, user_id, title, ai_summary, user_understanding, status,
	origin_session_id, origin_event_id, dedup_key, recall_count, compare_count, last_recalled_at, created_at, updated_at`

const knowledgeSourceCols = `id, item_id, app_name, user_id, source_type, source_title, source_url,
	quote_text, source_session_id, source_event_id, source_document_id, created_at`

// scanKnowledgeItem 读出一行 knowledge_items。
func scanKnowledgeItem(sc scanner) (*storage.KnowledgeItem, error) {
	var it storage.KnowledgeItem
	var lastRecalled, created, updated int64
	if err := sc.Scan(&it.ID, &it.AppName, &it.UserID, &it.Title, &it.AISummary, &it.UserUnderstanding,
		&it.Status, &it.OriginSessionID, &it.OriginEventID, &it.DedupKey,
		&it.RecallCount, &it.CompareCount, &lastRecalled, &created, &updated); err != nil {
		return nil, err
	}
	if lastRecalled > 0 {
		it.LastRecalledAt = time.Unix(lastRecalled, 0)
	}
	it.CreatedAt = time.Unix(created, 0)
	it.UpdatedAt = time.Unix(updated, 0)
	return &it, nil
}

// scanKnowledgeSource 读出一行 knowledge_sources。
func scanKnowledgeSource(sc scanner) (*storage.KnowledgeSource, error) {
	var src storage.KnowledgeSource
	var created int64
	if err := sc.Scan(&src.ID, &src.ItemID, &src.AppName, &src.UserID, &src.SourceType, &src.SourceTitle,
		&src.SourceURL, &src.QuoteText, &src.SourceSessionID, &src.SourceEventID, &src.SourceDocumentID, &created); err != nil {
		return nil, err
	}
	src.CreatedAt = time.Unix(created, 0)
	return &src, nil
}

// getKnowledgeItemRow 按任意条件读单条知识条目；无行返回 sql.ErrNoRows 由调用方定性。
func getKnowledgeItemRow(ctx context.Context, q queryRower, query string, args ...any) (*storage.KnowledgeItem, error) {
	return scanKnowledgeItem(q.QueryRowContext(ctx, query, args...))
}

// CreateKnowledge 幂等创建：单事务写 item + N 条 sources；同 (app,user,dedup_key)
// 已存在时（INSERT OR IGNORE 未命中）回读既有条目返回 created=false，不新增、
// 不触碰既有 sources。时间戳由本层填充。
func (ss *sqliteStore) CreateKnowledge(ctx context.Context, app, user string, item *storage.KnowledgeItem, sources []*storage.KnowledgeSource) (*storage.KnowledgeItem, bool, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	tx, err := ss.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO knowledge_items(`+knowledgeItemCols+`)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.ID, app, user, item.Title, item.AISummary, item.UserUnderstanding, item.Status,
		item.OriginSessionID, item.OriginEventID, item.DedupKey, 0, 0, 0, now, now)
	if err != nil {
		return nil, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if n == 0 {
		// 幂等命中：dedup 唯一索引拦下重复提交，回读既有条目（原子，无双击竞态窗口）
		existing, err := getKnowledgeItemRow(ctx, tx,
			`SELECT `+knowledgeItemCols+` FROM knowledge_items WHERE app_name=? AND user_id=? AND dedup_key=?`,
			app, user, item.DedupKey)
		if err != nil {
			return nil, false, err
		}
		return existing, false, nil
	}
	for _, src := range sources {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO knowledge_sources(`+knowledgeSourceCols+`)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			src.ID, item.ID, app, user, src.SourceType, src.SourceTitle, src.SourceURL,
			src.QuoteText, src.SourceSessionID, src.SourceEventID, src.SourceDocumentID, now); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	// 回填本层填充的时间戳与来源计数：调用方拿到的快照须与库内一致（否则前端看到零值）
	item.SourceCount = len(sources)
	item.CreatedAt = time.Unix(now, 0)
	item.UpdatedAt = item.CreatedAt
	return item, true, nil
}

// GetKnowledge 按 ID 读取条目与全部来源（来源按写入顺序）；不存在返回 (nil, nil, nil)。
func (ss *sqliteStore) GetKnowledge(ctx context.Context, app, user, id string) (*storage.KnowledgeItem, []*storage.KnowledgeSource, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	item, err := getKnowledgeItemRow(ctx, ss.db,
		`SELECT `+knowledgeItemCols+` FROM knowledge_items WHERE app_name=? AND user_id=? AND id=?`,
		app, user, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	rows, err := ss.db.QueryContext(ctx,
		`SELECT `+knowledgeSourceCols+` FROM knowledge_sources WHERE app_name=? AND user_id=? AND item_id=? ORDER BY created_at, rowid`,
		app, user, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var sources []*storage.KnowledgeSource
	for rows.Next() {
		src, err := scanKnowledgeSource(rows)
		if err != nil {
			return nil, nil, err
		}
		sources = append(sources, src)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	item.SourceCount = len(sources)
	return item, sources, nil
}

// ListKnowledge 按 status 过滤列出条目（status 空串=全部），按更新时间新→旧。
// 通过聚合子查询一次带出 source_count（零 N+1 查询）；完整来源正文由 GetKnowledge 按需读取。
func (ss *sqliteStore) ListKnowledge(ctx context.Context, app, user, status string) ([]*storage.KnowledgeItem, error) {
	ss.mu.RLock()
	defer ss.mu.RUnlock()
	query := `SELECT ki.id, ki.app_name, ki.user_id, ki.title, ki.ai_summary, ki.user_understanding, ki.status,
		ki.origin_session_id, ki.origin_event_id, ki.dedup_key, ki.recall_count, ki.compare_count,
		ki.last_recalled_at, ki.created_at, ki.updated_at, COALESCE(sc.cnt, 0)
		FROM knowledge_items ki
		LEFT JOIN (
			SELECT item_id, COUNT(*) AS cnt FROM knowledge_sources WHERE app_name=? AND user_id=? GROUP BY item_id
		) sc ON sc.item_id = ki.id
		WHERE ki.app_name=? AND ki.user_id=?`
	args := []any{app, user, app, user}
	if status != "" {
		query += ` AND ki.status=?`
		args = append(args, status)
	}
	query += ` ORDER BY ki.updated_at DESC, ki.rowid DESC`
	rows, err := ss.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*storage.KnowledgeItem
	for rows.Next() {
		var it storage.KnowledgeItem
		var lastRecalled, created, updated int64
		if err := rows.Scan(&it.ID, &it.AppName, &it.UserID, &it.Title, &it.AISummary, &it.UserUnderstanding,
			&it.Status, &it.OriginSessionID, &it.OriginEventID, &it.DedupKey,
			&it.RecallCount, &it.CompareCount, &lastRecalled, &created, &updated, &it.SourceCount); err != nil {
			return nil, err
		}
		if lastRecalled > 0 {
			it.LastRecalledAt = time.Unix(lastRecalled, 0)
		}
		it.CreatedAt = time.Unix(created, 0)
		it.UpdatedAt = time.Unix(updated, 0)
		out = append(out, &it)
	}
	return out, rows.Err()
}

// UpdateKnowledgeText 编辑可变文本三列（title/ai_summary/user_understanding），
// 刷新 updated_at。语句层面不触碰 knowledge_sources。
func (ss *sqliteStore) UpdateKnowledgeText(ctx context.Context, app, user, id, title, aiSummary, userUnderstanding string) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx,
		`UPDATE knowledge_items SET title=?, ai_summary=?, user_understanding=?, updated_at=?
		 WHERE app_name=? AND user_id=? AND id=?`,
		title, aiSummary, userUnderstanding, time.Now().Unix(), app, user, id)
	return err
}

// AppendKnowledgeSources 向已有条目追加来源（1:N 合并演进用），单事务写入并刷新条目 updated_at。
// 同条目内已存在相同 (source_type, source_url, quote_text) 时静默跳过，避免多次合并产生重复来源行。
func (ss *sqliteStore) AppendKnowledgeSources(ctx context.Context, app, user, itemID string, sources []*storage.KnowledgeSource) error {
	if len(sources) == 0 {
		return nil
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	tx, err := ss.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	inserted, err := insertKnowledgeSourcesTx(ctx, tx, app, user, itemID, sources, now)
	if err != nil {
		return err
	}
	if inserted > 0 {
		if _, err := tx.ExecContext(ctx,
			`UPDATE knowledge_items SET updated_at=? WHERE app_name=? AND user_id=? AND id=?`,
			now, app, user, itemID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MergeKnowledge 在单事务内原子更新条目文本并追加去重后的来源，避免半提交状态。
func (ss *sqliteStore) MergeKnowledge(ctx context.Context, app, user, id, title, aiSummary, userUnderstanding string, sources []*storage.KnowledgeSource) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	tx, err := ss.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx,
		`UPDATE knowledge_items SET title=?, ai_summary=?, user_understanding=?, updated_at=?
		 WHERE app_name=? AND user_id=? AND id=?`,
		title, aiSummary, userUnderstanding, now, app, user, id); err != nil {
		return err
	}
	if _, err := insertKnowledgeSourcesTx(ctx, tx, app, user, id, sources, now); err != nil {
		return err
	}
	return tx.Commit()
}

func insertKnowledgeSourcesTx(ctx context.Context, tx *sql.Tx, app, user, itemID string, sources []*storage.KnowledgeSource, now int64) (int, error) {
	inserted := 0
	for _, src := range sources {
		if src == nil {
			continue
		}
		res, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO knowledge_sources(`+knowledgeSourceCols+`)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			src.ID, itemID, app, user, src.SourceType, src.SourceTitle, src.SourceURL,
			src.QuoteText, src.SourceSessionID, src.SourceEventID, src.SourceDocumentID, now)
		if err != nil {
			return inserted, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	return inserted, nil
}

// RecordKnowledgeRecall 批量累加召回次数并刷新最近召回时间（不修改 updated_at，不影响列表排序）。
func (ss *sqliteStore) RecordKnowledgeRecall(ctx context.Context, app, user string, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(itemIDs))
	uniq := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(uniq)), ",")
	args := make([]any, 0, len(uniq)+3)
	args = append(args, time.Now().Unix(), app, user)
	for _, id := range uniq {
		args = append(args, id)
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx,
		`UPDATE knowledge_items
		 SET recall_count = recall_count + 1, last_recalled_at = ?
		 WHERE app_name = ? AND user_id = ? AND id IN (`+ph+`)`, args...)
	return err
}

// RecordKnowledgeCompare 累加用户主动点击「比较新旧理解」的强正反馈次数（不修改 updated_at）。
func (ss *sqliteStore) RecordKnowledgeCompare(ctx context.Context, app, user, itemID string) error {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return nil
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx,
		`UPDATE knowledge_items
		 SET compare_count = compare_count + 1, last_recalled_at = ?
		 WHERE app_name = ? AND user_id = ? AND id = ?`,
		time.Now().Unix(), app, user, itemID)
	return err
}

// SetKnowledgeStatus 归档/重开（软删除语义），刷新 updated_at。
func (ss *sqliteStore) SetKnowledgeStatus(ctx context.Context, app, user, id, status string) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx,
		`UPDATE knowledge_items SET status=?, updated_at=? WHERE app_name=? AND user_id=? AND id=?`,
		status, time.Now().Unix(), app, user, id)
	return err
}

// DeleteKnowledge 硬删除：单事务先清 sources 再删 item（引用完整性由本层保证）；
// 目标不存在时为幂等空操作。
func (ss *sqliteStore) DeleteKnowledge(ctx context.Context, app, user, id string) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	tx, err := ss.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM knowledge_sources WHERE app_name=? AND user_id=? AND item_id=?`, app, user, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM knowledge_items WHERE app_name=? AND user_id=? AND id=?`, app, user, id); err != nil {
		return err
	}
	return tx.Commit()
}

// searchPrefilterCap 候选召回硬上限：打分在服务层，预筛只决定进入打分池的规模。
// 200 保证旧但高度相关的知识不被新近记录挤出打分池（updated_at 降序预筛的
// 副作用）；数据量扩大后再考虑 FTS5/SQL 相关性排序。
const searchPrefilterCap = 200

// likePattern 生成含转义的 LIKE 模式（ESCAPE '\'）：关键词中的 %、_、\ 按字面匹配。
func likePattern(kw string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(kw) + "%"
}

// SearchKnowledgeWithSources 按关键词 LIKE 预筛 active 知识条目（匹配条目文本或来源字段），
// 并批量回填命中条目的全部来源；keywords 为空返回空切片。
func (ss *sqliteStore) SearchKnowledgeWithSources(ctx context.Context, app, user string, keywords []string, limit int) ([]*storage.KnowledgeHit, error) {
	kws := make([]string, 0, len(keywords))
	for _, kw := range keywords {
		if kw = strings.TrimSpace(kw); kw != "" {
			kws = append(kws, kw)
		}
	}
	if len(kws) == 0 {
		return []*storage.KnowledgeHit{}, nil
	}
	if limit <= 0 {
		limit = searchPrefilterCap
	}
	if limit > searchPrefilterCap {
		limit = searchPrefilterCap
	}

	// OR 链：items 三字段 + sources 两字段（EXISTS），
	// 逐 (关键词, 字段) 展开占位符，与参数严格对齐。
	var conds []string
	args := []any{app, user}
	itemCols := []string{"title", "ai_summary", "user_understanding"}
	for _, kw := range kws {
		pat := likePattern(kw)
		for _, col := range itemCols {
			conds = append(conds, "ki."+col+` LIKE ? ESCAPE '\'`)
			args = append(args, pat)
		}
		conds = append(conds,
			`EXISTS(SELECT 1 FROM knowledge_sources ks WHERE ks.item_id=ki.id AND (ks.quote_text LIKE ? ESCAPE '\' OR ks.source_title LIKE ? ESCAPE '\'))`)
		args = append(args, pat, pat)
	}

	query := `SELECT ` + knowledgeItemCols + ` FROM knowledge_items ki
		WHERE ki.app_name=? AND ki.user_id=? AND ki.status='active'
		  AND (` + strings.Join(conds, " OR ") + `)
		ORDER BY updated_at DESC, rowid DESC LIMIT ?`
	args = append(args, limit)

	ss.mu.RLock()
	defer ss.mu.RUnlock()
	rows, err := ss.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var items []*storage.KnowledgeItem
	ids := map[string]bool{}
	for rows.Next() {
		it, err := scanKnowledgeItem(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, it)
		ids[it.ID] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(items) == 0 {
		return []*storage.KnowledgeHit{}, nil
	}

	// 批量回填命中条目的全部来源（单查 IN 列表，避免 N+1）
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	sargs := make([]any, 0, len(ids)+2)
	sargs = append(sargs, app, user)
	for _, it := range items {
		sargs = append(sargs, it.ID)
	}
	srows, err := ss.db.QueryContext(ctx,
		`SELECT `+knowledgeSourceCols+` FROM knowledge_sources
		 WHERE app_name=? AND user_id=? AND item_id IN (`+ph+`) ORDER BY created_at, rowid`, sargs...)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	sourcesByItem := map[string][]*storage.KnowledgeSource{}
	for srows.Next() {
		src, err := scanKnowledgeSource(srows)
		if err != nil {
			return nil, err
		}
		sourcesByItem[src.ItemID] = append(sourcesByItem[src.ItemID], src)
	}
	if err := srows.Err(); err != nil {
		return nil, err
	}
	out := make([]*storage.KnowledgeHit, 0, len(items))
	for _, it := range items {
		out = append(out, &storage.KnowledgeHit{Item: it, Sources: sourcesByItem[it.ID]})
	}
	return out, nil
}
