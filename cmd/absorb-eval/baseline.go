package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/evaluation"
)

const (
	baselineSchemaVersion = 1
	diffFloatEpsilon      = 1e-9
)

// BaselineReport stores a reproducible evaluation snapshot keyed by subject/judge
// models and prompt/skill SHA256 fingerprints for regression diffing.
type BaselineReport struct {
	SchemaVersion      int                     `json:"schema_version"`
	CreatedAt          string                  `json:"created_at"`
	GitCommit          string                  `json:"git_commit,omitempty"`
	SubjectProvider    string                  `json:"subject_provider"`
	SubjectModel       string                  `json:"subject_model"`
	JudgeProvider      string                  `json:"judge_provider,omitempty"`
	JudgeModel         string                  `json:"judge_model,omitempty"`
	Runs               int                     `json:"runs"`
	PromptFingerprints map[string]string       `json:"prompt_fingerprints"`
	Sets               map[string]*SetBaseline `json:"sets"`
}

// SetBaseline summarizes one EvalSet's overall pass rate, metric averages, and per-case outcomes.
type SetBaseline struct {
	OverallStatus string                     `json:"overall_status"`
	PassRate      float64                    `json:"pass_rate"`
	PassedCases   int                        `json:"passed_cases"`
	TotalCases    int                        `json:"total_cases"`
	Metrics       map[string]*MetricBaseline `json:"metrics"`
	Cases         map[string]*CaseBaseline   `json:"cases"`
}

// MetricBaseline aggregates one metric across all cases in an EvalSet.
type MetricBaseline struct {
	Avg       float64 `json:"avg"`
	Min       float64 `json:"min"`
	Threshold float64 `json:"threshold"`
	PassRate  float64 `json:"pass_rate"`
}

// CaseBaseline records one eval case's pass/fail status and individual metric scores.
type CaseBaseline struct {
	Status  string             `json:"status"`
	Metrics map[string]float64 `json:"metrics"`
}

// PromptChange describes a prompt or skill file whose fingerprint changed since baseline.
type PromptChange struct {
	Path   string
	Before string
	After  string
}

// MetricDiff compares a single metric average between baseline and current run.
type MetricDiff struct {
	MetricName string
	BaseAvg    float64
	CurrAvg    float64
	Delta      float64
	Threshold  float64
	Regressed  bool
}

// SetDiff summarizes all metric and case-level changes for one EvalSet.
type SetDiff struct {
	SetID          string
	BasePassRate   float64
	CurrPassRate   float64
	MetricDiffs    []MetricDiff
	PassedToFailed []string
	FailedToPassed []string
	Regressed      bool
}

// BaselineDiff holds the complete regression comparison between a saved baseline and current run.
type BaselineDiff struct {
	BaseModel     string
	CurrModel     string
	MaxDrop       float64
	PromptChanges []PromptChange
	SetDiffs      []SetDiff
	NewSets       []string
	SkippedSets   []string
	HasRegression bool
}

// CollectPromptFingerprints computes short SHA256 fingerprints (12 hex chars) of all
// system prompt, prompt-assembly, profile prompt, and skill markdown files under repoRoot.
func CollectPromptFingerprints(repoRoot string) map[string]string {
	fixed := []string{
		"internal/chat/prompts/system.md",
		"internal/chat/prompt.go",
		"internal/profile/profile.go",
	}
	var relPaths []string
	for _, rel := range fixed {
		if _, err := os.Stat(filepath.Join(repoRoot, rel)); err == nil {
			relPaths = append(relPaths, rel)
		}
	}
	skillMatches, _ := filepath.Glob(filepath.Join(repoRoot, "skills", "*", "SKILL.md"))
	for _, abs := range skillMatches {
		if rel, err := filepath.Rel(repoRoot, abs); err == nil {
			relPaths = append(relPaths, filepath.ToSlash(rel))
		}
	}
	sort.Strings(relPaths)

	out := make(map[string]string, len(relPaths))
	for _, rel := range relPaths {
		data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		out[rel] = hex.EncodeToString(sum[:6])
	}
	return out
}

func currentGitCommit(repoRoot string) string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = repoRoot
	b, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// BuildSetBaseline converts a trpc-agent-go EvaluationResult into a deterministic SetBaseline.
