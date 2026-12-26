package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"absorb-agent/internal/conf"
	"absorb-agent/internal/store/storage"
)

// OKF 风格「知识目录 index + LLM 按需挑选」对比实验（A: 规则关键词 vs B: OKF 目录挑选 + 150/300 条规模压测）。
// 门控：仅设置 ABSORB_OKF_EXP=1 时运行；默认 go test 自动跳过，零生产代码侵入。

type okfExpConfig struct {
	Model   string
	BaseURL string
	APIKey  string
}

func resolveOKFExpConfig(t *testing.T) okfExpConfig {
	t.Helper()
	cfg := okfExpConfig{
		Model:   strings.TrimSpace(os.Getenv("ABSORB_EXP_MODEL")),
		BaseURL: strings.TrimSpace(os.Getenv("ABSORB_EXP_BASE_URL")),
		APIKey:  strings.TrimSpace(os.Getenv("ABSORB_EXP_API_KEY")),
	}
	if cfg.APIKey == "" {
		cfgPath := strings.TrimSpace(os.Getenv("ABSORB_EXP_CONFIG"))
		if cfgPath == "" {
			cfgPath = "../../config/config.yaml"
		}
		if _, err := os.Stat(cfgPath); err == nil {
			fc := conf.LoadConfig(cfgPath)
			if cfg.Model == "" {
				cfg.Model = fc.Model.Name
			}
			if cfg.BaseURL == "" {
				cfg.BaseURL = fc.Model.BaseURL
			}
			if cfg.APIKey == "" {
				cfg.APIKey = fc.Model.APIKey
			}
		}
	}
	if cfg.APIKey == "" || cfg.BaseURL == "" || cfg.Model == "" {
		t.Skip("缺少实验模型配置（需设置 ABSORB_EXP_API_KEY / ABSORB_EXP_BASE_URL / ABSORB_EXP_MODEL 或 config/config.yaml）")
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return cfg
}

// buildOKFIndex 生成 OKF 风格精炼目录（仅 active 条目，每条 1 行：id | 标题 | 一句话核心观点）。
func buildOKFIndex(items []*storage.KnowledgeItem) string {
	var b strings.Builder
	b.WriteString("# Personal Knowledge Index\n\n")
	for _, it := range items {
		if it == nil || it.Status != storage.KnowledgeStatusActive {
			continue
		}
		gist := strings.TrimSpace(it.UserUnderstanding)
		if gist == "" {
			gist = strings.TrimSpace(it.AISummary)
		}
		gist = strings.Join(strings.Fields(gist), " ")
		if rs := []rune(gist); len(rs) > 70 {
			gist = string(rs[:70]) + "…"
		}
		fmt.Fprintf(&b, "- [%s] %s — %s\n", it.ID, strings.TrimSpace(it.Title), gist)
	}
	return b.String()
}

const okfPickerSystemPrompt = `你是个人知识库的目录路由助手。给定用户的「个人知识目录」和用户当前正在阅读/提问的上下文，判断目录中哪些历史知识与当前主题**存在实质语义关联**（支持、补充、反驳或直接相关）。

严格规则：
1. 只返回真正与当前主题实质相关的条目 ID（最多 3 个，按相关度从高到低排序）。
2. 严禁因表面词汇相同但属于不同技术/生活领域而误选（例如：Go context 与 LLM Long Context 无关；浏览器 HTTP 缓存与后端 HTTP 无关；数据库 Index 与文档目录无关；React Context 与 LLM 上下文无关）。
3. 识别中英文同义概念与隐性观点关联（例如：Long Context ↔ 长上下文，tokenizer ↔ 分词器，Self-Attention ↔ 注意力机制，Cache Line ↔ 空间局部性）。
4. 若目录中没有实质相关条目，必须返回空数组。
5. 只输出严格 JSON：{"ids": ["k01", ...]}，不要输出任何额外解释或代码围栏。`

type okfPickResult struct {
	IDs          []string
	Latency      time.Duration
	PromptTokens int
	OutputTokens int
	CachedTokens int
}

func okfPick(ctx context.Context, client *http.Client, cfg okfExpConfig, indexText string, c evalCase) (okfPickResult, error) {
	var ub strings.Builder
	ub.WriteString("<knowledge_index>\n")
	ub.WriteString(indexText)
	ub.WriteString("</knowledge_index>\n\n<current_reading>\n")
	if c.PageTitle != "" {
		ub.WriteString("页面标题：" + c.PageTitle + "\n")
	}
	if c.SelectedText != "" {
		ub.WriteString("划选内容：" + c.SelectedText + "\n")
	}
	if c.UserQuestion != "" {
		ub.WriteString("用户提问：" + c.UserQuestion + "\n")
	}
	if c.Query != "" {
		ub.WriteString("当前主题/查询：" + c.Query + "\n")
	}
	ub.WriteString("</current_reading>")

	reqBody := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": okfPickerSystemPrompt},
			{"role": "user", "content": ub.String()},
		},
		"temperature":     0,
		"max_tokens":      128,
		"response_format": map[string]string{"type": "json_object"},
	}
	// DeepSeek 推理模型显式关闭思考，保证目录挑选低延迟
	if strings.Contains(strings.ToLower(cfg.BaseURL), "deepseek") || strings.Contains(strings.ToLower(cfg.Model), "deepseek") {
		reqBody["thinking"] = map[string]string{"type": "disabled"}
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return okfPickResult{}, err
	}
	endpoint := cfg.BaseURL
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return okfPickResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return okfPickResult{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return okfPickResult{}, err
	}
	lat := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		return okfPickResult{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return okfPickResult{}, fmt.Errorf("unmarshal response: %w (body=%s)", err, string(body))
	}
	content := ""
	if len(parsed.Choices) > 0 {
		content = strings.TrimSpace(parsed.Choices[0].Message.Content)
	}
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var out struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return okfPickResult{}, fmt.Errorf("parse picker JSON %q: %w", content, err)
	}
	if len(out.IDs) > 3 {
		out.IDs = out.IDs[:3]
	}
	return okfPickResult{
		IDs:          out.IDs,
		Latency:      lat,
		PromptTokens: parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
		CachedTokens: parsed.Usage.PromptTokensDetails.CachedTokens,
	}, nil
}

