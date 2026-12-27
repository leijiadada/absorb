package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/kind"
	"absorb-agent/internal/log"
	"absorb-agent/internal/store/storage"
	"absorb-agent/internal/telemetry/tokentracker"
)

const (
	defaultAutoAbsorbIdleAfter      = 15 * time.Minute
	defaultAutoAbsorbSweepInterval  = 5 * time.Minute
	defaultAutoAbsorbStartupDelay   = 15 * time.Second
	defaultAutoAbsorbStartupLimit   = 3
	defaultAutoAbsorbSweepLimit     = 5
	defaultAutoAbsorbMaxFails       = 3
	defaultAutoAbsorbLookback       = 7 * 24 * time.Hour
	defaultAutoAbsorbCallTimeout    = 45 * time.Second
	autoAbsorbMaxActionsPerWindow   = 3
	autoAbsorbEnabledAtAppStateKey  = "auto_absorb_enabled_at"
)

const autoAbsorbProductionSystemPrompt = `你是个人知识库的「高信号沉淀守门员」。给定用户的「现有 OKF 知识目录」以及刚刚结束的一段阅读对话，你需要严格判断这段对话里有哪些真正值得沉淀进用户的个人知识库的内容。

核心原则：**宁缺毋滥，防脏优先**。绝大多数查表、调试、工具测试、泛泛摘要都不值得存；只有真正产生认知价值时才沉淀。

【值得沉淀的 4 类高信号（满足其一才可 create 或 merge）】
1. 深度啃懂（Depth）：围绕底层原理、系统机制、核心架构概念或技术边界展开理解（含连续追问，或对复杂核心概念/工程机制给出清晰原理拆解），理清了“为什么这样设计”、内部工作机制、局限或适用边界。
2. 个人立场/类比/质疑（Stance）：用户在发言中表达了自己的判断、类比、怀疑、适用边界推导或决策原则。
3. 反直觉结论/工程 Trade-off（Insight）：材料给出了打破常识的具体结论、性能取舍、方法论框架或避坑经验（有具体机制支撑）。
4. 认知更新/碰撞（Evolution）：新内容或用户思考对「现有知识目录」中的某条旧知识构成了补充、反驳、前提修正或版本/例外演进（即使只有 1 轮问答，只要更新了已有条目，也必须 merge）。

【必须拦截的黑名单（命中任意一条必须跳过，不产出任何动作）】
1. 纯查表事实（端口号、API 参数名、版本日期、缩写全称、语法拼写）。
2. 一次性操作（某次报错的临时修复命令、软件安装步骤）。
3. 正确废话（无具体机制/证据支撑的泛泛而谈）。
4. 纯机械摘要或无有效内容（例如页面抓取失败/未读取到正文/仅读到封面目录）。
5. 助手能力测试、UI/画图功能演示、页面可见性探测（如“你能看到几张图”“能看到正文吗”“展示画图能力”“测试提问工具”）或 PoC 测试样例文档。
6. 生活闲聊或无阅读材料的工具问答。

【合并优先于新建】
- 必须先对照「现有 OKF 知识目录」逐条检查。
- 如果当前对话主题与目录中某条旧知识属于**同一概念/同一工具/同一机制**（即使换了文章、换了说法或中英文不同），**必须**选 action="merge" 并填写精确的 merge_target_id，严禁新建重复条目。
- 只有目录中确实没有同主题条目时，才选 action="create"。

【多主题支持】
- 一段阅读对话可能不值得沉淀（返回 "actions": []），也可能包含 1~3 个相互独立的知识点（返回 1~3 条动作，每条独立决定 create 或 merge）。

【严禁捏造用户观点】
- user_understanding 字段**只能**记录用户在对话中**亲口表达**的判断、类比、追问推导或工程决策。
- 如果用户只是提问、没发表任何个人看法，user_understanding **必须为空字符串 ""**，严禁把助手的解释改写成“用户认为...”。

只输出严格 JSON（不要代码围栏或额外说明）：
{
  "actions": [
    {
      "action": "create" | "merge",
      "merge_target_id": "仅 merge 时填写目录中的精确 ID，否则为空字符串",
      "title": "不超过 25 字的核心知识点标题",
      "ai_summary": "不超过 150 字的机制/结论提炼（忠实于对话，不编造）",
      "user_understanding": "仅填用户亲口表达的观点/理解，无则为空字符串",
      "reason": "一句话说明沉淀或合并依据"
    }
  ],
  "skip_reason": "仅当 actions 为空时填写一句话拦截理由，否则为空字符串"
}`

