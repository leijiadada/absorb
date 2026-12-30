package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/evaluation/evalset"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/evaluator"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/status"
	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/chat"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/store"
	"absorb-agent/pkg/document/fetchhttp"
)

const (
	forbiddenToolsEvaluatorName = "forbidden_tools"
	mockHTTPBasePlaceholder     = "{{MOCK_HTTP_BASE}}"
)

// forbiddenToolsEvaluator deterministically fails an invocation when any forbidden tool
// appears in actual.Tools. Configured via metric.EvalMetric.Extension:
//
//	{
//	  "forbidden": ["tool_a"],
//	  "byInvocation": {"fp-04-1": ["fetch_page"]}
//	}
type forbiddenToolsEvaluator struct{}

func (e forbiddenToolsEvaluator) Name() string { return forbiddenToolsEvaluatorName }

func (e forbiddenToolsEvaluator) Description() string {
	return "Deterministic guard ensuring specified tools are not invoked."
}

type forbiddenToolsConfig struct {
	Forbidden    []string            `json:"forbidden"`
	ByInvocation map[string][]string `json:"byInvocation"`
}

func (e forbiddenToolsEvaluator) Evaluate(_ context.Context, actuals, expecteds []*evalset.Invocation, evalMetric *metric.EvalMetric) (*evaluator.EvaluateResult, error) {
	if len(actuals) != len(expecteds) {
		return nil, fmt.Errorf("actual invocations (%d) and expected invocations (%d) count mismatch", len(actuals), len(expecteds))
	}
	cfg := parseForbiddenToolsConfig(evalMetric)
	threshold := 1.0
	if evalMetric != nil && evalMetric.Threshold > 0 {
		threshold = evalMetric.Threshold
	}

	perInv := make([]*evaluator.PerInvocationResult, 0, len(actuals))
	var sum float64
	for i := range actuals {
		act := actuals[i]
		exp := expecteds[i]
		forbidden := forbiddenSetForInvocation(cfg, exp)
		var violated []string
		if act != nil && len(forbidden) > 0 {
			seen := map[string]struct{}{}
			for _, tc := range act.Tools {
				if tc == nil {
					continue
				}
				name := strings.TrimSpace(tc.Name)
				if _, bad := forbidden[name]; bad {
					if _, dup := seen[name]; !dup {
						violated = append(violated, name)
						seen[name] = struct{}{}
					}
				}
			}
		}
		score := 1.0
		st := status.EvalStatusPassed
		reason := "no forbidden tools called"
		if len(violated) > 0 {
			score = 0.0
			st = status.EvalStatusFailed
			reason = "called forbidden tool(s): " + strings.Join(violated, ", ")
		}
		sum += score
		perInv = append(perInv, &evaluator.PerInvocationResult{
			ActualInvocation:   act,
			ExpectedInvocation: exp,
			Score:              score,
			Status:             st,
			Details: &evaluator.PerInvocationDetails{
				Reason: reason,
				Score:  score,
			},
		})
	}
	overall := 1.0
	if len(perInv) > 0 {
		overall = sum / float64(len(perInv))
	}
	overallStatus := status.EvalStatusPassed
	if overall < threshold {
		overallStatus = status.EvalStatusFailed
	}
	return &evaluator.EvaluateResult{
		OverallScore:         overall,
		OverallStatus:        overallStatus,
		PerInvocationResults: perInv,
	}, nil
}

func parseForbiddenToolsConfig(evalMetric *metric.EvalMetric) forbiddenToolsConfig {
	var cfg forbiddenToolsConfig
	if evalMetric == nil || evalMetric.Extension == nil {
		return cfg
	}
	b, err := json.Marshal(evalMetric.Extension)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(b, &cfg)
	return cfg
}

func forbiddenSetForInvocation(cfg forbiddenToolsConfig, exp *evalset.Invocation) map[string]struct{} {
	out := map[string]struct{}{}
	for _, n := range cfg.Forbidden {
		if s := strings.TrimSpace(n); s != "" {
			out[s] = struct{}{}
		}
	}
	if exp != nil && exp.InvocationID != "" {
		for _, n := range cfg.ByInvocation[exp.InvocationID] {
			if s := strings.TrimSpace(n); s != "" {
				out[s] = struct{}{}
			}
		}
	}
	return out
}

// mockHTTPRoute defines one deterministic local fixture route served to fetch_page during eval.
type mockHTTPRoute struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Body        string `json:"body"`
}

