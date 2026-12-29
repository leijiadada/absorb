package knowledge

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
)

type fakeIndexPicker struct {
	ids    []string
	err    error
	called int
	lastIx string
}

func (f *fakeIndexPicker) Pick(_ context.Context, indexText string, _ RetrievalQuery, _ int) ([]string, error) {
	f.called++
	f.lastIx = indexText
	return f.ids, f.err
}

type fakePickerModel struct {
	content string
	err     error
}

func (f *fakePickerModel) Info() model.Info { return model.Info{Name: "fake-model"} }
func (f *fakePickerModel) GenerateContent(_ context.Context, _ *model.Request) (<-chan *model.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Done: true,
		Choices: []model.Choice{{
			Message: model.Message{Role: model.RoleAssistant, Content: f.content},
		}},
	}
	close(ch)
	return ch, nil
}

func TestBuildOKFIndex_DeterministicAppendOnlyOrder(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	items := []*storage.KnowledgeItem{
		{ID: "k2", Title: "第二条", AISummary: "摘要二", Status: storage.KnowledgeStatusActive, CreatedAt: t0.Add(time.Hour)},
		{ID: "k-arch", Title: "归档条目", AISummary: "不应出现", Status: storage.KnowledgeStatusArchived, CreatedAt: t0},
		{ID: "k1", Title: "第一条", UserUnderstanding: "我的理解一", AISummary: "摘要一", Status: storage.KnowledgeStatusActive, CreatedAt: t0},
	}

	ix := BuildOKFIndex(items)
	if strings.Contains(ix, "k-arch") {
		t.Fatalf("archived item must be excluded: %s", ix)
	}
	p1 := strings.Index(ix, "[k1]")
	p2 := strings.Index(ix, "[k2]")
	if !(p1 > 0 && p1 < p2) {
		t.Fatalf("items must be ordered by CreatedAt ascending for prefix cache stability:\n%s", ix)
	}
	if !strings.Contains(ix, "我的理解一") {
		t.Fatalf("should prefer UserUnderstanding when non-empty:\n%s", ix)
	}
}

func TestParsePickerIDs(t *testing.T) {
	ids, err := parsePickerIDs("```json\n{\"ids\": [\"k03\", \"k01\", \"k03\", \"k02\"]}\n```", 2)
	if err != nil {
		t.Fatalf("parsePickerIDs: %v", err)
	}
	if len(ids) != 2 || ids[0] != "k03" || ids[1] != "k01" {
		t.Fatalf("got %v, want [k03 k01]", ids)
	}
	if _, err := parsePickerIDs("not json", 3); err == nil {
		t.Fatalf("expected error on invalid json")
	}
}

func TestLLMIndexPicker_GenerateAndParse(t *testing.T) {
	p := NewLLMIndexPicker(&fakePickerModel{content: `{"ids":["k03","k10"]}`})
	ids, err := p.Pick(context.Background(), "- [k03] 长上下文 — 成本高", RetrievalQuery{Query: "long context"}, 3)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if len(ids) != 2 || ids[0] != "k03" || ids[1] != "k10" {
		t.Fatalf("got %v, want [k03 k10]", ids)
	}
}

func TestServiceSearchRelevant_OKFPickerLifecycle(t *testing.T) {
	svcStore, err := store.NewSessionService(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	t.Cleanup(func() { _ = svcStore.Close() })
	ctx := context.Background()

	// 1. 知识库为空：跳过 picker 调用（零开销）
	emptyPicker := &fakeIndexPicker{ids: []string{"k1"}}
	ks := NewService(svcStore.Storage()).SetIndexPicker(emptyPicker)
	cands, _, err := ks.SearchRelevant(ctx, "app", "u1", RetrievalQuery{Kind: RetrievalKindQuestion, Query: "hello"}, RetrievalOptions{})
	if err != nil || len(cands) != 0 || emptyPicker.called != 0 {
		t.Fatalf("empty library should skip picker: cands=%v called=%d err=%v", cands, emptyPicker.called, err)
	}

	// 写入 1 条 active + 1 条 archived
	_, _, err = svcStore.Storage().CreateKnowledge(ctx, "app", "u1", &storage.KnowledgeItem{
		ID: "k1", AppName: "app", UserID: "u1", Title: "长上下文成本",
		UserUnderstanding: "token 增长与注意力稀释", AISummary: "长上下文代价",
		Status: storage.KnowledgeStatusActive, DedupKey: "dk1",
	}, []*storage.KnowledgeSource{
		{ID: "s1", ItemID: "k1", AppName: "app", UserID: "u1", SourceType: storage.KnowledgeSourceConversation},
		{ID: "s2", ItemID: "k1", AppName: "app", UserID: "u1", SourceType: storage.KnowledgeSourceQuote, QuoteText: "原文摘录", SourceTitle: "长上下文实测"},
	})
	if err != nil {
		t.Fatalf("seed k1: %v", err)
	}
	_, _, err = svcStore.Storage().CreateKnowledge(ctx, "app", "u1", &storage.KnowledgeItem{
		ID: "k-arch", AppName: "app", UserID: "u1", Title: "已归档",
		AISummary: "不应返回", Status: storage.KnowledgeStatusArchived, DedupKey: "dk-arch",
	}, []*storage.KnowledgeSource{
		{ID: "s3", ItemID: "k-arch", AppName: "app", UserID: "u1", SourceType: storage.KnowledgeSourceQuote, QuoteText: "旧摘录"},
	})
	if err != nil {
		t.Fatalf("seed k-arch: %v", err)
	}

	// 2. OKF picker 命中：过滤幻觉 ID 与 archived ID，TopSource 优先 quote
	okPicker := &fakeIndexPicker{ids: []string{"hallucinated", "k-arch", "k1"}}
	ks.SetIndexPicker(okPicker)
	cands, _, err = ks.SearchRelevant(ctx, "app", "u1", RetrievalQuery{Kind: RetrievalKindQuestion, Query: "long context"}, RetrievalOptions{})
	if err != nil {
		t.Fatalf("SearchRelevant(okf): %v", err)
	}
	if len(cands) != 1 || cands[0].ItemID != "k1" {
		t.Fatalf("expected only active [k1], got %+v", cands)
	}
	if cands[0].TopSource == nil || cands[0].TopSource.QuoteText != "原文摘录" {
		t.Fatalf("expected quote TopSource, got %+v", cands[0].TopSource)
	}

	// 3. OKF picker 失败：自动降级到规则词法检索（仍能召回 k1）
	failPicker := &fakeIndexPicker{err: errors.New("upstream timeout")}
	ks.SetIndexPicker(failPicker)
	cands, _, err = ks.SearchRelevant(ctx, "app", "u1", RetrievalQuery{Kind: RetrievalKindQuestion, Query: "长上下文成本"}, RetrievalOptions{})
	if err != nil {
		t.Fatalf("SearchRelevant(fallback): %v", err)
	}
	if len(cands) != 1 || cands[0].ItemID != "k1" {
		t.Fatalf("expected lexical fallback to return [k1], got %+v", cands)
	}
}
