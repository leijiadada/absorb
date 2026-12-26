package chat

// ask_user 挂起全链路集成测试（真实 runner + 假模型端点，官方 HITL 范式）：
//  1. /api/ask：模型调 ask_user（一批问题）→ 工具返回 pending → SSE 下发卡片帧 →
//     done(pending:true)，本轮被收尾静默丢弃语义终止，卡片帧之后的模型输出不得外显；
//  2. /api/ask/answer：批量回答组装成更新 JSON 作为新 user message 发起续答 run，
//     续答 token 流式下发，done 正常收尾；续答轮再次提问 → 第二张卡片帧 + done(pending)
//     （连环回路），ticket 回读校验与防重放覆盖失效路径。
//
// 断言的是接线行为（帧形状/终止语义/续答通路），模型决策质量由评测体系覆盖。
import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/session"

	askuser "absorb-agent/tool/askuser"

	"absorb-agent/internal/conf"
	"absorb-agent/internal/store"
)

// askUserCapture 记录假端点按次收到的请求体（ask_user 全链路有多次 LLM 调用）。
type askUserCapture struct {
	mu     sync.Mutex
	bodies []string
}

func (c *askUserCapture) add(b string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, b)
}

func (c *askUserCapture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

// llmCallsContaining 返回包含指定子串的请求体列表（按 openai 请求体特征过滤）。
func (c *askUserCapture) llmCallsContaining(sub string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, b := range c.bodies {
		if strings.Contains(b, sub) {
			out = append(out, b)
		}
	}
	return out
}

// askTwoQStream 一次调用带两问的工具调用流（批量形态，delta.tool_calls + finish_reason=tool_calls）。
const askTwoQStream = "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_ask_1\",\"type\":\"function\",\"function\":{\"name\":\"ask_user\",\"arguments\":\"{\\\"questions\\\":[{\\\"question\\\":\\\"你想了解哪种存储引擎？\\\",\\\"options\\\":[\\\"B+ 树\\\",\\\"LSM 树\\\"]},{\\\"question\\\":\\\"更关注读性能还是写性能？\\\",\\\"options\\\":[\\\"读\\\",\\\"写\\\",\\\"都关注\\\"]}]}\"}}]},\"finish_reason\":null}]}\n\n" +
	"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
	"data: [DONE]\n\n"

// askOneQStream 续答轮再次提问的工具调用流（连环第二问，单题）。
const askOneQStream = "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_ask_2\",\"type\":\"function\",\"function\":{\"name\":\"ask_user\",\"arguments\":\"{\\\"questions\\\":[{\\\"question\\\":\\\"你想先看哪种场景？\\\",\\\"options\\\":[\\\"读多写少\\\",\\\"写多读少\\\"]}]}\"}}]},\"finish_reason\":null}]}\n\n" +
	"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
	"data: [DONE]\n\n"

// answerStream 续答轮的正常内容流。
const answerStream = "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"好的，聚焦 LSM 树：它的代价是读放大与写放大。\"},\"finish_reason\":null}]}\n\n" +
	"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

// ackStream2 连环提问挂起后的收尾 ack 流（后端静默丢弃，不外显）。
const ackStream2 = "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"好的，先看读多写少的场景。\"},\"finish_reason\":null}]}\n\n" +
	"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

// setupAskUser 构建假端点：按 LLM 调用序号依次返回 scripts 中的流（超出取最后一段）。
// 每轮 ask 消耗两段（工具调用流 + 挂起后 ack 流），续答轮按连环层数追加。
// 返回 /api/ask 与 /api/ask/answer 两个 handler 及请求捕获器。
func setupAskUser(t *testing.T, scripts ...string) (askH, answerH http.HandlerFunc, svc *store.SessionService, cap *askUserCapture) {
	t.Helper()
	c := &askUserCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.add(string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		idx := c.count() - 1
		if idx >= len(scripts) {
			idx = len(scripts) - 1
		}
		_, _ = io.WriteString(w, scripts[idx])
	}))
	t.Cleanup(srv.Close)

	svc, err := store.NewSessionService(filepath.Join(t.TempDir(), "session.db"))
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	mc := &store.ModelConfig{
		ID: "m1", Provider: "openai", ModelID: "test-model",
		BaseURL: srv.URL, FullURL: true, APIKey: "test-key",
	}
	if err := svc.CreateModelConfig(ctx, mc); err != nil {
		t.Fatalf("CreateModelConfig: %v", err)
	}
	if err := svc.UpdateAppState(ctx, AppName, session.StateMap{"default_model_id": []byte("m1")}); err != nil {
		t.Fatalf("UpdateAppState: %v", err)
	}

	cfg := conf.Config{}
	cfg.Memory.DBPath = ":memory:"
	cfg.Fetch.TimeoutSeconds = 30
	pb := NewPromptBuilder("")
	dm := NewDynamicModel(svc, func() string { return "" })
	r, _, err := NewRunner(cfg, func() string { return "" }, dm, pb, svc, NewMemoryGate(false))
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	reg := NewRunRegistry()
	askH = AskHandler(r, AppName, "absorb-user", reg, InvocationDeps{
		SessionSvc: svc,
		Prompt:     pb,
		WSFn:       func() conf.WorkingSetConfig { return conf.WorkingSetConfig{} },
	})
	answerH = AnswerHandler(r, svc, AppName, "absorb-user", reg)
	return askH, answerH, svc, c
}

