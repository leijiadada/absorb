package knowledge

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/store/storage"

	// 注册 sqlite 后端，storage.New("sqlite", …) 可用
	_ "absorb-agent/internal/store/sqlite"
)

// newTestStore 临时文件库（自带建库建表与迁移）。
func newTestStore(t *testing.T) storage.Storage {
	t.Helper()
	st, err := storage.New("sqlite", filepath.Join(t.TempDir(), "knowledge-test.db"))
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// seedSession 预建来源会话：M2.5 起保存链路有 L1 校验，origin session 须真实存在。
func seedSession(t *testing.T, st storage.Storage, app, user, id string) {
	t.Helper()
	if _, err := st.CreateSession(context.Background(), session.Key{AppName: app, UserID: user, SessionID: id}, nil); err != nil {
		t.Fatalf("CreateSession(%s/%s/%s): %v", app, user, id, err)
	}
}

func createInput() CreateInput {
	return CreateInput{
		Title:             "checkpoint 机制",
		AISummary:         "WAL 通过 checkpoint 把日志并回主库",
		UserUnderstanding: "",
		OriginSessionID:   "s1",
		OriginEventID:     "e1",
		Sources: []SourceInput{{
			SourceTitle:     "SQLite WAL 文档",
			SourceURL:       "https://example.invalid/wal",
			QuoteText:       "checkpoint 会把 WAL 中的内容写回数据库",
			SourceSessionID: "s1",
			SourceEventID:   "e1",
		}},
	}
}

// 创建→幂等重复提交→读取：验收标准"同一保存请求重复提交，不会产生重复记录"。
func TestServiceCreateIdempotent(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	item, created, err := svc.Create(ctx, "app", "user", createInput())
	if err != nil || !created {
		t.Fatalf("create: %v, created=%v", err, created)
	}
	if item.Status != storage.KnowledgeStatusActive {
		t.Fatalf("status = %q, want active", item.Status)
	}
	if item.DedupKey != dedupKey("s1", "e1") {
		t.Fatalf("dedup key not derived from origin: %q", item.DedupKey)
	}

	// 同一回答事件重复提交：created=false、同一条目、来源不增
	dup, created, err := svc.Create(ctx, "app", "user", createInput())
	if err != nil || created {
		t.Fatalf("duplicate create: %v, created=%v", err, created)
	}
	if dup.ID != item.ID {
		t.Fatalf("duplicate returned %s, want %s", dup.ID, item.ID)
	}
	_, srcs, err := svc.Get(ctx, "app", "user", item.ID)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources after duplicate: %v, n=%d", err, len(srcs))
	}
}

// 入参校验：标题必填、来源 ≥ 1、引用必填、状态枚举合法。
func TestServiceValidation(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1") // 保证引用必填校验失败是字段问题而非来源缺失
	svc := NewService(st)
	ctx := context.Background()

	bad := createInput()
	bad.Title = "  "
	if _, _, err := svc.Create(ctx, "app", "user", bad); err == nil {
		t.Fatal("blank title accepted")
	}
	bad = createInput()
	bad.Sources = nil
	if _, _, err := svc.Create(ctx, "app", "user", bad); err == nil {
		t.Fatal("zero sources accepted")
	}
	bad = createInput()
	bad.Sources[0].QuoteText = " "
	if _, _, err := svc.Create(ctx, "app", "user", bad); err == nil {
		t.Fatal("blank quote accepted")
	}
	if _, err := svc.List(ctx, "app", "user", "bogus"); err == nil {
		t.Fatal("invalid list status accepted")
	}
	if _, _, err := svc.Get(ctx, "app", "user", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing: %v, want ErrNotFound", err)
	}
	if err := svc.Update(ctx, "app", "user", "missing", "t", "a", "u"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: %v, want ErrNotFound", err)
	}
	if err := svc.SetStatus(ctx, "app", "user", "missing", storage.KnowledgeStatusArchived); !errors.Is(err, ErrNotFound) {
		t.Fatalf("set status missing: %v, want ErrNotFound", err)
	}
}

