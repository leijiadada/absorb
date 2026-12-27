package chat

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/errs"
	"absorb-agent/internal/telemetry/tokentracker"
)

func strPtr(s string) *string { return &s }

func captureTokenSink(t *testing.T) <-chan tokentracker.Record {
	t.Helper()
	ch := make(chan tokentracker.Record, 8)
	tokentracker.SetSink(func(rec tokentracker.Record) {
		ch <- rec
	})
	t.Cleanup(func() { tokentracker.SetSink(nil) })
	return ch
}

func newTestSpan(t *testing.T, name string) (*tracetest.InMemoryExporter, func() tracetest.SpanStubs, *sseEnv, *httptest.ResponseRecorder) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	_, span := tp.Tracer("test").Start(context.Background(), name)
	rec := httptest.NewRecorder()
	env := &sseEnv{
		w:      rec,
		span:   span,
		appCtx: errs.ModelContext{Provider: "openai", ModelID: "gpt-test", DisplayName: "GPT Test"},
	}
	finish := func() tracetest.SpanStubs {
		span.End()
		return exp.GetSpans()
	}
	return exp, finish, env, rec
}

func makeDeltaEvent(reasoning, content string, fr *string) *event.Event {
	return &event.Event{
		Response: &model.Response{
			IsPartial: true,
			Choices: []model.Choice{{
				Delta: model.Message{
					Role:             model.RoleAssistant,
					ReasoningContent: reasoning,
					Content:          content,
				},
				FinishReason: fr,
			}},
		},
	}
}

func makeFinalEvent(content string, usage *model.Usage) *event.Event {
	resp := &model.Response{
		Done: true,
		Choices: []model.Choice{{
			Message: model.Message{
				Role:    model.RoleAssistant,
				Content: content,
			},
		}},
	}
	if usage != nil {
		resp.Usage = usage
	}
	return &event.Event{Response: resp}
}

func makePendingToolEvent(ticketID string) *event.Event {
	return &event.Event{
		Response: &model.Response{
			Choices: []model.Choice{{
				Message: model.Message{
					Role:    model.RoleTool,
					Content: `{"status":"pending","ticket_id":"` + ticketID + `","kind":"clarify","questions":[{"id":"q1","question":"想看哪部分？","options":["A","B"]}]}`,
				},
			}},
		},
	}
}

func spanHasAttr(spans tracetest.SpanStubs, key, want string) bool {
	for _, s := range spans {
		for _, a := range s.Attributes {
			if string(a.Key) == key && a.Value.Emit() == want {
				return true
			}
		}
	}
	return false
}

func TestStreamRunNormalWithBeforeDoneAndUsage(t *testing.T) {
	sinkCh := captureTokenSink(t)
	_, finishSpan, env, rec := newTestSpan(t, "ask")

	ch := make(chan *event.Event, 4)
	ch <- makeDeltaEvent("思考中", "", nil)
	ch <- makeDeltaEvent("", "回答正文", nil)
	ch <- makeFinalEvent("回答正文", &model.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
		PromptTokensDetails: model.PromptTokensDetails{
			CachedTokens: 40,
		},
		CompletionTokensDetails: model.CompletionTokensDetails{
			ReasoningTokens: 10,
		},
	})
	close(ch)

	beforeDoneCalled := false
	res := streamRun(ch, env, streamConfig{
		Phase:           "ask",
		SessionID:       "s-1",
		RequestID:       "req-1",
		PromptID:        "glm",
		EmitPendingCard: true,
		EmitDone:        true,
		BeforeDone: func() {
			beforeDoneCalled = true
			writeSSE(env.w, map[string]any{"type": "associations"})
		},
	})
	_ = finishSpan()

	if res.HadError || res.Pending != nil || !res.SentDone {
		t.Fatalf("unexpected streamResult: %+v", res)
	}
	if !beforeDoneCalled {
		t.Fatalf("BeforeDone should be invoked before done")
	}
	sse := rec.Body.String()
	idxReasoning := strings.Index(sse, `"type":"reasoning"`)
	idxToken := strings.Index(sse, `"type":"token"`)
	idxAssoc := strings.Index(sse, `"type":"associations"`)
	idxDone := strings.Index(sse, `"done":true`)
	if !(idxReasoning >= 0 && idxReasoning < idxToken && idxToken < idxAssoc && idxAssoc < idxDone) {
		t.Fatalf("unexpected SSE event order: %s", sse)
	}

	select {
	case got := <-sinkCh:
		if got.Kind != tokentracker.KindChat || got.Model != "gpt-test" || got.TotalTokens != 150 || got.CachedTokens != 40 || got.ReasoningTokens != 10 {
			t.Fatalf("unexpected token record: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected token usage to be tracked")
	}
}

