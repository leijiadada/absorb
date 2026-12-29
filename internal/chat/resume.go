package chat

// 中断恢复：会话末事件悬挂 tool_calls 时，先执行恢复轮补齐工具调用，再按用户输入决定是否进入正常轮。
// 框架约束：WithResume 只能配空消息——真实用户消息一旦落库，末事件不再是 tool_calls，
// resume 检查必然 miss，故"补执行 + 答新题"必须拆两阶段编排。

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"trpc.group/trpc-go/trpc-agent-go/agent"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/runner"

	"absorb-agent/internal/errs"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/log"
	"absorb-agent/internal/store"
)

// sseEnv 一轮问答的 SSE 输出环境：响应写手、flusher、宿主 span 与错误归一化
// 上下文。问答主循环与恢复轮共享，避免逐参传递；恢复轮的错误标记打在自己的
// 子 span（ask.resume）上，不写 env.span。
type sseEnv struct {
	w       http.ResponseWriter
	flusher http.Flusher
	span    trace.Span
	appCtx  errs.ModelContext
}

// continueLikeReplies "继续类"输入白名单：命中 → 恢复轮续答即视为完成本轮，不再跑
// 用户问题轮（省一次 LLM 调用）。漏命中无害——恢复轮续答后，用户输入作为正常轮再跑，
// 模型面对已续答的上下文会自然收尾。大小写/标点不敏感。
var continueLikeReplies = map[string]struct{}{
	"继续": {}, "继续吧": {}, "请继续": {}, "继续说": {}, "继续讲": {},
	"接着说": {}, "接着讲": {}, "接着写": {}, "接着回答": {}, "继续生成": {},
	"继续回答": {}, "把话说完": {}, "说完": {}, "继续说下去": {},
	"continue": {}, "go on": {}, "go ahead": {}, "keep going": {}, "keepgoon": {},
}

// isContinueLike 判断用户输入是否为"继续类"：去空白与中英文标点后小写比对白名单。
func isContinueLike(question string) bool {
	norm := strings.ToLower(strings.TrimSpace(question))
	norm = strings.Trim(norm, "。．.!！?？~～，, ")
	if norm == "" {
		return true // 空输入视同"继续"（唯一安全的默认：恢复续答，不猜测新问题）
	}
	_, ok := continueLikeReplies[norm]
	return ok
}

// resumeIfDangling 中断恢复编排入口（从 AskHandler 调用）：会话末事件悬挂 tool_calls
// 时先跑恢复轮，再按用户输入决定是否继续正常轮。返回 true 表示本轮已在恢复路径内
// 终结（continue-like 完成 / 恢复失败已下发 error），调用方应直接 return。
// 检测失败按无悬挂降级：只丢恢复能力，不影响正常问答。
func resumeIfDangling(
	ctx context.Context,
	r runner.Runner,
	sessionSvc *store.SessionService,
	app, user, sessionID, question string,
	reg *RunRegistry,
	env *sseEnv,
) bool {
	dangling, derr := sessionSvc.HasDanglingToolCall(ctx, app, user, sessionID)
	if derr != nil {
		// 检测失败按无悬挂降级：正常轮仍可用，仅恢复能力缺失
		log.Warnf("[Absorb] dangling tool call check failed, skip resume (session=%s): %v", sessionID, derr)
		return false
	}
	if !dangling {
		return false
	}
	env.span.SetAttributes(attribute.Bool("resume_pending_tools", true))
	// 恢复轮可能触发 ask_user pending（补执行后模型重新提问）。卡片是否下发由输入
	// 类型决定：继续类 → 尊重提问，下发卡片并以 done(pending) 终结；新问题 → pending
	// 静默（新问题优先级高于挂起提问），照常进入正常轮，正常轮 drain 会拦截模型重新
	// 发起的提问——避免"用户的问题没送达模型、卡片却弹出来"的断链。
	continueLike := isContinueLike(question)
	reqIDA, pendingSeen := resumePhase(ctx, r, sessionSvc, app, user, sessionID, reg, env, continueLike)
	if reqIDA == "" {
		// 恢复失败：SSE error 已下发。悬挂仍在，带着残缺历史跑新问题可能 400，不降级
		return true
	}
	if pendingSeen && continueLike {
		// 恢复轮以提问挂起收尾：卡片帧已随流下发，done 带 pending 让前端进入作答流程
		writeSSE(env.w, map[string]any{"done": true, "requestId": reqIDA, "resumed": true, "pending": true})
		if env.flusher != nil {
			env.flusher.Flush()
		}
		return true
	}
	if continueLike {
		// "继续"类输入：恢复轮续答即完成本轮；requestId 随 done 下发（知识入口挂恢复轮）
		writeSSE(env.w, map[string]any{"done": true, "requestId": reqIDA, "resumed": true})
		if env.flusher != nil {
			env.flusher.Flush()
		}
		return true
	}
	// 新问题：phase 边界事件让前端开启新消息气泡，随后正常轮照旧
	writeSSE(env.w, map[string]any{"type": "phase"})
	if env.flusher != nil {
		env.flusher.Flush()
	}
	return false
}