// postSSE 发起 POST 请求并返回 SSE 输出全文。
func postSSE(t *testing.T, h http.HandlerFunc, path string, body map[string]any) string {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Body.String()
}

// extractAskUserCard 从 SSE 全文取 ask_user 卡片帧（无则返回 nil）。
func extractAskUserCard(t *testing.T, sse string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(sse, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var evt map[string]any
		if err := json.Unmarshal([]byte(line[6:]), &evt); err != nil {
			continue
		}
		if evt["type"] == "ask_user" {
			return evt
		}
	}
	return nil
}

func TestAskUser_PendingFlow(t *testing.T) {
	askH, _, _, _ := setupAskUser(t, askTwoQStream, answerStream)
	sse := postSSE(t, askH, "/api/ask", map[string]any{"question": "这个有什么问题？"})

	card := extractAskUserCard(t, sse)
	if card == nil {
		t.Fatalf("应下发 ask_user 卡片帧。SSE: %s", sse)
	}
	if card["ticketId"] == "" {
		t.Errorf("卡片帧应携带 ticketId: %v", card)
	}
	if card["kind"] != "clarify" {
		t.Errorf("ask_user 卡片帧应携带 kind=clarify: %v", card)
	}
	qs, _ := card["questions"].([]any)
	if len(qs) != 2 {
		t.Fatalf("卡片帧应携带 2 个问题: %v", card)
	}
	q1, _ := qs[0].(map[string]any)
	if q1["id"] != "q1" || q1["question"] == "" {
		t.Errorf("问题应携带编号与题干: %v", q1)
	}
	opts, _ := q1["options"].([]any)
	if len(opts) != 2 {
		t.Errorf("问题应携带 options: %v", q1)
	}
	if !strings.Contains(sse, `"pending":true`) {
		t.Errorf("done 应带 pending:true 标记。SSE: %s", sse)
	}
	// 卡片帧之后不得外显任何续答 token（挂起后收尾输出静默丢弃）
	if strings.Contains(sse, "聚焦 LSM 树") {
		t.Errorf("卡片帧之后不应有模型补讲内容外显。SSE: %s", sse)
	}
}

