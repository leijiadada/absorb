// absorb-eval 评测入口，复用生产 Runner 与 PrepareInvocation 链路执行 EvalSet 评估。
// 数据布局：<data>/<appName>/<evalSetId>.evalset.json 与同名 .metrics.json，结果落盘 <out>/absorb-reader/。
// 支持双后端：
//   - Subject: config/openai（生产 config.yaml 或 ABSORB_EVAL_MODEL_* 环境变量）或 agy（当前 agy CLI 登录态）
//   - Judge:   openai（ABSORB_EVAL_JUDGE_* 环境变量）或 agy（独立新会话，推荐使用与 Subject 不同的模型）
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"trpc.group/trpc-go/trpc-agent-go/agent"
	"trpc.group/trpc-go/trpc-agent-go/evaluation"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/evalresult"
	evalresultlocal "trpc.group/trpc-go/trpc-agent-go/evaluation/evalresult/local"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/evalset"
	evalsetlocal "trpc.group/trpc-go/trpc-agent-go/evaluation/evalset/local"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/evaluator/registry"
	"trpc.group/trpc-go/trpc-agent-go/evaluation/metric"
	"trpc.group/trpc-go/trpc-agent-go/event"

	// metric/registry 是判据扩展注册表（rouge tokenizer 等），与 evaluator/registry（评分器注册表）不同
	metriclocal "trpc.group/trpc-go/trpc-agent-go/evaluation/metric/local"
	metricregistry "trpc.group/trpc-go/trpc-agent-go/evaluation/metric/registry"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/runner"

	"absorb-agent/internal/chat"
	"absorb-agent/internal/conf"
	"absorb-agent/internal/log"
	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store"
	fetch "absorb-agent/tool/fetch_page"
)

// evalRunner 生产 runner 包装器：把评估用例（userContent + sessionInput.State）经
// chat.PrepareInvocation 组装后再交给真实 runner。评估框架只认 runner.Runner 接口，
// 组装逻辑（scope 继承/参考材料/页面缓存/提示词/工具状态/工作集 L1）全部复用生产实现。
type evalRunner struct {
	inner              runner.Runner
	sess               *store.SessionService
	prompt             *chat.PromptBuilder
	wsFn               func() conf.WorkingSetConfig
	defaultProfilePath string
	profileTmpDir      string
	mockHTTP           *evalMockHTTPServer
}