func TestStreamRunFinishReasonInterceptAndUsage(t *testing.T) {
	sinkCh := captureTokenSink(t)
	_, finishSpan, env, rec := newTestSpan(t, "answer")

	ch := make(chan *event.Event, 4)
	ch <- makeDeltaEvent("", "截断前内容", strPtr("length"))
	ch <- makeDeltaEvent("", "重复截断", strPtr("length"))
	ch <- makeFinalEvent("截断前内容", &model.Usage{
		PromptTokens:     80,
		CompletionTokens: 20,
		TotalTokens:      100,
	})
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:           "answer",
		SessionID:       "s-2",
		RequestID:       "req-2",
		EmitPendingCard: true,
		EmitDone:        true,
		EmitDoneOnEOF:   true,
	})
	spans := finishSpan()

	if !res.HadError {
		t.Fatalf("expected HadError=true on finish_reason=length")
	}
	sse := rec.Body.String()
	if n := strings.Count(sse, `"type":"error"`); n != 1 {
		t.Fatalf("expected exactly 1 error frame, got %d; SSE=%s", n, sse)
	}
	if strings.Contains(sse, `"done":true`) {
		t.Fatalf("must not emit done after finish_reason error; SSE=%s", sse)
	}
	if !spanHasAttr(spans, "error.code", string(errs.CodeContextTooLong)) {
		t.Fatalf("expected error.code=%s on span", errs.CodeContextTooLong)
	}

	// 即便因 length 截断，已消耗的 token 仍需上报统计。
	select {
	case got := <-sinkCh:
		if got.TotalTokens != 100 {
			t.Fatalf("unexpected token total: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected token usage to be tracked even on finish_reason=length")
	}
}

func TestStreamRunModelErrorDrainsChannel(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "ask")

	ch := make(chan *event.Event, 4)
	ch <- &event.Event{Response: &model.Response{Error: &model.ResponseError{Code: strPtr("429"), Message: "rate limit"}}}
	ch <- &event.Event{Response: &model.Response{Error: &model.ResponseError{Code: strPtr("500"), Message: "trailing error"}}}
	ch <- makeDeltaEvent("", "should not emit", nil)
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:           "ask",
		SessionID:       "s-3",
		RequestID:       "req-3",
		EmitPendingCard: true,
		EmitDone:        true,
	})
	spans := finishSpan()

	if !res.HadError || res.SentDone {
		t.Fatalf("unexpected streamResult: %+v", res)
	}
	if len(ch) != 0 {
		t.Fatalf("expected channel to be fully drained, remaining=%d", len(ch))
	}
	sse := rec.Body.String()
	if n := strings.Count(sse, `"type":"error"`); n != 1 {
		t.Fatalf("expected exactly 1 error frame, got %d; SSE=%s", n, sse)
	}
	if strings.Contains(sse, "should not emit") || strings.Contains(sse, `"done":true`) {
		t.Fatalf("unexpected trailing output after error: %s", sse)
	}
	if !spanHasAttr(spans, "error.code", string(errs.CodeRateLimited)) {
		t.Fatalf("expected error.code=%s on span", errs.CodeRateLimited)
	}
}

func TestStreamRunPendingCardAndSwallowTrailing(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "answer")

	ch := make(chan *event.Event, 4)
	ch <- makePendingToolEvent("t-chain-1")
	ch <- makeDeltaEvent("", "收尾 ack 不应外显", nil)
	ch <- &event.Event{Response: &model.Response{Error: &model.ResponseError{Message: "ack error ignored"}}}
	ch <- makeFinalEvent("收尾 ack 不应外显", nil)
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:             "answer",
		SessionID:         "s-4",
		RequestID:         "req-4",
		EmitPendingCard:   true,
		PendingAttrPrefix: "chain",
		EmitDone:          true,
		EmitDoneOnEOF:     true,
	})
	spans := finishSpan()

	if res.HadError || res.Pending == nil || res.Pending.TicketID != "t-chain-1" || !res.SentDone {
		t.Fatalf("unexpected streamResult: %+v", res)
	}
	sse := rec.Body.String()
	if !strings.Contains(sse, `"type":"ask_user"`) || !strings.Contains(sse, `"pending":true`) {
		t.Fatalf("expected ask_user card and done(pending:true); SSE=%s", sse)
	}
	if strings.Contains(sse, "收尾 ack") || strings.Contains(sse, `"type":"error"`) {
		t.Fatalf("post-pending output and errors must be swallowed; SSE=%s", sse)
	}
	if !spanHasAttr(spans, "chain_ticket", "t-chain-1") {
		t.Fatalf("expected chain_ticket=t-chain-1 on span")
	}
}

