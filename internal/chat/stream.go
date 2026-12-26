package chat

import (
	"go.opentelemetry.io/otel/attribute"
	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"

	askuser "absorb-agent/tool/askuser"

	"absorb-agent/internal/errs"
	"absorb-agent/internal/log"
	"absorb-agent/internal/telemetry/tokentracker"
)

// streamConfig 统一 SSE 事件泵的轮次差异化配置。
type streamConfig struct {
	Phase             string // "ask" | "answer" | "resume"
	SessionID         string
	RequestID         string
	PromptID          string // 非空时在 debug 日志记录完整回答文本
	EmitPendingCard   bool   // 命中 ask_user pending 时是否下发卡片帧
	PendingAttrPrefix string // span 属性前缀，空值默认 "ask_user"（answer 续答用 "chain"）
	EmitDone          bool   // 终帧/挂起收尾时是否由泵下发 done（resumePhase 为 false）
	EmitDoneOnEOF     bool   // 无终帧且无错/无 pending 时是否在流关闭兜底发 done
	BeforeDone        func() // 正常终帧下发 done 前的钩子（如 associations）
}

// streamResult 事件泵消费完成后的语义结果。
type streamResult struct {
	Pending  *askuser.PendingOutput
	HadError bool
	SentDone bool
}

// streamRun 消费单轮 runner 事件流并向 SSE 推流。
// 全程 drain 至 channel 关闭（包括出错或已发 done 后），防止 runner 在落库完成事件时因
// 上游取消而失败或 goroutine 泄漏；ask_user 挂起后静默丢弃后续输出与收尾期异常。
func streamRun(eventChan <-chan *event.Event, env *sseEnv, cfg streamConfig) streamResult {
	prefix := cfg.PendingAttrPrefix
	if prefix == "" {
		prefix = "ask_user"
	}
	p := &streamPump{env: env, cfg: cfg, pendingPrefix: prefix}

	for evt := range eventChan {
		if evt == nil {
			continue
		}
		if evt.Error != nil {
			p.handleError(evt.Error)
			continue
		}
		if p.res.Pending != nil {
			continue
		}
		if evt.Response != nil && len(evt.Response.Choices) > 0 {
			p.handleChoice(evt.Response.Choices[0])
		}
		if p.res.Pending == nil && !p.res.SentDone && evt.IsFinalResponse() {
			p.handleFinal(evt.Response)
		}
	}
	p.finish()
	return p.res
}

type streamPump struct {
	env           *sseEnv
	cfg           streamConfig
	pendingPrefix string
	res           streamResult
}

func (p *streamPump) handleError(evtErr *model.ResponseError) {
	// 提问挂起后的收尾期异常不外显，避免破坏已下发的卡片交互。
	if p.res.Pending != nil || p.res.HadError {
		return
	}
	norm := emitModelErr(p.env.w, p.env.flusher, p.env.span, evtErr, p.env.appCtx)
	if p.env.span != nil && norm.Code != "" {
		p.env.span.SetAttributes(attribute.String("error.code", string(norm.Code)))
	}
	rawCode := ""
	if evtErr.Code != nil {
		rawCode = *evtErr.Code
	}
	log.Errorf("[Absorb] %s model error | provider=%s code=%s session=%s raw_code=%v raw_msg=%q",
		p.cfg.Phase, p.env.appCtx.Provider, norm.Code, p.cfg.SessionID, rawCode, evtErr.Message)
	p.res.HadError = true
}

func (p *streamPump) handleChoice(c model.Choice) {
	if p.res.HadError {
		return
	}
	if pending := detectPendingAsk(c); pending != nil {
		p.onPending(pending)
		return
	}
	// content_filter/length 等异常在 HTTP 200 流里通过 finish_reason 承载，不会进入 evt.Error。
	if fr := finishReason(c.FinishReason); fr != "" {
		if norm := errs.FromFinishReason(fr); norm != nil {
			log.Errorf("[Absorb] %s stream finish_reason=%s | provider=%s model=%s session=%s code=%s",
				p.cfg.Phase, fr, p.env.appCtx.Provider, p.env.appCtx.ModelID, p.cfg.SessionID, norm.Code)
			if p.env.span != nil && norm.Code != "" {
				p.env.span.SetAttributes(attribute.String("error.code", string(norm.Code)))
			}
			writeSSE(p.env.w, map[string]any{"type": "error", "code": string(norm.Code), "message": norm.Message})
			p.flush()
			p.res.HadError = true
		}
	}
	forwardDelta(p.env.w, p.env.flusher, c)
}

func (p *streamPump) onPending(pending *askuser.PendingOutput) {
	p.res.Pending = pending
	if p.env.span != nil {
		p.env.span.SetAttributes(
			attribute.String(p.pendingPrefix+"_ticket", pending.TicketID),
			attribute.Int(p.pendingPrefix+"_questions", len(pending.Questions)),
		)
	}
	if p.cfg.EmitPendingCard {
		log.Infof("[Absorb] %s ask_user pending (session=%s ticket=%s questions=%d)",
			p.cfg.Phase, p.cfg.SessionID, pending.TicketID, len(pending.Questions))
		emitAskCard(p.env.w, p.env.flusher, pending, p.cfg.RequestID)
		return
	}
	log.Infof("[Absorb] %s pending swallowed (session=%s ticket=%s)",
		p.cfg.Phase, p.cfg.SessionID, pending.TicketID)
}

func (p *streamPump) handleFinal(resp *model.Response) {
	if resp != nil {
		if p.cfg.PromptID != "" && len(resp.Choices) > 0 {
			if content := resp.Choices[0].Message.Content; content != "" {
				log.Debugf("[Absorb] [%s] LLM answer:\n%s\n---", p.cfg.PromptID, content)
			}
		}
		if u := resp.Usage; u.TotalTokens > 0 {
			log.Debugf("[Absorb] [%s] token usage: prompt=%d completion=%d reasoning=%d total=%d",
				p.cfg.Phase, u.PromptTokens, u.CompletionTokens,
				u.CompletionTokensDetails.ReasoningTokens, u.TotalTokens)
			tokentracker.Track(tokentracker.KindChat, p.env.appCtx.ModelID, tokentracker.Usage{
				PromptTokens:     u.PromptTokens,
				CompletionTokens: u.CompletionTokens,
				ReasoningTokens:  u.CompletionTokensDetails.ReasoningTokens,
				TotalTokens:      u.TotalTokens,
				CachedTokens:     u.PromptTokensDetails.CachedTokens,
			})
		}
	}
	if p.res.HadError {
		p.res.SentDone = true
		return
	}
	if p.cfg.EmitDone {
		if p.cfg.BeforeDone != nil {
			p.cfg.BeforeDone()
		}
		writeSSE(p.env.w, map[string]any{"done": true, "requestId": p.cfg.RequestID})
		p.flush()
		p.res.SentDone = true
	}
}

func (p *streamPump) finish() {
	if !p.cfg.EmitDone || p.res.HadError || p.res.SentDone {
		return
	}
	if p.res.Pending != nil {
		writeSSE(p.env.w, map[string]any{"done": true, "requestId": p.cfg.RequestID, "pending": true})
		p.flush()
		p.res.SentDone = true
		return
	}
	if p.cfg.EmitDoneOnEOF {
		writeSSE(p.env.w, map[string]any{"done": true, "requestId": p.cfg.RequestID})
		p.flush()
		p.res.SentDone = true
	}
}

func (p *streamPump) flush() {
	if p.env.flusher != nil {
		p.env.flusher.Flush()
	}
}