// Run 拦截评估框架的每次调用：userContent 即用户问题；sessionInput.State 经
// agent.WithRuntimeState 随 opts 传入（见 evaluation/service/internal/inference）。
func (w *evalRunner) Run(ctx context.Context, userID, sessionID string, message model.Message, opts ...agent.RunOption) (<-chan *event.Event, error) {
	ro := agent.NewRunOptions(opts...)
	mockBase := w.mockHTTP.BaseURL()
	in := chat.InvocationInput{Question: expandMockBase(message.Content, mockBase), SessionID: sessionID}
	profilePath := w.defaultProfilePath
	gate := chat.NewMemoryGate(false)
	wsFn := w.wsFn
	var priorOverride []chat.PriorKnowledge

	if st := ro.RuntimeState; st != nil {
		if w.mockHTTP != nil && st["mock_http_routes"] != nil {
			w.mockHTTP.RegisterRoutes(st["mock_http_routes"])
		}
		if hasSeededSummary, err := seedSessionFixtures(ctx, w.sess, chat.AppName, userID, sessionID, st); err != nil {
			return nil, fmt.Errorf("注入历史与摘要夹具失败: %w", err)
		} else if hasSeededSummary {
			// 摘要折叠评测期关闭 L1 工作集，防止被折叠的历史原文经 L1 重新回灌上下文。
			off := false
			wsFn = func() conf.WorkingSetConfig { return conf.WorkingSetConfig{Enabled: &off} }
		}
		if items, err := parsePriorKnowledgeFixtures(st); err != nil {
			return nil, fmt.Errorf("解析 prior_knowledge 夹具失败: %w", err)
		} else if len(items) > 0 {
			priorOverride = items
		}
		in.Context = &chat.ContextInput{
			Text:          expandMockBase(stateStr(st, "quote"), mockBase),
			Paragraph:     expandMockBase(stateStr(st, "paragraph"), mockBase),
			PageContext:   expandMockBase(stateStr(st, "page_context"), mockBase),
			URL:           expandMockBase(stateStr(st, "source_url"), mockBase),
			PageMd:        expandMockBase(stateStr(st, "page_md"), mockBase),
			ContentStatus: stateStr(st, "content_status"),
		}
		if u := expandMockBase(stateStr(st, "page_url"), mockBase); u != "" || stateStr(st, "page_title") != "" || stateStr(st, "document_id") != "" {
			in.Page = &chat.PageInput{
				URL:        u,
				Title:      stateStr(st, "page_title"),
				DocumentID: stateStr(st, "document_id"), // UUID 须与 -db 库内 documents.id 一致
			}
		}
		if inlineProfile := strings.TrimSpace(stateStr(st, "profile_md")); inlineProfile != "" {
			p, err := w.writeTempProfile(inlineProfile)
			if err != nil {
				return nil, fmt.Errorf("写入用例级 profile_md 失败: %w", err)
			}
			profilePath = p
		}
	}
	if profilePath != "" {
		gate = chat.NewMemoryGate(true)
	}

	prep, err := chat.PrepareInvocation(ctx, chat.AppName, userID, in, chat.InvocationDeps{
		SessionSvc:             w.sess,
		Prompt:                 w.prompt,
		WSFn:                   wsFn,
		PriorKnowledgeOverride: priorOverride,
		ProfilePath:            profilePath,
		MemoryGate:             gate,
	})
	if err != nil {
		return nil, err
	}
	return w.inner.Run(prep.RunCtx, userID, prep.SessionID, prep.Message, append(opts, prep.RunOpts...)...)
}

func (w *evalRunner) writeTempProfile(content string) (string, error) {
	f, err := os.CreateTemp(w.profileTmpDir, "profile-*.md")
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return f.Name(), nil
}

// Close 透传释放生产 runner 资源（满足 runner.Runner 接口）。
func (w *evalRunner) Close() error { return w.inner.Close() }

// stateStr 读 SessionInput.State 中的字符串键（缺键/类型不符返回空串）。
func stateStr(st map[string]any, key string) string {
	if v, ok := st[key].(string); ok {
		return v
	}
	return ""
}

// cjkCharTokenizer 中文兼容的 rouge 分词器：框架内置分词器只认 ASCII 词
// （^[a-z0-9]+$），中文文本会被切成零 token 导致 rouge 恒 0。此实现按 CJK 字符
// 逐字切分（unigram），连续拉丁字母/数字按词切分，其余字符视作分隔。
// metrics.json 中以 "tokenizerName": "cjk-char" 引用。
type cjkCharTokenizer struct{}

func (cjkCharTokenizer) Tokenize(text string) []string {
	text = strings.ToLower(text)
	var tokens []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			tokens = append(tokens, word.String())
			word.Reset()
		}
	}
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flush()
			tokens = append(tokens, string(r))
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			word.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return tokens
}

func defaultEvalConfig(tmpDir string) conf.Config {
	var cfg conf.Config
	cfg.Model.Variant = "openai"
	cfg.Model.Temperature = 0.7
	cfg.Store.Backend = "sqlite"
	cfg.Store.SQLite.Path = filepath.Join(tmpDir, "sessions.db")
	cfg.Memory.DBPath = filepath.Join(tmpDir, "memory.db")
	cfg.Memory.Profile.FilePath = filepath.Join(tmpDir, "profile.md")
	cfg.Fetch.TimeoutSeconds = 30
	cfg.Fetch.MaxContentMB = 10
	cfg.Log.Dir = filepath.Join(tmpDir, "logs")
	cfg.Log.Level = "info"
	cfg.Log.MaxSizeMB = 10
	cfg.Log.MaxBackups = 2
	cfg.Log.MaxAgeDays = 1
	return cfg
}