const autoAbsorbMergeSystemPrompt = `你是个人知识库的「无损合并编辑」。给定一条已有的个人知识条目和本轮新阅读产生的增量认识，你需要把两者融合为一条更完整、精炼且无信息丢失的条目。

严格规则：
1. title：保持简洁准确（不超过 25 字）；若新内容拓展了边界，可微调使其涵盖新旧要点。
2. ai_summary：整合旧摘要与新增量（不超过 220 字），保留原有核心机制与数字/边界细节，去掉重复表述，不编造对话外的信息。
3. user_understanding：绝对不可丢弃旧的个人理解。若新输入无个人理解，原样保留旧值；若两者都有，合并保留全部个人观点（观点冲突时保留演进脉络，不要抹掉旧认识）。

只输出严格 JSON（不要代码围栏或额外说明）：
{"title":"...","ai_summary":"...","user_understanding":"..."}`

type autoAbsorbGateAction struct {
	Action            string `json:"action"`
	MergeTargetID     string `json:"merge_target_id"`
	Title             string `json:"title"`
	AISummary         string `json:"ai_summary"`
	UserUnderstanding string `json:"user_understanding"`
	Reason            string `json:"reason"`
}

type autoAbsorbGateResult struct {
	Actions    []autoAbsorbGateAction `json:"actions"`
	SkipReason string                 `json:"skip_reason"`
}

type autoAbsorbMergeResult struct {
	Title             string `json:"title"`
	AISummary         string `json:"ai_summary"`
	UserUnderstanding string `json:"user_understanding"`
}

type llmCallMeta struct {
	Model        string
	LatencyMs    int64
	PromptTokens int
	CachedTokens int
}

// AutoAbsorbStore 自动知识沉淀器所需的最小存储契约：游标/增量/决策账本 + 仅用于冷启动水位线的 app_states。
type AutoAbsorbStore interface {
	storage.AutoAbsorbStore
	ListAppStates(ctx context.Context, appName string) (session.StateMap, error)
	UpdateAppState(ctx context.Context, appName string, state session.StateMap) error
}

