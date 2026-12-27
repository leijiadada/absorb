package chat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/runner"

	"absorb-agent/internal/errs"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/knowledge"
	"absorb-agent/internal/log"
	"absorb-agent/internal/store"
)

// UserID 会话归属的固定用户标识（单用户桌面形态）。
const UserID = "absorb-user"

// scopeReadable 返回 scope 的可读形态：有 URL 取归一网址，否则取通用占位。
func scopeReadable(scopeURL string) string {
	if u := store.NormalizeScopeID(scopeURL); u != "" {
		return u
	}
	return kind.ScopeGeneralDesc
}

// maxRunDuration run 与 SSE 连接解耦（DetachedCancel），不随连接关闭取消；此为 run 最长存活时间
const maxRunDuration = 5 * time.Minute

// RunRegistry 维护 sessionId -> 当前运行中的 requestID 映射，
// 供 /api/cancel 按会话定位并中断对应 run（与 SSE 连接生命周期解耦）。
type RunRegistry struct {
	mu        sync.Mutex
	bySession map[string]string
}

func NewRunRegistry() *RunRegistry {
	return &RunRegistry{bySession: make(map[string]string)}
}

// trySet 登记在途 run；同会话已有在途 run 时返回 false（会话级并发互斥）。
// 空参数为防御分支，放行但不登记。
func (rr *RunRegistry) trySet(sessionID, requestID string) bool {
	if sessionID == "" || requestID == "" {
		return true
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if _, busy := rr.bySession[sessionID]; busy {
		return false
	}
	rr.bySession[sessionID] = requestID
	return true
}

// del 按请求比对删除：仅当映射仍指向本请求时才清除。并发下先结束的请求不得
// 误删后启动 run 的注册（否则 /api/cancel 定位不到仍存活的 run）。
func (rr *RunRegistry) del(sessionID, requestID string) {
	if sessionID == "" {
		return
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if rr.bySession[sessionID] == requestID {
		delete(rr.bySession, sessionID)
	}
}

func (rr *RunRegistry) get(sessionID string) string {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.bySession[sessionID]
}

// IsBusy 返回该会话当前是否有正在进行中的流式问答（供后台自动沉淀巡检避让）。
func (rr *RunRegistry) IsBusy(sessionID string) bool {
	if rr == nil || sessionID == "" {
		return false
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	_, busy := rr.bySession[sessionID]
	return busy
}

func imageSource(im ImageInput) string {
	if im.URL != "" {
		return im.URL
	}
	return im.DataURL
}

// validateImage 校验单图：URL 仅放行 http/https（防借 url 字段偷塞 base64 或 SSRF）；
// base64 形态校验 mime/大小，URL 形态因远端无法预检而跳过。
func validateImage(im ImageInput) error {
	if u := im.URL; u != "" {
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("图片链接仅支持 http/https 地址")
		}
		return nil
	}
	allowedMime := map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true}
	if !allowedMime[im.Mime] {
		return fmt.Errorf("图片格式不支持（仅 png/jpeg/webp）")
	}
	if len(im.DataURL) > 20*1024*1024 {
		return fmt.Errorf("单张图片过大（≤ 20MB）")
	}
	return nil
}

// maxImagesPayloadBytes 单次请求图片总大小上限（32MiB；URL 形态仅按地址长度近似计入）。
const maxImagesPayloadBytes = 32 * 1024 * 1024

// validateImageBudget 校验图片数量上限（≤9 张）与总大小上限（≤32MiB）。
func validateImageBudget(images []ImageInput) error {
	if len(images) > 9 {
		return fmt.Errorf("图片数量过多（最多 9 张）")
	}
	total := 0
	for _, im := range images {
		total += len(im.DataURL) + len(im.URL)
	}
	if total > maxImagesPayloadBytes {
		return fmt.Errorf("图片总大小超限（≤ 32MB），请删除部分图片后重试")
	}
	return nil
}

// maxTrackedAssocScopes assocTracker 最多追踪的 (session, scope) 数量，防内存无限增长。
const maxTrackedAssocScopes = 256

// assocTracker 按 (sessionId, filterKey) 记录已向 UI 下发过的关联知识 itemId，
// 避免同一篇文章内连续追问或点击比较后反复弹出同一张关联卡片。
// 仅过滤 SSE associations 卡片，不影响 Prompt 侧 <prior_knowledge> 注入。
type assocTracker struct {
	mu   sync.Mutex
	seen map[string]map[string]struct{}
}

func newAssocTracker() *assocTracker {
	return &assocTracker{seen: make(map[string]map[string]struct{})}
}

func (t *assocTracker) filterUnseen(sessionID, filterKey string, res KnowledgeRetrievalResult) KnowledgeRetrievalResult {
	if len(res.Candidates) == 0 || sessionID == "" {
		return res
	}
	key := sessionID + "\x00" + filterKey
	t.mu.Lock()
	defer t.mu.Unlock()
	bucket, ok := t.seen[key]
	if !ok {
		if len(t.seen) >= maxTrackedAssocScopes {
			clear(t.seen)
		}
		bucket = make(map[string]struct{})
		t.seen[key] = bucket
	}
	unseen := make([]*knowledge.RetrievalCandidate, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		if c == nil || c.ItemID == "" {
			continue
		}
		if _, dup := bucket[c.ItemID]; dup {
			continue
		}
		bucket[c.ItemID] = struct{}{}
		unseen = append(unseen, c)
	}
	res.Candidates = unseen
	return res
}

// AskHandler 处理 POST /api/ask：组装调用入参、运行 agent 并将流式事件以 SSE 推送给客户端。
// 运行时依赖（SessionSvc/Prompt/WSFn/Knowledge/ProfilePath/MemoryGate）统一经 deps 注入。
func AskHandler(r runner.Runner, app, user string, reg *RunRegistry, deps InvocationDeps) http.HandlerFunc {
	sessionSvc := deps.SessionSvc
	pb := deps.Prompt
	if pb == nil {
		pb = NewPromptBuilder("")
		deps.Prompt = pb
	}
	assocSeen := newAssocTracker()
	return func(w http.ResponseWriter, req *http.Request) {
		// CORS 响应头（OPTIONS 预检与方法校验由路由层承担，见 bridge.CorsPreflight 与 "POST /api/ask" 模式）
		// 在 Decode 前即声明 SSE 响应头，避免请求体解析失败或超限时以 text/plain 返回导致扩展端解析异常。
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		flusher, _ := w.(http.Flusher)

		var body InvocationInput
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			writeSSE(w, map[string]any{"type": "error", "message": "请求体解析失败: " + err.Error()})
			return
		}

		// 根 span 贯穿整轮问答：覆盖多模态校验 → 组装（PrepareInvocation，ctx 贯通
		// 框架埋点）→ runner（gen_ai.* 子 span 挂其下成树）→ SSE drain（含完成
		// 事件落库）。defer End 实际触发于 handler 返回，即落库完成后。
		ctx, span := otel.Tracer("absorb/chat").Start(req.Context(), "ask")
		defer span.End()
		span.SetAttributes(
			attribute.String("app_name", app),
			attribute.String("user_id", user),
			attribute.String("question", truncateRunes(body.Question, 2000)),
			attribute.Bool("has_selection", body.Context != nil && strings.TrimSpace(body.Context.Text) != ""),
		)
		if body.Page != nil {
			span.SetAttributes(attribute.String("scope_url", body.Page.URL))
		}

		// 多模态前置校验（仅携带图片时）：数量 / 格式 / 大小 / 模型视觉能力。
		// 不在此预检 GLM——GLM 端点会返回 1210，由下方模型调用错误统一提示。
		if len(body.Images) > 0 {
			if err := validateImageBudget(body.Images); err != nil {
				span.SetStatus(codes.Error, err.Error())
				writeSSE(w, map[string]any{"type": "error", "message": err.Error()})
				return
			}
			for _, im := range body.Images {
				if err := validateImage(im); err != nil {
					span.SetStatus(codes.Error, err.Error())
					writeSSE(w, map[string]any{"type": "error", "message": err.Error()})
					return
				}
			}
			mc, merr := sessionSvc.GetDefaultModelConfig(ctx, app)
			if merr != nil {
				span.SetStatus(codes.Error, merr.Error())
				writeSSE(w, map[string]any{"type": "error", "message": "读取模型配置失败: " + merr.Error()})
				return
			}
			if mc != nil && !mc.ImageSupport {
				span.SetStatus(codes.Error, "model has no image support")
				writeSSE(w, map[string]any{"type": "error", "message": "当前模型不支持图片输入，请切换到支持视觉的模型后重试"})
				return
			}
		}

		sessionID := body.SessionID
		if sessionID == "" {
			sessionID = uuid.NewString()
		}
		// 会话事件先于组装发出（扩展后续多轮带 sessionId）；组装失败时错误仍带会话上下文
		writeSSE(w, map[string]any{"type": "session", "sessionId": sessionID})
		if flusher != nil {
			flusher.Flush()
		}

		// 错误归一化所需的模型上下文；取不到时走通用回退层（主循环与恢复轮共用）
		appCtx := errs.ModelContext{}
		if mc, merr := sessionSvc.GetDefaultModelConfig(ctx, app); merr == nil && mc != nil {
			appCtx = errs.ModelContext{Provider: mc.Provider, ModelID: mc.ModelID, DisplayName: mc.DisplayName}
		}

		// 会话末事件悬挂 tool_calls 时先执行恢复轮补齐工具调用；返回 true 表示本轮已终结。
		if resumeIfDangling(ctx, r, sessionSvc, app, user, sessionID, body.Question, reg,
			&sseEnv{w: w, flusher: flusher, span: span, appCtx: appCtx}) {
			return
		}

		// 先抢占会话锁再执行 PrepareInvocation（其中会写 scope_urls/page_texts 并调 OKF 路由），
		// 防止同会话并发第二请求在尚未被拒前就改写共享状态。
		requestID := uuid.NewString()
		if !reg.trySet(sessionID, requestID) {
			span.SetStatus(codes.Error, "session busy")
			writeSSE(w, map[string]any{"type": "error", "message": "上一轮回答仍在生成，请等待完成或先停止后再提问"})
			return
		}
		defer reg.del(sessionID, requestID)

		// 组装 runner 入参（传 span 贯通的 ctx，使框架 gen_ai.* 子 span 挂在根 span 下）。
		body.SessionID = sessionID
		body.RequestID = requestID
		prep, perr := PrepareInvocation(ctx, app, user, body, deps)
		if perr != nil {
			span.SetStatus(codes.Error, perr.Error())
			writeSSE(w, map[string]any{"type": "error", "message": perr.Error()})
			return
		}
		span.SetAttributes(
			attribute.String("request_id", prep.RequestID),
			attribute.String("session_id", prep.SessionID),
		)

		eventChan, err := r.Run(prep.RunCtx, user, prep.SessionID, prep.Message, prep.RunOpts...)
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			writeSSE(w, map[string]any{"type": "error", "message": "agent 启动失败: " + err.Error()})
			return
		}

		// ask_user 挂起时不能立即 Cancel：工具结果事件可能尚未落库，取消会留下悬挂
		// tool_calls，导致该会话后续请求被模型端 400 拒绝。故交由 streamRun 静默丢弃后续输出并全程 drain。
		streamRun(eventChan, &sseEnv{w: w, flusher: flusher, span: span, appCtx: appCtx}, streamConfig{
			Phase:           "ask",
			SessionID:       sessionID,
			RequestID:       requestID,
			PromptID:        pb.ID(),
			EmitPendingCard: true,
			EmitDone:        true,
			BeforeDone: func() {
				filtered := assocSeen.filterUnseen(prep.SessionID, prep.FilterKey, prep.KnowledgeResult)
				emitAssociations(filtered, requestID, w, flusher)
			},
		})
	}
}

