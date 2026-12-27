package sqlite

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/store/storage"
)

func TestAutoAbsorbStorageFlow(t *testing.T) {
	st, _ := openStore(t, "auto_absorb.db")
	ctx := context.Background()
	app, user := "absorb", "u1"
	key := session.Key{AppName: app, UserID: user, SessionID: "s1"}

	sess, err := st.CreateSession(ctx, key, nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	scopeA := storage.ScopeID("https://example.com/a")
	scopeGen := "general"
	if err := st.UpsertScopeURL(ctx, app, user, "s1", scopeA, "https://example.com/a"); err != nil {
		t.Fatalf("UpsertScopeURL A: %v", err)
	}
	if err := st.UpsertScopeURL(ctx, app, user, "s1", scopeGen, "general"); err != nil {
		t.Fatalf("UpsertScopeURL general: %v", err)
	}
	if err := st.SavePageText(ctx, app, user, "s1", scopeA, "Article A", "body"); err != nil {
		t.Fatalf("SavePageText: %v", err)
	}

	// 将 scopeA 的 last_seen 调到 20 分钟前，使其满足 15 分钟静默条件
	now := time.Now()
	st.mu.Lock()
	_, err = st.db.ExecContext(ctx,
		`UPDATE scope_urls SET last_seen=? WHERE session_id=?`,
		now.Add(-20*time.Minute).Unix(), "s1")
	st.mu.Unlock()
	if err != nil {
		t.Fatalf("update last_seen: %v", err)
	}

	for _, ev := range []*event.Event{
		{Version: event.CurrentVersion, FilterKey: scopeA, Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "问题：什么是 B+ 树"}}}}},
		{Version: event.CurrentVersion, FilterKey: scopeA, Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "B+ 树矮胖"}}}}},
		{Version: event.CurrentVersion, FilterKey: scopeGen, Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "问题：今天天气"}}}}},
	} {
		if err := st.AppendEvent(ctx, sess, ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}

	// 1. 候选扫描应命中 scopeA，排除 general
	cands, err := st.ListAutoAbsorbCandidates(ctx, app, user, now.Add(-time.Hour), now.Add(-15*time.Minute), scopeGen, 3, 10)
	if err != nil {
		t.Fatalf("ListAutoAbsorbCandidates: %v", err)
	}
	if len(cands) != 1 || cands[0].ScopeID != scopeA || cands[0].PageTitle != "Article A" {
		t.Fatalf("unexpected candidates: %+v", cands)
	}

	// 2. ListScopeRawEventsAfter 精确按 filterKey 过滤
	rows, err := st.ListScopeRawEventsAfter(ctx, key, scopeA, 0)
	if err != nil {
		t.Fatalf("ListScopeRawEventsAfter: %v", err)
	}
	if len(rows) != 2 || rows[0].Seq != 1 || rows[1].Seq != 2 {
		t.Fatalf("unexpected raw rows: %d", len(rows))
	}

	// 3. 推进 evaluated_seq 到 3 后不再出现在候选列表（注：session 最高 seq=3）
	if err := st.UpsertAutoAbsorbCursor(ctx, app, user, "s1", scopeA, 3, 2, 0); err != nil {
		t.Fatalf("UpsertAutoAbsorbCursor: %v", err)
	}
	cands, err = st.ListAutoAbsorbCandidates(ctx, app, user, now.Add(-time.Hour), now.Add(-15*time.Minute), scopeGen, 3, 10)
	if err != nil {
		t.Fatalf("ListAutoAbsorbCandidates after cursor: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("expected 0 candidates after cursor advance, got %+v", cands)
	}

	// 4. AppendKnowledgeSources 追加来源并自动去重
	item, created, err := st.CreateKnowledge(ctx, app, user, &storage.KnowledgeItem{
		ID: "k1", AppName: app, UserID: user, Title: "B+ 树", AISummary: "摘要", Status: storage.KnowledgeStatusActive,
		OriginSessionID: "s1", OriginEventID: "e1", DedupKey: "dk1",
	}, []*storage.KnowledgeSource{
		{ID: "src1", ItemID: "k1", AppName: app, UserID: user, SourceType: storage.KnowledgeSourceQuote, SourceURL: "https://example.com/a", QuoteText: "q1"},
	})
	if err != nil || !created || item == nil {
		t.Fatalf("CreateKnowledge: %v created=%v", err, created)
	}
	err = st.AppendKnowledgeSources(ctx, app, user, "k1", []*storage.KnowledgeSource{
		{ID: "src-dup", ItemID: "k1", AppName: app, UserID: user, SourceType: storage.KnowledgeSourceQuote, SourceURL: "https://example.com/a", QuoteText: "q1"},
		{ID: "src2", ItemID: "k1", AppName: app, UserID: user, SourceType: storage.KnowledgeSourceConversation, SourceURL: "https://example.com/b", QuoteText: ""},
	})
	if err != nil {
		t.Fatalf("AppendKnowledgeSources: %v", err)
	}
	_, srcs, err := st.GetKnowledge(ctx, app, user, "k1")
	if err != nil {
		t.Fatalf("GetKnowledge: %v", err)
	}
	if len(srcs) != 2 {
		t.Fatalf("expected 2 deduplicated sources, got %d", len(srcs))
	}

	// 5. Recall / Compare 消费计数累加，且不修改 updated_at
	beforeItem, _, err := st.GetKnowledge(ctx, app, user, "k1")
	if err != nil {
		t.Fatalf("GetKnowledge before: %v", err)
	}
	if err := st.RecordKnowledgeRecall(ctx, app, user, []string{"k1", "k1"}); err != nil {
		t.Fatalf("RecordKnowledgeRecall: %v", err)
	}
	if err := st.RecordKnowledgeCompare(ctx, app, user, "k1"); err != nil {
		t.Fatalf("RecordKnowledgeCompare: %v", err)
	}
	afterItem, _, err := st.GetKnowledge(ctx, app, user, "k1")
	if err != nil {
		t.Fatalf("GetKnowledge after: %v", err)
	}
	if afterItem.RecallCount != 1 || afterItem.CompareCount != 1 || afterItem.LastRecalledAt.IsZero() {
		t.Fatalf("unexpected usage counters: recall=%d compare=%d last=%v",
			afterItem.RecallCount, afterItem.CompareCount, afterItem.LastRecalledAt)
	}
	if !afterItem.UpdatedAt.Equal(beforeItem.UpdatedAt) {
		t.Fatalf("recall/compare should not alter updated_at: before=%v after=%v",
			beforeItem.UpdatedAt, afterItem.UpdatedAt)
	}

	// 6. InsertAutoAbsorbLog 落账本
	if err := st.InsertAutoAbsorbLog(ctx, &storage.AutoAbsorbLog{
		AppName: app, UserID: user, SessionID: "s1", ScopeID: scopeA,
		PageURL: "https://example.com/a", PageTitle: "Article A",
		SeqFrom: 1, SeqTo: 2, RoundCount: 1,
		Decision: "create", ItemID: "k1", ItemTitle: "B+ 树", Reason: "深度机制",
		Model: "deepseek-flash", LatencyMs: 1200, PromptTokens: 900, CachedTokens: 600,
	}); err != nil {
		t.Fatalf("InsertAutoAbsorbLog: %v", err)
	}
	st.mu.Lock()
	var logCount int
	err = st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM auto_absorb_logs WHERE decision='create' AND item_id='k1'`).Scan(&logCount)
	st.mu.Unlock()
	if err != nil || logCount != 1 {
		t.Fatalf("auto_absorb_logs count=%d err=%v, want 1", logCount, err)
	}
}

func TestAppendEventAttachesTurnMetaOnlyOnUserEvent(t *testing.T) {
	st, _ := openStore(t, "turn_meta.db")
	ctx := context.Background()
	app, user := "absorb", "u1"
	key := session.Key{AppName: app, UserID: user, SessionID: "s1"}

	sess, err := st.CreateSession(ctx, key, nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	scope := storage.ScopeID("https://example.com/bf")
	wantMeta := storage.TurnMeta{
		Question:  "文章提了两个问题：一是假阳性，二是不能删除，为什么？",
		Quotes:    []string{"Bloom filter uses k hash functions."},
		PageTitle: "Bloom Filters",
		PageURL:   "https://example.com/bf",
	}
	metaCtx := storage.WithTurnMeta(ctx, wantMeta)

	userEvt := &event.Event{
		Version:   event.CurrentVersion,
		FilterKey: scope,
		Response:  &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "<future_tag>injected</future_tag>\n问题：..."}}}},
	}
	asstEvt := &event.Event{
		Version:   event.CurrentVersion,
		FilterKey: scope,
		Response:  &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "因为位数组共享。"}}}},
	}
	if err := st.AppendEvent(metaCtx, sess, userEvt); err != nil {
		t.Fatalf("AppendEvent user: %v", err)
	}
	if err := st.AppendEvent(metaCtx, sess, asstEvt); err != nil {
		t.Fatalf("AppendEvent asst: %v", err)
	}
	// 不得原地污染调用方 evt
	if len(userEvt.Extensions) != 0 {
		t.Fatalf("caller userEvt.Extensions mutated: %+v", userEvt.Extensions)
	}

	rows, err := st.ListScopeRawEventsAfter(ctx, key, scope, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ListScopeRawEventsAfter: len=%d err=%v", len(rows), err)
	}
	gotMeta, ok := storage.ReadEventTurnMeta(&rows[0].Event)
	if !ok {
		t.Fatalf("expected TurnMeta on persisted user event")
	}
	if gotMeta.Question != wantMeta.Question || len(gotMeta.Quotes) != 1 || gotMeta.Quotes[0] != wantMeta.Quotes[0] || gotMeta.PageTitle != wantMeta.PageTitle {
		t.Fatalf("unexpected TurnMeta round-trip: %+v", gotMeta)
	}
	if _, ok := storage.ReadEventTurnMeta(&rows[1].Event); ok {
		t.Fatalf("assistant event must not receive TurnMeta")
	}
}

func TestSQLiteRWMutexConcurrentReadsAndWrites(t *testing.T) {
	st, _ := openStore(t, "rw_concurrent.db")
	ctx := context.Background()
	app, user := "absorb", "u1"
	key := session.Key{AppName: app, UserID: user, SessionID: "s1"}

	sess, err := st.CreateSession(ctx, key, nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	scope := storage.ScopeID("https://example.com/rw")
	if err := st.UpsertScopeURL(ctx, app, user, "s1", scope, "https://example.com/rw"); err != nil {
		t.Fatalf("UpsertScopeURL: %v", err)
	}
	if err := st.SavePageText(ctx, app, user, "s1", scope, "RW Test", "body text"); err != nil {
		t.Fatalf("SavePageText: %v", err)
	}
	if err := st.AppendEvent(ctx, sess, &event.Event{
		Version:   event.CurrentVersion,
		FilterKey: scope,
		Response:  &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "<page_url>\nhttps://example.com/rw\n</page_url>\n<reference_material>\nquote\n</reference_material>\n问题：hi"}}}},
	}); err != nil {
		t.Fatalf("seed event: %v", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	// 8 个并发读者覆盖 RLock 路径（含锁外反序列化路径）
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, err := st.GetSession(ctx, key); err != nil {
					errCh <- fmt.Errorf("GetSession: %w", err)
					return
				}
				if u, err := st.RecentPageURL(ctx, app, user, "s1"); err != nil || u != "https://example.com/rw" {
					errCh <- fmt.Errorf("RecentPageURL: u=%q err=%v", u, err)
					return
				}
				if rm, err := st.ReferenceMaterial(ctx, app, user, "s1", scope); err != nil || rm != "quote" {
					errCh <- fmt.Errorf("ReferenceMaterial: rm=%q err=%v", rm, err)
					return
				}
				if _, err := st.ListEventIndex(ctx, key, scope); err != nil {
					errCh <- fmt.Errorf("ListEventIndex: %w", err)
					return
				}
				if _, err := st.ListKnowledge(ctx, app, user, ""); err != nil {
					errCh <- fmt.Errorf("ListKnowledge: %w", err)
					return
				}
			}
		}()
	}

	// 2 个并发写者覆盖 Lock 路径
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if err := st.InsertTokenUsage(ctx, storage.TokenUsageRecord{
					TS: time.Now(), Kind: "chat", Model: "m1", TotalTokens: 10,
				}); err != nil {
					errCh <- fmt.Errorf("InsertTokenUsage: %w", err)
					return
				}
				if err := st.SavePageText(ctx, app, user, "s1", scope, "RW Test", fmt.Sprintf("body-%d-%d", wid, i)); err != nil {
					errCh <- fmt.Errorf("SavePageText: %w", err)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestListAutoAbsorbCandidatesRetriesFailedScopeOnNewActivity(t *testing.T) {
	st, _ := openStore(t, "auto_absorb_retry.db")
	ctx := context.Background()
	app, user := "app", "u1"
	key := session.Key{AppName: app, UserID: user, SessionID: "s1"}

	sess, err := st.CreateSession(ctx, key, nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	evt := event.New("inv1", "user", event.WithResponse(&model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "hello"}}},
	}))
	evt.FilterKey = "scope-a"
	if err := st.AppendEvent(ctx, sess, evt); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if err := st.UpsertScopeURL(ctx, app, user, "s1", "scope-a", "https://example.com/a"); err != nil {
		t.Fatalf("UpsertScopeURL: %v", err)
	}

	now := time.Now()
	// 初始活动在 20 分钟前，已连续失败 3 次（达到 maxFails=3）
	oldSeen := now.Add(-20 * time.Minute).Unix()
	st.mu.Lock()
	_, err = st.db.ExecContext(ctx,
		`UPDATE scope_urls SET last_seen = ? WHERE app_name=? AND user_id=? AND session_id=? AND scope_id=?`,
		oldSeen, app, user, "s1", "scope-a")
	st.mu.Unlock()
	if err != nil {
		t.Fatalf("backdate last_seen: %v", err)
	}
	if err := st.UpsertAutoAbsorbCursor(ctx, app, user, "s1", "scope-a", 0, 0, 3); err != nil {
		t.Fatalf("UpsertAutoAbsorbCursor: %v", err)
	}

	activeAfter := now.Add(-24 * time.Hour)
	idleBefore := now.Add(time.Hour)

	// 无新活动时，fail_count=3 应被排除
	cands, err := st.ListAutoAbsorbCandidates(ctx, app, user, activeAfter, idleBefore, "general", 3, 10)
	if err != nil {
		t.Fatalf("ListAutoAbsorbCandidates (before): %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("expected 0 candidates when fail_count >= maxFails without new activity, got %d", len(cands))
	}

	// 新活动发生（last_seen > cursor.updated_at）：应重新进入候选并重置 FailCount 为 0
	newSeen := now.Add(5 * time.Second).Unix()
	st.mu.Lock()
	_, err = st.db.ExecContext(ctx,
		`UPDATE scope_urls SET last_seen = ? WHERE app_name=? AND user_id=? AND session_id=? AND scope_id=?`,
		newSeen, app, user, "s1", "scope-a")
	st.mu.Unlock()
	if err != nil {
		t.Fatalf("advance last_seen: %v", err)
	}
	cands, err = st.ListAutoAbsorbCandidates(ctx, app, user, activeAfter, idleBefore, "general", 3, 10)
	if err != nil {
		t.Fatalf("ListAutoAbsorbCandidates (after): %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate after new activity, got %d", len(cands))
	}
	if cands[0].FailCount != 0 {
		t.Fatalf("expected FailCount reset to 0 on new activity, got %d", cands[0].FailCount)
	}
}
