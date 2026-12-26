package storage

import (
	"context"
	"encoding/json"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/event"
)

// TurnMetaKey 是 event.Event.Extensions 中承载干净用户输入元数据的稳定命名空间键。
// trpc-agent-go 的模型请求处理器（ContentRequestProcessor）不读取 Extensions，
// 因此挂载本元数据不影响主问答 Prompt 与 Prompt Prefix Caching。
const TurnMetaKey = "absorb.turn_meta"

// TurnMeta 问答轮次的干净用户输入契约（跨领域显式接口）：
// 由 chat 层随 runCtx 透传，在 AppendEvent 落库 user 事件时写入 evt.Extensions[TurnMetaKey]；
// knowledge/AutoAbsorber 直接读取此结构，不再依赖正则反解 Prompt XML 模板。
type TurnMeta struct {
	Question  string   `json:"question"`
	Quotes    []string `json:"quotes,omitempty"`
	PageTitle string   `json:"pageTitle,omitempty"`
	PageURL   string   `json:"pageUrl,omitempty"`
	Kind      string   `json:"kind,omitempty"` // ""=常规提问, "ask_user_answer"=HITL 续答
}

type turnMetaCtxKey struct{}

// WithTurnMeta 将本轮干净用户输入元数据附着到 ctx（供 AppendEvent 落库 user 事件时提取）。
func WithTurnMeta(ctx context.Context, meta TurnMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, turnMetaCtxKey{}, meta)
}

// TurnMetaFromContext 从 ctx 读取本轮 TurnMeta；缺失或问题为空时返回 false。
func TurnMetaFromContext(ctx context.Context) (TurnMeta, bool) {
	if ctx == nil {
		return TurnMeta{}, false
	}
	meta, ok := ctx.Value(turnMetaCtxKey{}).(TurnMeta)
	if !ok {
		return TurnMeta{}, false
	}
	meta.Question = strings.TrimSpace(meta.Question)
	if meta.Question == "" && len(meta.Quotes) == 0 {
		return TurnMeta{}, false
	}
	return meta, true
}

// AttachTurnMeta 返回携带 TurnMeta 的事件浅拷贝（不原地改写调用方的 evt 与 Extensions map）。
func AttachTurnMeta(evt *event.Event, meta TurnMeta) *event.Event {
	if evt == nil {
		return nil
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return evt
	}
	cp := *evt
	ext := make(map[string]json.RawMessage, len(evt.Extensions)+1)
	for k, v := range evt.Extensions {
		ext[k] = v
	}
	ext[TurnMetaKey] = raw
	cp.Extensions = ext
	return &cp
}

// ReadEventTurnMeta 从持久化事件的 Extensions 中解析 TurnMeta；不存在或解析失败返回 false。
func ReadEventTurnMeta(evt *event.Event) (TurnMeta, bool) {
	if evt == nil || len(evt.Extensions) == 0 {
		return TurnMeta{}, false
	}
	raw, ok := evt.Extensions[TurnMetaKey]
	if !ok || len(raw) == 0 {
		return TurnMeta{}, false
	}
	var meta TurnMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return TurnMeta{}, false
	}
	meta.Question = strings.TrimSpace(meta.Question)
	meta.PageTitle = strings.TrimSpace(meta.PageTitle)
	meta.PageURL = strings.TrimSpace(meta.PageURL)
	if meta.Question == "" && len(meta.Quotes) == 0 {
		return TurnMeta{}, false
	}
	return meta, true
}
