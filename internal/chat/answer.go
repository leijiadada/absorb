package chat

// /api/ask/answer：ask_user 系 pending 提问的用户回答端点（官方 Human-in-the-Loop 范式）。
// 用户回答组装成更新 JSON（tool/askuser.BuildAnswerUpdate）作为新 user message
// 发起续答 run；会话历史中已有 pending 工具结果，序列合法，模型据此继续回答。
// 流式语义与 /api/ask 一致（token/reasoning/done），前端把续答渲染进同一气泡。
// 续答轮模型再次提问（连环追问）时 drain 同样拦截并下发卡片帧，done 带 pending:true，
// 前端据此循环弹卡；连环轮次由前端循环与提示词约束，服务端不记账。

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
func AnswerHandler(r runner.Runner, ps PromptStrategy, sessionSvc *store.SessionService, app, user string, reg *RunRegistry) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// CORS 响应头（OPTIONS 预检由路由层注册）
		w.Header().Set("Access-Control-Allow-Origin", "*")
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
		// L1 校验：会话不存在/已清理时不开续答（与知识保存的来源校验同口径）。
		// GetSession 对不存在 key 会自动建空会话，空事件序列同样判缺失。
		key := session.Key{AppName: app, UserID: user, SessionID: body.SessionID}
		sess, gerr := sessionSvc.GetSession(ctx, key)
		if gerr != nil || sess == nil || len(sess.Events) == 0 {
			log.Warnf("[Absorb] answer session missing (session=%s): %v", body.SessionID, gerr)
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 1, "message": "会话不存在或已清理，无法继续回答"})
			return
		}

		// 回读 pending：ticket 匹配 + 未重复回答（按形状不按工具名，confirm 类同链路）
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

		// scope 继承：pending 提问归属页面的 scope，事件过滤键与问答链路同源
		scopeURL, _ := sessionSvc.RecentPageURL(ctx, app, user, body.SessionID)
		filterKey := store.ScopeID(scopeURL)
		if filterKey == "" {
			filterKey = kind.ScopeGeneral
		}

		ctx, span := otel.Tracer("absorb/chat").Start(ctx, "ask.answer")
		defer span.End()
		requestID := uuid.NewString()
		if !reg.trySet(body.SessionID, requestID) {
			writeJSON(w, http.StatusConflict, map[string]any{"code": 1, "message": "上一轮回答仍在生成，请等待完成后再提交回答"})
			return
		}
		defer reg.del(body.SessionID, requestID)
		span.SetAttributes(
			attribute.String("request_id", requestID),
			attribute.String("session_id", body.SessionID),
			attribute.String("filter_key", filterKey),
			attribute.String("ask_user_ticket", pending.TicketID),
			attribute.Int("ask_user_questions", len(pending.Questions)),
		)

		// 工具运行态注入（与 resume.go 同口径）：续答轮可能继续调 read_page /
		// search_document / recall_history，缺注入会让工具状态为空。
		// 恢复轮无 documentId 上下文，docScope=nil = 租户内全部已索引文档。
		pageText, perr := sessionSvc.LoadPageText(ctx, app, user, body.SessionID, filterKey)
		if perr != nil {
			log.Warnf("[Absorb] answer load page cache failed (session=%s): %v", body.SessionID, perr)
		}
		runCtx := injectToolState(ctx, sessionSvc, app, user, body.SessionID, filterKey, pageText, nil)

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

		// 更新 JSON 回执由提示词约束为内部回执（禁止复述），本端点不对其做流式过滤；
		// 挂起语义与 /api/ask 一致（pending 后静默丢弃，连环追问下发新卡片帧）
		var pendingAsk *askuser.PendingOutput
		sentDone := false
		for evt := range eventChan {
			if evt.Error != nil {
				// 提问挂起后的收尾期异常：不外显（ack 阶段出错无用户可见损失）
				if pendingAsk != nil {
					continue
				}
				norm := emitModelErr(w, flusher, span, evt.Error, appCtx)
				log.Errorf("[Absorb] answer model error | provider=%s code=%s session=%s",
					appCtx.Provider, norm.Code, body.SessionID)
				return
			}
			if evt.Response != nil && len(evt.Response.Choices) > 0 {
				c := evt.Response.Choices[0]
				if pendingAsk == nil {
					if p := detectPendingAsk(c); p != nil {
						pendingAsk = p
						span.SetAttributes(
							attribute.String("chain_ticket", p.TicketID),
							attribute.Int("chain_questions", len(p.Questions)),
						)
						log.Infof("[Absorb] answer chained pending (session=%s ticket=%s questions=%d)",
							body.SessionID, p.TicketID, len(p.Questions))
						emitAskCard(w, flusher, p, requestID)
						continue
					}
				}
				if pendingAsk != nil {
					// 提问挂起后模型可能仍在生成收尾内容：不出卡片不外显，静默丢弃
					continue
				}
				forwardDelta(w, flusher, c)
			}
			if pendingAsk == nil && !sentDone && evt.IsFinalResponse() {
				writeSSE(w, map[string]any{"done": true, "requestId": requestID})
				if flusher != nil {
					flusher.Flush()
				}
				sentDone = true
				// 不 break：继续 drain 到 runner 完成事件落库并关闭 channel
			}
		}
		if !sentDone {
			done := map[string]any{"done": true, "requestId": requestID}
			if pendingAsk != nil {
				// 连环提问收尾：done 带 pending 标记，前端据此继续弹卡
				done["pending"] = true
			}
			writeSSE(w, done)
			if flusher != nil {
				flusher.Flush()
			}
		}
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