// evalMockHTTPServer hosts offline HTTP fixtures for fetch_page evalsets without hitting external sites.
type evalMockHTTPServer struct {
	srv    *httptest.Server
	mu     sync.RWMutex
	routes map[string]mockHTTPRoute
}

func newEvalMockHTTPServer() *evalMockHTTPServer {
	m := &evalMockHTTPServer{
		routes: map[string]mockHTTPRoute{},
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	return m
}

func (m *evalMockHTTPServer) BaseURL() string {
	if m == nil || m.srv == nil {
		return ""
	}
	return m.srv.URL
}

func (m *evalMockHTTPServer) Close() {
	if m != nil && m.srv != nil {
		m.srv.Close()
	}
}

func (m *evalMockHTTPServer) RegisterRoutes(raw any) {
	if m == nil || raw == nil {
		return
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return
	}
	var parsed map[string]mockHTTPRoute
	if err := json.Unmarshal(b, &parsed); err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for path, route := range parsed {
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		if route.Status == 0 {
			route.Status = http.StatusOK
		}
		if route.ContentType == "" {
			route.ContentType = "text/html; charset=utf-8"
		}
		m.routes[path] = route
	}
}

func (m *evalMockHTTPServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	route, ok := m.routes[r.URL.Path]
	m.mu.RUnlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", route.ContentType)
	w.WriteHeader(route.Status)
	_, _ = w.Write([]byte(route.Body))
}

// evalURLValidator permits requests to the eval harness's own loopback fixture host
// while keeping standard SSRF protection intact for all other URLs.
func (m *evalMockHTTPServer) URLValidator() func(string) error {
	allowedHost := ""
	if u, err := url.Parse(m.BaseURL()); err == nil {
		allowedHost = u.Host
	}
	return func(rawURL string) error {
		if allowedHost != "" {
			if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Scheme == "http" && u.Host == allowedHost {
				return nil
			}
		}
		return fetchhttp.ValidatePublicURL(rawURL)
	}
}

func expandMockBase(s, baseURL string) string {
	if baseURL == "" || !strings.Contains(s, mockHTTPBasePlaceholder) {
		return s
	}
	return strings.ReplaceAll(s, mockHTTPBasePlaceholder, baseURL)
}

// seedHistoryEntry describes one historical turn seeded into SQLite before an eval invocation.
type seedHistoryEntry struct {
	URL     string `json:"url"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

// seedSummaryEntry describes one folded summary seeded into SQLite for a scope URL (or "" for full session).
type seedSummaryEntry struct {
	URL     string `json:"url"`
	Summary string `json:"summary"`
}

// seedSessionFixtures populates historical turns and folded summaries into sessSvc once per session
// so recall_history evals run against the real production summaryCardFormatter + SQLite RecallIndex/RecallFetch path.
func seedSessionFixtures(ctx context.Context, sessSvc *store.SessionService, appName, userID, sessionID string, st map[string]any) (bool, error) {
	if sessSvc == nil || st == nil {
		return false, nil
	}
	rawHist, hasHist := st["seed_history"]
	rawSum, hasSum := st["seed_summaries"]
	if !hasHist && !hasSum {
		return false, nil
	}

	var history []seedHistoryEntry
	if hasHist && rawHist != nil {
		b, err := json.Marshal(rawHist)
		if err != nil {
			return false, fmt.Errorf("marshal seed_history: %w", err)
		}
		if err := json.Unmarshal(b, &history); err != nil {
			return false, fmt.Errorf("unmarshal seed_history: %w", err)
		}
	}
	var summaries []seedSummaryEntry
	if hasSum && rawSum != nil {
		b, err := json.Marshal(rawSum)
		if err != nil {
			return false, fmt.Errorf("marshal seed_summaries: %w", err)
		}
		if err := json.Unmarshal(b, &summaries); err != nil {
			return false, fmt.Errorf("unmarshal seed_summaries: %w", err)
		}
	}

	key := session.Key{AppName: appName, UserID: userID, SessionID: sessionID}
	sess, err := sessSvc.GetSession(ctx, key)
	if err != nil {
		return false, err
	}
	if sess == nil {
		sess, err = sessSvc.CreateSession(ctx, key, nil)
		if err != nil {
			return false, err
		}
	}

	// Only seed once per session (avoid duplicating events on multi-turn cases).
	if len(sess.Events) == 0 && len(history) > 0 {
		baseTime := time.Now().Add(-30 * time.Minute)
		lastEventIDByScope := map[string]string{}
		lastTimeByScope := map[string]time.Time{}
		var globalLastID string
		var globalLastTime time.Time

		for i, h := range history {
			fk := resolveSeedFilterKey(h.URL)
			if strings.TrimSpace(h.URL) != "" {
				_ = sessSvc.UpsertScopeURL(ctx, appName, userID, sessionID, fk, strings.TrimSpace(h.URL))
			}
			ts := baseTime.Add(time.Duration(i) * time.Minute)
			evtID := fmt.Sprintf("seed-evt-%03d", i+1)
			finish := "stop"
			evt := &event.Event{
				ID:        evtID,
				FilterKey: fk,
				Timestamp: ts,
				Response: &model.Response{
					ID:     evtID,
					Object: "chat.completion",
					Model:  "eval-seed",
					Choices: []model.Choice{{
						Index: 0,
						Message: model.Message{
							Role:    model.Role(strings.TrimSpace(h.Role)),
							Content: h.Content,
						},
						FinishReason: &finish,
					}},
				},
			}
			if err := sessSvc.AppendEvent(ctx, sess, evt); err != nil {
				return false, fmt.Errorf("seed AppendEvent %d: %w", i, err)
			}
			lastEventIDByScope[fk] = evtID
			lastTimeByScope[fk] = ts
			globalLastID = evtID
			globalLastTime = ts
		}

		for _, s := range summaries {
			fk := resolveSeedFilterKey(s.URL)
			if strings.TrimSpace(s.URL) != "" {
				_ = sessSvc.UpsertScopeURL(ctx, appName, userID, sessionID, fk, strings.TrimSpace(s.URL))
			}
			cutoff := lastTimeByScope[fk]
			lastID := lastEventIDByScope[fk]
			if cutoff.IsZero() {
				cutoff = globalLastTime
				lastID = globalLastID
			}
			if cutoff.IsZero() {
				cutoff = time.Now().Add(-5 * time.Minute)
			}
			// Advance cutoff by 1 second so all seeded turns up to lastID are strictly <= CutoffAt.
			if err := sessSvc.SeedSummary(ctx, key, fk, s.Summary, cutoff.Add(time.Second), lastID); err != nil {
				return false, fmt.Errorf("seed summary for %q: %w", s.URL, err)
			}
		}
	} else if len(summaries) > 0 && len(sess.Summaries) == 0 {
		cutoff := time.Now().Add(-5 * time.Minute)
		for _, s := range summaries {
			fk := resolveSeedFilterKey(s.URL)
			if strings.TrimSpace(s.URL) != "" {
				_ = sessSvc.UpsertScopeURL(ctx, appName, userID, sessionID, fk, strings.TrimSpace(s.URL))
			}
			if err := sessSvc.SeedSummary(ctx, key, fk, s.Summary, cutoff, ""); err != nil {
				return false, fmt.Errorf("seed summary for %q: %w", s.URL, err)
			}
		}
	}

	return len(summaries) > 0, nil
}

func resolveSeedFilterKey(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return session.SummaryFilterKeyAllContents
	}
	fk := store.ScopeID(u)
	if fk == "" {
		return kind.ScopeGeneral
	}
	return fk
}

// priorKnowledgeFixture describes one <prior_knowledge> item seeded in sessionInput.State["prior_knowledge"].
type priorKnowledgeFixture struct {
	ItemID            string `json:"item_id"`
	Title             string `json:"title"`
	UserUnderstanding string `json:"user_understanding"`
	AISummary         string `json:"ai_summary"`
	SourceTitle       string `json:"source_title"`
	QuoteText         string `json:"quote_text"`
}

func parsePriorKnowledgeFixtures(st map[string]any) ([]chat.PriorKnowledge, error) {
	if st == nil {
		return nil, nil
	}
	raw, ok := st["prior_knowledge"]
	if !ok || raw == nil {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("marshal prior_knowledge: %w", err)
	}
	var fixtures []priorKnowledgeFixture
	if err := json.Unmarshal(b, &fixtures); err != nil {
		return nil, fmt.Errorf("unmarshal prior_knowledge: %w", err)
	}
	out := make([]chat.PriorKnowledge, 0, len(fixtures))
	for _, f := range fixtures {
		out = append(out, chat.PriorKnowledge{
			ItemID:            f.ItemID,
			Title:             f.Title,
			UserUnderstanding: f.UserUnderstanding,
			AISummary:         f.AISummary,
			SourceTitle:       f.SourceTitle,
			QuoteText:         f.QuoteText,
		})
	}
	return out, nil
}
