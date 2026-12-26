package chat

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"trpc.group/trpc-go/trpc-agent-go/agent"
	"trpc.group/trpc-go/trpc-agent-go/memory"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"
	"trpc.group/trpc-go/trpc-agent-go/skill"

	retriever "absorb-agent/tool/pageretriever"
	readpage "absorb-agent/tool/read_page"
	recall "absorb-agent/tool/recall_history"
	searchdoc "absorb-agent/tool/search_document"

	"absorb-agent/internal/conf"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/knowledge"
	"absorb-agent/internal/log"
	"absorb-agent/internal/retrieval"
	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
	"absorb-agent/pkg/document/extract"
)

// ImageInput 侧栏发来的单张图片。DataURL（base64）与 URL（公网链接）互斥，由 imageSource 解析。
// ID 供正文 marker [[absorb-image:id]] 关联内联位置（未引用时尾部追加），Source 标记来源，Alt 为替代文本。
type ImageInput struct {
	ID      string `json:"id"`
	DataURL string `json:"dataUrl"`
	URL     string `json:"url"`
	Mime    string `json:"mime"`
	Source  string `json:"source"`
	Alt     string `json:"alt"`
	W       int    `json:"w"`
	H       int    `json:"h"`
}

// PageImageInput 当前页自动预选图片的元数据，与 in.Images 中 source=page 的资源按 ID 对应，
// 供 prompt 侧 <page_images> 块声明在场视觉材料。仅当轮消费，不入 page_texts 缓存。
type PageImageInput struct {
	ID    string `json:"id"`
	Alt   string `json:"alt"`
	Order int    `json:"order"`
}

// numberPageImages 按附件数组实际顺序给 PageImages 排序编号，使编号与模型看到的图片次序一致；
// images 中不存在的 ID 直接剔除，防止声明未实际发送的图片。
func numberPageImages(metas []PageImageInput, images []ImageInput) []PageImageInput {
	if len(metas) == 0 {
		return nil
	}
	pos := make(map[string]int, len(images))
	for i, im := range images {
		if im.ID != "" {
			pos[im.ID] = i
		}
	}
	type ranked struct {
		meta PageImageInput
		idx  int
	}
	present := make([]ranked, 0, len(metas))
	for _, m := range metas {
		if idx, ok := pos[m.ID]; ok {
			present = append(present, ranked{meta: m, idx: idx})
		}
	}
	if len(present) == 0 {
		return nil
	}
	sort.Slice(present, func(i, j int) bool { return present[i].idx < present[j].idx })
	numbered := make([]PageImageInput, 0, len(present))
	for i, r := range present {
		numbered = append(numbered, PageImageInput{ID: r.meta.ID, Alt: r.meta.Alt, Order: i + 1})
	}
	return numbered
}

// ContextInput 划词上下文（扩展端采集）。
type ContextInput struct {
	Text          string           `json:"text"`
	QuoteTexts    []string         `json:"quoteTexts"` // 多引用全部文本（含第一条，序号=chip 顺序；空表示单引用）
	Paragraph     string           `json:"paragraph"`
	PageContext   string           `json:"pageContext"`
	URL           string           `json:"url"`
	PageMd        string           `json:"pageMd"`        // 整页结构化文本（扩展端已转换，直读入缓存，上限 100K 字符）
	ContentStatus string           `json:"contentStatus"` // 页面正文完整度：full/partial/selected_only/unavailable（空=不上报，提示词不渲染）
	PageImages    []PageImageInput `json:"pageImages"`    // 当前页预选图片元数据（仅当轮，不落缓存）
}

// PageInput 当前浏览页上下文；DocumentID 非空时优先注入已提取的文档正文。
type PageInput struct {
	URL        string `json:"url"`
	Title      string `json:"title"`
	DocumentID string `json:"documentId"`
}

// InvocationInput 一次问答的请求输入：/api/ask 请求体与评估用例共用同一形状，
// 保证评估路径与生产一致（评估侧由 SessionInput.State 映射而来）。
type InvocationInput struct {
	Question      string        `json:"question"`
	Images        []ImageInput  `json:"images"`
	Context       *ContextInput `json:"context"`
	Page          *PageInput    `json:"page"`
	SessionID     string        `json:"sessionId"`
	CompareItemID string        `json:"compareItemId"` // 点击「比较新旧理解」时显式指定的知识条目 ID
}

