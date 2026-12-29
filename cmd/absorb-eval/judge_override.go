package main

import (
	"context"
	"maps"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric/criterion"
	criterionllm "trpc.group/trpc-go/trpc-agent-go/evaluation/metric/criterion/llm"
)

// judgeOverrideConfig controls runtime rewriting of llmJudge.judgeModel in metrics.json
// without modifying the checked-in metric definition files.
type judgeOverrideConfig struct {
	Provider  string // "agy", "openai", or "" (keep metrics.json as-is)
	ModelName string
	Effort    string
	BaseURL   string
	APIKey    string
}

type judgeOverrideMetricManager struct {
	inner metric.Manager
	cfg   judgeOverrideConfig
}

func newJudgeOverrideMetricManager(inner metric.Manager, cfg judgeOverrideConfig) metric.Manager {
	if strings.TrimSpace(cfg.Provider) == "" {
		return inner
	}
	return &judgeOverrideMetricManager{inner: inner, cfg: cfg}
}

func (m *judgeOverrideMetricManager) List(ctx context.Context, appName, evalSetID string) ([]string, error) {
	return m.inner.List(ctx, appName, evalSetID)
}

func (m *judgeOverrideMetricManager) Get(ctx context.Context, appName, evalSetID, metricName string) (*metric.EvalMetric, error) {
	em, err := m.inner.Get(ctx, appName, evalSetID, metricName)
	if err != nil || em == nil || em.Criterion == nil || em.Criterion.LLMJudge == nil {
		return em, err
	}
	return applyJudgeOverride(em, m.cfg), nil
}

func (m *judgeOverrideMetricManager) Add(ctx context.Context, appName, evalSetID string, em *metric.EvalMetric) error {
	return m.inner.Add(ctx, appName, evalSetID, em)
}

func (m *judgeOverrideMetricManager) Delete(ctx context.Context, appName, evalSetID, metricName string) error {
	return m.inner.Delete(ctx, appName, evalSetID, metricName)
}

func (m *judgeOverrideMetricManager) Update(ctx context.Context, appName, evalSetID string, em *metric.EvalMetric) error {
	return m.inner.Update(ctx, appName, evalSetID, em)
}

func (m *judgeOverrideMetricManager) Close() error {
	return m.inner.Close()
}

func applyJudgeOverride(src *metric.EvalMetric, cfg judgeOverrideConfig) *metric.EvalMetric {
	// Shallow-copy wrapper structs down to JudgeModel so we never mutate the underlying manager's copy.
	out := *src
	critCopy := *src.Criterion
	llmCopy := *src.Criterion.LLMJudge
	var jmCopy criterionllm.JudgeModelOptions
	if llmCopy.JudgeModel != nil {
		jmCopy = *llmCopy.JudgeModel
		if llmCopy.JudgeModel.ExtraFields != nil {
			jmCopy.ExtraFields = make(map[string]any, len(llmCopy.JudgeModel.ExtraFields))
			maps.Copy(jmCopy.ExtraFields, llmCopy.JudgeModel.ExtraFields)
		}
	}

	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case agyProviderName:
		jmCopy.ProviderName = agyProviderName
		if strings.TrimSpace(cfg.ModelName) != "" {
			jmCopy.ModelName = strings.TrimSpace(cfg.ModelName)
		} else if strings.TrimSpace(jmCopy.ModelName) == "" {
			jmCopy.ModelName = defaultAGYJudge
		}
		jmCopy.Variant = ""
		jmCopy.BaseURL = ""
		jmCopy.APIKey = ""
		if strings.TrimSpace(cfg.Effort) != "" {
			if jmCopy.ExtraFields == nil {
				jmCopy.ExtraFields = map[string]any{}
			}
			jmCopy.ExtraFields["effort"] = strings.TrimSpace(cfg.Effort)
		}
	case "openai":
		if jmCopy.ProviderName == "" {
			jmCopy.ProviderName = "openai"
		}
		if strings.TrimSpace(cfg.ModelName) != "" {
			jmCopy.ModelName = strings.TrimSpace(cfg.ModelName)
		}
		if strings.TrimSpace(cfg.BaseURL) != "" {
			jmCopy.BaseURL = strings.TrimSpace(cfg.BaseURL)
		}
		if strings.TrimSpace(cfg.APIKey) != "" {
			jmCopy.APIKey = strings.TrimSpace(cfg.APIKey)
		}
	}

	llmCopy.JudgeModel = &jmCopy
	critCopy.LLMJudge = &llmCopy
	out.Criterion = (*criterion.Criterion)(&critCopy)
	return &out
}