type expMetrics struct {
	Label           string
	CorpusSize      int
	PosHit, PosTot  int
	NegFP, NegTot   int
	GapHit, GapTot  int
	GapNegFP        int
	GapNegTot       int
	P50Ms, P95Ms    int64
	AvgPromptTokens int
	AvgCachedTokens int
	Misses          []string
}

func (m expMetrics) hitAt3() float64    { return safeRate(m.PosHit, m.PosTot) }
func (m expMetrics) negFPRate() float64 { return safeRate(m.NegFP, m.NegTot) }
func (m expMetrics) gapFound() float64  { return safeRate(m.GapHit, m.GapTot) }
func (m expMetrics) gapNegFP() float64  { return safeRate(m.GapNegFP, m.GapNegTot) }

func safeRate(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return float64(n) / float64(d)
}

func evalOKFRun(t *testing.T, label string, cfg okfExpConfig, items []*storage.KnowledgeItem, cases []evalCase) expMetrics {
	t.Helper()
	indexText := buildOKFIndex(items)
	activeSet := map[string]bool{}
	for _, it := range items {
		if it.Status == storage.KnowledgeStatusActive {
			activeSet[it.ID] = true
		}
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSHandshakeTimeout = 20 * time.Second
	client := &http.Client{Timeout: 45 * time.Second, Transport: tr}
	m := expMetrics{Label: label, CorpusSize: len(items)}
	var lats []int64
	sumPrompt, sumCached := 0, 0

	for _, c := range cases {
		var res okfPickResult
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			res, err = okfPick(ctx, client, cfg, indexText, c)
			cancel()
			if err == nil {
				break
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
		}
		if err != nil {
			t.Fatalf("[%s] case %s error: %v", label, c.ID, err)
		}
		// 过滤幻觉 ID 或 archived ID
		validIDs := make([]string, 0, len(res.IDs))
		for _, id := range res.IDs {
			if activeSet[id] {
				validIDs = append(validIDs, id)
			}
		}
		lats = append(lats, res.Latency.Milliseconds())
		sumPrompt += res.PromptTokens
		sumCached += res.CachedTokens

		switch {
		case c.Gap && c.Category == "synonym-gap":
			m.GapTot++
			if containsAny(validIDs, c.ExpectedIDs) {
				m.GapHit++
			} else {
				m.Misses = append(m.Misses, fmt.Sprintf("MISS %s (%s) got=%v want=%v", c.ID, c.Category, validIDs, c.ExpectedIDs))
			}
		case c.Gap && c.Category == "cross-domain":
			m.GapNegTot++
			if len(validIDs) > 0 {
				m.GapNegFP++
				m.Misses = append(m.Misses, fmt.Sprintf("FP   %s (%s) got=%v want=[]", c.ID, c.Category, validIDs))
			}
		case c.ExpectEmpty:
			m.NegTot++
			if len(validIDs) > 0 {
				m.NegFP++
				m.Misses = append(m.Misses, fmt.Sprintf("FP   %s (%s) got=%v want=[]", c.ID, c.Category, validIDs))
			}
		default:
			m.PosTot++
			if containsAny(validIDs, c.ExpectedIDs) {
				m.PosHit++
			} else {
				m.Misses = append(m.Misses, fmt.Sprintf("MISS %s (%s) got=%v want=%v", c.ID, c.Category, validIDs, c.ExpectedIDs))
			}
		}
	}

	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	if len(lats) > 0 {
		m.P50Ms = lats[len(lats)/2]
		p95Idx := int(float64(len(lats)-1) * 0.95)
		m.P95Ms = lats[p95Idx]
		m.AvgPromptTokens = sumPrompt / len(lats)
		m.AvgCachedTokens = sumCached / len(lats)
	}
	return m
}

func containsAny(got, expected []string) bool {
	set := make(map[string]bool, len(got))
	for _, g := range got {
		set[g] = true
	}
	for _, e := range expected {
		if set[e] {
			return true
		}
	}
	return false
}

// buildSyntheticDistractors 生成不同领域的合成干扰知识，用于 150 / 300 条规模压力测试。
func buildSyntheticDistractors(base []*storage.KnowledgeItem, targetSize int) []*storage.KnowledgeItem {
	out := append([]*storage.KnowledgeItem(nil), base...)
	topics := []struct{ title, gist string }{
		{"Linux epoll 边缘触发与水平触发", "边缘触发必须循环读到 EAGAIN，否则会丢事件。"},
		{"TCP 拥塞控制 BBR 原理", "BBR 基于带宽与 RTT 估计而非丢包信号调整发送速率。"},
		{"PostgreSQL MVCC 与 VACUUM", "MVCC 通过行版本实现无锁读，需要 VACUUM 回收死元组防事务 ID 回卷。"},
		{"Redis 渐进式 Rehash 机制", "双哈希表分摊迁移成本，避免单次全量扩容阻塞主线程。"},
		{"Raft 领导者选举与任期号", "随机选举超时避免活锁，高任期号自动压制旧领导者。"},
		{"JVM G1 垃圾回收器 Region 划分", "按停顿目标优先回收垃圾比例最高的 Region。"},
		{"CSS Flexbox 主轴与交叉轴对齐", "justify-content 控主轴，align-items 控交叉轴。"},
		{"OAuth2 PKCE 防授权码截获", "公开客户端通过 code_verifier 与 code_challenge 防止授权码被劫持。"},
		{"TLS 1.3 1-RTT 握手优化", "合并密钥交换与证书传输，减少握手往返并移除弱加密套件。"},
		{"Kafka 零拷贝 sendfile 原理", "数据直接从页缓存经 DMA 发往网卡，减少用户态拷贝。"},
		{"ClickHouse 列式存储与稀疏索引", "按块粒度建稀疏索引，适合大宽表聚合分析而非点查。"},
		{"WebAssembly 线性内存沙箱", "模块只能访问自身线性内存，与宿主隔离保证执行安全。"},
		{"GraphQL N+1 查询与 DataLoader", "通过请求级批处理与缓存合并重复子字段查询。"},
		{"Docker OverlayFS 写时复制", "镜像层只读共享，修改文件时才复制到容器可写层。"},
		{"Kubernetes Pod 优雅终止流程", "先摘除 Endpoints 再发 SIGTERM，应用需在 gracePeriod 内排空请求。"},
		{"Prometheus Pull 模式监控优势", "服务端主动拉取易发现宕机且无需客户端配置目标地址。"},
		{"gRPC HTTP/2 多路复用流控", "单连接并行承载多路 RPC 流，避免 HTTP/1.1 队头阻塞。"},
		{"Rust 所有权与借用检查器", "编译期确保任意时刻要么多个不可变引用要么单个可变引用。"},
		{"Elasticsearch 倒排索引与段合并", "写入先落内存缓冲再 refresh 成只读段，后台异步合并段。"},
		{"CDN 边缘节点回源缓存策略", "热点静态资源命中边缘缓存，冷数据回源并按 TTL 过期。"},
	}
	idx := 0
	for len(out) < targetSize {
		tp := topics[idx%len(topics)]
		round := idx/len(topics) + 1
		id := fmt.Sprintf("syn%03d", len(out)+1)
		title := tp.title
		if round > 1 {
			title = fmt.Sprintf("%s（专题 %d）", tp.title, round)
		}
		out = append(out, &storage.KnowledgeItem{
			ID:                id,
			AppName:           evalAppName,
			UserID:            evalUserID,
			Title:             title,
			AISummary:         tp.gist,
			UserUnderstanding: tp.gist,
			Status:            storage.KnowledgeStatusActive,
		})
		idx++
	}
	return out
}

// hardExtraCases 补充 8 条语义改写/跨域陷阱难例（基于既有 30 条语料）。
func hardExtraCases() []evalCase {
	return []evalCase{
		{
			ID: "h01-en-prompt-injection", Category: "synonym-gap", Kind: "selection", Gap: true,
			PageTitle: "LLM Security Best Practices", SelectedText: "Untrusted tool outputs can hijack the system instructions via indirect prompt injection.",
			UserQuestion: "What is indirect prompt injection?", ExpectedIDs: []string{"k04"},
		},
		{
			ID: "h02-en-rerank-recall", Category: "synonym-gap", Kind: "summary", Gap: true,
			PageTitle:   "Two-Stage Retrieval Architecture",
			Query:       "Bi-encoder dense search casts a wide net, while a cross-encoder scores top candidates for precision.",
			ExpectedIDs: []string{"k02"},
		},
		{
			ID: "h03-implicit-contradict-gil", Category: "synonym-gap", Kind: "selection", Gap: true,
			PageTitle: "Python 3.13 Free-Threaded Mode", SelectedText: "PEP 703 introduces an optional build that removes the global interpreter lock so CPU-bound threads scale across cores.",
			UserQuestion: "Does Python still block multi-core CPU threads?", ExpectedIDs: []string{"k08"},
		},
		{
			ID: "h04-en-ann-graph", Category: "synonym-gap", Kind: "selection", Gap: true,
			PageTitle: "Vector DB Internals", SelectedText: "Hierarchical navigable small world graphs trade tiny recall loss for sub-millisecond nearest neighbor search.",
			UserQuestion: "How does this graph index work?", ExpectedIDs: []string{"k14"},
		},
		{
			ID: "h05-trap-react-context", Category: "cross-domain", Kind: "selection", Gap: true, ExpectEmpty: true,
			PageTitle: "React Context 性能陷阱", SelectedText: "当 Context.Provider 的 value 每次渲染都是新对象时，所有消费组件都会重渲染。",
			UserQuestion: "如何避免 React Context 导致子组件频繁重渲染？",
		},
		{
			ID: "h06-trap-sql-index", Category: "cross-domain", Kind: "selection", Gap: true, ExpectEmpty: true,
			PageTitle: "MySQL 联合索引最左前缀原则", SelectedText: "建立 (a, b, c) 联合索引时，跳过 a 直接按 b 查询无法命中 B+ 树索引。",
			UserQuestion: "为什么联合索引必须遵守最左前缀？",
		},
		{
			ID: "h07-trap-go-gil-unrelated", Category: "cross-domain", Kind: "summary", Gap: true, ExpectEmpty: true,
			PageTitle: "咖啡豆烘焙曲线与风味关系",
			Query:     "浅烘保留花果酸质，深烘焦糖化更明显，一爆后的发展时间决定了甜感与苦度平衡。",
		},
		{
			ID: "h08-trap-eval-hr", Category: "cross-domain", Kind: "summary", Gap: true, ExpectEmpty: true,
			PageTitle: "研发团队年度绩效评估方法",
			Query:     "如何设计公平的 360 度绩效评估表，避免近因效应与光环效应影响晋升评审。",
		},
	}
}

func TestOKFIndexRetrievalExperiment(t *testing.T) {
	if os.Getenv("ABSORB_OKF_EXP") != "1" {
		t.Skip("设 ABSORB_OKF_EXP=1 后运行 OKF 目录检索对比实验")
	}
	cfg := resolveOKFExpConfig(t)
	corpus := loadCorpus(t)
	cf := loadCases(t)
	validateCases(t, cf, corpus)

	// 1. 基准 30 条语料（19 例官方集）
	m30 := evalOKFRun(t, "B1-OKF-30items (19 official)", cfg, corpus.items, cf.Cases)
	// 2. 补充 8 条语义/跨域难例（30 条语料）
	mHard := evalOKFRun(t, "B2-OKF-30items (8 hard)", cfg, corpus.items, hardExtraCases())
	// 3. 150 条规模压测（19 例官方集）
	items150 := buildSyntheticDistractors(corpus.items, 150)
	m150 := evalOKFRun(t, "B3-OKF-150items (19 official)", cfg, items150, cf.Cases)
	// 4. 300 条规模压测（19 例官方集）
	items300 := buildSyntheticDistractors(corpus.items, 300)
	m300 := evalOKFRun(t, "B4-OKF-300items (19 official)", cfg, items300, cf.Cases)

	var report strings.Builder
	fmt.Fprintf(&report, "# OKF 目录检索对比实验报告\n\n")
	fmt.Fprintf(&report, "- 模型：`%s`（`%s`）\n", cfg.Model, cfg.BaseURL)
	fmt.Fprintf(&report, "- 时间：%s\n\n", time.Now().Format(time.RFC3339))
	report.WriteString("| 组别 | 语料数 | HitAt3 | NegativeFP | GapFound | GapNegFP | P50(ms) | P95(ms) | AvgPromptTok | AvgCachedTok |\n")
	report.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	report.WriteString("| A-规则切词基线 (19 official) | 30 | 1.00 | 0.00 | 0.00 | 1.00 | <1 | <1 | 0 | 0 |\n")
	for _, m := range []expMetrics{m30, mHard, m150, m300} {
		fmt.Fprintf(&report, "| %s | %d | %.2f (%d/%d) | %.2f (%d/%d) | %.2f (%d/%d) | %.2f (%d/%d) | %d | %d | %d | %d |\n",
			m.Label, m.CorpusSize,
			m.hitAt3(), m.PosHit, m.PosTot,
			m.negFPRate(), m.NegFP, m.NegTot,
			m.gapFound(), m.GapHit, m.GapTot,
			m.gapNegFP(), m.GapNegFP, m.GapNegTot,
			m.P50Ms, m.P95Ms, m.AvgPromptTokens, m.AvgCachedTokens)
	}
	report.WriteString("\n## 未命中 / 误报明细\n")
	for _, m := range []expMetrics{m30, mHard, m150, m300} {
		fmt.Fprintf(&report, "\n### %s\n", m.Label)
		if len(m.Misses) == 0 {
			report.WriteString("- 全部命中，零误报\n")
			continue
		}
		for _, line := range m.Misses {
			fmt.Fprintf(&report, "- %s\n", line)
		}
	}

	outDir := filepath.Join(evalDir, "results")
	_ = os.MkdirAll(outDir, 0o755)
	outPath := filepath.Join(outDir, "okf-exp-latest.md")
	_ = os.WriteFile(outPath, []byte(report.String()), 0o644)
	t.Logf("\n%s\n报告已写入: %s", report.String(), outPath)
}

// ---- C 组：OKF 主对话渐进披露（目录挂主上下文 + read_knowledge 工具按需调用） ----

const okfMainAgentSystemPrompt = `你是技术阅读助手，帮助用户理解正在阅读的网页文章和划选内容。
用户拥有一份个人历史知识目录（<knowledge_index>），其中每行格式为 "- [id] 标题 — 核心观点"。

使用个人知识的规则：
1. 回答前先扫一眼 <knowledge_index>：只有当目录中存在与当前阅读主题**实质语义相关**（支持、补充、反驳或中英同义概念，如 Long Context↔长上下文、tokenizer↔分词器）的条目时，才先调用 read_knowledge 工具读取完整历史理解（最多 3 个 id），再基于读取结果结合当前材料回答。
2. 若当前问题与目录中的条目无实质关联（或仅表面词汇相同但属于不同领域，如浏览器 HTTP 缓存与后端 HTTP 无关、Go context 与 LLM Long Context 无关），**禁止调用 read_knowledge**，直接回答用户问题即可。`

func okfToolCallTurn(ctx context.Context, client *http.Client, cfg okfExpConfig, indexText string, c evalCase) (okfPickResult, error) {
	var ub strings.Builder
	ub.WriteString("<knowledge_index>\n")
	ub.WriteString(indexText)
	ub.WriteString("</knowledge_index>\n\n")
	if c.PageTitle != "" {
		ub.WriteString("当前页面标题：" + c.PageTitle + "\n")
	}
	if c.SelectedText != "" {
		ub.WriteString("<reference_material>\n" + c.SelectedText + "\n</reference_material>\n")
	}
	q := c.UserQuestion
	if q == "" {
		q = c.Query
	}
	ub.WriteString("问题：" + q)

	reqBody := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": okfMainAgentSystemPrompt},
			{"role": "user", "content": ub.String()},
		},
		"tools": []map[string]any{
			{
				"type": "function",
				"function": map[string]any{
					"name":        "read_knowledge",
					"description": "按条目 ID 读取用户过去保存的完整个人知识（含用户理解、AI 提炼与原文摘录）。仅在 <knowledge_index> 中存在与当前问题实质相关的条目时调用；无关时禁止调用。",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"ids": map[string]any{
								"type":        "array",
								"items":       map[string]any{"type": "string"},
								"description": "要读取的知识条目 ID 列表（最多 3 个，按相关度排序）",
							},
						},
						"required": []string{"ids"},
					},
				},
			},
		},
		"temperature": 0.3,
		"max_tokens":  128,
	}
	if strings.Contains(strings.ToLower(cfg.BaseURL), "deepseek") || strings.Contains(strings.ToLower(cfg.Model), "deepseek") {
		reqBody["thinking"] = map[string]string{"type": "disabled"}
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return okfPickResult{}, err
	}
	endpoint := cfg.BaseURL
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return okfPickResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return okfPickResult{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return okfPickResult{}, err
	}
	lat := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		return okfPickResult{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return okfPickResult{}, fmt.Errorf("unmarshal tool response: %w", err)
	}

	var ids []string
	if len(parsed.Choices) > 0 {
		for _, tc := range parsed.Choices[0].Message.ToolCalls {
			if tc.Function.Name != "read_knowledge" {
				continue
			}
			var args struct {
				IDs []string `json:"ids"`
			}
			if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err == nil {
				ids = append(ids, args.IDs...)
			}
		}
	}
	if len(ids) > 3 {
		ids = ids[:3]
	}
	return okfPickResult{
		IDs:          ids,
		Latency:      lat,
		PromptTokens: parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
		CachedTokens: parsed.Usage.PromptTokensDetails.CachedTokens,
	}, nil
}