func resolveEvalSets(dataDir, appName, setFlag string, hasDB bool) ([]string, []string, bool, error) {
	trimmed := strings.TrimSpace(setFlag)
	if strings.EqualFold(trimmed, "all") {
		appDir := filepath.Join(dataDir, appName)
		matches, err := filepath.Glob(filepath.Join(appDir, "*.evalset.json"))
		if err != nil {
			return nil, nil, true, err
		}
		var sets, skipped []string
		for _, path := range matches {
			base := filepath.Base(path)
			id := strings.TrimSuffix(base, ".evalset.json")
			metricsPath := filepath.Join(appDir, id+".metrics.json")
			if _, err := os.Stat(metricsPath); err != nil {
				continue
			}
			if !hasDB && evalSetRequiresDB(path) {
				skipped = append(skipped, id)
				continue
			}
			sets = append(sets, id)
		}
		sort.Strings(sets)
		sort.Strings(skipped)
		if len(sets) == 0 {
			return nil, skipped, true, fmt.Errorf("未在 %s 找到可执行评估集（同时包含 .evalset.json 与 .metrics.json）", appDir)
		}
		return sets, skipped, true, nil
	}
	rawParts := strings.Split(trimmed, ",")
	var sets []string
	for _, p := range rawParts {
		if id := strings.TrimSpace(p); id != "" {
			sets = append(sets, id)
		}
	}
	if len(sets) == 0 {
		return nil, nil, false, fmt.Errorf("-set 不能为空")
	}
	return sets, nil, false, nil
}

