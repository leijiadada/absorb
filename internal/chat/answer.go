package chat

// /api/ask/answer：ask_user 挂起提问的用户续答端点（Human-in-the-Loop）。
// 将用户回答组装为更新 JSON 作为新 user message 发起续答 run，续答轮再次提问时同样下发卡片帧。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"trpc.group/trpc-go/trpc-agent-go/agent"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/runner"
	"trpc.group/trpc-go/trpc-agent-go/session"

	askuser "absorb-agent/tool/askuser"

	"absorb-agent/internal/errs"
	"absorb-agent/internal/kind"
	"absorb-agent/internal/log"
	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
)

// answerInput 回答请求里的一条答案：questionId 对齐 pending 编号（q1..qn）。
type answerInput struct {
	QuestionID string `json:"questionId"`
	Answer     string `json:"answer"`
}

// answerRequest /api/ask/answer 请求体。
type answerRequest struct {
	SessionID string        `json:"sessionId"`
	TicketID  string        `json:"ticketId"`
	Answers   []answerInput `json:"answers"`
}

// AnswerHandler 处理 POST /api/ask/answer：body {sessionId, ticketId, answers[]}。
// 校验失败返回 JSON 错误（400）；run 启动后走 SSE（token/reasoning/ask_user/done）。
func AnswerHandler(r runner.Runner, sessionSvc *store.SessionService, app, user string, reg *RunRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// CORS 响应头（OPTIONS 预检由路由层注册）
		var body answerRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "请求体解析失败: " + err.Error()})
			return
		}
		if strings.TrimSpace(body.SessionID) == "" || strings.TrimSpace(body.TicketID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "sessionId 与 ticketId 不能为空"})
			return
		}
		if len(body.Answers) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "answers 不能为空"})
			return
		}

		ctx := req.Context()
		ctx, span := otel.Tracer("absorb/chat").Start(ctx, "ask.answer")
		defer span.End()

		// 先抢占会话锁，再回读 pending 与判重，防止同一 ticket 并发双提交同时通过 answered==false 校验。
		requestID := uuid.NewString()
		if !reg.trySet(body.SessionID, requestID) {
			writeJSON(w, http.StatusConflict, map[string]any{"code": 1, "message": "上一轮回答仍在生成，请等待完成后再提交回答"})
			return
		}
		defer reg.del(body.SessionID, requestID)

		// GetSession 对不存在的 key 会自动建空会话，故空事件序列同样视为会话缺失。
		key := session.Key{AppName: app, UserID: user, SessionID: body.SessionID}
		sess, gerr := sessionSvc.GetSession(ctx, key)
		if gerr != nil || sess == nil || len(sess.Events) == 0 {
			log.Warnf("[Absorb] answer session missing (session=%s): %v", body.SessionID, gerr)
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "会话不存在或已清理，无法继续回答"})
			return
		}

		// 回读 pending 并校验未重复回答
		pending, answered := findPendingByTicket(sess, body.TicketID)
		if pending == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "提问不存在或已失效"})
			return
		}
		if answered {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "该提问已回答"})
			return
		}
		answers, aerr := buildAnswers(pending, body.Answers)
		if aerr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": aerr.Error()})
			return
		}

		// 继承当前会话最近的页面 scope
		scopeURL, _ := sessionSvc.RecentPageURL(ctx, app, user, body.SessionID)
		filterKey := store.ScopeID(scopeURL)
		if filterKey == "" {
			filterKey = kind.ScopeGeneral
		}
		span.SetAttributes(
			attribute.String("request_id", requestID),
			attribute.String("session_id", body.SessionID),
			attribute.String("filter_key", filterKey),
			attribute.String("ask_user_ticket", pending.TicketID),
			attribute.Int("ask_user_questions", len(pending.Questions)),
		)

		// 注入工具运行态；按 scopeURL 恢复单文档锚定（命中已入库文档时保住读页/页码/单文档范围）。
		pageText, perr := sessionSvc.LoadPageText(ctx, app, user, body.SessionID, filterKey)
		if perr != nil {
			log.Warnf("[Absorb] answer load page cache failed (session=%s): %v", body.SessionID, perr)
		}
		docScope := resolveDocScopeByURL(ctx, sessionSvc, app, user, scopeURL)
		runCtx := injectToolState(ctx, sessionSvc, app, user, body.SessionID, filterKey, pageText, docScope)
		runCtx = storage.WithTurnMeta(runCtx, storage.TurnMeta{
			Question: formatReadableAnswers(answers),
			PageURL:  strings.TrimSpace(scopeURL),
			Kind:     "ask_user_answer",
		})

		update := askuser.BuildAnswerUpdate(body.TicketID, answers)
		eventChan, err := r.Run(runCtx, user, body.SessionID, model.NewUserMessage(update),
			newRunOpts(requestID, agent.WithEventFilterKey(filterKey))...)
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 1, "message": "续答启动失败: " + err.Error()})
			return
		}

		// SSE 头（校验失败路径未写过头，此处才开始事件流）
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, _ := w.(http.Flusher)

		appCtx := errs.ModelContext{}
		if mc, merr := sessionSvc.GetDefaultModelConfig(ctx, app); merr == nil && mc != nil {
			appCtx = errs.ModelContext{Provider: mc.Provider, ModelID: mc.ModelID, DisplayName: mc.DisplayName}
		}

		// 续答轮使用 "chain" 前缀标记连环提问 span 属性（避免覆盖本轮已写入的 ask_user_ticket）。
		streamRun(eventChan, &sseEnv{w: w, flusher: flusher, span: span, appCtx: appCtx}, streamConfig{
			Phase:             "answer",
			SessionID:         body.SessionID,
			RequestID:         requestID,
			EmitPendingCard:   true,
			PendingAttrPrefix: "chain",
			EmitDone:          true,
			EmitDoneOnEOF:     true,
		})
	}
}

