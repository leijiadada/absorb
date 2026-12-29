package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/evaluation"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/evalresult"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric/criterion"
	criterionllm "trpc.group/trpc-go/trpc-agent-go/evaluation/metric/criterion/llm"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/status"
)

type stubMetricManager struct {
	m *metric.EvalMetric
}

func (s *stubMetricManager) List(context.Context, string, string) ([]string, error) {
	return []string{s.m.MetricName}, nil
}
func (s *stubMetricManager) Get(context.Context, string, string, string) (*metric.EvalMetric, error) {
	return s.m, nil
}
func (s *stubMetricManager) Add(context.Context, string, string, *metric.EvalMetric) error {
	return nil
}
func (s *stubMetricManager) Delete(context.Context, string, string, string) error { return nil }
func (s *stubMetricManager) Update(context.Context, string, string, *metric.EvalMetric) error {
	return nil
}
func (s *stubMetricManager) Close() error { return nil }

func TestJudgeOverrideMetricManager_AGY(t *testing.T) {
	orig := &metric.EvalMetric{
		MetricName: "grounding_judge",
		Threshold:  0.9,
		Criterion: &criterion.Criterion{
			LLMJudge: &criterionllm.LLMCriterion{
				JudgeModel: &criterionllm.JudgeModelOptions{
					ProviderName: "openai",
					Variant:      "deepseek",
					ModelName:    "deepseek-chat",
					BaseURL:      "https://api.example.com/v1",
					APIKey:       "secret-key",
				},
			},
		},
	}
	mgr := newJudgeOverrideMetricManager(&stubMetricManager{m: orig}, judgeOverrideConfig{
		Provider:  "agy",
		ModelName: "gemini-4-neon-high",
		Effort:    "medium",
	})
	got, err := mgr.Get(context.Background(), "absorb-reader", "conflict-cases", "grounding_judge")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	jm := got.Criterion.LLMJudge.JudgeModel
	if jm.ProviderName != "agy" || jm.ModelName != "gemini-4-neon-high" {
		t.Fatalf("unexpected judge model: %+v", jm)
	}
	if jm.APIKey != "" || jm.BaseURL != "" || jm.Variant != "" {
		t.Fatalf("expected openai credentials cleared, got %+v", jm)
	}
	if jm.ExtraFields["effort"] != "medium" {
		t.Fatalf("expected effort=medium, got %+v", jm.ExtraFields)
	}
	// Ensure original metric was not mutated
	if orig.Criterion.LLMJudge.JudgeModel.ProviderName != "openai" {
		t.Fatalf("original metric was mutated")
	}
}

func TestBuildAndCompareBaseline(t *testing.T) {
	resBase := &evaluation.EvaluationResult{
		EvalSetID:     "conflict-cases",
		OverallStatus: status.EvalStatusPassed,
		EvalCases: []*evaluation.EvaluationCaseResult{
			{
				EvalCaseID:    "c1",
				OverallStatus: status.EvalStatusPassed,
				MetricResults: []*evalresult.EvalMetricResult{
					{MetricName: "grounding", Score: 1.0, Threshold: 0.9, EvalStatus: status.EvalStatusPassed},
				},
			},
			{
				EvalCaseID:    "c2",
				OverallStatus: status.EvalStatusPassed,
				MetricResults: []*evalresult.EvalMetricResult{
					{MetricName: "grounding", Score: 0.9, Threshold: 0.9, EvalStatus: status.EvalStatusPassed},
				},
			},
		},
	}
	resCurr := &evaluation.EvaluationResult{
		EvalSetID:     "conflict-cases",
		OverallStatus: status.EvalStatusFailed,
		EvalCases: []*evaluation.EvaluationCaseResult{
			{
				EvalCaseID:    "c1",
				OverallStatus: status.EvalStatusPassed,
				MetricResults: []*evalresult.EvalMetricResult{
					{MetricName: "grounding", Score: 1.0, Threshold: 0.9, EvalStatus: status.EvalStatusPassed},
				},
			},
			{
				EvalCaseID:    "c2",
				OverallStatus: status.EvalStatusFailed,
				MetricResults: []*evalresult.EvalMetricResult{
					{MetricName: "grounding", Score: 0.5, Threshold: 0.9, EvalStatus: status.EvalStatusFailed},
				},
			},
		},
	}

	base := &BaselineReport{
		SchemaVersion:      1,
		SubjectProvider:    "agy",
		SubjectModel:       "gemini-4-carbon-medium",
		PromptFingerprints: map[string]string{"internal/chat/prompts/system.md": "aaa111"},
		Sets:               map[string]*SetBaseline{"conflict-cases": BuildSetBaseline(resBase)},
	}
	curr := &BaselineReport{
		SchemaVersion:      1,
		SubjectProvider:    "agy",
		SubjectModel:       "gemini-4-carbon-medium",
		PromptFingerprints: map[string]string{"internal/chat/prompts/system.md": "bbb222"},
		Sets:               map[string]*SetBaseline{"conflict-cases": BuildSetBaseline(resCurr)},
	}

	diff := CompareBaseline(base, curr, 0.05)
	if !diff.HasRegression {
		t.Fatalf("expected regression, got false")
	}
	if len(diff.PromptChanges) != 1 || diff.PromptChanges[0].Path != "internal/chat/prompts/system.md" {
		t.Fatalf("expected prompt change detected, got %+v", diff.PromptChanges)
	}
	if len(diff.SetDiffs) != 1 || len(diff.SetDiffs[0].PassedToFailed) != 1 || diff.SetDiffs[0].PassedToFailed[0] != "c2" {
		t.Fatalf("expected c2 newly failing, got %+v", diff.SetDiffs)
	}
	txt := FormatDiffTable(diff)
	if !strings.Contains(txt, "REGRESSION DETECTED") || !strings.Contains(txt, "aaa111 -> bbb222") {
		t.Fatalf("unexpected diff table:\n%s", txt)
	}
}