func TestAskUser_PendingRoundNoDangling(t *testing.T) {
	// 回归：pending 轮结束后会话不得悬挂 tool_calls——若工具结果未落库，
	// 该会话后续所有消息都会触发模型端 400（实测事故根因）
	askH, _, svc, _ := setupAskUser(t, askTwoQStream, answerStream)
	_ = postSSE(t, askH, "/api/ask", map[string]any{
		"question":  "这个有什么问题？",
		"sessionId": askSessionID,
	})
	dangling, err := svc.HasDanglingToolCall(context.Background(), AppName, "absorb-user", askSessionID)
	if err != nil {
		t.Fatalf("HasDanglingToolCall: %v", err)
	}
	if dangling {
		t.Errorf("pending 轮结束后不应悬挂 tool_calls（工具结果必须落库）")
	}
}

// askSessionID 显式会话 ID：ask 与 answer 两轮共用，模拟前端持有的会话。
const askSessionID = "s-askuser-fixed"

// askAnswers 批量回答两问的标准请求体（questionId 对齐 pending 编号）。
func askAnswers() []map[string]string {
	return []map[string]string{
		{"questionId": "q1", "answer": "LSM 树"},
		{"questionId": "q2", "answer": "都关注"},
	}
}

func TestAskUser_AnswerContinuation(t *testing.T) {
	askH, answerH, _, cap := setupAskUser(t, askTwoQStream, answerStream)
	sse1 := postSSE(t, askH, "/api/ask", map[string]any{
		"question":  "这个有什么问题？",
		"sessionId": askSessionID,
	})
	card := extractAskUserCard(t, sse1)
	if card == nil {
		t.Fatalf("前置：第一轮应下发卡片帧。SSE: %s", sse1)
	}
	ticket, _ := card["ticketId"].(string)

	sse2 := postSSE(t, answerH, "/api/ask/answer", map[string]any{
		"sessionId": askSessionID,
		"ticketId":  ticket,
		"answers":   askAnswers(),
	})
	if !strings.Contains(sse2, "聚焦 LSM 树") {
		t.Errorf("续答应流式返回内容。SSE: %s", sse2)
	}
	if !strings.Contains(sse2, `"done":true`) || strings.Contains(sse2, `"pending":true`) {
		t.Errorf("续答 done 应为正常收尾（无 pending 标记）。SSE: %s", sse2)
	}
	// 续答 Run 应携带官方 HITL 更新 JSON（answered 状态 + 含题干的 answers 数组）。
	// 请求体是 JSON-in-JSON 的转义形态，用不带引号的字段名匹配。
	if len(cap.llmCallsContaining("question_id")) == 0 {
		t.Errorf("续答 Run 应携带 answered 更新 JSON（answers 含 question_id）")
	}
	if len(cap.llmCallsContaining("你想了解哪种存储引擎")) == 0 {
		t.Errorf("更新 JSON 应含题干原文，续答轮模型无需回读历史")
	}
}

func TestAskUser_AnswerValidation(t *testing.T) {
	_, answerH, _, _ := setupAskUser(t, askTwoQStream, answerStream)
	t.Run("missing_ticket", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": "s1", "ticketId": "",
			"answers": []map[string]string{{"questionId": "q1", "answer": "x"}},
		})
		if !strings.Contains(out, "不能为空") {
			t.Errorf("空 ticketId 应返回校验错误。SSE: %s", out)
		}
	})
	t.Run("empty_answers", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": "s1", "ticketId": "t1", "answers": []map[string]string{},
		})
		if !strings.Contains(out, "answers 不能为空") {
			t.Errorf("空 answers 应返回校验错误。SSE: %s", out)
		}
	})
	t.Run("session_missing", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": "s-not-exist", "ticketId": "t1",
			"answers": []map[string]string{{"questionId": "q1", "answer": "LSM 树"}},
		})
		if !strings.Contains(out, "会话不存在或已清理") {
			t.Errorf("会话不存在应返回 L1 校验错误。SSE: %s", out)
		}
	})
}

