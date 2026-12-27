package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/log"
	"absorb-agent/internal/store/storage"
)

// ListAutoAbsorbCandidates 查询满足巡检条件的 (session_id, scope_id) 候选窗口：
//   - 排除空 scope 与 excludeScopeID（如通用对话 "general"）；
//   - scope_urls.last_seen 落在 [activeAfter, idleBefore]（防冷启动历史轰炸 + 静默门槛）；
//   - fail_count < maxFails（连续失败达上限则跳过防死循环）；
//   - 对应 session 存在 seq > evaluated_seq 的未评估事件；
//   - 按 last_seen 升序返回（老到新，保证跨文章知识按真实阅读顺序演化）。
func (ss *sqliteStore) ListAutoAbsorbCandidates(
	ctx context.Context,
	app, user string,
	activeAfter, idleBefore time.Time,
	excludeScopeID string,
	maxFails, limit int,
) ([]storage.AutoAbsorbScope, error) {
	if limit <= 0 {
		limit = 20
	}
	if maxFails <= 0 {
		maxFails = 3
	}
	ss.mu.RLock()
	defer ss.mu.RUnlock()

	rows, err := ss.db.QueryContext(ctx, `
		SELECT su.session_id,
		       su.scope_id,
		       su.url,
		       COALESCE(pt.page_title, ''),
		       su.last_seen,
		       COALESCE(c.evaluated_seq, 0),
		       COALESCE(c.absorbed_seq, 0),
		       (SELECT COALESCE(MAX(se.seq), 0) FROM session_events se
		        WHERE se.app_name = su.app_name
		          AND se.user_id = su.user_id
		          AND se.session_id = su.session_id) AS max_seq,
		       CASE
		         WHEN COALESCE(c.fail_count, 0) >= ? AND su.last_seen > COALESCE(c.updated_at, 0) THEN 0
		         ELSE COALESCE(c.fail_count, 0)
		       END
		FROM scope_urls su
		LEFT JOIN auto_absorb_cursors c
		  ON c.app_name = su.app_name
		 AND c.user_id = su.user_id
		 AND c.session_id = su.session_id
		 AND c.scope_id = su.scope_id
		LEFT JOIN page_texts pt
		  ON pt.app_name = su.app_name
		 AND pt.user_id = su.user_id
		 AND pt.session_id = su.session_id
		 AND pt.scope_id = su.scope_id
		WHERE su.app_name = ?
		  AND su.user_id = ?
		  AND su.scope_id != ''
		  AND su.scope_id != ?
		  AND su.last_seen >= ?
		  AND su.last_seen <= ?
		  AND (COALESCE(c.fail_count, 0) < ? OR su.last_seen > COALESCE(c.updated_at, 0))
		  AND EXISTS (
		    SELECT 1 FROM session_events se
		    WHERE se.app_name = su.app_name
		      AND se.user_id = su.user_id
		      AND se.session_id = su.session_id
		      AND se.seq > COALESCE(c.evaluated_seq, 0)
		  )
		ORDER BY su.last_seen ASC
		LIMIT ?`,
		maxFails, app, user, excludeScopeID, activeAfter.Unix(), idleBefore.Unix(), maxFails, limit)
	if err != nil {
		return nil, fmt.Errorf("list auto absorb candidates: %w", err)
	}
	defer rows.Close()

	var out []storage.AutoAbsorbScope
	for rows.Next() {
		var item storage.AutoAbsorbScope
		var lastSeen int64
		if err := rows.Scan(
			&item.SessionID,
			&item.ScopeID,
			&item.URL,
			&item.PageTitle,
			&lastSeen,
			&item.EvaluatedSeq,
			&item.AbsorbedSeq,
			&item.SessionMaxSeq,
			&item.FailCount,
		); err != nil {
			return nil, fmt.Errorf("scan auto absorb candidate: %w", err)
		}
		item.LastSeen = time.Unix(lastSeen, 0)
		out = append(out, item)
	}
	return out, rows.Err()
}

