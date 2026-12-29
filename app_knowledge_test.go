package main

import (
	"context"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/chat"
	"absorb-agent/internal/knowledge"
	"absorb-agent/internal/store/storage"
)

func TestAppKnowledgeBindings(t *testing.T) {
	rt := newTestBridgeRuntime(t)
	ctx := context.Background()
	if _, err := rt.sessionSvc.CreateSession(ctx, session.Key{
		AppName: chat.AppName, UserID: chat.UserID, SessionID: "sess-kb-1",
	}, nil); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	app := NewApp(rt.cfgH, "", t.TempDir(), nil, rt.sessionSvc, rt.reg, rt.bridge, rt.ksvc, nil, nil)

	// 初始列表为空数组（非 nil）
	empty, err := app.ListKnowledge("")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty ListKnowledge = (%v, %v); want non-nil empty slice", empty, err)
	}

	created, ok, err := rt.ksvc.Create(ctx, chat.AppName, chat.UserID, knowledge.CreateInput{
		Title:             "pprof 锁剖面",
		AISummary:         "原始 AI 提炼不可篡改",
		UserUnderstanding: "",
		OriginSessionID:   "sess-kb-1",
		OriginEventID:     "ev-1",
		Sources: []knowledge.SourceInput{{
			SourceType:      storage.KnowledgeSourceQuote,
			SourceTitle:     "Farmer 博客",
			SourceURL:       "https://example.com/pprof",
			QuoteText:       "mutex profile 测锁争用等待时间",
			SourceSessionID: "sess-kb-1",
			SourceEventID:   "ev-1",
		}},
	})
	if err != nil || !ok {
		t.Fatalf("Create: ok=%v err=%v", ok, err)
	}

	// ListKnowledge 带出 sourceCount=1
	list, err := app.ListKnowledge(storage.KnowledgeStatusActive)
	if err != nil || len(list) != 1 || list[0].SourceCount != 1 {
		t.Fatalf("ListKnowledge active: len=%d sourceCount=%d err=%v", len(list), list[0].SourceCount, err)
	}

	// GetKnowledge 返回条目 + 来源
	detail, err := app.GetKnowledge(created.ID)
	if err != nil || detail == nil || len(detail.Sources) != 1 {
		t.Fatalf("GetKnowledge: detail=%+v err=%v", detail, err)
	}

	// UpdateKnowledge 只改 title 和 userUnderstanding，aiSummary 严格保持原值
	updated, err := app.UpdateKnowledge(KnowledgeUpdateInput{
		ID:                created.ID,
		Title:             "pprof mutex 剖面要点",
		UserUnderstanding: "生产先指标+trace再低频抽样",
	})
	if err != nil {
		t.Fatalf("UpdateKnowledge: %v", err)
	}
	if updated.Title != "pprof mutex 剖面要点" ||
		updated.UserUnderstanding != "生产先指标+trace再低频抽样" ||
		updated.AISummary != "原始 AI 提炼不可篡改" {
		t.Fatalf("UpdateKnowledge unexpected item: %+v", updated)
	}

	// 归档 → 恢复 → 删除
	if err := app.SetKnowledgeStatus(created.ID, storage.KnowledgeStatusArchived); err != nil {
		t.Fatalf("archive: %v", err)
	}
	archived, err := app.ListKnowledge(storage.KnowledgeStatusArchived)
	if err != nil || len(archived) != 1 {
		t.Fatalf("ListKnowledge archived: len=%d err=%v", len(archived), err)
	}
	if err := app.SetKnowledgeStatus(created.ID, storage.KnowledgeStatusActive); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if err := app.DeleteKnowledge(created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	afterDel, err := app.ListKnowledge("")
	if err != nil || len(afterDel) != 0 {
		t.Fatalf("after delete: len=%d err=%v", len(afterDel), err)
	}

	// OpenExternalURL 仅放行 http/https
	for _, bad := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "ftp://example.com/a"} {
		if err := app.OpenExternalURL(bad); err == nil {
			t.Errorf("OpenExternalURL(%q) should fail", bad)
		}
	}
	if err := app.OpenExternalURL("https://example.com/pprof"); err != nil {
		t.Errorf("OpenExternalURL(https) failed: %v", err)
	}
}