// buildAnswers 校验答案恰好覆盖 pending 的全部问题（trim 非空、questionId 不重复、
// 不多不少），并按 pending 顺序组装含题干的答案列表（更新 JSON 内题干供模型对齐）。
func buildAnswers(pending *askuser.PendingOutput, in []answerInput) ([]askuser.Answer, error) {
	valid := make(map[string]bool, len(pending.Questions))
	for _, q := range pending.Questions {
		valid[q.ID] = true
	}
	byID := make(map[string]string, len(in))
	for _, a := range in {
		ans := strings.TrimSpace(a.Answer)
		if ans == "" {
			return nil, errors.New("答案不能为空")
		}
		if !valid[a.QuestionID] {
			return nil, fmt.Errorf("问题 %s 不存在", a.QuestionID)
		}
		if _, dup := byID[a.QuestionID]; dup {
			return nil, fmt.Errorf("问题 %s 重复回答", a.QuestionID)
		}
		byID[a.QuestionID] = ans
	}
	answers := make([]askuser.Answer, 0, len(pending.Questions))
	for _, q := range pending.Questions {
		ans, ok := byID[q.ID]
		if !ok {
			return nil, errors.New("还有未回答的问题")
		}
		answers = append(answers, askuser.Answer{QuestionID: q.ID, Question: q.Question, Answer: ans})
	}
	return answers, nil
}

// formatReadableAnswers 将 ask_user 结构化回答拼为可读文本，存入 TurnMeta 供自动沉淀直接消费。
func formatReadableAnswers(answers []askuser.Answer) string {
	segs := make([]string, 0, len(answers))
	for _, a := range answers {
		ans := strings.TrimSpace(a.Answer)
		if ans == "" {
			continue
		}
		if q := strings.TrimSpace(a.Question); q != "" {
			segs = append(segs, q+"："+ans)
		} else {
			segs = append(segs, ans)
		}
	}
	if len(segs) == 0 {
		return ""
	}
	return "用户回答：" + strings.Join(segs, "；")
}
