package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
			// 并行工具调用返回时，trpc-agent-go 会把多个 RoleTool 响应打包在同一个
			// event 的 Choices[0..N-1] 中，必须遍历全部 choice，不能只看 Choices[0]。
			for _, c := range evt.Response.Choices {
				if p.res.Pending != nil {
					break
				}
				p.handleChoice(c, evt.Response.IsPartial)
			}
		}
		if p.res.Pending == nil && !p.res.SentDone && evt.IsFinalResponse() {
			p.handleFinal(evt.Response)
		}
	}
	p.finish()
	return p.res
}

type activeTool struct {
	name      string
	doneLabel string
	errLabel  string
	startedAt time.Time
}

type streamPump struct {
	env                 *sseEnv
	cfg                 streamConfig
	pendingPrefix       string
	res                 streamResult
	activeTools         map[string]activeTool
	emittedReasoning    bool // 本轮已流出过思考文本（供隐藏工具后的段落分隔判定）
	pendingReasoningSep bool // 隐藏工具（如 skill_load）完成后，下一段思考前插入空行分隔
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

func (p *streamPump) handleChoice(c model.Choice, isPartial bool) {
	if p.res.HadError {
		return
	}
	if !isPartial {
		if pending := detectPendingAsk(c); pending != nil {
			p.onPending(pending)
			return
		}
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
			return
		}
	}
	if !isPartial {
		p.emitToolLifecycle(c.Message)
	}
	if rc := c.Delta.ReasoningContent; rc != "" {
		if p.pendingReasoningSep {
			p.pendingReasoningSep = false
			if !strings.HasPrefix(rc, "\n") {
				c.Delta.ReasoningContent = "\n\n" + rc
			}
		}
		p.emittedReasoning = true
	}
	forwardDelta(p.env.w, p.env.flusher, c)
}

// isHiddenProcessTool 判定不需要暴露给用户的内部/专用工具：
//   - ask_user 走专属交互提问卡片；
//   - skill_*（如 skill_load）属内部排版规范加载，不展示为查阅步骤。
func isHiddenProcessTool(name string) bool {
	n := strings.TrimSpace(name)
	return n == "" || n == "ask_user" || strings.HasPrefix(n, "skill_")
}

func (p *streamPump) emitToolLifecycle(msg model.Message) {
	switch msg.Role {
	case model.RoleAssistant:
		if len(msg.ToolCalls) == 0 {
			return
		}
		for _, tc := range msg.ToolCalls {
			name := strings.TrimSpace(tc.Function.Name)
			if isHiddenProcessTool(name) {
				if name != "ask_user" && p.emittedReasoning {
					p.pendingReasoningSep = true
				}
				continue
			}
			id := strings.TrimSpace(tc.ID)
			if id == "" {
				id = fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
			}
			startLabel, doneLabel, errLabel := formatToolStepLabels(name, tc.Function.Arguments)
			if p.activeTools == nil {
				p.activeTools = make(map[string]activeTool)
			}
			p.activeTools[id] = activeTool{
				name:      name,
				doneLabel: doneLabel,
				errLabel:  errLabel,
				startedAt: time.Now(),
			}
			p.pendingReasoningSep = false
			writeSSE(p.env.w, map[string]any{
				"type":   "tool_start",
				"id":     id,
				"action": name,
				"label":  startLabel,
			})
			p.flush()
		}
	case model.RoleTool:
		id := strings.TrimSpace(msg.ToolID)
		if id == "" || p.activeTools == nil {
			return
		}
		at, ok := p.activeTools[id]
		if !ok {
			return
		}
		delete(p.activeTools, id)
		status := "ok"
		label := at.doneLabel
		if toolResultFailed(msg.Content) {
			status = "error"
			label = at.errLabel
		}
		durMs := time.Since(at.startedAt).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}
		writeSSE(p.env.w, map[string]any{
			"type":       "tool_end",
			"id":         id,
			"status":     status,
			"label":      label,
			"durationMs": durMs,
		})
		p.flush()
	}
}

// flushRemainingTools 兜底收尾：终帧前若仍有未配对的在途工具（如框架合并响应缺 ToolID），
// 补发 tool_end，避免前端出现永久转圈。
func (p *streamPump) flushRemainingTools() {
	if len(p.activeTools) == 0 {
		return
	}
	for id, at := range p.activeTools {
		durMs := time.Since(at.startedAt).Milliseconds()
		if durMs < 0 {
			durMs = 0
		}
		writeSSE(p.env.w, map[string]any{
			"type":       "tool_end",
			"id":         id,
			"status":     "ok",
			"label":      at.doneLabel,
			"durationMs": durMs,
		})
		delete(p.activeTools, id)
	}
	p.flush()
}

// toolResultFailed 解析工具返回 JSON 中的 {"success": false} 标记；非 JSON 或缺省按成功处理。
func toolResultFailed(content string) bool {
	s := strings.TrimSpace(content)
	if !strings.HasPrefix(s, "{") {
		return false
	}
	var payload struct {
		Success *bool `json:"success"`
	}
	if err := json.Unmarshal([]byte(s), &payload); err != nil || payload.Success == nil {
		return false
	}
	return !*payload.Success
}

// formatToolStepLabels 将内部工具名与参数转为面向用户的自然语言过程文案，
// 严禁暴露内部函数名（对齐 system.md 工具边界约定）。
func formatToolStepLabels(name string, rawArgs []byte) (startLabel, doneLabel, errLabel string) {
	switch name {
	case "read_page":
		var args struct {
			Section int `json:"section"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if args.Section > 0 {
			return fmt.Sprintf("正在阅读页面第 %d 节", args.Section),
				fmt.Sprintf("已阅读页面第 %d 节", args.Section),
				fmt.Sprintf("读取页面第 %d 节未成功", args.Section)
		}
		return "正在查看页面目录", "已查看页面目录", "查看页面目录未成功"

	case "search_document":
		var args struct {
			Query     string `json:"query"`
			StartPage int    `json:"start_page"`
			PageCount int    `json:"page_count"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if q := strings.TrimSpace(args.Query); q != "" {
			q = truncateRunes(q, 16)
			return fmt.Sprintf("正在检索文档「%s」", q),
				fmt.Sprintf("已检索文档「%s」", q),
				fmt.Sprintf("检索文档「%s」未成功", q)
		}
		if args.StartPage > 0 {
			if args.PageCount > 1 {
				endPage := args.StartPage + args.PageCount - 1
				return fmt.Sprintf("正在阅读文档第 %d–%d 页", args.StartPage, endPage),
					fmt.Sprintf("已阅读文档第 %d–%d 页", args.StartPage, endPage),
					fmt.Sprintf("读取文档第 %d–%d 页未成功", args.StartPage, endPage)
			}
			return fmt.Sprintf("正在阅读文档第 %d 页", args.StartPage),
				fmt.Sprintf("已阅读文档第 %d 页", args.StartPage),
				fmt.Sprintf("读取文档第 %d 页未成功", args.StartPage)
		}
		return "正在检索文档", "已检索文档", "检索文档未成功"

	case "fetch_page":
		return "正在读取网页正文", "已读取网页正文", "读取网页正文未成功"

	case "recall_history":
		return "正在回溯较早对话记录", "已回溯较早对话记录", "回溯历史记录未成功"

	default:
		return "正在查阅相关资料", "已查阅相关资料", "查阅资料未成功"
	}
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
		if u := resp.Usage; u != nil && u.TotalTokens > 0 {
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
	p.flushRemainingTools()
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
	p.flushRemainingTools()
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