// UpsertAutoAbsorbCursor 持久化某 (session_id, scope_id) 的双游标与失败计数。
func (ss *sqliteStore) UpsertAutoAbsorbCursor(
	ctx context.Context,
	app, user, sessionID, scopeID string,
	evaluatedSeq, absorbedSeq int64,
	failCount int,
) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx, `
		INSERT INTO auto_absorb_cursors(
			app_name, user_id, session_id, scope_id,
			evaluated_seq, absorbed_seq, fail_count, updated_at
		) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(app_name, user_id, session_id, scope_id)
		DO UPDATE SET
			evaluated_seq = excluded.evaluated_seq,
			absorbed_seq  = excluded.absorbed_seq,
			fail_count    = excluded.fail_count,
			updated_at    = excluded.updated_at`,
		app, user, sessionID, scopeID, evaluatedSeq, absorbedSeq, failCount, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("upsert auto absorb cursor: %w", err)
	}
	return nil
}

// ListScopeRawEventsAfter 读取某会话中 seq > afterSeq 且精确匹配 filterKey 的原始事件（seq 升序）。
// 反序列化在锁外执行，避免大事件解码阻塞其他读写；坏 JSON 行跳过并告警。
func (ss *sqliteStore) ListScopeRawEventsAfter(
	ctx context.Context,
	key session.Key,
	filterKey string,
	afterSeq int64,
) ([]storage.RawEventRow, error) {
	if err := key.CheckSessionKey(); err != nil {
		return nil, err
	}
	type rawPair struct {
		seq int64
		raw string
	}

	ss.mu.RLock()
	rows, err := ss.db.QueryContext(ctx,
		`SELECT seq, event FROM session_events
		 WHERE app_name=? AND user_id=? AND session_id=? AND seq > ?
		 ORDER BY seq ASC`,
		key.AppName, key.UserID, key.SessionID, afterSeq)
	if err != nil {
		ss.mu.RUnlock()
		return nil, fmt.Errorf("query scope raw events: %w", err)
	}
	var pairs []rawPair
	for rows.Next() {
		var p rawPair
		if err := rows.Scan(&p.seq, &p.raw); err != nil {
			rows.Close()
			ss.mu.RUnlock()
			return nil, err
		}
		pairs = append(pairs, p)
	}
	rowsErr := rows.Err()
	rows.Close()
	ss.mu.RUnlock()
	if rowsErr != nil {
		return nil, rowsErr
	}

	out := make([]storage.RawEventRow, 0, len(pairs))
	for _, p := range pairs {
		var evt event.Event
		if err := json.Unmarshal([]byte(p.raw), &evt); err != nil {
			log.Warnf("[Absorb] session_events 坏 JSON 行跳过 (auto_absorb, session=%s seq=%d): %v",
				key.SessionID, p.seq, err)
			continue
		}
		if filterKey != "" && evt.FilterKey != filterKey {
			continue
		}
		out = append(out, storage.RawEventRow{Seq: p.seq, Event: evt})
	}
	return out, nil
}

// InsertAutoAbsorbLog 追加一条自动沉淀决策审计日志（只增不改）。
func (ss *sqliteStore) InsertAutoAbsorbLog(ctx context.Context, rec *storage.AutoAbsorbLog) error {
	if rec == nil {
		return nil
	}
	ts := rec.CreatedAt
	if ts.IsZero() {
		ts = time.Now()
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	_, err := ss.db.ExecContext(ctx, `
		INSERT INTO auto_absorb_logs(
			app_name, user_id, session_id, scope_id,
			page_url, page_title, seq_from, seq_to, round_count,
			decision, item_id, item_title, reason, error_msg,
			model, latency_ms, prompt_tokens, cached_tokens, created_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.AppName, rec.UserID, rec.SessionID, rec.ScopeID,
		rec.PageURL, rec.PageTitle, rec.SeqFrom, rec.SeqTo, rec.RoundCount,
		rec.Decision, rec.ItemID, rec.ItemTitle, rec.Reason, rec.ErrorMsg,
		rec.Model, rec.LatencyMs, rec.PromptTokens, rec.CachedTokens, ts.Unix())
	if err != nil {
		return fmt.Errorf("insert auto absorb log: %w", err)
	}
	return nil
}