// InvocationDeps 组装所需的运行时依赖：生产 AskHandler 与评估入口注入同一套实例。
type InvocationDeps struct {
	SessionSvc   *store.SessionService
	Prompt       *PromptBuilder               // 公共提示词渲染器（nil 时退化 NewPromptBuilder("")）
	WSFn         func() conf.WorkingSetConfig // 工作集配置读取闭包（nil 视为默认启用）
	Knowledge    *knowledge.Service           // 个人知识服务（nil 时跳过生成前召回）
	MemoryReader memory.Reader                // L1 相关记忆检索（nil 时跳过注入）
	ProfilePath  string                       // L3 用户画像文件路径（空时跳过注入）
	MemoryGate   *MemoryGate                  // 记忆运行时开关（控制画像读取；nil 视为开启）
}

// KnowledgeRetrievalResult 单次生成前检索的完整结果，供 Prompt 注入与关联卡片复用。
type KnowledgeRetrievalResult struct {
	Kind       knowledge.RetrievalKind
	Keywords   []string
	Candidates []*knowledge.RetrievalCandidate
}

// stableSkillsOverview 技能概览的稳定渲染：仅技能名+描述清单（按名排序）。
// 不含默认渲染里的逐请求推荐行与路由提示，保证 system message 跨请求字节级一致。
func stableSkillsOverview(_ context.Context, req agent.AvailableSkillsRenderRequest) string {
	if len(req.Summaries) == 0 {
		return ""
	}
	sums := append([]skill.Summary(nil), req.Summaries...)
	sort.Slice(sums, func(i, j int) bool { return sums[i].Name < sums[j].Name })
	var b strings.Builder
	fmt.Fprintf(&b, "Available skills (%d):\n", len(sums))
	for _, s := range sums {
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
	}
	return b.String()
}

// PreparedInvocation 组装结果：调用 runner.Run 所需的全部入参。
// RequestID 由调用方登记到 RunRegistry（生产 /api/cancel 用；评估侧可忽略）。
type PreparedInvocation struct {
	SessionID string
	RequestID string
	FilterKey string // scope 身份（文章哈希或 kind.ScopeGeneral）
	ScopeURL  string // 可读网址（日志/调试；空串表示无页面上下文）
	Message   model.Message
	RunCtx    context.Context
	RunOpts   []agent.RunOption

	KnowledgeResult KnowledgeRetrievalResult // 生成前召回结果（未启用时零值，关联卡片与 Prompt 同源）
}

// newRunOpts 每轮 run 的公共选项：请求标识（/api/cancel 按其定位 run）、取消
// 信号与 SSE 连接解耦（断连不影响收尾落库）、run 最长存活时间。轮次专属选项
// （scope 打标 / 技能渲染 / 恢复标记）由调用方经 extra 按原顺序追加。
func newRunOpts(requestID string, extra ...agent.RunOption) []agent.RunOption {
	opts := []agent.RunOption{
		agent.WithRequestID(requestID),
		agent.WithDetachedCancel(true),
		agent.WithMaxRunDuration(maxRunDuration),
	}
	return append(opts, extra...)
}