// finishReason 安全取出 *string 类型的 finish_reason（nil 视为空串）。
func finishReason(fr *string) string {
	if fr == nil {
		return ""
	}
	return *fr
}

// truncateRunes rune 安全截断（span 属性与 Prompt 知识块的字段截断共用）。
func truncateRunes(s string, n int) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) <= n {
		return string(rs)
	}
	return string(rs[:n])
}

// emitAssociations 下发 associations SSE 事件；无候选时静默跳过。
func emitAssociations(res KnowledgeRetrievalResult, requestID string, w http.ResponseWriter, flusher http.Flusher) {
	if len(res.Candidates) == 0 {
		return
	}
	writeSSE(w, map[string]any{
		"type": "associations", "requestId": requestID,
		"kind": string(res.Kind), "candidates": res.Candidates,
	})
	if flusher != nil {
		flusher.Flush()
	}
}

func writeSSE(w http.ResponseWriter, data any) {
	b, _ := json.Marshal(data)
	fmt.Fprintf(w, "data: %s\n\n", b)
}

// forwardDelta 流式增量转发：思考与正文互斥（思考阶段 ReasoningContent 有值/
// Content 空，回答阶段反之），逐块写出并 flush。
func forwardDelta(w http.ResponseWriter, flusher http.Flusher, c model.Choice) {
	if rc := c.Delta.ReasoningContent; rc != "" {
		writeSSE(w, map[string]any{"type": "reasoning", "content": rc})
		if flusher != nil {
			flusher.Flush()
		}
	}
	if content := c.Delta.Content; content != "" {
		writeSSE(w, map[string]any{"type": "token", "content": content})
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// emitModelErr 模型错误的统一出口：错误归一化 → span 标记 → SSE 下发。
// 返回归一化错误，供调用方落各自口径的技术日志（含原始厂商码）与补挂
// error.code span 属性；问答/续答/恢复三条链路共用。
func emitModelErr(w http.ResponseWriter, flusher http.Flusher, span trace.Span, evtErr *model.ResponseError, appCtx errs.ModelContext) *errs.Norm {
	norm := errs.FromModel(evtErr, appCtx)
	if span != nil {
		span.SetStatus(codes.Error, norm.Message)
	}
	writeSSE(w, map[string]any{"type": "error", "code": string(norm.Code), "message": norm.Message})
	if flusher != nil {
		flusher.Flush()
	}
	return norm
}

// writeJSON 写普通 JSON 响应（非 SSE，用于 /api/cancel）
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// CancelHandler 处理 /api/cancel：按 sessionId 定位当前 run 并中断。
// 与 SSE 连接生命周期解耦——主动停止不依赖 abort/断连,而是显式取消请求。
// r.Run 已开启 WithDetachedCancel(true),run 不继承 req.Context 取消信号,
// 但 managed.Cancel(requestID) 触发的 run 级 execCancel 仍然生效,可正常停止。
func CancelHandler(r runner.Runner, reg *RunRegistry) http.HandlerFunc {
	managed, ok := r.(runner.ManagedRunner)
	if !ok {
		return func(w http.ResponseWriter, req *http.Request) {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 1, "message": "runner does not support cancel"})
		}
	}
	return func(w http.ResponseWriter, req *http.Request) {
		// CORS 响应头（OPTIONS 预检与方法校验由路由层承担）
		var body struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "请求体解析失败: " + err.Error()})
			return
		}
		requestID := reg.get(body.SessionID)
		if requestID == "" {
			writeJSON(w, http.StatusOK, map[string]any{"code": 0, "canceled": false})
			return
		}
		if !managed.Cancel(requestID) {
			// 命中了 registry 但 Cancel 未找到对应 run（可能刚好结束），按无事发生返回
			reg.del(body.SessionID, requestID)
			writeJSON(w, http.StatusOK, map[string]any{"code": 0, "canceled": false})
			return
		}
		log.Infof("[Absorb] run cancel requested (session=%s requestID=%s)", body.SessionID, requestID)
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "canceled": true})
	}
}
