package main

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/evaluation/evalset"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/status"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/store"
)

func TestForbiddenToolsEvaluator(t *testing.T) {
	ev := forbiddenToolsEvaluator{}
	em := &metric.EvalMetric{
		MetricName:    "forbidden_tools_guard",
		EvaluatorName: forbiddenToolsEvaluatorName,
		Threshold:     1.0,
		Extension: map[string]any{
			"byInvocation": map[string]any{
				"fp-04-1": []string{"fetch_page"},
			},
		},
	}

	// Pass: called read_page only
	res, err := ev.Evaluate(context.Background(),
		[]*evalset.Invocation{{Tools: []*evalset.Tool{{Name: "read_page"}}}},
		[]*evalset.Invocation{{InvocationID: "fp-04-1"}},
		em,
	)
	if err != nil {
		t.Fatalf("Evaluate error: %v", err)
	}
	if res.OverallStatus != status.EvalStatusPassed || res.OverallScore != 1.0 {
		t.Fatalf("expected pass, got status=%s score=%.2f", res.OverallStatus, res.OverallScore)
	}

	// Fail: called forbidden fetch_page alongside read_page
	res2, err := ev.Evaluate(context.Background(),
		[]*evalset.Invocation{{Tools: []*evalset.Tool{{Name: "read_page"}, {Name: "fetch_page"}}}},
		[]*evalset.Invocation{{InvocationID: "fp-04-1"}},
		em,
	)
	if err != nil {
		t.Fatalf("Evaluate error: %v", err)
	}
	if res2.OverallStatus != status.EvalStatusFailed || res2.OverallScore != 0.0 {
		t.Fatalf("expected fail, got status=%s score=%.2f", res2.OverallStatus, res2.OverallScore)
	}
	if !strings.Contains(res2.PerInvocationResults[0].Details.Reason, "fetch_page") {
		t.Fatalf("expected reason mentioning fetch_page, got %q", res2.PerInvocationResults[0].Details.Reason)
	}
}

func TestEvalMockHTTPServerAndValidator(t *testing.T) {
	srv := newEvalMockHTTPServer()
	defer srv.Close()

	srv.RegisterRoutes(map[string]any{
		"/bench": map[string]any{
			"status":       200,
			"content_type": "text/plain; charset=utf-8",
			"body":         "P99=14.2ms",
		},
		"/private": map[string]any{
			"status": 403,
			"body":   "Forbidden",
		},
	})

	validate := srv.URLValidator()
	if err := validate(srv.BaseURL() + "/bench"); err != nil {
		t.Fatalf("validator rejected own mock server: %v", err)
	}
	if err := validate("http://127.0.0.1:1/other"); err == nil {
		t.Fatalf("validator should still reject unrelated loopback ports")
	}

	resp, err := http.Get(srv.BaseURL() + "/bench")
	if err != nil {
		t.Fatalf("GET /bench failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "P99=14.2ms" {
		t.Fatalf("unexpected /bench response: status=%d body=%q", resp.StatusCode, string(body))
	}
}

func TestSeedSessionFixtures_RecallAndSummary(t *testing.T) {
	svc, err := store.NewSessionService(filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	defer svc.Close()

	ctx := context.Background()
	articleURL := "https://db.example.com/pool"
	st := map[string]any{
		"seed_history": []map[string]any{
			{"url": articleURL, "role": "user", "content": "连接池超时和重试参数是多少？"},
			{"url": articleURL, "role": "assistant", "content": "原文规定 idleTimeout=45s，maxRetries=2，退避基数 300ms。"},
		},
		"seed_summaries": []map[string]any{
			{"url": articleURL, "summary": "双方讨论了连接池超时配置与重试策略。"},
		},
	}

	hasSummary, err := seedSessionFixtures(ctx, svc, "absorb-reader", "u1", "s1", st)
	if err != nil {
		t.Fatalf("seedSessionFixtures error: %v", err)
	}
	if !hasSummary {
		t.Fatalf("expected hasSummary=true")
	}

	key := session.Key{AppName: "absorb-reader", UserID: "u1", SessionID: "s1"}
	fk := store.ScopeID(articleURL)
	cutoffs := svc.SummaryCutoffs(ctx, key)
	if cutoffs[fk].IsZero() {
		t.Fatalf("expected non-zero summary cutoff for scope %q", fk)
	}

	idx, err := svc.RecallIndex(ctx, key, fk, nil, cutoffs[fk])
	if err != nil {
		t.Fatalf("RecallIndex failed: %v", err)
	}
	if !strings.Contains(idx, "已覆盖") && !strings.Contains(idx, "idleTimeout") {
		t.Fatalf("unexpected RecallIndex output: %s", idx)
	}

	fetched, err := svc.RecallFetch(ctx, key, fk, []string{"idleTimeout"}, nil)
	if err != nil {
		t.Fatalf("RecallFetch failed: %v", err)
	}
	if !strings.Contains(fetched, "45s") || !strings.Contains(fetched, "300ms") {
		t.Fatalf("expected fetched history to contain 45s and 300ms, got: %s", fetched)
	}
}

func TestParsePriorKnowledgeFixtures(t *testing.T) {
	st := map[string]any{
		"prior_knowledge": []map[string]any{
			{
				"item_id":            "pk-1",
				"title":              "B+ 树范围扫描",
				"user_understanding": "",
				"ai_summary":         "叶子节点成链利于范围扫描",
				"source_title":       "数据库内核笔记",
				"quote_text":         "B+ 树叶子节点按键有序串联",
			},
		},
	}
	items, err := parsePriorKnowledgeFixtures(st)
	if err != nil {
		t.Fatalf("parsePriorKnowledgeFixtures failed: %v", err)
	}
	if len(items) != 1 || items[0].Title != "B+ 树范围扫描" || items[0].UserUnderstanding != "" || items[0].QuoteText == "" {
		t.Fatalf("unexpected items: %+v", items)
	}
}