func TestStreamRunPendingSwallowedForResumeNewQuestion(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "ask.resume")

	ch := make(chan *event.Event, 3)
	ch <- makePendingToolEvent("t-resume-1")
	ch <- &event.Event{Response: &model.Response{Error: &model.ResponseError{Message: "post-pending error"}}}
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:           "resume",
		SessionID:       "s-5",
		RequestID:       "req-5",
		EmitPendingCard: false,
		EmitDone:        false,
	})
	spans := finishSpan()

	if res.HadError || res.Pending == nil || res.SentDone {
		t.Fatalf("unexpected streamResult: %+v", res)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("swallowed resume pending must not emit any SSE frames, got: %s", rec.Body.String())
	}
	if !spanHasAttr(spans, "ask_user_ticket", "t-resume-1") {
		t.Fatalf("expected ask_user_ticket=t-resume-1 on resume span")
	}
}

func TestStreamRunEmitDoneFalseStillTracksUsage(t *testing.T) {
	sinkCh := captureTokenSink(t)
	_, finishSpan, env, rec := newTestSpan(t, "ask.resume")

	ch := make(chan *event.Event, 2)
	ch <- makeDeltaEvent("", "恢复轮续答", nil)
	ch <- makeFinalEvent("恢复轮续答", &model.Usage{PromptTokens: 30, CompletionTokens: 15, TotalTokens: 45})
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:           "resume",
		SessionID:       "s-6",
		RequestID:       "req-6",
		EmitPendingCard: true,
		EmitDone:        false,
	})
	_ = finishSpan()

	if res.HadError || res.Pending != nil || res.SentDone {
		t.Fatalf("unexpected streamResult: %+v", res)
	}
	sse := rec.Body.String()
	if !strings.Contains(sse, "恢复轮续答") || strings.Contains(sse, `"done":true`) {
		t.Fatalf("resume mode should stream tokens without done; SSE=%s", sse)
	}
	select {
	case got := <-sinkCh:
		if got.TotalTokens != 45 {
			t.Fatalf("unexpected token record: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("expected token usage to be tracked in resume phase")
	}
}

func TestStreamRunEmitDoneOnEOF(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "answer")

	ch := make(chan *event.Event, 1)
	ch <- makeDeltaEvent("", "无终帧的正常流", nil)
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:         "answer",
		SessionID:     "s-7",
		RequestID:     "req-7",
		EmitDone:      true,
		EmitDoneOnEOF: true,
	})
	_ = finishSpan()

	if res.HadError || !res.SentDone {
		t.Fatalf("expected SentDone=true on clean EOF with EmitDoneOnEOF, got %+v", res)
	}
	if !strings.Contains(rec.Body.String(), `"done":true`) {
		t.Fatalf("expected fallback done frame, SSE=%s", rec.Body.String())
	}
}

func TestStreamRunToolLifecycleAndHiddenSkill(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "ask")

	ch := make(chan *event.Event, 12)
	// 第 1 轮思考 + 触发 read_page(目录) + 隐藏 skill_load
	ch <- makeDeltaEvent("先看目录", "", nil)
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{
				Role: model.RoleAssistant,
				ToolCalls: []model.ToolCall{
					{ID: "call-1", Function: model.FunctionDefinitionParam{Name: "read_page", Arguments: []byte(`{"section":0}`)}},
					{ID: "call-skill", Function: model.FunctionDefinitionParam{Name: "skill_load", Arguments: []byte(`{"name":"visual-explanation"}`)}},
				},
			},
		}},
	}}
	// 工具返回（skill_load 不应下发 tool_end）
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{Role: model.RoleTool, ToolID: "call-1", ToolName: "read_page", Content: `{"success":true,"content":"目录"}`},
		}},
	}}
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{Role: model.RoleTool, ToolID: "call-skill", ToolName: "skill_load", Content: `{"ok":true}`},
		}},
	}}
	// 第 2 轮思考 + 触发 search_document(失败)
	ch <- makeDeltaEvent("再查文档", "", nil)
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{
				Role: model.RoleAssistant,
				ToolCalls: []model.ToolCall{
					{ID: "call-2", Function: model.FunctionDefinitionParam{Name: "search_document", Arguments: []byte(`{"query":"mutex 锁争用"}`)}},
				},
			},
		}},
	}}
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{Role: model.RoleTool, ToolID: "call-2", ToolName: "search_document", Content: `{"success":false,"message":"no hits"}`},
		}},
	}}
	ch <- makeDeltaEvent("", "最终回答", nil)
	ch <- makeFinalEvent("最终回答", nil)
	close(ch)

	res := streamRun(ch, env, streamConfig{
		Phase:     "ask",
		SessionID: "s-tool",
		RequestID: "req-tool",
		EmitDone:  true,
	})
	_ = finishSpan()
	if res.HadError || !res.SentDone {
		t.Fatalf("unexpected res: %+v", res)
	}
	sse := rec.Body.String()
	for _, want := range []string{
		`"type":"tool_start"`, `"id":"call-1"`, `"label":"正在查看页面目录"`,
		`"type":"tool_end"`, `"status":"ok"`, `"label":"已查看页面目录"`,
		`"id":"call-2"`, `"label":"正在检索文档「mutex 锁争用」"`,
		`"status":"error"`, `"label":"检索文档「mutex 锁争用」未成功"`,
	} {
		if !strings.Contains(sse, want) {
			t.Errorf("SSE missing %s\nfull SSE:\n%s", want, sse)
		}
	}
	if strings.Contains(sse, "skill_load") || strings.Contains(sse, "call-skill") {
		t.Errorf("hidden skill_load must not leak to SSE:\n%s", sse)
	}
}