// PrepareInvocation 将一次问答输入组装为 runner.Run 入参（生产 AskHandler 与评测链路共用）。
// 流水线顺序：入参归并 → scope 解析 → 追问重申 → 网页缓存/PDF 正文 → 画像/记忆/知识召回 →
// Prompt 与多模态构建 → 工具运行态注入 → 工作集 L1。
func PrepareInvocation(ctx context.Context, app, user string, in InvocationInput, deps InvocationDeps) (*PreparedInvocation, error) {
	sessionSvc := deps.SessionSvc
	pb := deps.Prompt
	if pb == nil {
		pb = NewPromptBuilder("")
	}
	sessionID := in.SessionID
	if sessionID == "" {
		sessionID = uuid.NewString()
	}

	askCtx := buildInitialAskContext(in)
	scopeURL, filterKey := resolveSessionScope(ctx, sessionSvc, app, user, sessionID, askCtx.URL)
	restateReferenceMaterial(ctx, sessionSvc, app, user, sessionID, filterKey, &askCtx)
	pageText, docScope := hydratePageOrDocument(ctx, sessionSvc, app, user, sessionID, filterKey, in, &askCtx)

	askCtx.UserProfile = loadUserProfile(deps.ProfilePath, deps.MemoryGate)
	askCtx.RelatedMemories = searchRelatedMemories(ctx, app, user, askCtx.Question, deps.MemoryReader)
	priorItems, knowledgeResult := resolvePriorKnowledge(ctx, app, user, askCtx, in.CompareItemID, deps.Knowledge)
	askCtx.PriorKnowledge = priorItems

	prompt := pb.BuildUserMessage(askCtx)
	log.Debugf("[Absorb] [%s] prompt:\n%s\n---", pb.ID(), prompt)
	msg := buildMultimodalMessage(prompt, in.Images)

	runCtx := injectToolState(ctx, sessionSvc, app, user, sessionID, filterKey, pageText, docScope)
	runCtx = storage.WithTurnMeta(runCtx, storage.TurnMeta{
		Question:  strings.TrimSpace(askCtx.Question),
		Quotes:    collectTurnQuotes(askCtx),
		PageTitle: strings.TrimSpace(askCtx.PageTitle),
		PageURL:   strings.TrimSpace(scopeURL),
	})

	requestID := uuid.NewString()
	runOpts := newRunOpts(requestID,
		agent.WithAvailableSkillsRenderer(stableSkillsOverview),
		agent.WithEventFilterKey(filterKey),
	)
	log.Infof("[Absorb] summary scope filterKey=%q url=%q (session=%s)",
		filterKey, scopeReadable(scopeURL), sessionID)

	if l1Msgs := loadWorkingSetMessages(ctx, sessionSvc, app, user, sessionID, filterKey, deps.WSFn); len(l1Msgs) > 0 {
		runOpts = append(runOpts, agent.WithLateContextMessages(l1Msgs))
	}

	return &PreparedInvocation{
		SessionID:       sessionID,
		RequestID:       requestID,
		FilterKey:       filterKey,
		ScopeURL:        scopeReadable(scopeURL),
		Message:         msg,
		RunCtx:          runCtx,
		RunOpts:         runOpts,
		KnowledgeResult: knowledgeResult,
	}, nil
}

