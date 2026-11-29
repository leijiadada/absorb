package chat

// ask_user 系 pending 工具结果的公共处理：drain 检测、卡片帧下发、会话回读。
// 检测按结果形状（ParsePending）不按工具名——ask_user（kind=clarify）等 LongRunning
// 工具的 pending 走同一套拦截/续答/前端卡片链路；kind=confirm 标签保留但暂无消费方
//（方向调整：发布/提交按钮由用户在网页上亲手点击，agent 不再代发布）。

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

// findPendingByTicket 会话回读：倒序找 ticket_id 匹配的 pending 工具结果事件。
// 事件形状与 drain 侧同源（Response.Choices[0].Message，HasDanglingToolCall 同口径）。
// 返回 pending 内容与 answered 标记——其后已存在该 ticket 的 answered/skipped 更新
// 消息时 answered 为 true，调用方据此拒绝重复续答（防同一 ticket 重放）。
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
		p := askuser.ParsePending(evt.Response.Choices[0].Message.Content)
		if p == nil || p.TicketID != ticketID {
			continue
		}
		for j := i + 1; j < len(sess.Events); j++ {
			if isTicketUpdate(sess.Events[j], ticketID) {
				return p, true
			}
		}
		return p, false
	}
	return nil, false
}

// isTicketUpdate 判断事件是否为该 ticket 的 answered/skipped 更新消息
// （user role，回答经 /api/ask/answer 组装后作为 user message 落库）。
func isTicketUpdate(evt event.Event, ticketID string) bool {
	if evt.Response == nil || len(evt.Response.Choices) == 0 {
		return false
	}
	msg := evt.Response.Choices[0].Message
	if msg.Role != model.RoleUser {
		return false
	}
	var upd struct {
		Status   string `json:"status"`
		TicketID string `json:"ticket_id"`
	}
	if err := json.Unmarshal([]byte(msg.Content), &upd); err != nil {
		return false
	}
	return upd.TicketID == ticketID &&
		(upd.Status == askuser.StatusAnswered || upd.Status == askuser.StatusSkipped)
}