// AutoAbsorber 后台静默自动知识沉淀器：
// 持久化双游标（evaluated_seq / absorbed_seq）+ 周期长静默巡检 + 启动补扫，
// 通用对话（kind.ScopeGeneral）不参与，前端零提示。
type AutoAbsorber struct {
	svc    *Service
	st     AutoAbsorbStore
	m      model.Model // 传入主 DynamicModel（保留思考开关，实测 100% 拦噪音 + 100% 准合并）
	app    string
	user   string

	isBusy         func(sessionID string) bool
	enabled        func() bool
	idleAfter      time.Duration
	sweepInterval  time.Duration
	startupDelay   time.Duration
	startupLimit   int
	sweepLimit     int
	maxFails       int
	lookbackWindow time.Duration
	callTimeout    time.Duration
	now            func() time.Time

	mu          sync.Mutex
	activeAfter time.Time
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

// AutoAbsorbOption 构造 AutoAbsorber 的可选配置。
type AutoAbsorbOption func(*AutoAbsorber)

func WithBusyChecker(fn func(sessionID string) bool) AutoAbsorbOption {
	return func(a *AutoAbsorber) { a.isBusy = fn }
}

func WithEnabledFunc(fn func() bool) AutoAbsorbOption {
	return func(a *AutoAbsorber) { a.enabled = fn }
}

func WithIdleAfter(d time.Duration) AutoAbsorbOption {
	return func(a *AutoAbsorber) {
		if d > 0 {
			a.idleAfter = d
		}
	}
}

func WithSweepInterval(d time.Duration) AutoAbsorbOption {
	return func(a *AutoAbsorber) {
		if d > 0 {
			a.sweepInterval = d
		}
	}
}

func WithStartupDelay(d time.Duration) AutoAbsorbOption {
	return func(a *AutoAbsorber) {
		if d >= 0 {
			a.startupDelay = d
		}
	}
}

func WithStartupLimit(n int) AutoAbsorbOption {
	return func(a *AutoAbsorber) {
		if n > 0 {
			a.startupLimit = n
		}
	}
}

func WithClock(fn func() time.Time) AutoAbsorbOption {
	return func(a *AutoAbsorber) {
		if fn != nil {
			a.now = fn
		}
	}
}

func WithActiveAfter(t time.Time) AutoAbsorbOption {
	return func(a *AutoAbsorber) { a.activeAfter = t }
}

// NewAutoAbsorber 创建后台自动沉淀器。
func NewAutoAbsorber(svc *Service, st AutoAbsorbStore, m model.Model, app, user string, opts ...AutoAbsorbOption) *AutoAbsorber {
	a := &AutoAbsorber{
		svc:            svc,
		st:             st,
		m:              m,
		app:            app,
		user:           user,
		idleAfter:      defaultAutoAbsorbIdleAfter,
		sweepInterval:  defaultAutoAbsorbSweepInterval,
		startupDelay:   defaultAutoAbsorbStartupDelay,
		startupLimit:   defaultAutoAbsorbStartupLimit,
		sweepLimit:     defaultAutoAbsorbSweepLimit,
		maxFails:       defaultAutoAbsorbMaxFails,
		lookbackWindow: defaultAutoAbsorbLookback,
		callTimeout:    defaultAutoAbsorbCallTimeout,
		now:            time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

// Start 启动后台巡检协程（幂等）：延迟 startupDelay 补扫一次，随后每 sweepInterval 巡检一次。
func (a *AutoAbsorber) Start() {
	if a == nil || a.svc == nil || a.st == nil || a.m == nil {
		return
	}
	a.mu.Lock()
	if a.cancel != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.wg.Add(1)
	a.mu.Unlock()

	go a.loop(ctx)
}

// Stop 停止后台巡检并等待在途任务退出（幂等，优雅停机）。
func (a *AutoAbsorber) Stop() {
	if a == nil {
		return
	}
	a.mu.Lock()
	cancel := a.cancel
	a.cancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
		a.wg.Wait()
	}
}

func (a *AutoAbsorber) loop(ctx context.Context) {
	defer a.wg.Done()

	// 启动后先初始化上线基准时间戳，避免把升级前的老历史全扫一遍
	if _, err := a.ensureActiveAfter(ctx); err != nil {
		log.Warnf("[Absorb] auto_absorb init watermark failed: %v", err)
	}

	// 1. 启动延迟补扫（上限 startupLimit）
	startupTimer := time.NewTimer(a.startupDelay)
	select {
	case <-ctx.Done():
		startupTimer.Stop()
		return
	case <-startupTimer.C:
		if n, err := a.SweepOnce(ctx, a.startupLimit); err != nil && !errors.Is(err, context.Canceled) {
			log.Warnf("[Absorb] auto_absorb startup sweep failed: %v", err)
		} else if n > 0 {
			log.Infof("[Absorb] auto_absorb startup sweep processed %d scope(s)", n)
		}
	}

	// 2. 周期巡检
	ticker := time.NewTicker(a.sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if n, err := a.SweepOnce(ctx, a.sweepLimit); err != nil && !errors.Is(err, context.Canceled) {
				log.Warnf("[Absorb] auto_absorb periodic sweep failed: %v", err)
			} else if n > 0 {
				log.Infof("[Absorb] auto_absorb periodic sweep processed %d scope(s)", n)
			}
		}
	}
}

// ensureActiveAfter 懒初始化并持久化上线基准时间：首次启用写入当前 Unix 秒，
// 后续重启读取持久化值，确保只扫上线后的活跃对话、绝不回溯历史老账。
func (a *AutoAbsorber) ensureActiveAfter(ctx context.Context) (time.Time, error) {
	a.mu.Lock()
	if !a.activeAfter.IsZero() {
		t := a.activeAfter
		a.mu.Unlock()
		return t, nil
	}
	a.mu.Unlock()

	states, err := a.st.ListAppStates(ctx, a.app)
	if err != nil {
		return time.Time{}, err
	}
	if raw, ok := states[autoAbsorbEnabledAtAppStateKey]; ok && len(raw) > 0 {
		if sec, perr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); perr == nil && sec > 0 {
			t := time.Unix(sec, 0)
			a.mu.Lock()
			a.activeAfter = t
			a.mu.Unlock()
			return t, nil
		}
	}

	t := a.now().Truncate(time.Second)
	if err := a.st.UpdateAppState(ctx, a.app, map[string][]byte{
		autoAbsorbEnabledAtAppStateKey: []byte(strconv.FormatInt(t.Unix(), 10)),
	}); err != nil {
		return time.Time{}, err
	}
	a.mu.Lock()
	a.activeAfter = t
	a.mu.Unlock()
	return t, nil
}