func TestStreamRunHiddenSkillSeparatesReasoning(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "ask")

	ch := make(chan *event.Event, 8)
	ch <- makeDeltaEvent("第一段思考", "", nil)
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{
				Role: model.RoleAssistant,
				ToolCalls: []model.ToolCall{
					{ID: "call-s", Function: model.FunctionDefinitionParam{Name: "skill_load", Arguments: []byte(`{}`)}},
				},
			},
		}},
	}}
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{Role: model.RoleTool, ToolID: "call-s", ToolName: "skill_load", Content: `ok`},
		}},
	}}
	ch <- makeDeltaEvent("第二段思考", "", nil)
	ch <- makeFinalEvent("答", nil)
	close(ch)

	_ = streamRun(ch, env, streamConfig{Phase: "ask", SessionID: "s-h", RequestID: "r-h", EmitDone: true})
	_ = finishSpan()
	sse := rec.Body.String()
	if !strings.Contains(sse, `\n\n第二段思考`) {
		t.Errorf("expected paragraph break before second reasoning after hidden skill_load, got:\n%s", sse)
	}
}

// 回归测试：并行工具调用在 trpc-agent-go 中会合并成单条 event 的多个 Choices[0..N-1]，
// 每个可见工具都必须收到配对的 tool_end（不能漏掉 Choices[1:] 导致前端永久加载）。
func TestStreamRunParallelToolResponsesInSingleEvent(t *testing.T) {
	_, finishSpan, env, rec := newTestSpan(t, "ask")

	ch := make(chan *event.Event, 8)
	ch <- makeDeltaEvent("并行读两节", "", nil)
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{{
			Message: model.Message{
				Role: model.RoleAssistant,
				ToolCalls: []model.ToolCall{
					{ID: "call-sec2", Function: model.FunctionDefinitionParam{Name: "read_page", Arguments: []byte(`{"section":2}`)}},
					{ID: "call-sec3", Function: model.FunctionDefinitionParam{Name: "read_page", Arguments: []byte(`{"section":3}`)}},
				},
			},
		}},
	}}
	// trpc-agent-go 并行工具响应形态：单个 event 携带 2 个 Choices
	ch <- &event.Event{Response: &model.Response{
		IsPartial: false,
		Choices: []model.Choice{
			{Message: model.Message{Role: model.RoleTool, ToolID: "call-sec2", ToolName: "read_page", Content: `{"success":true,"content":"sec2"}`}},
			{Message: model.Message{Role: model.RoleTool, ToolID: "call-sec3", ToolName: "read_page", Content: `{"success":true,"content":"sec3"}`}},
		},
	}}
	ch <- makeDeltaEvent("", "总结两节内容", nil)
	ch <- makeFinalEvent("总结两节内容", nil)
	close(ch)

	res := streamRun(ch, env, streamConfig{Phase: "ask", SessionID: "s-par", RequestID: "r-par", EmitDone: true})
	_ = finishSpan()
	if res.HadError || !res.SentDone {
		t.Fatalf("unexpected res: %+v", res)
	}
	sse := rec.Body.String()
	for _, want := range []string{
		`"type":"tool_start"`, `"id":"call-sec2"`, `"label":"正在阅读页面第 2 节"`,
		`"id":"call-sec3"`, `"label":"正在阅读页面第 3 节"`,
		`"type":"tool_end"`, `"label":"已阅读页面第 2 节"`, `"label":"已阅读页面第 3 节"`,
	} {
		if !strings.Contains(sse, want) {
			t.Errorf("SSE missing %s\nfull SSE:\n%s", want, sse)
		}
	}
}