func TestAskUser_AnswerReadback(t *testing.T) {
	// 回读校验：ticket 匹配、答案恰好覆盖、防重放（同一 ticket 二次提交拒绝）
	askH, answerH, _, _ := setupAskUser(t, askTwoQStream, answerStream)
	sse1 := postSSE(t, askH, "/api/ask", map[string]any{
		"question":  "这个有什么问题？",
		"sessionId": askSessionID,
	})
	card := extractAskUserCard(t, sse1)
	if card == nil {
		t.Fatalf("前置：应下发卡片帧。SSE: %s", sse1)
	}
	ticket, _ := card["ticketId"].(string)

	t.Run("unknown_question", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": askSessionID, "ticketId": ticket,
			"answers": []map[string]string{{"questionId": "q9", "answer": "x"}},
		})
		if !strings.Contains(out, "不存在") {
			t.Errorf("未知 questionId 应返回 400。SSE: %s", out)
		}
	})
	t.Run("missing_answer", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": askSessionID, "ticketId": ticket,
			"answers": []map[string]string{{"questionId": "q1", "answer": "LSM 树"}},
		})
		if !strings.Contains(out, "还有未回答的问题") {
			t.Errorf("缺一题应返回 400。SSE: %s", out)
		}
	})
	t.Run("blank_answer", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": askSessionID, "ticketId": ticket,
			"answers": []map[string]string{{"questionId": "q1", "answer": "  "}},
		})
		if !strings.Contains(out, "答案不能为空") {
			t.Errorf("空白答案应返回 400。SSE: %s", out)
		}
	})
	t.Run("wrong_ticket", func(t *testing.T) {
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": askSessionID, "ticketId": "t-not-exist",
			"answers": askAnswers(),
		})
		if !strings.Contains(out, "提问不存在或已失效") {
			t.Errorf("ticket 不匹配应返回 400。SSE: %s", out)
		}
	})
	t.Run("replay_rejected", func(t *testing.T) {
		sse2 := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": askSessionID, "ticketId": ticket, "answers": askAnswers(),
		})
		if !strings.Contains(sse2, `"done":true`) {
			t.Errorf("正常回答应收尾成功。SSE: %s", sse2)
		}
		// 同一 ticket 再次回答 → 拒绝（防重放产生重复续答）
		out := postSSE(t, answerH, "/api/ask/answer", map[string]any{
			"sessionId": askSessionID, "ticketId": ticket, "answers": askAnswers(),
		})
		if !strings.Contains(out, "该提问已回答") {
			t.Errorf("同一 ticket 重复回答应返回 400。SSE: %s", out)
		}
	})
}

func TestAskUser_ChainedPending(t *testing.T) {
	// 连环回路：续答轮模型再次 ask_user → answer 端点下发第二张卡片帧 + done(pending)，
	// 前端据此循环弹卡；第二次回答后正常收尾
	askH, answerH, _, _ := setupAskUser(t, askTwoQStream, answerStream, askOneQStream, ackStream2, answerStream)
	sse1 := postSSE(t, askH, "/api/ask", map[string]any{
		"question":  "这个有什么问题？",
		"sessionId": askSessionID,
	})
	card1 := extractAskUserCard(t, sse1)
	if card1 == nil {
		t.Fatalf("前置：第一轮应下发卡片帧。SSE: %s", sse1)
	}
	ticket1, _ := card1["ticketId"].(string)
	if !strings.Contains(sse1, `"pending":true`) {
		t.Errorf("第一轮 done 应带 pending:true。SSE: %s", sse1)
	}

	sse2 := postSSE(t, answerH, "/api/ask/answer", map[string]any{
		"sessionId": askSessionID,
		"ticketId":  ticket1,
		"answers":   askAnswers(),
	})
	card2 := extractAskUserCard(t, sse2)
	if card2 == nil {
		t.Fatalf("续答轮再次提问应下发第二张卡片帧。SSE: %s", sse2)
	}
	if !strings.Contains(sse2, "你想先看哪种场景") {
		t.Errorf("第二张卡片应为续问题干。SSE: %s", sse2)
	}
	if !strings.Contains(sse2, `"pending":true`) {
		t.Errorf("连环轮 done 应带 pending:true。SSE: %s", sse2)
	}
	if strings.Contains(sse2, "先看读多写少") {
		t.Errorf("连环轮 ack 内容不得外显。SSE: %s", sse2)
	}
	ticket2, _ := card2["ticketId"].(string)
	if ticket2 == "" || ticket2 == ticket1 {
		t.Errorf("连环轮应使用新 ticket（每轮一个）：ticket1=%s ticket2=%s", ticket1, ticket2)
	}

	sse3 := postSSE(t, answerH, "/api/ask/answer", map[string]any{
		"sessionId": askSessionID,
		"ticketId":  ticket2,
		"answers":   []map[string]string{{"questionId": "q1", "answer": "读多写少"}},
	})
	if !strings.Contains(sse3, "聚焦 LSM 树") {
		t.Errorf("终答应流式返回内容。SSE: %s", sse3)
	}
	if !strings.Contains(sse3, `"done":true`) || strings.Contains(sse3, `"pending":true`) {
		t.Errorf("终答 done 应为正常收尾（无 pending 标记）。SSE: %s", sse3)
	}
}