// SweepOnce 执行单次串行巡检，最多处理 limit 个候选阅读窗口，返回实际处理数。
func (a *AutoAbsorber) SweepOnce(ctx context.Context, limit int) (int, error) {
	if a.enabled != nil && !a.enabled() {
		return 0, nil
	}
	if limit <= 0 {
		limit = a.sweepLimit
	}
	enabledAt, err := a.ensureActiveAfter(ctx)
	if err != nil {
		return 0, err
	}

	now := a.now()
	activeAfter := now.Add(-a.lookbackWindow)
	if enabledAt.After(activeAfter) {
		activeAfter = enabledAt
	}
	idleBefore := now.Add(-a.idleAfter)

	cands, err := a.st.ListAutoAbsorbCandidates(
		ctx, a.app, a.user, activeAfter, idleBefore, kind.ScopeGeneral, a.maxFails, limit,
	)
	if err != nil {
		return 0, err
	}

	processed := 0
	for _, cand := range cands {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		if a.isBusy != nil && a.isBusy(cand.SessionID) {
			log.Debugf("[Absorb] auto_absorb skip busy session=%s scope=%s", cand.SessionID, cand.ScopeID)
			continue
		}
		evaluated, err := a.processCandidate(ctx, cand)
		if err != nil {
			log.Warnf("[Absorb] auto_absorb candidate failed (session=%s scope=%s fail=%d): %v",
				cand.SessionID, cand.ScopeID, cand.FailCount+1, err)
			continue
		}
		if evaluated {
			processed++
		}
	}
	return processed, nil
}

