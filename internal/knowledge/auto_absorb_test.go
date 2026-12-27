package knowledge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/kind"
	"absorb-agent/internal/store/storage"
)

type fakeAutoAbsorbModel struct {
	mu      sync.Mutex
	replies []string
	errs    []error
	prompts []string
	idx     int
}

func (f *fakeAutoAbsorbModel) Info() model.Info { return model.Info{Name: "fake-absorb"} }

func (f *fakeAutoAbsorbModel) GenerateContent(_ context.Context, req *model.Request) (<-chan *model.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(req.Messages) > 1 {
		f.prompts = append(f.prompts, req.Messages[1].Content)
	}
	i := f.idx
	f.idx++
	if i < len(f.errs) && f.errs[i] != nil {
		return nil, f.errs[i]
	}
	reply := `{"actions":[],"skip_reason":"default"}`
	if i < len(f.replies) {
		reply = f.replies[i]
	}
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: reply}}},
		Usage:   &model.Usage{PromptTokens: 100, CompletionTokens: 30, TotalTokens: 130, PromptTokensDetails: model.PromptTokensDetails{CachedTokens: 60}},
	}
	close(ch)
	return ch, nil
}

func TestAutoAbsorbCleanAndExtractRounds(t *testing.T) {
	txt1 := "<user_profile>\nprofile\n</user_profile>\n<prior_knowledge>\nold knowledge\n</prior_knowledge>\n<page_content>\nhuge page\n</page_content>\n<page_context>\n标题：Bloom Filters Guide\n</page_context>\n<reference_material>\n【引用1】\nBloom filter uses k hashes.\n\n【引用2】\nFalse positives can occur.\n</reference_material>\n问题：什么是假阳性？"
	partTxt := txt1
	baseTime := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	rows := []storage.RawEventRow{
		// 1. 失败报错轮（应被跳过）
		{Seq: 1, Event: event.Event{Timestamp: baseTime, Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "问题：出错轮"}}}}}},
		{Seq: 2, Event: event.Event{Timestamp: baseTime.Add(time.Second), Response: &model.Response{Error: &model.ResponseError{Message: "boom"}, Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "An error occurred"}}}}}},
		// 2. ask_user 挂起轮（应被跳过）
		{Seq: 3, Event: event.Event{Timestamp: baseTime.Add(2 * time.Minute), Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: "问题：帮我讲讲"}}}}}},
		{Seq: 4, Event: event.Event{Timestamp: baseTime.Add(2*time.Minute + time.Second), Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, ToolCalls: []model.ToolCall{{Function: model.FunctionDefinitionParam{Name: "ask_user"}}}}}}}}},
		{Seq: 5, Event: event.Event{Timestamp: baseTime.Add(2*time.Minute + 2*time.Second), Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "请先回答上面的问题"}}}}}},
		// 3. 多模态 ContentParts + :::absorb-visual 正常轮（应保留并剥离脏块）
		{Seq: 6, Event: event.Event{Timestamp: baseTime.Add(5 * time.Minute), Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, ContentParts: []model.ContentPart{{Type: model.ContentTypeText, Text: &partTxt}, {Type: model.ContentTypeImage}}}}}}}},
		{Seq: 7, Event: event.Event{Timestamp: baseTime.Add(5*time.Minute + 3*time.Second), InvocationID: "inv-7", Response: &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: ":::absorb-visual\n---\ntemplate: sheet\ntitle: Bloom\n---\n\nBloom filter 只会有假阳性。\n```mermaid\ngraph TD;A-->B;\n```\n:::"}}}}}},
	}

	rounds := extractCleanRounds(rows)
	if len(rounds) != 1 {
		t.Fatalf("expected 1 clean round, got %d: %+v", len(rounds), rounds)
	}
	r := rounds[0]
	if r.Question != "什么是假阳性？" {
		t.Fatalf("unexpected cleaned question: %q", r.Question)
	}
	if len(r.Quotes) != 2 || r.Quotes[0] != "Bloom filter uses k hashes." {
		t.Fatalf("unexpected quotes: %+v", r.Quotes)
	}
	if r.FallbackTitle != "Bloom Filters Guide" {
		t.Fatalf("unexpected fallback title: %q", r.FallbackTitle)
	}
	if strings.Contains(r.Answer, "absorb-visual") || strings.Contains(r.Answer, "graph TD") || !strings.Contains(r.Answer, "Bloom filter 只会有假阳性") {
		t.Fatalf("unexpected cleaned answer: %q", r.Answer)
	}

	prompt, dedupQuotes := buildAutoAbsorbPrompt("", "", "https://example.com/bf", rounds)
	if len(dedupQuotes) != 2 {
		t.Fatalf("expected 2 dedup quotes, got %d", len(dedupQuotes))
	}
	for _, forbidden := range []string{"<user_profile>", "<prior_knowledge>", "huge page", "old knowledge"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("prompt leaked forbidden content %q:\n%s", forbidden, prompt)
		}
	}
	if !strings.Contains(prompt, "Bloom Filters Guide") || !strings.Contains(prompt, "什么是假阳性？") {
		t.Fatalf("prompt missing expected content:\n%s", prompt)
	}
}

