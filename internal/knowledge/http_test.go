package knowledge

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"absorb-agent/internal/bridge"
)

// newTestHTTP 起一个注册了知识端点的 httptest 服务并返回对应的 Service（供自动沉淀写入路径测试）。
func newTestHTTP(t *testing.T) (*httptest.Server, *Service) {
	t.Helper()
	st := newTestStore(t)
	seedSession(t, st, "app", "user", "s1")
	svc := NewService(st)
	mux := http.NewServeMux()
	NewHTTP(svc, "app", "user").Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, svc
}

func decode(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return m
}

func sampleCreateInput() CreateInput {
	return CreateInput{
		Title:           "checkpoint 机制",
		AISummary:       "WAL 通过 checkpoint 把日志并回主库",
		OriginSessionID: "s1",
		OriginEventID:   "e1",
		Sources: []SourceInput{{
			SourceTitle:     "SQLite WAL 文档",
			SourceURL:       "https://example.invalid/wal",
			QuoteText:       "checkpoint 会把 WAL 中的内容写回数据库",
			SourceSessionID: "s1",
			SourceEventID:   "e1",
		}},
	}
}

// TestHTTPReadPatchDelete 全链路：服务端创建 → 列表 → 详情（含来源）
// → 编辑（改提炼不改引用）→ 归档 → 删除（幂等）→ 404，并验证手动创建/草稿端点已下线。
func TestHTTPReadPatchDelete(t *testing.T) {
	srv, svc := newTestHTTP(t)
	base := srv.URL

	// 手动创建与草稿端点已彻底移除
	resp, err := http.Post(base+"/api/knowledge", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("post /api/knowledge: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/knowledge status = %d, want 405", resp.StatusCode)
	}
	resp, err = http.Post(base+"/api/knowledge/draft", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("post /api/knowledge/draft: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /api/knowledge/draft status = %d, want 404/405", resp.StatusCode)
	}

	// 通过 Service 写入一条知识（模拟后台自动沉淀）
	createdItem, created, err := svc.Create(context.Background(), "app", "user", sampleCreateInput())
	if err != nil || !created {
		t.Fatalf("svc.Create: err=%v created=%v", err, created)
	}
	id := createdItem.ID

	// 列表：active 有 1 条；非法 status 400
	resp, err = http.Get(base + "/api/knowledge?status=active")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	m := decode(t, resp)
	if len(m["items"].([]any)) != 1 {
		t.Fatalf("active items = %v, want 1", m["items"])
	}
	resp, err = http.Get(base + "/api/knowledge?status=bogus")
	if err != nil {
		t.Fatalf("list bogus: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bogus status status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// 详情含来源
	resp, err = http.Get(base + "/api/knowledge/" + id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	m = decode(t, resp)
	itemMap := m["item"].(map[string]any)
	if _, leak := itemMap["dedupKey"]; leak {
		t.Fatalf("dedupKey leaked to frontend")
	}
	srcs := m["sources"].([]any)
	if len(srcs) != 1 {
		t.Fatalf("sources = %d, want 1", len(srcs))
	}
	quote := srcs[0].(map[string]any)["quoteText"].(string)
	if !strings.Contains(quote, "checkpoint") {
		t.Fatalf("quote = %q", quote)
	}

	// 详情 404
	resp, err = http.Get(base + "/api/knowledge/no-such-id")
	if err != nil {
		t.Fatalf("get missing: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()

	// 编辑：改提炼不改引用
	patch := `{"aiSummary": "用户改过的提炼", "title": "checkpoint 补充"}`
	req, _ := http.NewRequest(http.MethodPatch, base+"/api/knowledge/"+id, strings.NewReader(patch))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	resp, _ = http.Get(base + "/api/knowledge/" + id)
	m = decode(t, resp)
	if m["item"].(map[string]any)["aiSummary"] != "用户改过的提炼" {
		t.Fatalf("aiSummary not updated")
	}
	if got := m["sources"].([]any)[0].(map[string]any)["quoteText"].(string); got != quote {
		t.Fatalf("quote changed after edit: %q", got)
	}

	// 归档 + 归档列表
	req, _ = http.NewRequest(http.MethodPatch, base+"/api/knowledge/"+id, strings.NewReader(`{"status":"archived"}`))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	resp, _ = http.Get(base + "/api/knowledge?status=archived")
	m = decode(t, resp)
	if len(m["items"].([]any)) != 1 {
		t.Fatalf("archived items = %v, want 1", m["items"])
	}

	// 删除幂等 + 之后 404
	req, _ = http.NewRequest(http.MethodDelete, base+"/api/knowledge/"+id, nil)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204", resp.StatusCode)
	}
	resp.Body.Close()
	req, _ = http.NewRequest(http.MethodDelete, base+"/api/knowledge/"+id, nil)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("idempotent delete status = %d, want 204", resp.StatusCode)
	}
	resp.Body.Close()
	resp, _ = http.Get(base + "/api/knowledge/" + id)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("after delete status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestHTTPOPTIONSPreflight 预检放行 PATCH/DELETE 且带正确方法集。
func TestHTTPOPTIONSPreflight(t *testing.T) {
	srv, _ := newTestHTTP(t)
	req, _ := http.NewRequest(http.MethodOptions, srv.URL+"/api/knowledge", nil)
	req.Header.Set("Access-Control-Request-Method", "PATCH")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", resp.StatusCode)
	}
	if methods := resp.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(methods, "PATCH") || !strings.Contains(methods, "DELETE") {
		t.Fatalf("allow-methods = %q", methods)
	}
}

// TestHTTPEventsSSE 订阅 SSE 后做 创建→幂等重复（静默）→编辑→删除，按序收到三种事件。
func TestHTTPEventsSSE(t *testing.T) {
	srv, svc := newTestHTTP(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/knowledge/events", nil)
	evResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer evResp.Body.Close()
	if ct := evResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}

	item, created, err := svc.Create(ctx, "app", "user", sampleCreateInput())
	if err != nil || !created {
		t.Fatalf("svc.Create: err=%v created=%v", err, created)
	}
	id := item.ID
	if _, dupCreated, err := svc.Create(ctx, "app", "user", sampleCreateInput()); err != nil || dupCreated {
		t.Fatalf("idempotent create: err=%v created=%v", err, dupCreated)
	}
	req, _ = http.NewRequest(http.MethodPatch, srv.URL+"/api/knowledge/"+id, strings.NewReader(`{"aiSummary":"改"}`))
	if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatalf("patch: %v", err)
	} else {
		resp.Body.Close()
	}
	req, _ = http.NewRequest(http.MethodDelete, srv.URL+"/api/knowledge/"+id, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatalf("delete: %v", err)
	} else {
		resp.Body.Close()
	}

	reader := bufio.NewReader(evResp.Body)
	want := []string{EventCreated, EventUpdated, EventDeleted}
	for _, w := range want {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read event %q: %v", w, err)
		}
		if line == "\n" {
			line, err = reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read event %q after blank: %v", w, err)
			}
		}
		if !strings.HasPrefix(line, "data: ") {
			t.Fatalf("unexpected line %q", line)
		}
		var ev KnowledgeEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("unmarshal event: %v", err)
		}
		if ev.Kind != w {
			t.Fatalf("event kind = %q, want %q", ev.Kind, w)
		}
		if ev.Item == nil {
			t.Fatalf("event %s missing item", w)
		}
	}
	extra := make(chan string, 1)
	go func() {
		for {
			line, _ := reader.ReadString('\n')
			if line != "\n" {
				extra <- line
				return
			}
		}
	}()
	select {
	case line := <-extra:
		t.Fatalf("unexpected extra event frame: %q", line)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	_, _ = io.Copy(io.Discard, evResp.Body)
}

// TestBridgeExtraRoutes 端到端：bridge.Deps.Extra 整组注册后知识端点经桥可达。
func TestBridgeExtraRoutes(t *testing.T) {
	svc := NewService(newTestStore(t))
	b := bridge.New(0, "test", "", bridge.Deps{Extra: NewHTTP(svc, "app", "user").Register})
	b.Start()
	defer b.Stop()
	if err := b.StartErr(); err != nil {
		t.Fatalf("bridge start: %v", err)
	}
	resp, err := http.Get("http://localhost:" + strconv.Itoa(b.Port()) + "/api/knowledge?status=active")
	if err != nil {
		t.Fatalf("list via bridge: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list via bridge status = %d, want 200", resp.StatusCode)
	}
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := m["items"]; !ok {
		t.Fatalf("missing items field: %v", m)
	}
}