func TestSaveBaseline_MergeSameModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "baseline.json")

	r1 := &BaselineReport{
		SchemaVersion:      1,
		SubjectProvider:    "agy",
		SubjectModel:       "gemini-4-carbon-medium",
		PromptFingerprints: map[string]string{},
		Sets: map[string]*SetBaseline{
			"set-a": {OverallStatus: "passed", PassRate: 1.0},
		},
	}
	if err := SaveBaseline(path, r1, true); err != nil {
		t.Fatalf("SaveBaseline r1: %v", err)
	}
	r2 := &BaselineReport{
		SchemaVersion:      1,
		SubjectProvider:    "agy",
		SubjectModel:       "gemini-4-carbon-medium",
		PromptFingerprints: map[string]string{},
		Sets: map[string]*SetBaseline{
			"set-b": {OverallStatus: "passed", PassRate: 0.8},
		},
	}
	if err := SaveBaseline(path, r2, true); err != nil {
		t.Fatalf("SaveBaseline r2: %v", err)
	}
	loaded, err := LoadBaseline(path)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	if loaded.Sets["set-a"] == nil || loaded.Sets["set-b"] == nil {
		t.Fatalf("expected both set-a and set-b preserved, got %+v", loaded.Sets)
	}
}

func TestCollectPromptFingerprints(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("internal/chat/prompts/system.md", "sys v1")
	mustWrite("skills/mermaid/SKILL.md", "mermaid v1")

	fp := CollectPromptFingerprints(root)
	if len(fp["internal/chat/prompts/system.md"]) != 12 {
		t.Fatalf("unexpected fingerprint: %+v", fp)
	}
	if len(fp["skills/mermaid/SKILL.md"]) != 12 {
		t.Fatalf("unexpected skill fingerprint: %+v", fp)
	}
}

func TestResolveEvalSets_SkipsDBOnlyWithoutDB(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "absorb-reader")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(name, content string) {
		if err := os.WriteFile(filepath.Join(appDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("normal.evalset.json", `{"evalCases":[{"sessionInput":{"state":{"quote":"hi"}}}]}`)
	mustWrite("normal.metrics.json", `[]`)
	mustWrite("doconly.evalset.json", `{"evalCases":[{"sessionInput":{"state":{"document_id":"uuid-1"}}}]}`)
	mustWrite("doconly.metrics.json", `[]`)

	sets, skipped, isAll, err := resolveEvalSets(dir, "absorb-reader", "all", false)
	if err != nil || !isAll {
		t.Fatalf("resolveEvalSets(hasDB=false) err=%v isAll=%v", err, isAll)
	}
	if len(sets) != 1 || sets[0] != "normal" {
		t.Fatalf("sets = %v, want [normal]", sets)
	}
	if len(skipped) != 1 || skipped[0] != "doconly" {
		t.Fatalf("skipped = %v, want [doconly]", skipped)
	}

	setsWithDB, skippedWithDB, _, err := resolveEvalSets(dir, "absorb-reader", "all", true)
	if err != nil {
		t.Fatalf("resolveEvalSets(hasDB=true) err=%v", err)
	}
	if len(setsWithDB) != 2 || len(skippedWithDB) != 0 {
		t.Fatalf("withDB sets=%v skipped=%v", setsWithDB, skippedWithDB)
	}
}