// collectTurnQuotes 提取本轮用户真实划选的原文片段（去空），供 TurnMeta 持久化给下游复用。
func collectTurnQuotes(c AskContext) []string {
	var out []string
	for _, q := range c.QuoteTexts {
		if s := strings.TrimSpace(q); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		if s := strings.TrimSpace(c.SelectedText); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// buildInitialAskContext 归并划词上下文与当前浏览页元信息，并纠正内置查看器扩展页 URL。
func buildInitialAskContext(in InvocationInput) AskContext {
	askCtx := AskContext{Question: in.Question}
	if in.Context != nil {
		askCtx.SelectedText = in.Context.Text
		askCtx.QuoteTexts = in.Context.QuoteTexts
		askCtx.Paragraph = in.Context.Paragraph
		askCtx.PageContext = in.Context.PageContext
		askCtx.URL = in.Context.URL
		askCtx.PageMd = in.Context.PageMd
		askCtx.ContentStatus = in.Context.ContentStatus
		askCtx.PageImages = numberPageImages(in.Context.PageImages, in.Images)
	}
	if in.Page != nil {
		if strings.TrimSpace(askCtx.URL) == "" {
			askCtx.URL = in.Page.URL
		}
		if strings.TrimSpace(askCtx.PageTitle) == "" {
			askCtx.PageTitle = in.Page.Title
		}
		// 划词 URL 为浏览器内置查看器扩展页时回退为正常浏览页 URL，须先于 scope 解析落位。
		if isViewerURL(askCtx.URL) && isHTTPURL(in.Page.URL) {
			log.Infof("[Absorb] quote url is viewer page, fallback to page url: %s", scopeReadable(in.Page.URL))
			askCtx.URL = in.Page.URL
		}
	}
	return askCtx
}

// resolveSessionScope 确定本轮 scope URL 与哈希 filterKey（无 URL 时从会话历史继承），
// 并写入 scope_urls 可读映射表。
func resolveSessionScope(ctx context.Context, sessionSvc *store.SessionService, app, user, sessionID, rawURL string) (string, string) {
	scopeURL := strings.TrimSpace(rawURL)
	if scopeURL == "" && sessionID != "" {
		if inherited, err := sessionSvc.RecentPageURL(ctx, app, user, sessionID); err != nil {
			log.Warnf("[Absorb] inherit page url failed: %v", err)
		} else {
			scopeURL = strings.TrimSpace(inherited)
		}
	}
	// 定长哈希不含 "/" 且互不为前缀，使 SDK 分支过滤退化为精确匹配，防目录页被子路径摘要波及。
	filterKey := store.ScopeID(scopeURL)
	if filterKey == "" {
		filterKey = kind.ScopeGeneral
	}
	if sessionID != "" {
		if err := sessionSvc.UpsertScopeURL(ctx, app, user, sessionID, filterKey, scopeReadable(scopeURL)); err != nil {
			log.Warnf("[Absorb] upsert scope url mapping failed (session=%s): %v", sessionID, err)
		}
	}
	return scopeURL, filterKey
}

// restateReferenceMaterial 无新划词时从当前 scope 的会话历史重申最近参考材料，
// 并将历史文本中的图片标记还原为文字提及。
func restateReferenceMaterial(ctx context.Context, sessionSvc *store.SessionService, app, user, sessionID, filterKey string, askCtx *AskContext) {
	if strings.TrimSpace(askCtx.SelectedText) != "" || sessionID == "" {
		return
	}
	rm, err := sessionSvc.RecentReferenceMaterial(ctx, app, user, sessionID, filterKey)
	if err != nil {
		log.Errorf("[Absorb] query historical reference material failed: %v", err)
		return
	}
	if rm != "" {
		askCtx.ReferenceMaterial = restoreImageMarkers(rm)
		log.Infof("[Absorb] restated reference material for follow-up (%d chars)", len(rm))
	}
}

// hydratePageOrDocument 负责网页缓存读写与 PDF 文档正文注入，返回工具层所需的 pageText 与 docScope。
func hydratePageOrDocument(
	ctx context.Context,
	sessionSvc *store.SessionService,
	app, user, sessionID, filterKey string,
	in InvocationInput,
	askCtx *AskContext,
) (string, []string) {
	docID := ""
	if in.Page != nil {
		docID = strings.TrimSpace(in.Page.DocumentID)
	}
	if docID == "" {
		return syncPageTextCache(ctx, sessionSvc, app, user, sessionID, filterKey, in.Context, askCtx.PageTitle), nil
	}
	injectDocumentContext(ctx, sessionSvc, app, user, docID, askCtx)
	if askCtx.DocumentID != "" {
		return "", []string{askCtx.DocumentID}
	}
	return "", nil
}

// syncPageTextCache 读写网页文本缓存（供 read_page 使用，按 scope 隔离）。
func syncPageTextCache(
	ctx context.Context,
	sessionSvc *store.SessionService,
	app, user, sessionID, filterKey string,
	ctxIn *ContextInput,
	pageTitle string,
) string {
	pageText := ""
	if ctxIn != nil && strings.TrimSpace(ctxIn.PageMd) != "" {
		pageText = retriever.TruncatePageText(ctxIn.PageMd)
	}
	if pageText != "" {
		if err := sessionSvc.SavePageText(ctx, app, user, sessionID, filterKey, pageTitle, pageText); err != nil {
			log.Errorf("[Absorb] save page cache failed: %v", err)
		} else {
			log.Infof("[Absorb] page cache updated (scope=%q %d chars)", filterKey, len(pageText))
		}
		return pageText
	}
	if sessionID == "" {
		return ""
	}
	t, err := sessionSvc.LoadPageText(ctx, app, user, sessionID, filterKey)
	if err != nil {
		log.Errorf("[Absorb] read page cache failed: %v", err)
		return ""
	}
	return t
}

// injectDocumentContext 加载已准备文档的正文（ID 优先、URL 回退），可注入时回写 askCtx。
func injectDocumentContext(ctx context.Context, sessionSvc *store.SessionService, app, user, docID string, askCtx *AskContext) {
	dc, derr := sessionSvc.LoadDocumentContentByID(ctx, app, user, docID)
	if dc == nil && derr == nil {
		dc, derr = sessionSvc.LoadDocumentContent(ctx, app, user, docID)
	}
	switch {
	case derr != nil:
		log.Warnf("[Absorb] load document content failed (doc=%s): %v", docID, derr)
	case dc == nil || !extract.Injectable(dc.ExtractionStatus):
		status := ""
		if dc != nil {
			status = dc.ExtractionStatus
		}
		log.Infof("[Absorb] document not injectable (doc=%s status=%q)", docID, status)
	default:
		askCtx.PageMd = retriever.TruncatePageText(dc.ContentText)
		askCtx.DocumentID = docID
		askCtx.DocType = docTypeOf(dc.ContentType, dc.URL)
		log.Infof("[Absorb] document content injected (doc=%s status=%s stored=%d chars injected<=%d)",
			docID, dc.ExtractionStatus, dc.CharCount, retriever.PageTextMaxLen)
	}
}

// loadWorkingSetMessages 加载工作集 L1 跨文章最近轮次（不落库、逐 run 注入）；关闭或失败均降级返回 nil。
func loadWorkingSetMessages(
	ctx context.Context,
	sessionSvc *store.SessionService,
	app, user, sessionID, filterKey string,
	wsFn func() conf.WorkingSetConfig,
) []model.Message {
	var wsCfg conf.WorkingSetConfig
	if wsFn != nil {
		wsCfg = wsFn()
	}
	if !wsCfg.On() {
		return nil
	}
	rounds, rerr := sessionSvc.RecentGlobalRounds(ctx,
		session.Key{AppName: app, UserID: user, SessionID: sessionID}, wsCfg.L1Rounds())
	if rerr != nil {
		log.Warnf("[Absorb] working-set L1 read rounds failed, degraded (session=%s): %v", sessionID, rerr)
		return nil
	}
	keepImages := false
	if mcCaps, merr := sessionSvc.GetDefaultModelConfig(ctx, app); merr == nil && mcCaps != nil {
		keepImages = mcCaps.ImageSupport
	}
	l1Msgs, stats := buildWorkingSetL1(rounds, filterKey, wsCfg.L1Tokens(), keepImages)
	if stats.TrimmedOld > 0 {
		log.Warnf("[Absorb] working-set L1 over budget, trimmed oldest %d round(s), kept est_tokens=%d (session=%s)",
			stats.TrimmedOld, stats.EstTokens, sessionID)
	}
	log.Infof("[Absorb] working-set L1 | selected=%d kept=%d dropped_dup=%d trimmed_old=%d msgs=%d est_tokens=%d path=late_context (session=%s)",
		stats.Selected, stats.Kept, stats.DroppedDup, stats.TrimmedOld, stats.Messages, stats.EstTokens, sessionID)
	return l1Msgs
}

// injectToolState 注入三个工具的运行态上下文（生产组装轮与恢复轮共用）：
//   - read_page：页面章节索引与页文本（WithPageSectionState）
//   - search_document：文档检索状态，docScope 非空 = 锚定当前文档（检索与归属
//     校验都在服务端），为空 = 租户内全部已索引文档；SharedEmbedder 为 nil
//     （未配置）时自动纯词法
//   - recall_history：会话定位 + 当前 scope + 各摘要 boundary CutoffAt（目录
//     "摘要已覆盖"列判定用）。首轮会话尚未落库时 cutoffs 为空，全部标记未覆盖
//     （降级安全）。
func injectToolState(ctx context.Context, sessionSvc *store.SessionService, app, user, sessionID, filterKey, pageText string, docScope []string) context.Context {
	runCtx := readpage.WithPageSectionState(ctx, pageText)
	runCtx = searchdoc.WithDocumentQueryState(runCtx, sessionSvc.Storage(),
		retrieval.SharedEmbedder(), sessionSvc.Storage(), sessionSvc.Storage(), app, user, docScope)
	recallKey := session.Key{AppName: app, UserID: user, SessionID: sessionID}
	return recall.WithRecallState(runCtx, sessionSvc, recallKey, filterKey,
		sessionSvc.SummaryCutoffs(ctx, recallKey))
}

// resolveDocScopeByURL 按会话最近页面 URL 恢复单文档检索锚定（供续答/恢复轮使用）：
// 命中已入库文档返回 []string{doc.ID}（保住 read_pages、页码标注与单文档配额）；
// 普通网页或查无时返回 nil（租户内全部已索引文档）。
func resolveDocScopeByURL(ctx context.Context, sessionSvc *store.SessionService, app, user, scopeURL string) []string {
	u := strings.TrimSpace(scopeURL)
	if u == "" || sessionSvc == nil {
		return nil
	}
	doc, err := sessionSvc.FindDocumentByURL(ctx, app, user, u)
	if err != nil {
		log.Warnf("[Absorb] resolve doc scope by url failed: %v", err)
		return nil
	}
	if doc == nil || doc.ID == "" {
		return nil
	}
	return []string{doc.ID}
}

// isViewerURL 报告 u 是否为浏览器内置查看器的扩展页地址（Chrome/Edge 内置 PDF
// 查看器内划词时 grab 自报的 location.href），此类地址不参与来源渲染与 scope 归组。
func isViewerURL(u string) bool {
	return strings.HasPrefix(u, "chrome-extension://") || strings.HasPrefix(u, "moz-extension://")
}

// relatedMemory 检索预算常量：条数上限与超时。
const (
	relatedMemoryMaxResults = 6
	relatedMemoryTimeout    = 1500 * time.Millisecond
)

// loadUserProfile 读取 L3 用户画像文件；路径为空、记忆关闭或文件缺失/为空时返回空串。
func loadUserProfile(profilePath string, gate *MemoryGate) string {
	if strings.TrimSpace(profilePath) == "" {
		return ""
	}
	if gate != nil && !gate.Enabled() {
		return ""
	}
	b, err := os.ReadFile(profilePath)
	if err != nil {
		return ""
	}
	text := string(b)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	if runes := []rune(text); len(runes) > maxProfileRunes {
		log.Warnf("[Absorb] profile.md 超过 %d 字符，已截断注入（实际 %d）", maxProfileRunes, len(runes))
		text = string(runes[:maxProfileRunes])
	}
	return text
}

// searchRelatedMemories 按当前问题检索 L1 相关记忆（透传 ctx/app/user 并挂 OTel 子 span）；
// 检索失败或无结果时回退最近记忆，仍失败/未启用/问题为空时降级返回 nil。
func searchRelatedMemories(ctx context.Context, app, user, question string, reader memory.Reader) []string {
	if reader == nil || strings.TrimSpace(question) == "" {
		return nil
	}
	rctx, rspan := otel.Tracer("absorb/chat").Start(ctx, "retrieval.related_memories")
	defer rspan.End()
	sctx, cancel := context.WithTimeout(rctx, relatedMemoryTimeout)
	defer cancel()

	userKey := memory.UserKey{AppName: app, UserID: user}
	entries, err := reader.SearchMemories(sctx, userKey, question,
		memory.WithSearchOptions(memory.SearchOptions{MaxResults: relatedMemoryMaxResults}))
	if err != nil || len(entries) == 0 {
		entries, err = reader.ReadMemories(sctx, userKey, relatedMemoryMaxResults)
	}
	if err != nil {
		rspan.SetStatus(codes.Error, err.Error())
		log.Debugf("[Absorb] related memories load failed, skip injection: %v", err)
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e == nil || e.Memory == nil {
			continue
		}
		if s := strings.TrimSpace(e.Memory.Memory); s != "" {
			out = append(out, s)
		}
	}
	rspan.SetAttributes(attribute.Int("memory_count", len(out)))
	return out
}

// priorKnowledgeRecallTimeout 生成前知识召回的预算上限（兼顾 OKF 目录挑选与降级兜底）：
// 超时或失败一律降级，不影响主问答。
const priorKnowledgeRecallTimeout = 2500 * time.Millisecond

// assocPlaceholderRe 引用占位符 [[n]]：问题里的 chip 占位对检索是噪声，剥掉。
var assocPlaceholderRe = regexp.MustCompile(`\[\[\d+\]\]`)

// resolvePriorKnowledge 组装生成前历史知识：
//  1. 携带 compareItemId 时直接按 ID 精准加载该条知识置顶进 Prompt（不依赖关键词碰运气），
//     并从关联卡片候选中排除该 ID（正在比较时不重复推荐「比较新旧理解」）；
//  2. 其余候选仍由 searchPriorKnowledge 补充，确保模型上下文与关联卡片同源。
func resolvePriorKnowledge(
	ctx context.Context,
	app, user string,
	askCtx AskContext,
	compareItemID string,
	ks *knowledge.Service,
) ([]PriorKnowledge, KnowledgeRetrievalResult) {
	if ks == nil {
		return nil, KnowledgeRetrievalResult{}
	}
	res := searchPriorKnowledge(ctx, app, user, askCtx, ks)
	compareID := strings.TrimSpace(compareItemID)
	if compareID == "" {
		pks := toPriorKnowledge(res.Candidates)
		recordRecalledPriorKnowledge(ctx, app, user, pks, "", ks)
		return pks, res
	}

	// 从关联卡片候选中排除正在比较的条目，避免点完比较后再次弹出同一张比较卡片。
	filtered := make([]*knowledge.RetrievalCandidate, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		if c != nil && c.ItemID == compareID {
			continue
		}
		filtered = append(filtered, c)
	}
	res.Candidates = filtered

	// 按 ID 精准加载被比较条目置顶注入 Prompt（失败/已删除时降级仅用检索结果）。
	var pinned *PriorKnowledge
	if item, sources, err := ks.Get(ctx, app, user, compareID); err == nil && item != nil {
		ks.RecordCompare(ctx, app, user, compareID)
		pk := PriorKnowledge{
			ItemID:            item.ID,
			Title:             item.Title,
			UserUnderstanding: item.UserUnderstanding,
			AISummary:         item.AISummary,
		}
		for _, src := range sources {
			if src != nil && strings.TrimSpace(src.QuoteText) != "" {
				pk.SourceTitle = src.SourceTitle
				pk.QuoteText = src.QuoteText
				break
			}
		}
		if pk.SourceTitle == "" && len(sources) > 0 && sources[0] != nil {
			pk.SourceTitle = sources[0].SourceTitle
		}
		pinned = &pk
	} else if err != nil {
		log.Warnf("[Absorb] load compareItemId=%s failed, fallback to retrieval: %v", compareID, err)
	}

	rest := toPriorKnowledge(filtered)
	if pinned == nil {
		recordRecalledPriorKnowledge(ctx, app, user, rest, "", ks)
		return rest, res
	}
	out := make([]PriorKnowledge, 0, priorKnowledgeMaxItems)
	out = append(out, *pinned)
	for _, pk := range rest {
		if len(out) >= priorKnowledgeMaxItems {
			break
		}
		if pk.ItemID == pinned.ItemID {
			continue
		}
		out = append(out, pk)
	}
	recordRecalledPriorKnowledge(ctx, app, user, out, pinned.ItemID, ks)
	return out, res
}

// recordRecalledPriorKnowledge 上报本轮真正注入 Prompt 的召回条目（跳过 compare 置顶条目，避免重复计入）。
func recordRecalledPriorKnowledge(ctx context.Context, app, user string, items []PriorKnowledge, skipID string, ks *knowledge.Service) {
	if ks == nil || len(items) == 0 {
		return
	}
	ids := make([]string, 0, len(items))
	for _, pk := range items {
		if pk.ItemID != "" && pk.ItemID != skipID {
			ids = append(ids, pk.ItemID)
		}
	}
	if len(ids) > 0 {
		ks.RecordRecall(ctx, app, user, ids)
	}
}

// searchPriorKnowledge 执行生成前个人知识召回；未启用/超时/失败均返回零值结果，不阻断组装。
func searchPriorKnowledge(ctx context.Context, app, user string, askCtx AskContext, ks *knowledge.Service) KnowledgeRetrievalResult {
	if ks == nil {
		return KnowledgeRetrievalResult{}
	}
	q := buildKnowledgeQuery(askCtx)
	rctx, rspan := otel.Tracer("absorb/chat").Start(ctx, "retrieval.prior_knowledge")
	sctx, cancel := context.WithTimeout(rctx, priorKnowledgeRecallTimeout)
	defer cancel()
	cands, kws, err := ks.SearchRelevant(sctx, app, user, q, knowledge.RetrievalOptions{})
	if err != nil {
		rspan.SetStatus(codes.Error, err.Error())
		rspan.End()
		log.Warnf("[Absorb] prior knowledge retrieval failed (kind=%s): %v", q.Kind, err)
		return KnowledgeRetrievalResult{}
	}
	rspan.SetAttributes(
		attribute.StringSlice("keywords", kws),
		attribute.String("kind", string(q.Kind)),
		attribute.Int("candidate_count", len(cands)),
	)
	rspan.End()
	log.Infof("[Absorb] prior knowledge: kind=%s keywords=%d candidates=%d", q.Kind, len(kws), len(cands))
	return KnowledgeRetrievalResult{Kind: q.Kind, Keywords: kws, Candidates: cands}
}

// buildKnowledgeQuery 从提问上下文构造生成前检索查询：
// 划词 → selection（SelectedText + UserQuestion），否则 question（Query=问题）。
// 页面语境只取标题与章节提示，不携带整篇正文，防止长文稀释实际问题。
func buildKnowledgeQuery(askCtx AskContext) knowledge.RetrievalQuery {
	question := strings.TrimSpace(assocPlaceholderRe.ReplaceAllString(askCtx.Question, " "))
	q := knowledge.RetrievalQuery{
		Kind:        knowledge.RetrievalKindQuestion,
		Query:       question,
		PageTitle:   askCtx.PageTitle,
		PageContext: retrievalPageContext(askCtx),
	}
	if strings.TrimSpace(askCtx.SelectedText) != "" {
		q.Kind = knowledge.RetrievalKindSelection
		q.SelectedText = askCtx.SelectedText
		q.UserQuestion = question
	}
	return q
}

// retrievalPageContext 检索用的页面语境：优先扩展端上报的 PageContext；
// 缺省时从 PageMd 提取前 5 个 Markdown 标题（只取标题，不提取正文）。
func retrievalPageContext(askCtx AskContext) string {
	if s := strings.TrimSpace(askCtx.PageContext); s != "" {
		return s
	}
	if strings.TrimSpace(askCtx.PageMd) == "" {
		return ""
	}
	var heads []string
	for _, line := range strings.Split(askCtx.PageMd, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimLeft(line, "# ")
		if line != "" {
			heads = append(heads, line)
			if len(heads) >= 5 {
				break
			}
		}
	}
	return strings.Join(heads, " / ")
}

// toPriorKnowledge 取检索候选前 3 条映射为 Prompt 视图（候选已按 Score 降序）。
func toPriorKnowledge(cands []*knowledge.RetrievalCandidate) []PriorKnowledge {
	if len(cands) > priorKnowledgeMaxItems {
		cands = cands[:priorKnowledgeMaxItems]
	}
	out := make([]PriorKnowledge, 0, len(cands))
	for _, c := range cands {
		pk := PriorKnowledge{
			ItemID:            c.ItemID,
			Title:             c.Title,
			UserUnderstanding: c.UserUnderstanding,
			AISummary:         c.AISummary,
		}
		if c.TopSource != nil {
			pk.SourceTitle = c.TopSource.SourceTitle
			pk.QuoteText = c.TopSource.QuoteText
		}
		out = append(out, pk)
	}
	return out
}

// isHTTPURL 报告 u 是否为正常网页地址（http/https）。
func isHTTPURL(u string) bool {
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}

// docTypeOf 服务端自查材料形态：ContentType 权威（服务端按 content-type 兜底分类），
// URL 后缀兜底；非 PDF 落网页口径（DocTypeWeb）。未知格式未来加枚举项再扩。
func docTypeOf(contentType, url string) kind.DocType {
	if strings.EqualFold(strings.TrimSpace(contentType), "application/pdf") ||
		strings.HasSuffix(strings.ToLower(strings.TrimSpace(url)), ".pdf") {
		return kind.DocTypePDF
	}
	return kind.DocTypeWeb
}