func TestAutoAbsorbTurnMetaDecouplesFromPromptTemplate(t *testing.T) {
	baseTime := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	meta := storage.TurnMeta{
		Question:  "文章提了两个问题：一是假阳性，二是不能删除，为什么不能删除？",
		Quotes:    []string{"Bloom filter uses k hash functions and an m-bit array."},
		PageTitle: "Stream Processing and Probabilistic Methods",
		PageURL:   "https://example.com/bf",
	}
	// 故意在 Prompt 里放入未知 XML 标签 + 不再使用“问题：”前缀，验证 TurnMeta 完全免疫模板变化
	userEvt := storage.AttachTurnMeta(&event.Event{
		Timestamp: baseTime,
		Response: &model.Response{Choices: []model.Choice{{Message: model.Message{
			Role:    model.RoleUser,
			Content: "<future_unknown_block>secret prompt text</future_unknown_block>\nQuestion: something else",
		}}}},
	}, meta)

	rows := []storage.RawEventRow{
		{Seq: 1, Event: *userEvt},
		{Seq: 2, Event: event.Event{
			Timestamp: baseTime.Add(2 * time.Second),
			Response: &model.Response{Choices: []model.Choice{{Message: model.Message{
				Role:    model.RoleAssistant,
				Content: "因为多个元素共用同一个 bit 位，清零会影响其他元素，产生假阴性。",
			}}}},
		}},
	}

	rounds := extractCleanRounds(rows)
	if len(rounds) != 1 {
		t.Fatalf("expected 1 round, got %d", len(rounds))
	}
	if rounds[0].Question != meta.Question {
		t.Fatalf("question truncated or altered: got=%q want=%q", rounds[0].Question, meta.Question)
	}
	if len(rounds[0].Quotes) != 1 || rounds[0].Quotes[0] != meta.Quotes[0] {
		t.Fatalf("unexpected quotes: %+v", rounds[0].Quotes)
	}
	if rounds[0].FallbackTitle != meta.PageTitle {
		t.Fatalf("unexpected title: %q", rounds[0].FallbackTitle)
	}
	prompt, _ := buildAutoAbsorbPrompt("", "", meta.PageURL, rounds)
	if strings.Contains(prompt, "secret prompt text") || strings.Contains(prompt, "future_unknown_block") {
		t.Fatalf("prompt leaked injected block despite TurnMeta:\n%s", prompt)
	}
	if !strings.Contains(prompt, meta.Question) {
		t.Fatalf("prompt missing intact question:\n%s", prompt)
	}
}

func TestSelectActiveClusterGapAndLimit(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	rounds := []cleanRound{
		{FinalSeq: 2, Time: t0},
		{FinalSeq: 4, Time: t0.Add(2 * time.Hour)}, // 超过 1 小时，断开
		{FinalSeq: 6, Time: t0.Add(2*time.Hour + 5*time.Minute)},
		{FinalSeq: 8, Time: t0.Add(2*time.Hour + 10*time.Minute)},
	}
	cl := selectActiveCluster(rounds, time.Hour, 2)
	if len(cl) != 2 || cl[0].FinalSeq != 6 || cl[1].FinalSeq != 8 {
		t.Fatalf("unexpected cluster: %+v", cl)
	}
}