// 编辑不改来源：验收标准"用户可以修改 AI 提炼，但修改不会改变原始引用"。
func TestServiceUpdateKeepsSources(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	item, _, err := svc.Create(ctx, "app", "user", createInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	before, srcsBefore, err := svc.Get(ctx, "app", "user", item.ID)
	if err != nil {
		t.Fatalf("get before: %v", err)
	}

	if err := svc.Update(ctx, "app", "user", item.ID, "新标题", "改成自己的话", "checkpoint 我理解为定期落盘"); err != nil {
		t.Fatalf("update: %v", err)
	}
	after, srcsAfter, err := svc.Get(ctx, "app", "user", item.ID)
	if err != nil {
		t.Fatalf("get after: %v", err)
	}
	if after.Title != "新标题" || after.AISummary != "改成自己的话" || after.UserUnderstanding != "checkpoint 我理解为定期落盘" {
		t.Fatalf("update not applied: %+v", after)
	}
	if len(srcsAfter) != len(srcsBefore) || srcsAfter[0].QuoteText != srcsBefore[0].QuoteText ||
		srcsAfter[0].ID != srcsBefore[0].ID || srcsAfter[0].SourceURL != srcsBefore[0].SourceURL {
		t.Fatalf("sources changed by update: %+v -> %+v", srcsBefore, srcsAfter)
	}
	if before.Status != storage.KnowledgeStatusActive || after.Status != storage.KnowledgeStatusActive {
		t.Fatal("status should be untouched by text update")
	}
}

// 归档与删除：验收标准"用户可以删除知识，或者执行归档操作"。
func TestServiceArchiveAndDelete(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	item, _, err := svc.Create(ctx, "app", "user", createInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := svc.SetStatus(ctx, "app", "user", item.ID, storage.KnowledgeStatusArchived); err != nil {
		t.Fatalf("archive: %v", err)
	}
	active, err := svc.List(ctx, "app", "user", storage.KnowledgeStatusActive)
	if err != nil || len(active) != 0 {
		t.Fatalf("list active after archive: %v, n=%d", err, len(active))
	}
	archived, err := svc.List(ctx, "app", "user", storage.KnowledgeStatusArchived)
	if err != nil || len(archived) != 1 {
		t.Fatalf("list archived: %v, n=%d", err, len(archived))
	}
	all, err := svc.List(ctx, "app", "user", "")
	if err != nil || len(all) != 1 {
		t.Fatalf("list all: %v, n=%d", err, len(all))
	}

	if err := svc.Delete(ctx, "app", "user", item.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, _, err := svc.Get(ctx, "app", "user", item.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v, want ErrNotFound", err)
	}
	// 删除幂等：再删不报错
	if err := svc.Delete(ctx, "app", "user", item.ID); err != nil {
		t.Fatalf("delete again: %v", err)
	}
}

// 用户隔离：不同 user 的知识互不可见、互不冲突（幂等键按 user 隔离）。
func TestServiceUserIsolation(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user-a", "s1")
	seedSession(t, st, "app", "user-b", "s1")
	svc := NewService(st)
	ctx := context.Background()

	a, created, err := svc.Create(ctx, "app", "user-a", createInput())
	if err != nil || !created {
		t.Fatalf("create user-a: %v, created=%v", err, created)
	}
	b, created, err := svc.Create(ctx, "app", "user-b", createInput())
	if err != nil || !created {
		t.Fatalf("same origin different user should create: %v, created=%v", err, created)
	}
	if a.ID == b.ID {
		t.Fatal("different users should get different items")
	}
	if _, _, err := svc.Get(ctx, "app", "user-a", b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user get: %v, want ErrNotFound", err)
	}
}

// M2.5 conversation 来源不变量：quote 强制清空（防客户端旧逻辑把非原文文本
// 写进证据字段），且带 URL 的来源回填 source_document_id（同 URL 复用同一文档锚点）。
func TestServiceConversationSourceInvariant(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	in := createInput()
	in.Sources[0].SourceType = storage.KnowledgeSourceConversation
	in.Sources[0].QuoteText = "这段是 AI 改写的话术，绝不能伪装成原文"
	item, created, err := svc.Create(ctx, "app", "user", in)
	if err != nil || !created {
		t.Fatalf("create: %v, created=%v", err, created)
	}
	_, srcs, err := svc.Get(ctx, "app", "user", item.ID)
	if err != nil || len(srcs) != 1 {
		t.Fatalf("get sources: %v, n=%d", err, len(srcs))
	}
	if srcs[0].SourceType != storage.KnowledgeSourceConversation {
		t.Fatalf("source type = %q", srcs[0].SourceType)
	}
	if srcs[0].QuoteText != "" {
		t.Fatalf("conversation quote must be forced empty, got %q", srcs[0].QuoteText)
	}
	if srcs[0].SourceDocumentID == "" {
		t.Fatal("source_document_id not backfilled")
	}

	// 反向：quote 来源缺引用仍拒绝
	bad := createInput()
	bad.Sources[0].QuoteText = ""
	if _, _, err := svc.Create(ctx, "app", "user", bad); !errors.Is(err, ErrValidation) {
		t.Fatalf("blank quote on quote source: %v, want ErrValidation", err)
	}
}

// L1 来源校验：origin session 不存在 / 为空 → ErrOriginSession。
func TestServiceCreateRejectsUnknownSession(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	ghost := createInput()
	ghost.OriginSessionID = "ghost"
	if _, _, err := svc.Create(ctx, "app", "user", ghost); !errors.Is(err, ErrOriginSession) {
		t.Fatalf("unknown session: %v, want ErrOriginSession", err)
	}
	empty := createInput()
	empty.OriginSessionID = ""
	if _, _, err := svc.Create(ctx, "app", "user", empty); !errors.Is(err, ErrOriginSession) {
		t.Fatalf("empty session: %v, want ErrOriginSession", err)
	}
}

func TestService_SourceCountAndMultiOnChange(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	var sub1, sub2 []string
	svc.AddOnChange(func(ev KnowledgeEvent) { sub1 = append(sub1, ev.Kind) })
	svc.AddOnChange(func(ev KnowledgeEvent) { sub2 = append(sub2, ev.Kind) })

	item, created, err := svc.Create(ctx, "app", "user", createInput())
	if err != nil || !created {
		t.Fatalf("create: %v, created=%v", err, created)
	}
	if item.SourceCount != 1 {
		t.Fatalf("created SourceCount = %d, want 1", item.SourceCount)
	}

	// 合并追加第 2 条来源后，List 与 Get 均返回 SourceCount=2
	if err := svc.Merge(ctx, "app", "user", item.ID, item.Title, item.AISummary+"；补充", "", []SourceInput{{
		SourceType:      storage.KnowledgeSourceConversation,
		SourceTitle:     "第二篇文章",
		SourceURL:       "https://example.com/2",
		SourceSessionID: "s1",
		SourceEventID:   "inv-2",
	}}); err != nil {
		t.Fatalf("merge: %v", err)
	}

	list, err := svc.List(ctx, "app", "user", storage.KnowledgeStatusActive)
	if err != nil || len(list) != 1 || list[0].SourceCount != 2 {
		t.Fatalf("List after merge: len=%d sourceCount=%d err=%v", len(list), list[0].SourceCount, err)
	}
	got, srcs, err := svc.Get(ctx, "app", "user", item.ID)
	if err != nil || len(srcs) != 2 || got.SourceCount != 2 {
		t.Fatalf("Get after merge: srcs=%d sourceCount=%d err=%v", len(srcs), got.SourceCount, err)
	}

	if len(sub1) != 2 || len(sub2) != 2 || sub1[0] != EventCreated || sub1[1] != EventUpdated || sub2[1] != EventUpdated {
		t.Fatalf("multi onChange mismatch: sub1=%v sub2=%v", sub1, sub2)
	}
}

// 回归测试（P0-1）：两条不同文章的 conversation 来源（quote_text 均为空串）合并到同一知识条目，
// 不应触发 uq_knowledge_source_quote 唯一键冲突，且两条来源均完整保留。
func TestServiceMergeTwoConversationArticles(t *testing.T) {
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	ctx := context.Background()

	in := createInput()
	in.Sources = []SourceInput{{
		SourceType:      storage.KnowledgeSourceConversation,
		SourceTitle:     "文章 A",
		SourceURL:       "https://example.com/a",
		SourceSessionID: "s1",
		SourceEventID:   "ev-a",
	}}
	item, created, err := svc.Create(ctx, "app", "user", in)
	if err != nil || !created {
		t.Fatalf("create article A: created=%v err=%v", created, err)
	}

	if err := svc.Merge(ctx, "app", "user", item.ID, "合并后标题", "合并后摘要", "", []SourceInput{{
		SourceType:      storage.KnowledgeSourceConversation,
		SourceTitle:     "文章 B",
		SourceURL:       "https://example.com/b",
		SourceSessionID: "s1",
		SourceEventID:   "ev-b",
	}}); err != nil {
		t.Fatalf("merge article B conversation source failed: %v", err)
	}

	got, srcs, err := svc.Get(ctx, "app", "user", item.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != "合并后标题" || len(srcs) != 2 || got.SourceCount != 2 {
		t.Fatalf("after merge: title=%q srcs=%d sourceCount=%d", got.Title, len(srcs), got.SourceCount)
	}
}