// evalSetRequiresDB inspects an evalset JSON to see if any case references a pre-indexed document_id
// (which requires passing -db with a populated SQLite database).
func evalSetRequiresDB(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var raw struct {
		EvalCases []struct {
			SessionInput struct {
				State map[string]any `json:"state"`
			} `json:"sessionInput"`
		} `json:"evalCases"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return false
	}
	for _, c := range raw.EvalCases {
		if docID, ok := c.SessionInput.State["document_id"].(string); ok && strings.TrimSpace(docID) != "" {
			return true
		}
	}
	return false
}

func resolveSubjectMode(flagVal, cfgPath, dbOverride string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(flagVal))
	switch mode {
	case "", "auto":
		if _, err := os.Stat(cfgPath); err == nil {
			return "config", nil
		}
		if strings.TrimSpace(os.Getenv("ABSORB_EVAL_MODEL_API_KEY")) != "" || strings.TrimSpace(dbOverride) != "" {
			return "config", nil
		}
		if hasAGYBinary() {
			return agyProviderName, nil
		}
		return "config", nil
	case "config", "openai":
		return "config", nil
	case agyProviderName:
		if !hasAGYBinary() {
			return "", fmt.Errorf("-subject=agy 需要 PATH 中存在 agy 命令")
		}
		return agyProviderName, nil
	default:
		return "", fmt.Errorf("未知 -subject 值 %q（可选 auto|config|agy）", flagVal)
	}
}

func resolveJudgeConfig(flagVal, judgeModelFlag, judgeEffortFlag string) (judgeOverrideConfig, error) {
	mode := strings.ToLower(strings.TrimSpace(flagVal))
	switch mode {
	case "", "auto":
		if strings.TrimSpace(os.Getenv("ABSORB_EVAL_JUDGE_API_KEY")) != "" {
			return judgeOverrideConfig{
				Provider:  "openai",
				ModelName: strings.TrimSpace(judgeModelFlag),
				BaseURL:   strings.TrimSpace(os.Getenv("ABSORB_EVAL_JUDGE_BASE_URL")),
				APIKey:    strings.TrimSpace(os.Getenv("ABSORB_EVAL_JUDGE_API_KEY")),
			}, nil
		}
		if hasAGYBinary() {
			modelName := strings.TrimSpace(judgeModelFlag)
			if modelName == "" {
				modelName = defaultAGYJudge
			}
			return judgeOverrideConfig{
				Provider:  agyProviderName,
				ModelName: modelName,
				Effort:    strings.TrimSpace(judgeEffortFlag),
			}, nil
		}
		return judgeOverrideConfig{}, nil
	case agyProviderName:
		if !hasAGYBinary() {
			return judgeOverrideConfig{}, fmt.Errorf("-judge=agy 需要 PATH 中存在 agy 命令")
		}
		modelName := strings.TrimSpace(judgeModelFlag)
		if modelName == "" {
			modelName = defaultAGYJudge
		}
		return judgeOverrideConfig{
			Provider:  agyProviderName,
			ModelName: modelName,
			Effort:    strings.TrimSpace(judgeEffortFlag),
		}, nil
	case "openai":
		return judgeOverrideConfig{
			Provider:  "openai",
			ModelName: strings.TrimSpace(judgeModelFlag),
			BaseURL:   strings.TrimSpace(os.Getenv("ABSORB_EVAL_JUDGE_BASE_URL")),
			APIKey:    strings.TrimSpace(os.Getenv("ABSORB_EVAL_JUDGE_API_KEY")),
		}, nil
	default:
		return judgeOverrideConfig{}, fmt.Errorf("未知 -judge 值 %q（可选 auto|agy|openai）", flagVal)
	}
}

func main() {
	cfgPath := flag.String("config", "config/config.yaml", "生产配置文件（模型/代理/抓取超时等沿用生产链路；-subject=agy 时可选）")
	dataDir := flag.String("data", "design/eval", "评估数据根目录（<data>/absorb-reader/<set>.evalset.json）")
	outDir := flag.String("out", "design/eval/results", "评估结果输出目录")
	setFlag := flag.String("set", "understanding-basic", "评估集 ID：单个、逗号分隔多个、或 all（自动发现全部带 metrics 的评估集）")
	runs := flag.Int("runs", 3, "每个用例的重复运行次数")
	parallel := flag.Int("parallel", 1, "用例级并发数（>1 开启并发推理与评分，加速 agy/远程评测）")
	dbOverride := flag.String("db", "", "直接使用指定会话库（跳过临时库）：文档场景评测用，库需已含 documents/document_contents/索引；注意评估会写该库")

	subjectFlag := flag.String("subject", "auto", "被测模型来源：auto（优先 config/env，缺省回退 agy）| config | agy")
	subjectModelFlag := flag.String("subject-model", "", "被测模型名（-subject=agy 默认 "+defaultAGYSubject+"；也可覆盖 ABSORB_EVAL_MODEL_NAME）")
	subjectEffortFlag := flag.String("subject-effort", "", "可选 agy 被测模型 reasoning effort（默认空，使用 model ID 自带档位）")

	judgeFlag := flag.String("judge", "auto", "LLM Judge 后端：auto（优先 ABSORB_EVAL_JUDGE_API_KEY，缺省回退 agy）| agy | openai")
	judgeModelFlag := flag.String("judge-model", "", "LLM Judge 模型名（-judge=agy 默认 "+defaultAGYJudge+"）")
	judgeEffortFlag := flag.String("judge-effort", "", "可选 agy Judge reasoning effort（默认空，使用 model ID 自带档位）")

	profileFile := flag.String("profile-file", "", "可选默认用户画像文件路径（仅作用于未自带 profile_md 的用例）")
	baselinePath := flag.String("baseline", "", "基线 JSON 路径：对比回归，发现退化时退出码 3")
	saveBaselinePath := flag.String("save-baseline", "", "将本次评估汇总写入基线 JSON（局部运行自动合并同模型旧基线）")
	maxDrop := flag.Float64("max-drop", 0.05, "与基线相比允许的最大单项指标均值跌幅（超出判定回归）")
	flag.Parse()

	evalSets, skippedDBSets, isAllSets, err := resolveEvalSets(*dataDir, chat.AppName, *setFlag, strings.TrimSpace(*dbOverride) != "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析评估集失败: %v\n", err)
		os.Exit(1)
	}
	if len(skippedDBSets) > 0 {
		fmt.Fprintf(os.Stderr, "提示：未传 -db，自动跳过依赖预建文档库的评估集: %s\n", strings.Join(skippedDBSets, ", "))
	}
	subjectMode, err := resolveSubjectMode(*subjectFlag, *cfgPath, *dbOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	judgeCfg, err := resolveJudgeConfig(*judgeFlag, *judgeModelFlag, *judgeEffortFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	tmpDir, err := os.MkdirTemp("", "absorb-eval-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建临时目录失败: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmpDir)

	var cfg conf.Config
	if _, err := os.Stat(*cfgPath); err == nil {
		cfg = conf.LoadConfig(*cfgPath)
	} else {
		cfg = defaultEvalConfig(tmpDir)
	}

	// 环境变量模型兜底（仅当 config.yaml 未配置时或显式提供环境变量时覆盖）
	if envName := strings.TrimSpace(os.Getenv("ABSORB_EVAL_MODEL_NAME")); envName != "" {
		cfg.Model.Name = envName
	}
	if envURL := strings.TrimSpace(os.Getenv("ABSORB_EVAL_MODEL_BASE_URL")); envURL != "" {
		cfg.Model.BaseURL = envURL
	}
	if envKey := strings.TrimSpace(os.Getenv("ABSORB_EVAL_MODEL_API_KEY")); envKey != "" {
		cfg.Model.APIKey = envKey
	}
	if subjectMode == "config" && strings.TrimSpace(*subjectModelFlag) != "" {
		cfg.Model.Name = strings.TrimSpace(*subjectModelFlag)
	}

	// 评测期关闭后台会话摘要，避免在短评估轮次外产生额外 LLM 调用。
	disableSummary := true
	cfg.Summary.Disabled = &disableSummary

	if err := log.InitLogging(cfg.Log); err != nil {
		fmt.Fprintf(os.Stderr, "init logging failed: %v\n", err)
		os.Exit(1)
	}

	// 配置了 embedding.api_key 时启用语义检索与精排，否则退回纯词法检索。
	if emb := cfg.Embedding; strings.TrimSpace(emb.APIKey) != "" {
		retrieval.SetSharedEmbedder(retrieval.NewOpenAICompatEmbedder(
			emb.BaseURL, emb.APIKey, emb.Model, emb.BatchSize, func() string { return cfg.Proxy.URL }))
		rrDesc := "off"
		if rrModel := strings.TrimSpace(emb.RerankModel); rrModel != "" {
			rrBase := emb.BaseURL
			if rrBase == "" {
				rrBase = "https://api.siliconflow.cn/v1"
			}
			retrieval.SetSharedReranker(retrieval.NewLlamaRerankClient(rrBase, rrModel, emb.APIKey,
				func() string { return cfg.Proxy.URL }), emb.RerankTopN)
			retrieval.SetSharedRerankLexSeed(emb.RerankLexSeed)
			rrDesc = rrModel
		}
		log.Infof("[Absorb] eval semantic retrieval | embedding=%s rerank=%s topN=%d lex_seed=%d",
			emb.Model, rrDesc, retrieval.SharedRerankTopN(), retrieval.SharedRerankLexSeed())
	} else {
		log.Infof("[Absorb] eval semantic retrieval disabled (embedding.api_key empty) — lexical only")
	}

	// 会话库：默认临时隔离（评估不读写生产 data/sessions.db，跑完即删）；
	// -db 直连模式用于文档场景评测（复用验收副本中已建索引的真实文档）。
	dbPath := filepath.Join(tmpDir, "sessions.db")
	if *dbOverride != "" {
		abs, err := filepath.Abs(*dbOverride)
		if err != nil {
			fmt.Fprintf(os.Stderr, "解析 -db 路径失败: %v\n", err)
			os.Exit(1)
		}
		if _, err := os.Stat(abs); err != nil {
			fmt.Fprintf(os.Stderr, "-db 库不存在: %s\n", abs)
			os.Exit(1)
		}
		dbPath = abs
	}
	cfg.Store.Backend = "sqlite"
	cfg.Store.SQLite.Path = dbPath

	ctx := context.Background()
	sessSvc, err := store.New(cfg.Store.Backend, dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建会话库失败: %v\n", err)
		os.Exit(1)
	}
	defer sessSvc.Close()

	proxyFn := func() string { return cfg.Proxy.URL }
	var subjectModel model.Model
	var subjectProviderName, subjectModelName string

	if subjectMode == agyProviderName {
		subjectProviderName = agyProviderName
		subjectModelName = strings.TrimSpace(*subjectModelFlag)
		if subjectModelName == "" {
			subjectModelName = defaultAGYSubject
		}
		subjectModel = newAGYModel(subjectModelName, withAGYEffort(*subjectEffortFlag))
		log.Infof("[Absorb] eval subject model: agy/%s (effort=%s)", subjectModelName, *subjectEffortFlag)
	} else {
		// -db 直连库已有默认模型时跳过配置迁移，避免 config.yaml 未配模型时误中止。
		if mc, _ := sessSvc.GetDefaultModelConfig(ctx, chat.AppName); mc == nil {
			migrated, err := sessSvc.MigrateLegacyModelConfig(ctx, chat.AppName,
				cfg.Model.Name, cfg.Model.APIKey, cfg.Model.BaseURL,
				cfg.Model.Temperature, cfg.Model.MaxTokens, cfg.Model.Thinking.Enabled)
			if err != nil {
				log.Warnf("[Absorb] migrate model config failed: %v", err)
			}
			if !migrated {
				fmt.Fprintln(os.Stderr, "评估中止：没有可用默认模型（请提供 config.yaml、ABSORB_EVAL_MODEL_* 环境变量，或使用 -subject agy）")
				os.Exit(1)
			}
		}
		mc, _ := sessSvc.GetDefaultModelConfig(ctx, chat.AppName)
		subjectProviderName = "openai"
		if mc != nil {
			subjectModelName = mc.ModelID
			log.Infof("[Absorb] eval subject model: openai/%s (%s)", mc.ModelID, mc.BaseURL)
		}
		subjectModel = chat.NewDynamicModel(sessSvc, proxyFn)
	}

	if subjectProviderName == agyProviderName && judgeCfg.Provider == agyProviderName && subjectModelName == judgeCfg.ModelName {
		fmt.Fprintf(os.Stderr, "警告：Subject 与 Judge 使用了相同的 agy 模型 (%s)，建议用 -subject-model 与 -judge-model 区分不同模型以避免自评偏差\n", subjectModelName)
	}

	// 静态关闭画像注入与长期记忆，保证评测确定性（用例自带 profile_md 时在 evalRunner 内按需开启）。
	gate := chat.NewMemoryGate(false)
	prompt := chat.NewPromptBuilder(cfg.Model.Variant)

	mockHTTP := newEvalMockHTTPServer()
	defer mockHTTP.Close()

	r, err := chat.NewRunner(cfg, proxyFn, subjectModel, prompt, sessSvc, gate, fetch.WithURLValidator(mockHTTP.URLValidator()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建 runner 失败: %v\n", err)
		os.Exit(1)
	}
	defer r.Close()

	// 注册中文兼容分词器，供 metrics.json 的 finalResponse.rouge.tokenizerName 引用。
	metricReg := metricregistry.New()
	if err := metricReg.RegisterRougeTokenizer("cjk-char", cjkCharTokenizer{}); err != nil {
		fmt.Fprintf(os.Stderr, "注册中文分词器失败: %v\n", err)
		os.Exit(1)
	}
	evalReg := registry.New()
	if err := evalReg.Register(forbiddenToolsEvaluatorName, forbiddenToolsEvaluator{}); err != nil {
		fmt.Fprintf(os.Stderr, "注册 forbidden_tools 评分器失败: %v\n", err)
		os.Exit(1)
	}
	evalSetManager := evalsetlocal.New(evalset.WithBaseDir(*dataDir))
	baseMetricManager := metriclocal.New(metric.WithBaseDir(*dataDir))
	metricManager := newJudgeOverrideMetricManager(baseMetricManager, judgeCfg)
	evalResultManager := evalresultlocal.New(evalresult.WithBaseDir(*outDir))

	evalOpts := []evaluation.Option{
		evaluation.WithEvalSetManager(evalSetManager),
		evaluation.WithMetricManager(metricManager),
		evaluation.WithEvalResultManager(evalResultManager),
		evaluation.WithRegistry(evalReg),
		evaluation.WithMetricRegistry(metricReg),
		evaluation.WithNumRuns(*runs),
	}
	if *parallel > 1 {
		evalOpts = append(evalOpts,
			evaluation.WithEvalCaseParallelInferenceEnabled(true),
			evaluation.WithEvalCaseParallelEvaluationEnabled(true),
			evaluation.WithEvalCaseParallelism(*parallel),
		)
	}
	agentEvaluator, err := evaluation.New(chat.AppName, &evalRunner{
		inner:              r,
		sess:               sessSvc,
		prompt:             prompt,
		wsFn:               func() conf.WorkingSetConfig { return cfg.WorkingSet },
		defaultProfilePath: strings.TrimSpace(*profileFile),
		profileTmpDir:      tmpDir,
		mockHTTP:           mockHTTP,
	}, evalOpts...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建评估器失败: %v\n", err)
		os.Exit(1)
	}
	defer agentEvaluator.Close()

	repoRoot, _ := os.Getwd()
	judgeProviderOut := judgeCfg.Provider
	judgeModelOut := judgeCfg.ModelName
	if judgeProviderOut == "" {
		judgeProviderOut = "metrics-default"
	}
	report := newBaselineReport(repoRoot, subjectProviderName, subjectModelName, judgeProviderOut, judgeModelOut, *runs)

	fmt.Printf("== Absorb Prompt/Skill 评估启动 ==\n")
	fmt.Printf("Subject: %s/%s | Judge: %s/%s | Runs: %d | Sets(%d): %s\n",
		subjectProviderName, subjectModelName, judgeProviderOut, emptyDash(judgeModelOut), *runs, len(evalSets), strings.Join(evalSets, ", "))

	totalFailed := 0
	totalCases := 0
	for _, setID := range evalSets {
		result, err := agentEvaluator.Evaluate(ctx, setID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "评估集 %s 执行失败: %v\n", setID, err)
			os.Exit(1)
		}
		report.Sets[setID] = BuildSetBaseline(result)

		fmt.Printf("\n== 评估集: %s | 运行次数: %d | 总体: %s ==\n", result.EvalSetID, *runs, result.OverallStatus)
		failed := 0
		for _, caseResult := range result.EvalCases {
			fmt.Printf("用例 %-32s -> %s\n", caseResult.EvalCaseID, caseResult.OverallStatus)
			for _, mr := range caseResult.MetricResults {
				fmt.Printf("    %-28s score=%.2f threshold=%.2f -> %s\n",
					mr.MetricName, mr.Score, mr.Threshold, mr.EvalStatus)
			}
			for _, runRes := range caseResult.EvalCaseResults {
				if runRes != nil && strings.TrimSpace(runRes.ErrorMessage) != "" {
					fmt.Printf("    [run %d error] %s\n", runRes.RunID, runRes.ErrorMessage)
				}
			}
			if !strings.EqualFold(string(caseResult.OverallStatus), "passed") {
				failed++
			}
		}
		totalFailed += failed
		totalCases += len(result.EvalCases)
	}
	fmt.Printf("\n结果目录: %s\n", filepath.Join(*outDir, chat.AppName))
	if totalFailed > 0 {
		fmt.Printf("未通过用例: %d/%d\n", totalFailed, totalCases)
	}

	if *saveBaselinePath != "" {
		if err := SaveBaseline(*saveBaselinePath, report, !isAllSets); err != nil {
			fmt.Fprintf(os.Stderr, "保存基线失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("基线已保存: %s\n", *saveBaselinePath)
	}

	regressed := false
	if *baselinePath != "" {
		base, err := LoadBaseline(*baselinePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取基线失败: %v\n", err)
			os.Exit(1)
		}
		diff := CompareBaseline(base, report, *maxDrop)
		fmt.Print(FormatDiffTable(diff))
		regressed = diff.HasRegression
	}

	if regressed {
		os.Exit(3)
	}
	if totalFailed > 0 {
		os.Exit(2)
	}
}