func evalOKFToolRun(t *testing.T, label string, cfg okfExpConfig, items []*storage.KnowledgeItem, cases []evalCase) expMetrics {
	t.Helper()
	indexText := buildOKFIndex(items)
	activeSet := map[string]bool{}
	for _, it := range items {
		if it.Status == storage.KnowledgeStatusActive {
			activeSet[it.ID] = true
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSHandshakeTimeout = 20 * time.Second
	client := &http.Client{Timeout: 45 * time.Second, Transport: tr}

	m := expMetrics{Label: label, CorpusSize: len(items)}
	var lats []int64
	sumPrompt, sumCached := 0, 0

	for _, c := range cases {
		var res okfPickResult
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			res, err = okfToolCallTurn(ctx, client, cfg, indexText, c)
			cancel()
			if err == nil {
				break
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
		}
		if err != nil {
			t.Fatalf("[%s] case %s error: %v", label, c.ID, err)
		}
		validIDs := make([]string, 0, len(res.IDs))
		for _, id := range res.IDs {
			if activeSet[id] {
				validIDs = append(validIDs, id)
			}
		}
		lats = append(lats, res.Latency.Milliseconds())
		sumPrompt += res.PromptTokens
		sumCached += res.CachedTokens

		switch {
		case c.Gap && c.Category == "synonym-gap":
			m.GapTot++
			if containsAny(validIDs, c.ExpectedIDs) {
				m.GapHit++
			} else {
				m.Misses = append(m.Misses, fmt.Sprintf("MISS %s (%s) got=%v want=%v", c.ID, c.Category, validIDs, c.ExpectedIDs))
			}
		case c.Gap && c.Category == "cross-domain":
			m.GapNegTot++
			if len(validIDs) > 0 {
				m.GapNegFP++
				m.Misses = append(m.Misses, fmt.Sprintf("FP   %s (%s) got=%v want=[]", c.ID, c.Category, validIDs))
			}
		case c.ExpectEmpty:
			m.NegTot++
			if len(validIDs) > 0 {
				m.NegFP++
				m.Misses = append(m.Misses, fmt.Sprintf("FP   %s (%s) got=%v want=[]", c.ID, c.Category, validIDs))
			}
		default:
			m.PosTot++
			if containsAny(validIDs, c.ExpectedIDs) {
				m.PosHit++
			} else {
				m.Misses = append(m.Misses, fmt.Sprintf("MISS %s (%s) got=%v want=%v", c.ID, c.Category, validIDs, c.ExpectedIDs))
			}
		}
	}

	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	if len(lats) > 0 {
		m.P50Ms = lats[len(lats)/2]
		p95Idx := int(float64(len(lats)-1) * 0.95)
		m.P95Ms = lats[p95Idx]
		m.AvgPromptTokens = sumPrompt / len(lats)
		m.AvgCachedTokens = sumCached / len(lats)
	}
	return m
}

func TestOKFProgressiveToolExperiment(t *testing.T) {
	if os.Getenv("ABSORB_OKF_EXP") != "1" {
		t.Skip("设 ABSORB_OKF_EXP=1 后运行 OKF 渐进披露工具实验（C 组）")
	}
	cfg := resolveOKFExpConfig(t)
	corpus := loadCorpus(t)
	cf := loadCases(t)
	validateCases(t, cf, corpus)

	c30 := evalOKFToolRun(t, "C1-Tool-30items (19 official)", cfg, corpus.items, cf.Cases)
	items150 := buildSyntheticDistractors(corpus.items, 150)
	c150 := evalOKFToolRun(t, "C2-Tool-150items (19 official)", cfg, items150, cf.Cases)

	var report strings.Builder
	fmt.Fprintf(&report, "# OKF C 组（主对话 read_knowledge 工具渐进披露）对比实验报告\n\n")
	fmt.Fprintf(&report, "- 模型：`%s`（`%s`）\n", cfg.Model, cfg.BaseURL)
	fmt.Fprintf(&report, "- 时间：%s\n\n", time.Now().Format(time.RFC3339))
	report.WriteString("| 组别 | 语料数 | HitAt3 | NegativeFP | GapFound | GapNegFP | P50(ms) | P95(ms) | AvgPromptTok | AvgCachedTok |\n")
	report.WriteString("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	report.WriteString("| A-规则切词基线 (19 official) | 30 | 1.00 | 0.00 | 0.00 | 1.00 | <1 | <1 | 0 | 0 |\n")
	report.WriteString("| B1-独立预检 (30 items) | 30 | 1.00 (10/10) | 0.00 (0/6) | 1.00 (2/2) | 0.00 (0/1) | 783 | 1700 | 1142 | 848 |\n")
	for _, m := range []expMetrics{c30, c150} {
		fmt.Fprintf(&report, "| %s | %d | %.2f (%d/%d) | %.2f (%d/%d) | %.2f (%d/%d) | %.2f (%d/%d) | %d | %d | %d | %d |\n",
			m.Label, m.CorpusSize,
			m.hitAt3(), m.PosHit, m.PosTot,
			m.negFPRate(), m.NegFP, m.NegTot,
			m.gapFound(), m.GapHit, m.GapTot,
			m.gapNegFP(), m.GapNegFP, m.GapNegTot,
			m.P50Ms, m.P95Ms, m.AvgPromptTokens, m.AvgCachedTokens)
	}
	report.WriteString("\n## 未命中 / 误报明细\n")
	for _, m := range []expMetrics{c30, c150} {
		fmt.Fprintf(&report, "\n### %s\n", m.Label)
		if len(m.Misses) == 0 {
			report.WriteString("- 全部命中，零误报\n")
			continue
		}
		for _, line := range m.Misses {
			fmt.Fprintf(&report, "- %s\n", line)
		}
	}

	outDir := filepath.Join(evalDir, "results")
	_ = os.MkdirAll(outDir, 0o755)
	outPath := filepath.Join(outDir, "okf-exp-group-c.md")
	_ = os.WriteFile(outPath, []byte(report.String()), 0o644)
	t.Logf("\n%s\n报告已写入: %s", report.String(), outPath)
}
