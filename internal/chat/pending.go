package chat

// ask_user 挂起工具结果的公共处理：drain 检测、卡片帧下发与会话回读。
// 检测按结果形状（ParsePending）而非工具名匹配。

import (
	"encoding/json"
	"net/http"

	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	askuser "absorb-agent/tool/askuser"
)

// detectPendingAsk 判断单个 choice 是否为 pending 工具结果：role=tool 且 content
// 可解析出 pending 提问。命中返回提问内容，否则返回 nil。
func detectPendingAsk(c model.Choice) *askuser.PendingOutput {
	if c.Message.Role != model.RoleTool || c.Message.Content == "" {
		return nil
	}
	return askuser.ParsePending(c.Message.Content)
}

// emitAskCard 下发 ask_user 卡片帧（题干/选项/kind 随帧透传）并 flush。
func emitAskCard(w http.ResponseWriter, flusher http.Flusher, p *askuser.PendingOutput, requestID string) {
	qs := make([]map[string]any, 0, len(p.Questions))
	for _, q := range p.Questions {
		qs = append(qs, map[string]any{"id": q.ID, "question": q.Question, "options": q.Options})
	}
	writeSSE(w, map[string]any{
		"type":      "ask_user",
		"ticketId":  p.TicketID,
		"kind":      p.Kind,
		"requestId": requestID,
		"questions": qs,
	})
	if flusher != nil {
		flusher.Flush()
	}
}

// findPendingByTicket 倒序查找 ticket_id 匹配的 pending 工具结果事件。
// 遍历事件中全部 Choices（兼容单事件多工具并发结果），仅匹配 role=tool 的 pending 输出。
// 若其后已存在该 ticket 的 answered/skipped 更新消息，answered 返回 true（防重放）。
func findPendingByTicket(sess *session.Session, ticketID string) (*askuser.PendingOutput, bool) {
	if sess == nil || ticketID == "" {
		return nil, false
	}
	sess.EventMu.RLock()
	defer sess.EventMu.RUnlock()
	for i := len(sess.Events) - 1; i >= 0; i-- {
		evt := sess.Events[i]
		if evt.Response == nil || len(evt.Response.Choices) == 0 {
			continue
		}
		var matched *askuser.PendingOutput
		for _, c := range evt.Response.Choices {
			p := detectPendingAsk(c)
			if p != nil && p.TicketID == ticketID {
				matched = p
				break
			}
		}
		if matched == nil {
			continue
		}
		for j := i + 1; j < len(sess.Events); j++ {
			if isTicketUpdate(sess.Events[j], ticketID) {
				return matched, true
			}
		}
		return matched, false
	}
	return nil, false
}

// isTicketUpdate 判断事件是否为该 ticket 的 answered/skipped 更新消息
// （user role，回答经 /api/ask/answer 组装后作为 user message 落库）。
func isTicketUpdate(evt event.Event, ticketID string) bool {
	if evt.Response == nil || len(evt.Response.Choices) == 0 {
		return false
	}
	for _, c := range evt.Response.Choices {
		msg := c.Message
		if msg.Role != model.RoleUser {
			continue
		}
		var upd struct {
			Status   string `json:"status"`
			TicketID string `json:"ticket_id"`
		}
		if err := json.Unmarshal([]byte(msg.Content), &upd); err != nil {
			continue
		}
		if upd.TicketID == ticketID &&
			(upd.Status == askuser.StatusAnswered || upd.Status == askuser.StatusSkipped) {
			return true
		}
	}
	return false
}