func BuildSetBaseline(res *evaluation.EvaluationResult) *SetBaseline {
	sb := &SetBaseline{
		OverallStatus: string(res.OverallStatus),
		TotalCases:    len(res.EvalCases),
		Metrics:       map[string]*MetricBaseline{},
		Cases:         map[string]*CaseBaseline{},
	}
	type metricAcc struct {
		sum       float64
		min       float64
		threshold float64
		passed    int
		count     int
	}
	accs := map[string]*metricAcc{}

	for _, cr := range res.EvalCases {
		st := strings.ToLower(strings.TrimSpace(string(cr.OverallStatus)))
		if st == "passed" {
			sb.PassedCases++
		}
		cb := &CaseBaseline{
			Status:  st,
			Metrics: make(map[string]float64, len(cr.MetricResults)),
		}
		for _, mr := range cr.MetricResults {
			score := round4(mr.Score)
			cb.Metrics[mr.MetricName] = score
			acc, ok := accs[mr.MetricName]
			if !ok {
				acc = &metricAcc{min: score, threshold: round4(mr.Threshold)}
				accs[mr.MetricName] = acc
			}
			acc.sum += score
			if score < acc.min {
				acc.min = score
			}
			if strings.EqualFold(string(mr.EvalStatus), "passed") {
				acc.passed++
			}
			acc.count++
		}
		sb.Cases[cr.EvalCaseID] = cb
	}
	if sb.TotalCases > 0 {
		sb.PassRate = round4(float64(sb.PassedCases) / float64(sb.TotalCases))
	}
	for name, acc := range accs {
		if acc.count == 0 {
			continue
		}
		sb.Metrics[name] = &MetricBaseline{
			Avg:       round4(acc.sum / float64(acc.count)),
			Min:       round4(acc.min),
			Threshold: acc.threshold,
			PassRate:  round4(float64(acc.passed) / float64(acc.count)),
		}
	}
	return sb
}

func newBaselineReport(repoRoot, subjectProvider, subjectModel, judgeProvider, judgeModel string, runs int) *BaselineReport {
	return &BaselineReport{
		SchemaVersion:      baselineSchemaVersion,
		CreatedAt:          time.Now().Format(time.RFC3339),
		GitCommit:          currentGitCommit(repoRoot),
		SubjectProvider:    subjectProvider,
		SubjectModel:       subjectModel,
		JudgeProvider:      judgeProvider,
		JudgeModel:         judgeModel,
		Runs:               runs,
		PromptFingerprints: CollectPromptFingerprints(repoRoot),
		Sets:               map[string]*SetBaseline{},
	}
}

