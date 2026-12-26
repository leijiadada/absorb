package sqlite

import (
	"context"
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
}