func TestAskUser_ConfirmKindShape(t *testing.T) {
	// confirm_publish 等复用同一 pending 协议的工具：同形状 JSON 透传 kind，
	// ParsePending 按形状识别（不校验工具名），卡片帧透传 kind 与 questions
	content := `{"status":"pending","ticket_id":"t-confirm","kind":"confirm","questions":[{"id":"q1","question":"确认发布到 r/programming？","options":["发布","取消"]}]}`
	p := askuser.ParsePending(content)
	if p == nil {
		t.Fatalf("confirm 形状 pending 应可解析")
	}
	if p.Kind != "confirm" {
		t.Errorf("kind 应为 confirm: %v", p.Kind)
	}
	if p.TicketID != "t-confirm" || len(p.Questions) != 1 {
		t.Errorf("应保留 ticket 与问题列表: %v", p)
	}

	rec := httptest.NewRecorder()
	emitAskCard(rec, nil, p, "req-confirm")
	out := rec.Body.String()
	card := extractAskUserCard(t, out)
	if card == nil {
		t.Fatalf("emitAskCard 应产出卡片帧: %s", out)
	}
	if card["kind"] != "confirm" {
		t.Errorf("卡片帧应透传 kind: %v", card)
	}
	qs, _ := card["questions"].([]any)
	if len(qs) != 1 {
		t.Errorf("卡片帧应携带 questions: %v", card)
	}
}

func TestAskUser_AnswerFinishReasonIntercept(t *testing.T) {
	// 续答轮返回 finish_reason=content_filter 时，统一事件泵应下发错误帧且不发 done。
	filteredStream := "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"部分内容\"},\"finish_reason\":\"content_filter\"}]}\n\n" +
		"data: [DONE]\n\n"
	askH, answerH, _, _ := setupAskUser(t, askTwoQStream, ackStream2, filteredStream)

	sse1 := postSSE(t, askH, "/api/ask", map[string]any{
		"question":  "这个有什么问题？",
		"sessionId": askSessionID,
	})
	card := extractAskUserCard(t, sse1)
	if card == nil {
		t.Fatalf("前置：第一轮应下发卡片帧。SSE: %s", sse1)
	}
	ticket, _ := card["ticketId"].(string)

	sse2 := postSSE(t, answerH, "/api/ask/answer", map[string]any{
		"sessionId": askSessionID,
		"ticketId":  ticket,
		"answers":   askAnswers(),
	})
	if !strings.Contains(sse2, `"type":"error"`) {
		t.Errorf("续答轮 finish_reason=content_filter 应下发 error 帧。SSE: %s", sse2)
	}
	if strings.Contains(sse2, `"done":true`) {
		t.Errorf("续答轮异常终止后不应下发 done。SSE: %s", sse2)
	}
}