func seedReadingRound(t *testing.T, st storage.Storage, sess *session.Session, scopeID, url, title, userMsg, asstMsg string, ts time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertScopeURL(ctx, sess.AppName, sess.UserID, sess.ID, scopeID, url); err != nil {
		t.Fatalf("UpsertScopeURL: %v", err)
	}
	if title != "" {
		if err := st.SavePageText(ctx, sess.AppName, sess.UserID, sess.ID, scopeID, title, "page body"); err != nil {
			t.Fatalf("SavePageText: %v", err)
		}
	}
	uEv := &event.Event{
		Version:   event.CurrentVersion,
		FilterKey: scopeID,
		Timestamp: ts,
		Response:  &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleUser, Content: userMsg}}}},
	}
	aEv := &event.Event{
		Version:      event.CurrentVersion,
		FilterKey:    scopeID,
		Timestamp:    ts.Add(2 * time.Second),
		InvocationID: "inv-" + scopeID,
		Response:     &model.Response{Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: asstMsg}}}},
	}
	if err := st.AppendEvent(ctx, sess, uEv); err != nil {
		t.Fatalf("AppendEvent user: %v", err)
	}
	if err := st.AppendEvent(ctx, sess, aEv); err != nil {
		t.Fatalf("AppendEvent assistant: %v", err)
	}
}