func LoadBaseline(path string) (*BaselineReport, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rep BaselineReport
	if err := json.Unmarshal(b, &rep); err != nil {
		return nil, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if rep.Sets == nil {
		rep.Sets = map[string]*SetBaseline{}
	}
	if rep.PromptFingerprints == nil {
		rep.PromptFingerprints = map[string]string{}
	}
	return &rep, nil
}

// SaveBaseline writes report to path. When merge is true and an existing baseline for the
// same subject provider+model exists at path, untouched evalsets are preserved.
func SaveBaseline(path string, report *BaselineReport, merge bool) error {
	toWrite := *report
	mergedSets := make(map[string]*SetBaseline, len(report.Sets))
	if merge {
		if prev, err := LoadBaseline(path); err == nil &&
			prev.SubjectProvider == report.SubjectProvider &&
			prev.SubjectModel == report.SubjectModel {
			for k, v := range prev.Sets {
				mergedSets[k] = v
			}
		}
	}
	for k, v := range report.Sets {
		mergedSets[k] = v
	}
	toWrite.Sets = mergedSets

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(&toWrite, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

// CompareBaseline diffs current eval results against a saved baseline and flags regressions
// whenever any metric average drops by more than maxDrop OR any previously passing case fails.
func CompareBaseline(base, curr *BaselineReport, maxDrop float64) *BaselineDiff {
	diff := &BaselineDiff{
		BaseModel: fmt.Sprintf("%s/%s", base.SubjectProvider, base.SubjectModel),
		CurrModel: fmt.Sprintf("%s/%s", curr.SubjectProvider, curr.SubjectModel),
		MaxDrop:   maxDrop,
	}

	// Prompt fingerprint diff
	fpKeys := map[string]struct{}{}
	for k := range base.PromptFingerprints {
		fpKeys[k] = struct{}{}
	}
	for k := range curr.PromptFingerprints {
		fpKeys[k] = struct{}{}
	}
	sortedFP := sortedKeys(fpKeys)
	for _, k := range sortedFP {
		bHash := base.PromptFingerprints[k]
		cHash := curr.PromptFingerprints[k]
		if bHash != cHash {
			diff.PromptChanges = append(diff.PromptChanges, PromptChange{
				Path:   k,
				Before: bHash,
				After:  cHash,
			})
		}
	}

	// EvalSet diff
	setKeys := map[string]struct{}{}
	for k := range base.Sets {
		setKeys[k] = struct{}{}
	}
	for k := range curr.Sets {
		setKeys[k] = struct{}{}
	}
	for _, setID := range sortedKeys(setKeys) {
		bSet, inBase := base.Sets[setID]
		cSet, inCurr := curr.Sets[setID]
		if !inBase {
			diff.NewSets = append(diff.NewSets, setID)
			continue
		}
		if !inCurr {
			diff.SkippedSets = append(diff.SkippedSets, setID)
			continue
		}
		sd := SetDiff{
			SetID:        setID,
			BasePassRate: bSet.PassRate,
			CurrPassRate: cSet.PassRate,
		}
		metricNames := map[string]struct{}{}
		for m := range bSet.Metrics {
			metricNames[m] = struct{}{}
		}
		for m := range cSet.Metrics {
			metricNames[m] = struct{}{}
		}
		for _, mName := range sortedKeys(metricNames) {
			bm, okB := bSet.Metrics[mName]
			cm, okC := cSet.Metrics[mName]
			if !okB || !okC {
				continue
			}
			delta := round4(cm.Avg - bm.Avg)
			reg := delta < -(maxDrop + diffFloatEpsilon)
			if reg {
				sd.Regressed = true
			}
			sd.MetricDiffs = append(sd.MetricDiffs, MetricDiff{
				MetricName: mName,
				BaseAvg:    bm.Avg,
				CurrAvg:    cm.Avg,
				Delta:      delta,
				Threshold:  cm.Threshold,
				Regressed:  reg,
			})
		}

		caseNames := map[string]struct{}{}
		for c := range bSet.Cases {
			caseNames[c] = struct{}{}
		}
		for _, cID := range sortedKeys(caseNames) {
			bc := bSet.Cases[cID]
			cc, ok := cSet.Cases[cID]
			if !ok {
				continue
			}
			bPass := strings.EqualFold(bc.Status, "passed")
			cPass := strings.EqualFold(cc.Status, "passed")
			if bPass && !cPass {
				sd.PassedToFailed = append(sd.PassedToFailed, cID)
				sd.Regressed = true
			} else if !bPass && cPass {
				sd.FailedToPassed = append(sd.FailedToPassed, cID)
			}
		}

		if sd.Regressed {
			diff.HasRegression = true
		}
		diff.SetDiffs = append(diff.SetDiffs, sd)
	}
	return diff
}

func FormatDiffTable(d *BaselineDiff) string {
	var b strings.Builder
	b.WriteString("\n== Baseline Regression Diff ==\n")
	fmt.Fprintf(&b, "Baseline: %s | Current: %s | MaxDrop: %.2f\n", d.BaseModel, d.CurrModel, d.MaxDrop)
	if d.BaseModel != d.CurrModel {
		b.WriteString("WARNING: Subject model differs from baseline; score deltas may reflect model change.\n")
	}
	if len(d.PromptChanges) > 0 {
		b.WriteString("Changed prompts/skills since baseline:\n")
		for _, pc := range d.PromptChanges {
			fmt.Fprintf(&b, "  ~ %s (%s -> %s)\n", pc.Path, emptyDash(pc.Before), emptyDash(pc.After))
		}
	} else {
		b.WriteString("Prompt/skill fingerprints: unchanged\n")
	}

	for _, sd := range d.SetDiffs {
		tag := "OK"
		if sd.Regressed {
			tag = "REGRESSION"
		}
		fmt.Fprintf(&b, "\n[%s] %s (pass_rate %.0f%% -> %.0f%%)\n",
			tag, sd.SetID, sd.BasePassRate*100, sd.CurrPassRate*100)
		for _, md := range sd.MetricDiffs {
			flag := "  "
			if md.Regressed {
				flag = "!!"
			}
			fmt.Fprintf(&b, "  %s %-28s %.3f -> %.3f (%+.3f) [threshold=%.2f]\n",
				flag, md.MetricName, md.BaseAvg, md.CurrAvg, md.Delta, md.Threshold)
		}
		if len(sd.PassedToFailed) > 0 {
			fmt.Fprintf(&b, "  !! Newly failing cases: %s\n", strings.Join(sd.PassedToFailed, ", "))
		}
		if len(sd.FailedToPassed) > 0 {
			fmt.Fprintf(&b, "  ++ Newly passing cases: %s\n", strings.Join(sd.FailedToPassed, ", "))
		}
	}
	if len(d.NewSets) > 0 {
		fmt.Fprintf(&b, "\nNew sets (not in baseline): %s\n", strings.Join(d.NewSets, ", "))
	}
	if len(d.SkippedSets) > 0 {
		fmt.Fprintf(&b, "Skipped baseline sets (not run): %s\n", strings.Join(d.SkippedSets, ", "))
	}
	if d.HasRegression {
		b.WriteString("\nResult: REGRESSION DETECTED\n")
	} else {
		b.WriteString("\nResult: NO REGRESSION\n")
	}
	return b.String()
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func emptyDash(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
