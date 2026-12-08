package knowledge

// M3.2 PR-01 检索稳定性测试：停止词切分确定性、MinCoverage 过滤、
// 旧但高度相关的知识不被新近记录挤出预筛池。

import (
	"context"
	"strings"
	"testing"
	"time"

	"absorb-agent/internal/store/storage"
)

// TestSplitByStopwordsDeterministic 重叠停止词切分必须先命中长词：
// 「x为什么y」若先命中短词「什么」会留下「x为」这类脏碎片；同时
// 固定顺序切片保证重复切分结果逐字一致（修复前 map 遍历序随机漂移）。
// 纯 ASCII 词不做子串切分（reranker 不应被切成 rer+ker）。
func TestSplitByStopwordsDeterministic(t *testing.T) {
	got := splitByStopwords("x为什么y")
	if len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Fatalf("重叠停止词切分结果 = %q，期望 [x y]", got)
	}
	input := "为什么需要精排以及什么是混合召回"
	first := splitByStopwords(input)
	for i := 0; i < 100; i++ {
		if again := splitByStopwords(input); strings.Join(again, "|") != strings.Join(first, "|") {
			t.Fatalf("切分结果不确定：first=%q again=%q", first, again)
		}
	}
	t.Logf("切分结果: %q", first)
}

// TestRuleKeywordsASCIIAndDigits ASCII 词整词保留、纯数字碎片过滤：
// reranker/max-age 不得产出子串噪声碎片，8:00-22:00 不得产出 00/22 数字关键词。
func TestRuleKeywordsASCIIAndDigits(t *testing.T) {
	src := NewRuleKeywordSource()
	q := RetrievalQuery{
		Kind:      RetrievalKindQuestion,
		Query:     "图书馆主馆周一至周五 8:00-22:00 开放，reranker 与 max-age 的取舍",
		PageTitle: "",
	}
	kws, err := src.Keywords(context.Background(), q)
	if err != nil {
		t.Fatalf("Keywords: %v", err)
	}
	for _, kw := range kws {
		if isAllDigits(kw) {
			t.Errorf("纯数字关键词不应保留: %q (kws=%q)", kw, kws)
		}
		if kw == "ge" || kw == "rer" || kw == "ker" {
			t.Errorf("ASCII 子串噪声关键词不应保留: %q (kws=%q)", kw, kws)
		}
	}
	for _, want := range []string{"reranker", "max", "age"} {
		found := false
		for _, kw := range kws {
			if kw == want {
				found = true
			}
		}
		if !found {
			t.Errorf("ASCII 整词 %q 应保留，kws=%q", want, kws)
		}
	}
}

// TestDropShortSubsumed 被更长关键词包含的 ≤2 rune 中文短碎片必须丢弃：
// 「缓存」⊂「协商缓存」时裸短词只对泛词字段制造跨域噪声命中。
func TestDropShortSubsumed(t *testing.T) {
	src := NewRuleKeywordSource()
	q := RetrievalQuery{
		Kind:  RetrievalKindQuestion,
		Query: "浏览器 HTTP 缓存的 max-age 和协商缓存怎么取舍",
	}
	kws, err := src.Keywords(context.Background(), q)
	if err != nil {
		t.Fatalf("Keywords: %v", err)
	}
	for _, kw := range kws {
		if kw == "缓存" {
			t.Errorf("被「协商缓存」包含的短碎片不应保留: kws=%q", kws)
		}
	}
	for _, want := range []string{"浏览器", "协商缓存", "取舍"} {
		found := false
		for _, kw := range kws {
			if kw == want {
				found = true
			}
		}
		if !found {
			t.Errorf("独立关键词 %q 应保留，kws=%q", want, kws)
		}
	}
}