// resumePhase 执行恢复轮：以空消息 + WithResume(true) 补执行悬挂 tool_calls 并续答。
// 返回恢复轮 requestID 与是否出现 pending；失败返回空串（SSE error 已下发），调用方不得继续正常轮
// （悬挂仍在时带残缺历史跑新问题会被模型端 400 拒绝）。
func resumePhase(
	ctx context.Context,
	r runner.Runner,
	sessionSvc *store.SessionService,
	app, user, sessionID string,
	reg *RunRegistry,
	env *sseEnv,
	emitPendingCard bool,
) (string, bool) {
	// 按会话历史继承 scope 并注入工具状态（恢复轮可能补执行 read_page / search_document / recall_history）。
	scopeURL, _ := sessionSvc.RecentPageURL(ctx, app, user, sessionID)
	filterKey := store.ScopeID(scopeURL)
	if filterKey == "" {
		filterKey = kind.ScopeGeneral
	}
	pageText, perr := sessionSvc.LoadPageText(ctx, app, user, sessionID, filterKey)
	if perr != nil {
		log.Warnf("[Absorb] resume load page cache failed (session=%s): %v", sessionID, perr)
	}
	// 按 scopeURL 恢复单文档锚定，避免 PDF 恢复轮补执行 read_pages 失败或扩大检索范围。
	docScope := resolveDocScopeByURL(ctx, sessionSvc, app, user, scopeURL)
	runCtx := injectToolState(ctx, sessionSvc, app, user, sessionID, filterKey, pageText, docScope)

	requestID := uuid.NewString()
	if !reg.trySet(sessionID, requestID) {
		// 会话忙（另一请求在途）：跳过恢复轮。不登记本请求，后续正常轮的 trySet
		// 若仍忙会以明确提示终止整轮，不会与在途 run 重叠。
		log.Warnf("[Absorb] resume skipped: session busy (session=%s)", sessionID)
		writeSSE(env.w, map[string]any{"type": "error", "message": "上一轮回答仍在生成，请等待完成或先停止后再提问"})
		if env.flusher != nil {
			env.flusher.Flush()
		}
		return "", false
	}
	defer reg.del(sessionID, requestID)

	_, span := otel.Tracer("absorb/chat").Start(ctx, "ask.resume")
	defer span.End()
	span.SetAttributes(
		attribute.String("request_id", requestID),
		attribute.String("session_id", sessionID),
		attribute.String("filter_key", filterKey),
	)

	eventChan, err := r.Run(runCtx, user, sessionID, model.Message{}, newRunOpts(requestID,
		agent.WithEventFilterKey(filterKey),
		agent.WithResume(true))...)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		log.Errorf("[Absorb] resume run start failed (session=%s): %v", sessionID, err)
		writeSSE(env.w, map[string]any{"type": "error", "message": "恢复上次中断的回答失败: " + err.Error()})
		if env.flusher != nil {
			env.flusher.Flush()
		}
		return "", false
	}

	// 恢复轮不在此下发 done（由 resumeIfDangling 按输入类型补发或切 phase），
	// 且错误/pending 属性写入本轮子 span（ask.resume），不污染外层 env.span。
	resumeEnv := &sseEnv{w: env.w, flusher: env.flusher, span: span, appCtx: env.appCtx}
	res := streamRun(eventChan, resumeEnv, streamConfig{
		Phase:           "resume",
		SessionID:       sessionID,
		RequestID:       requestID,
		EmitPendingCard: emitPendingCard,
		EmitDone:        false,
	})
	if res.HadError {
		return "", false
	}
	return requestID, res.Pending != nil
}