func TestAutoAbsorberSweepCreateSkipMergeAndRetry(t *testing.T) {
	st := newTestStore(t)
	svc := NewService(st)
	ctx := context.Background()
	app, user := "absorb", "u1"

	// 准备会话与阅读内容
	sess, err := st.CreateSession(ctx, session.Key{AppName: app, UserID: user, SessionID: "s1"}, nil)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	now := time.Now()
	scopeA := storage.ScopeID("https://example.com/pprof")
	seedReadingRound(t, st, sess, scopeA, "https://example.com/pprof", "Go pprof",
		"<reference_material>\npprof samples CPU every 10ms.\n</reference_material>\n问题：pprof 采样有什么坑？",
		"10 秒窗口短容易漏 GC 高峰。", now.Add(-40*time.Minute))
	// 通用对话不应被扫到
	seedReadingRound(t, st, sess, kind.ScopeGeneral, "general", "", "问题：随便聊聊", "好的。", now.Add(-40*time.Minute))

	// 1. 第一次巡检：模拟模型返回 skip（不推进 absorbed_seq，只推进 evaluated_seq）
	fm := &fakeAutoAbsorbModel{
		replies: []string{
			`{"actions":[],"skip_reason":"只有一轮还不够深"}`,
		},
	}
	// 设置时钟在未来 30 分钟，使刚写入的 scope_urls.last_seen（当前时间）满足 15 分钟静默条件
	clockNow := now.Add(30 * time.Minute)
	absorber := NewAutoAbsorber(svc, st, fm, app, user,
		WithClock(func() time.Time { return clockNow }),
		WithActiveAfter(now.Add(-time.Hour)),
		WithIdleAfter(15*time.Minute),
	)

	n, err := absorber.SweepOnce(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("sweep 1: n=%d err=%v", n, err)
	}
	items, _ := svc.List(ctx, app, user, "")
	if len(items) != 0 {
		t.Fatalf("expected 0 items after skip, got %d", len(items))
	}

	// 2. 再次巡检应无新候选（evaluated_seq 已推进）
	n, err = absorber.SweepOnce(ctx, 5)
	if err != nil || n != 0 {
		t.Fatalf("sweep 2 expected 0, got n=%d err=%v", n, err)
	}

	// 3. 用户回来追问第 2 轮 → 因为 skip 没推进 absorbed_seq，两轮应被一起打包送给门控并触发 create
	seedReadingRound(t, st, sess, scopeA, "https://example.com/pprof", "Go pprof",
		"问题：那 mutex 剖面呢？我以后查高延迟先看 mutex。",
		"mutex profile 测锁争用等待时间。", now.Add(-35*time.Minute))
	fm.replies = append(fm.replies, `{"actions":[{"action":"create","title":"pprof 采样与 mutex 排查","ai_summary":"10 秒窗口易漏高峰，mutex profile 测锁争用。","user_understanding":"查高延迟先看 mutex 剖面。","reason":"两轮追问形成排查决策"}]}`)

	clockNow = now.Add(50 * time.Minute)
	n, err = absorber.SweepOnce(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("sweep 3: n=%d err=%v", n, err)
	}
	// 确认两轮都被打包进了第二次 prompt
	if len(fm.prompts) != 2 || !strings.Contains(fm.prompts[1], "pprof 采样有什么坑") || !strings.Contains(fm.prompts[1], "mutex 剖面") {
		t.Fatalf("expected both rounds in 2nd gate prompt, got:\n%s", fm.prompts[len(fm.prompts)-1])
	}
	items, _ = svc.List(ctx, app, user, storage.KnowledgeStatusActive)
	if len(items) != 1 {
		t.Fatalf("expected 1 created item, got %d", len(items))
	}
	createdID := items[0].ID
	_, srcs, _ := svc.Get(ctx, app, user, createdID)
	if len(srcs) != 1 || srcs[0].SourceType != storage.KnowledgeSourceQuote || srcs[0].QuoteText != "pprof samples CPU every 10ms." {
		t.Fatalf("expected 1 quote source, got %+v", srcs)
	}

	// 4. 另一篇新文章讨论同一主题 → 命中 merge + 二次无损合并 + 追加新来源且保留旧 user_understanding
	scopeB := storage.ScopeID("https://example.com/pprof-block")
	seedReadingRound(t, st, sess, scopeB, "https://example.com/pprof-block", "Go Block Profile",
		"问题：block profile 和 mutex profile 有何区别？",
		"block 包含 channel/select 阻塞，mutex 仅测锁竞争。", now.Add(-20*time.Minute))
	fm.replies = append(fm.replies,
		// 门控命中 merge（不带新用户观点）
		`{"actions":[{"action":"merge","merge_target_id":"`+createdID+`","title":"pprof 剖面区分","ai_summary":"block 含 channel 阻塞，mutex 仅测锁竞争。","user_understanding":"","reason":"同一主题补充"}]}`,
		// 二次无损合并故意返回空 user_understanding，测试硬保护是否保留旧观点
		`{"title":"pprof 采样与锁/阻塞剖面","ai_summary":"10 秒窗口易漏高峰；mutex 测锁争用，block 还覆盖 channel 阻塞。","user_understanding":""}`,
	)

	clockNow = now.Add(70 * time.Minute)
	n, err = absorber.SweepOnce(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("sweep 4 merge: n=%d err=%v", n, err)
	}
	merged, mergedSrcs, _ := svc.Get(ctx, app, user, createdID)
	if merged.Title != "pprof 采样与锁/阻塞剖面" {
		t.Fatalf("unexpected merged title: %q", merged.Title)
	}
	if merged.UserUnderstanding != "查高延迟先看 mutex 剖面。" {
		t.Fatalf("old user_understanding was lost: %q", merged.UserUnderstanding)
	}
	if len(mergedSrcs) != 2 {
		t.Fatalf("expected 2 sources after merge, got %d", len(mergedSrcs))
	}

	// 5. 在途会话（isBusy=true）必须跳过；LLM 连续失败后不推进游标，超过 maxFails 不再重试
	scopeC := storage.ScopeID("https://example.com/raft")
	seedReadingRound(t, st, sess, scopeC, "https://example.com/raft", "Raft", "问题：为什么随机超时？", "避免活锁。", now.Add(-10*time.Minute))
	busy := true
	absorber.isBusy = func(sid string) bool { return busy }
	clockNow = now.Add(90 * time.Minute)
	n, err = absorber.SweepOnce(ctx, 5)
	if err != nil || n != 0 {
		t.Fatalf("busy session should be skipped, got n=%d err=%v", n, err)
	}

	busy = false
	fm.errs = make([]error, fm.idx+3)
	fm.errs[fm.idx] = errors.New("net timeout 1")
	fm.errs[fm.idx+1] = errors.New("net timeout 2")
	fm.errs[fm.idx+2] = errors.New("net timeout 3")
	for attempt := 0; attempt < 4; attempt++ {
		_, _ = absorber.SweepOnce(ctx, 5)
	}
	// 最多只尝试 3 次（第 4 次因 fail_count==3 被 SQL 过滤）
	if fm.idx != len(fm.errs) {
		t.Fatalf("expected exactly 3 failed attempts, fm.idx=%d want=%d", fm.idx, len(fm.errs))
	}

	// 验证服务层 Recall / Compare 统计入口
	svc.RecordRecall(ctx, app, user, []string{createdID})
	svc.RecordCompare(ctx, app, user, createdID)
	finalItem, _, err := svc.Get(ctx, app, user, createdID)
	if err != nil {
		t.Fatalf("svc.Get final: %v", err)
	}
	if finalItem.RecallCount != 1 || finalItem.CompareCount != 1 {
		t.Fatalf("expected recall=1 compare=1, got recall=%d compare=%d",
			finalItem.RecallCount, finalItem.CompareCount)
	}
}