func (a *AutoAbsorber) processCandidate(ctx context.Context, cand storage.AutoAbsorbScope) (bool, error) {
	key := session.Key{AppName: a.app, UserID: a.user, SessionID: cand.SessionID}
	rows, err := a.st.ListScopeRawEventsAfter(ctx, key, cand.ScopeID, cand.AbsorbedSeq)
	if err != nil {
		return false, err
	}

	// 检查该 scope 是否有 seq > evaluated_seq 的新事件；同时记录本次实际读到的最大 seq
	// （快照 SessionMaxSeq 可能落后于实时新增事件，后续推进 evaluated_seq 取二者最大值）。
	hasNewScopeEvent := false
	maxSeenSeq := cand.SessionMaxSeq
	for _, r := range rows {
		if r.Seq > maxSeenSeq {
			maxSeenSeq = r.Seq
		}
		if r.Seq > cand.EvaluatedSeq {
			hasNewScopeEvent = true
		}
	}
	if !hasNewScopeEvent {
		return false, a.st.UpsertAutoAbsorbCursor(ctx, a.app, a.user, cand.SessionID, cand.ScopeID,
			maxSeenSeq, cand.AbsorbedSeq, 0)
	}

	rounds := extractCleanRounds(rows)
	cluster := selectActiveCluster(rounds, autoAbsorbMaxClusterGap, autoAbsorbMaxRounds)
	if len(cluster) == 0 {
		// 仅有报错帧或 ask_user 挂起帧，推进 evaluated_seq，不推进 absorbed_seq
		return false, a.st.UpsertAutoAbsorbCursor(ctx, a.app, a.user, cand.SessionID, cand.ScopeID,
			maxSeenSeq, cand.AbsorbedSeq, 0)
	}

	activeItems, err := a.svc.List(ctx, a.app, a.user, storage.KnowledgeStatusActive)
	if err != nil {
		return false, err
	}
	indexText := BuildOKFIndex(activeItems)
	userPrompt, quotes := buildAutoAbsorbPrompt(indexText, cand.PageTitle, cand.URL, cluster)

	firstRound := cluster[0]
	lastRound := cluster[len(cluster)-1]
	pageTitle := strings.TrimSpace(cand.PageTitle)
	if pageTitle == "" {
		for _, r := range cluster {
			if r.FallbackTitle != "" {
				pageTitle = r.FallbackTitle
				break
			}
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, a.callTimeout)
	gateRes, gateMeta, err := a.callGate(callCtx, userPrompt)
	cancel()
	if err != nil {
		a.logDecision(ctx, &storage.AutoAbsorbLog{
			AppName:      a.app,
			UserID:       a.user,
			SessionID:    cand.SessionID,
			ScopeID:      cand.ScopeID,
			PageURL:      cand.URL,
			PageTitle:    pageTitle,
			SeqFrom:      firstRound.UserSeq,
			SeqTo:        lastRound.FinalSeq,
			RoundCount:   len(cluster),
			Decision:     "error",
			ErrorMsg:     clipRunes(err.Error(), 300),
			Model:        gateMeta.Model,
			LatencyMs:    gateMeta.LatencyMs,
			PromptTokens: gateMeta.PromptTokens,
			CachedTokens: gateMeta.CachedTokens,
			CreatedAt:    a.now(),
		})
		// LLM 临时失败：不推进游标，累加 fail_count 供下次巡检重试（达上限后停止防死循环）
		_ = a.st.UpsertAutoAbsorbCursor(ctx, a.app, a.user, cand.SessionID, cand.ScopeID,
			cand.EvaluatedSeq, cand.AbsorbedSeq, cand.FailCount+1)
		return false, err
	}

	if len(gateRes.Actions) == 0 {
		log.Infof("[Absorb] auto_absorb skip | session=%s scope=%s rounds=%d reason=%q",
			cand.SessionID, cand.ScopeID, len(cluster), gateRes.SkipReason)
		a.logDecision(ctx, &storage.AutoAbsorbLog{
			AppName:      a.app,
			UserID:       a.user,
			SessionID:    cand.SessionID,
			ScopeID:      cand.ScopeID,
			PageURL:      cand.URL,
			PageTitle:    pageTitle,
			SeqFrom:      firstRound.UserSeq,
			SeqTo:        lastRound.FinalSeq,
			RoundCount:   len(cluster),
			Decision:     "skip",
			Reason:       strings.TrimSpace(gateRes.SkipReason),
			Model:        gateMeta.Model,
			LatencyMs:    gateMeta.LatencyMs,
			PromptTokens: gateMeta.PromptTokens,
			CachedTokens: gateMeta.CachedTokens,
			CreatedAt:    a.now(),
		})
		// skip：推进 evaluated_seq，保留 absorbed_seq（用户后续追问可打包前轮一起再评）
		nextEvaluated := max(maxSeenSeq, lastRound.FinalSeq)
		return true, a.st.UpsertAutoAbsorbCursor(ctx, a.app, a.user, cand.SessionID, cand.ScopeID,
			nextEvaluated, cand.AbsorbedSeq, 0)
	}

	sources := buildAutoAbsorbSources(cand.SessionID, lastRound.InvocationID, pageTitle, cand.URL, quotes)

	applied := 0
	var actionErrs []error
	metaAttributed := false
	actions := gateRes.Actions
	if len(actions) > autoAbsorbMaxActionsPerWindow {
		actions = actions[:autoAbsorbMaxActionsPerWindow]
	}
	for idx, act := range actions {
		rowMeta := llmCallMeta{Model: gateMeta.Model}
		if !metaAttributed {
			rowMeta = gateMeta
		}
		switch strings.ToLower(strings.TrimSpace(act.Action)) {
		case "create":
			title := strings.TrimSpace(act.Title)
			if title == "" {
				continue
			}
			originEventID := fmt.Sprintf("auto:%s:%d:%d", cand.ScopeID, lastRound.FinalSeq, idx)
			item, created, cerr := a.svc.Create(ctx, a.app, a.user, CreateInput{
				Title:             title,
				AISummary:         strings.TrimSpace(act.AISummary),
				UserUnderstanding: strings.TrimSpace(act.UserUnderstanding),
				OriginSessionID:   cand.SessionID,
				OriginEventID:     originEventID,
				Sources:           sources,
			})
			if cerr != nil {
				log.Warnf("[Absorb] auto_absorb create failed (title=%q): %v", title, cerr)
				actionErrs = append(actionErrs, cerr)
				continue
			}
			applied++
			metaAttributed = true
			a.logDecision(ctx, &storage.AutoAbsorbLog{
				AppName:      a.app,
				UserID:       a.user,
				SessionID:    cand.SessionID,
				ScopeID:      cand.ScopeID,
				PageURL:      cand.URL,
				PageTitle:    pageTitle,
				SeqFrom:      firstRound.UserSeq,
				SeqTo:        lastRound.FinalSeq,
				RoundCount:   len(cluster),
				Decision:     "create",
				ItemID:       item.ID,
				ItemTitle:    item.Title,
				Reason:       strings.TrimSpace(act.Reason),
				Model:        rowMeta.Model,
				LatencyMs:    rowMeta.LatencyMs,
				PromptTokens: rowMeta.PromptTokens,
				CachedTokens: rowMeta.CachedTokens,
				CreatedAt:    a.now(),
			})
			log.Infof("[Absorb] auto_absorb created | id=%s created=%v title=%q reason=%q",
				item.ID, created, item.Title, act.Reason)

		case "merge":
			targetID := strings.TrimSpace(act.MergeTargetID)
			if targetID == "" {
				continue
			}
			oldItem, _, gerr := a.svc.Get(ctx, a.app, a.user, targetID)
			if gerr != nil {
				if errors.Is(gerr, ErrNotFound) {
					log.Warnf("[Absorb] auto_absorb merge target not found (id=%s), skip", targetID)
					continue
				}
				return false, gerr
			}
			if oldItem.Status != storage.KnowledgeStatusActive {
				// 已被用户归档的旧条目不静默复活
				log.Infof("[Absorb] auto_absorb merge target archived (id=%s), skip", targetID)
				continue
			}
			merged, mergeMeta := a.mergeWithFallback(ctx, oldItem, act)
			if merr := a.svc.Merge(ctx, a.app, a.user, targetID,
				merged.Title, merged.AISummary, merged.UserUnderstanding, sources); merr != nil {
				log.Warnf("[Absorb] auto_absorb merge failed (id=%s): %v", targetID, merr)
				actionErrs = append(actionErrs, merr)
				continue
			}
			applied++
			metaAttributed = true
			a.logDecision(ctx, &storage.AutoAbsorbLog{
				AppName:      a.app,
				UserID:       a.user,
				SessionID:    cand.SessionID,
				ScopeID:      cand.ScopeID,
				PageURL:      cand.URL,
				PageTitle:    pageTitle,
				SeqFrom:      firstRound.UserSeq,
				SeqTo:        lastRound.FinalSeq,
				RoundCount:   len(cluster),
				Decision:     "merge",
				ItemID:       targetID,
				ItemTitle:    merged.Title,
				Reason:       strings.TrimSpace(act.Reason),
				Model:        rowMeta.Model,
				LatencyMs:    rowMeta.LatencyMs + mergeMeta.LatencyMs,
				PromptTokens: rowMeta.PromptTokens + mergeMeta.PromptTokens,
				CachedTokens: rowMeta.CachedTokens + mergeMeta.CachedTokens,
				CreatedAt:    a.now(),
			})
			log.Infof("[Absorb] auto_absorb merged | id=%s title=%q reason=%q",
				targetID, merged.Title, act.Reason)
		}
	}

	// 若动作全部因存储/写入失败未能落库：不推进游标，累加 fail_count 并记错误日志，留待下次重试。
	if applied == 0 && len(actionErrs) > 0 {
		joined := errors.Join(actionErrs...)
		a.logDecision(ctx, &storage.AutoAbsorbLog{
			AppName:      a.app,
			UserID:       a.user,
			SessionID:    cand.SessionID,
			ScopeID:      cand.ScopeID,
			PageURL:      cand.URL,
			PageTitle:    pageTitle,
			SeqFrom:      firstRound.UserSeq,
			SeqTo:        lastRound.FinalSeq,
			RoundCount:   len(cluster),
			Decision:     "error",
			ErrorMsg:     clipRunes(joined.Error(), 300),
			Model:        gateMeta.Model,
			LatencyMs:    gateMeta.LatencyMs,
			PromptTokens: gateMeta.PromptTokens,
			CachedTokens: gateMeta.CachedTokens,
			CreatedAt:    a.now(),
		})
		_ = a.st.UpsertAutoAbsorbCursor(ctx, a.app, a.user, cand.SessionID, cand.ScopeID,
			cand.EvaluatedSeq, cand.AbsorbedSeq, cand.FailCount+1)
		return false, joined
	}

	nextAbsorbed := cand.AbsorbedSeq
	if applied > 0 {
		nextAbsorbed = lastRound.FinalSeq
	}
	nextEvaluated := max(maxSeenSeq, lastRound.FinalSeq, nextAbsorbed)
	return true, a.st.UpsertAutoAbsorbCursor(ctx, a.app, a.user, cand.SessionID, cand.ScopeID,
		nextEvaluated, nextAbsorbed, 0)
}

func buildAutoAbsorbSources(sessionID, eventID, pageTitle, pageURL string, quotes []string) []SourceInput {
	if len(quotes) > 0 {
		out := make([]SourceInput, 0, len(quotes))
		for _, q := range quotes {
			out = append(out, SourceInput{
				SourceType:      storage.KnowledgeSourceQuote,
				SourceTitle:     pageTitle,
				SourceURL:       pageURL,
				QuoteText:       q,
				SourceSessionID: sessionID,
				SourceEventID:   eventID,
			})
		}
		return out
	}
	return []SourceInput{{
		SourceType:      storage.KnowledgeSourceConversation,
		SourceTitle:     pageTitle,
		SourceURL:       pageURL,
		SourceSessionID: sessionID,
		SourceEventID:   eventID,
	}}
}

func (a *AutoAbsorber) logDecision(ctx context.Context, rec *storage.AutoAbsorbLog) {
	if err := a.st.InsertAutoAbsorbLog(ctx, rec); err != nil {
		log.Warnf("[Absorb] auto_absorb log insert failed: %v", err)
	}
}

func (a *AutoAbsorber) callGate(ctx context.Context, userPrompt string) (autoAbsorbGateResult, llmCallMeta, error) {
	raw, meta, err := a.callJSONModel(ctx, autoAbsorbProductionSystemPrompt, userPrompt)
	if err != nil {
		return autoAbsorbGateResult{}, meta, err
	}
	var res autoAbsorbGateResult
	if err := json.Unmarshal([]byte(extractJSONBlock(raw)), &res); err != nil {
		return autoAbsorbGateResult{}, meta, fmt.Errorf("auto_absorb gate output not json: %w (raw=%.200s)", err, raw)
	}
	return res, meta, nil
}

// mergeWithFallback 命中 merge 后做二次精炼无损合并；二次调用失败时降级为确定性追加，绝不丢失旧内容。
func (a *AutoAbsorber) mergeWithFallback(ctx context.Context, old *storage.KnowledgeItem, inc autoAbsorbGateAction) (autoAbsorbMergeResult, llmCallMeta) {
	fallback := deterministicMerge(old, inc)

	var ub strings.Builder
	ub.WriteString("<existing_item>\n")
	ub.WriteString("标题：" + old.Title + "\n")
	ub.WriteString("AI 提炼：" + old.AISummary + "\n")
	if strings.TrimSpace(old.UserUnderstanding) != "" {
		ub.WriteString("用户理解：" + old.UserUnderstanding + "\n")
	} else {
		ub.WriteString("用户理解：（空）\n")
	}
	ub.WriteString("</existing_item>\n\n<new_increment>\n")
	if s := strings.TrimSpace(inc.Title); s != "" {
		ub.WriteString("新主题建议：" + s + "\n")
	}
	ub.WriteString("新增提炼：" + strings.TrimSpace(inc.AISummary) + "\n")
	if s := strings.TrimSpace(inc.UserUnderstanding); s != "" {
		ub.WriteString("用户新观点：" + s + "\n")
	} else {
		ub.WriteString("用户新观点：（无）\n")
	}
	ub.WriteString("</new_increment>")

	callCtx, cancel := context.WithTimeout(ctx, a.callTimeout)
	defer cancel()
	raw, meta, err := a.callJSONModel(callCtx, autoAbsorbMergeSystemPrompt, ub.String())
	if err != nil {
		log.Warnf("[Absorb] auto_absorb 2nd-pass merge degraded to append (id=%s): %v", old.ID, err)
		return fallback, meta
	}
	var res autoAbsorbMergeResult
	if err := json.Unmarshal([]byte(extractJSONBlock(raw)), &res); err != nil {
		log.Warnf("[Absorb] auto_absorb 2nd-pass merge parse failed (id=%s): %v", old.ID, err)
		return fallback, meta
	}
	res.Title = strings.TrimSpace(res.Title)
	res.AISummary = strings.TrimSpace(res.AISummary)
	res.UserUnderstanding = strings.TrimSpace(res.UserUnderstanding)
	if res.Title == "" {
		res.Title = fallback.Title
	}
	if res.AISummary == "" {
		res.AISummary = fallback.AISummary
	}
	// 硬保护：若旧条目已有用户观点，合并后不允许被清空；若本轮无新用户观点，原样保留旧值。
	if oldUV := strings.TrimSpace(old.UserUnderstanding); oldUV != "" {
		if strings.TrimSpace(inc.UserUnderstanding) == "" {
			res.UserUnderstanding = oldUV
		} else if res.UserUnderstanding == "" {
			res.UserUnderstanding = fallback.UserUnderstanding
		}
	}
	return res, meta
}

func deterministicMerge(old *storage.KnowledgeItem, inc autoAbsorbGateAction) autoAbsorbMergeResult {
	title := strings.TrimSpace(old.Title)
	if title == "" {
		title = strings.TrimSpace(inc.Title)
	}
	summary := strings.TrimSpace(old.AISummary)
	if add := strings.TrimSpace(inc.AISummary); add != "" {
		if summary == "" {
			summary = add
		} else if !strings.Contains(summary, add) {
			summary = summary + "；补充：" + add
		}
	}
	uv := strings.TrimSpace(old.UserUnderstanding)
	if addUV := strings.TrimSpace(inc.UserUnderstanding); addUV != "" {
		if uv == "" {
			uv = addUV
		} else if !strings.Contains(uv, addUV) {
			uv = uv + "\n" + addUV
		}
	}
	return autoAbsorbMergeResult{
		Title:             title,
		AISummary:         summary,
		UserUnderstanding: uv,
	}
}

func (a *AutoAbsorber) callJSONModel(ctx context.Context, systemPrompt, userPrompt string) (string, llmCallMeta, error) {
	start := time.Now()
	meta := llmCallMeta{Model: a.m.Info().Name}
	if r, ok := a.m.(ModelResolver); ok {
		if _, mc, rerr := r.Current(ctx); rerr == nil && mc != nil && mc.ModelID != "" {
			meta.Model = mc.ModelID
		}
	}
	temp := 0.0
	req := &model.Request{
		Messages: []model.Message{
			{Role: model.RoleSystem, Content: systemPrompt},
			{Role: model.RoleUser, Content: userPrompt},
		},
		GenerationConfig: model.GenerationConfig{
			Stream:      false,
			Temperature: &temp,
		},
	}

	respCh, err := a.m.GenerateContent(ctx, req)
	if err != nil {
		meta.LatencyMs = time.Since(start).Milliseconds()
		return "", meta, err
	}
	var sb strings.Builder
	var usage *model.Usage
	for resp := range respCh {
		if resp == nil {
			continue
		}
		if resp.Error != nil {
			meta.LatencyMs = time.Since(start).Milliseconds()
			return "", meta, fmt.Errorf("auto_absorb model error: %s", resp.Error.Message)
		}
		if resp.Usage != nil {
			usage = resp.Usage
		}
		for _, ch := range resp.Choices {
			sb.WriteString(ch.Message.Content)
		}
	}
	meta.LatencyMs = time.Since(start).Milliseconds()

	if usage != nil && usage.TotalTokens > 0 {
		meta.PromptTokens = usage.PromptTokens
		meta.CachedTokens = usage.PromptTokensDetails.CachedTokens
		tokentracker.Track(tokentracker.KindAutoAbsorb, meta.Model, tokentracker.Usage{
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			ReasoningTokens:  usage.CompletionTokensDetails.ReasoningTokens,
			TotalTokens:      usage.TotalTokens,
			CachedTokens:     usage.PromptTokensDetails.CachedTokens,
		})
	}

	out := strings.TrimSpace(sb.String())
	if out == "" {
		return "", meta, fmt.Errorf("auto_absorb model returned empty output")
	}
	return out, meta, nil
}

func extractJSONBlock(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '{'); i >= 0 {
		if j := strings.LastIndexByte(s, '}'); j > i {
			return s[i : j+1]
		}
	}
	return s
}