// TestSearchRelevantMinCoverage 覆盖率过滤仅在显式设置时生效：
// 长查询命中单个关键词的候选，显式 MinCoverage 下被过滤，零值下保持原行为。
func TestSearchRelevantMinCoverage(t *testing.T) {
	st, err := storage.New("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	app, user := "app-mcov", "u-mcov"
	it := &storage.KnowledgeItem{
		ID: "k-mcov", AppName: app, UserID: user,
		Title: "浏览器缓存策略", AISummary: "max-age 与协商缓存的取舍",
		Status:   storage.KnowledgeStatusActive,
		DedupKey: "dk-mcov",
	}
	if _, _, err := st.CreateKnowledge(ctx, app, user, it, []*storage.KnowledgeSource{{
		ID: "src-mcov", ItemID: it.ID, AppName: app, UserID: user,
		SourceType: storage.KnowledgeSourceQuote, QuoteText: "max-age 控制强缓存时长",
	}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	svc := NewService(st)
	// 5 个关键词仅命中「缓存」1 个 → coverage 0.2
	q := RetrievalQuery{Kind: RetrievalKindQuestion, Query: "缓存 分布式锁 令牌桶 布局偏移 连接池"}
	cands, _, err := svc.SearchRelevant(ctx, app, user, q, RetrievalOptions{MinCoverage: 0.5})
	if err != nil {
		t.Fatalf("SearchRelevant: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("覆盖率 0.2 < MinCoverage 0.5，候选应被过滤: %+v", cands)
	}
	cands, _, err = svc.SearchRelevant(ctx, app, user, q, RetrievalOptions{})
	if err != nil {
		t.Fatalf("SearchRelevant: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("未显式设置 MinCoverage 时应保持原行为（候选保留），实际 %d 条", len(cands))
	}
}

// TestSearchRelevantOldRelevantNotSqueezed 旧知识挤出回归：150 条新近记录以
// quote 命中关键词（权重 1，低于 MinScore 2），1 条旧知识 title 精确命中。
// 预筛池按 updated_at 降序截断，50 上限时旧知识被挤出池导致漏召回，
// 200 上限下必须进入打分池并被召回。
func TestSearchRelevantOldRelevantNotSqueezed(t *testing.T) {
	st, err := storage.New("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	app, user := "app-squeeze", "u-squeeze"

	oldItem := &storage.KnowledgeItem{
		ID: "k-old", AppName: app, UserID: user,
		Title: "分布式锁的正确姿势", AISummary: "锁过期与业务完成的竞态是高频误用",
		Status:    storage.KnowledgeStatusActive,
		DedupKey:  "dk-old",
		UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if _, _, err := st.CreateKnowledge(ctx, app, user, oldItem, []*storage.KnowledgeSource{{
		ID: "src-old", ItemID: oldItem.ID, AppName: app, UserID: user,
		SourceType: storage.KnowledgeSourceQuote, QuoteText: "续约与 fencing 才能闭环",
	}}); err != nil {
		t.Fatalf("seed old: %v", err)
	}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 150; i++ {
		it := &storage.KnowledgeItem{
			ID: "k-new-" + itoa(i), AppName: app, UserID: user,
			Title: "填充条目" + itoa(i), AISummary: "与检索主题无关的填充内容",
			Status:    storage.KnowledgeStatusActive,
			DedupKey:  "dk-new-" + itoa(i),
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if _, _, err := st.CreateKnowledge(ctx, app, user, it, []*storage.KnowledgeSource{{
			ID: "src-new-" + itoa(i), ItemID: it.ID, AppName: app, UserID: user,
			SourceType: storage.KnowledgeSourceQuote, QuoteText: "填充内容提到分布式锁仅作负压",
		}}); err != nil {
			t.Fatalf("seed new %d: %v", i, err)
		}
	}
	svc := NewService(st)
	cands, _, err := svc.SearchRelevant(ctx, app, user,
		RetrievalQuery{Kind: RetrievalKindQuestion, Query: "分布式锁"}, RetrievalOptions{})
	if err != nil {
		t.Fatalf("SearchRelevant: %v", err)
	}
	if len(cands) == 0 || cands[0].ItemID != "k-old" {
		t.Fatalf("旧的高相关知识被新记录挤出：candidates=%d top=%v", len(cands), cands)
	}
}

// itoa 小整数转十进制串（本文件造数据用，避免引入 strconv 以外的负担）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