// TestAutoAbsorbRealDBOfflineSmoke 离线冒烟验证：设 ABSORB_REAL_DB=<sessions.db> 时，
// 将真实库拷贝到临时目录执行 v11→v12 迁移、候选扫描与 Go 版输入清洗，验证零报错、零脏块泄露。
func TestAutoAbsorbRealDBOfflineSmoke(t *testing.T) {
	src := strings.TrimSpace(os.Getenv("ABSORB_REAL_DB"))
	if src == "" {
		t.Skip("设 ABSORB_REAL_DB=<sessions.db> 运行真实库离线迁移与清洗冒烟测试")
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read real db: %v", err)
	}
	tmpDB := filepath.Join(t.TempDir(), "sessions.db")
	if err := os.WriteFile(tmpDB, raw, 0o600); err != nil {
		t.Fatalf("copy real db: %v", err)
	}
	st, err := storage.New("sqlite", tmpDB)
	if err != nil {
		t.Fatalf("open & migrate real db: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	info, err := st.SchemaInfo(ctx)
	if err != nil || info.Version != 14 {
		t.Fatalf("SchemaInfo: version=%d err=%v, want 14", info.Version, err)
	}
	cands, err := st.ListAutoAbsorbCandidates(ctx, "absorb-reader", "absorb-user",
		time.Unix(0, 0), time.Now().Add(time.Hour), kind.ScopeGeneral, 3, 100)
	if err != nil {
		t.Fatalf("ListAutoAbsorbCandidates: %v", err)
	}
	if len(cands) == 0 {
		t.Fatalf("expected non-zero candidates from real db")
	}
	cleanCount := 0
	for _, c := range cands {
		if c.ScopeID == kind.ScopeGeneral {
			t.Fatalf("general scope leaked into candidates")
		}
		rows, err := st.ListScopeRawEventsAfter(ctx,
			session.Key{AppName: "absorb-reader", UserID: "absorb-user", SessionID: c.SessionID},
			c.ScopeID, 0)
		if err != nil {
			t.Fatalf("ListScopeRawEventsAfter(%s/%s): %v", c.SessionID, c.ScopeID, err)
		}
		rounds := extractCleanRounds(rows)
		cluster := selectActiveCluster(rounds, autoAbsorbMaxClusterGap, autoAbsorbMaxRounds)
		if len(cluster) == 0 {
			continue
		}
		prompt, _ := buildAutoAbsorbPrompt("", c.PageTitle, c.URL, cluster)
		for _, bad := range []string{"<user_profile>", "<related_memories>", "<prior_knowledge>", "<page_content>"} {
			if strings.Contains(prompt, bad) {
				t.Fatalf("prompt leaked %s on %s/%s", bad, c.SessionID, c.ScopeID)
			}
		}
		cleanCount++
	}
	t.Logf("real DB migrated to v%d: candidates=%d, clean_windows=%d", info.Version, len(cands), cleanCount)
}
