// m32-accept M3.2 真实场景验收 CLI：以真实知识库快照 + 真实模型跑生成前召回链路。
//
// 用法（仓库根执行）：
//
//	go run ./cmd/m32-accept -list            # 列出知识库快照条目
//	go run ./cmd/m32-accept -seed            # 向快照副本注入验收语料（不动日常数据）
//	go run ./cmd/m32-accept -ask "问题"      # 单问：打印召回明细 + 最终回答
//
// 数据安全：会话库与记忆库先复制到临时目录再打开，验收产生的会话/事件全部落在副本，
// 不触碰 data/ 下的日常数据。模型配置从副本库读取，缺省时回退 config.yaml 的 model 段。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"absorb-agent/internal/chat"
	"absorb-agent/internal/conf"
	"absorb-agent/internal/knowledge"
	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
)

func main() {
	list := flag.Bool("list", false, "列出知识库快照条目")
	seed := flag.Bool("seed", false, "向快照副本注入验收语料")
	fresh := flag.Bool("fresh", false, "强制从日常库重拷验收副本（丢弃已注入语料）")
	ask := flag.String("ask", "", "以给定问题跑一次完整问答")
	configPath := flag.String("config", "config/config.yaml", "配置文件路径（相对仓库根）")
	flag.Parse()

	cfg := conf.LoadConfig(*configPath)
	sessPath, memPath, cleanup := copyStores(cfg, *fresh)
	defer cleanup()

	sessSvc, err := store.New(cfg.Store.Backend, sessPath)
	if err != nil {
		log.Fatalf("打开会话库副本失败: %v", err)
	}
	defer sessSvc.Close()
	cfg.Memory.DBPath = memPath // 记忆库同样指向副本

	ctx := context.Background()
	if err := ensureDefaultModel(ctx, sessSvc, cfg); err != nil {
		log.Fatalf("%v", err)
	}

	ks := knowledge.NewService(sessSvc.Storage())
	switch {
	case *list:
		dumpKnowledge(ctx, ks)
	case *seed:
		seedAcceptCorpus(ctx, sessSvc.Storage())
	default:
		if *ask != "" {
			if err := runAsk(ctx, sessSvc, ks, cfg, *ask); err != nil {
				log.Fatalf("问答失败: %v", err)
			}
			return
		}
		flag.Usage()
	}
}

// copyStores 准备验收库副本：固定临时路径，缺文件时从日常库复制（跨调用持久，
// -seed 注入的语料对后续 -ask 可见）；fresh=true 时强制重拷。
func copyStores(cfg conf.Config, fresh bool) (sessPath, memPath string, cleanup func()) {
	tmp := filepath.Join(os.TempDir(), "m32-accept")
	if fresh {
		os.RemoveAll(tmp)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		log.Fatalf("创建验收目录失败: %v", err)
	}
	cleanup = func() {} // 副本持久复用，不做清理
	sessPath = filepath.Join(tmp, "sessions.db")
	if _, err := os.Stat(sessPath); err != nil || fresh {
		if _, err := copyFile(cfg.Store.SQLite.Path, sessPath); err != nil {
			log.Fatalf("复制会话库失败: %v", err)
		}
	}
	memPath = filepath.Join(tmp, "memory.db")
	if _, err := os.Stat(cfg.Memory.DBPath); err == nil {
		if _, err := os.Stat(memPath); err != nil || fresh {
			if _, err := copyFile(cfg.Memory.DBPath, memPath); err != nil {
				log.Fatalf("复制记忆库失败: %v", err)
			}
		}
	} else {
		memPath = ":memory:" // 记忆库缺省时用内存库，不影响验收主链路
	}
	return sessPath, memPath, cleanup
}

// copyFile 复制单个文件并返回目标路径。
func copyFile(src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	// 成功路径由 return 显式 Close 上抛错误；错误路径手动关闭，避免 defer 双关
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return "", err
	}
	return dst, out.Close()
}

// ensureDefaultModel 保证副本库里有默认模型配置（日常库已迁移时直接可用）。
func ensureDefaultModel(ctx context.Context, sessSvc *store.SessionService, cfg conf.Config) error {
	if mc, err := sessSvc.GetDefaultModelConfig(ctx, chat.AppName); err == nil && mc != nil {
		return nil
	}
	migrated, err := sessSvc.MigrateLegacyModelConfig(ctx, chat.AppName,
		cfg.Model.Name, cfg.Model.APIKey, cfg.Model.BaseURL,
		cfg.Model.Temperature, cfg.Model.MaxTokens, cfg.Model.Thinking.Enabled)
	if err != nil {
		return err
	}
	if !migrated {
		return fmt.Errorf("副本库与 config.yaml 均无可用默认模型")
	}
	return nil
}

// dumpKnowledge 列出快照中的 active 知识条目（标题/个人理解有无/摘录片段）。
func dumpKnowledge(ctx context.Context, ks *knowledge.Service) {
	items, err := ks.List(ctx, chat.AppName, chat.UserID, storage.KnowledgeStatusActive)
	if err != nil {
		log.Fatalf("读取知识列表失败: %v", err)
	}
	fmt.Printf("active 知识条目 %d 条：\n\n", len(items))
	for _, it := range items {
		mark := "（无个人理解）"
		if strings.TrimSpace(it.UserUnderstanding) != "" {
			mark = "（有个人理解）"
		}
		fmt.Printf("- %s | %s %s\n", it.ID, it.Title, mark)
		if s := strings.TrimSpace(it.UserUnderstanding); s != "" {
			fmt.Printf("    理解: %s\n", truncate(s, 60))
		}
		if s := strings.TrimSpace(it.AISummary); s != "" {
			fmt.Printf("    提炼: %s\n", truncate(s, 60))
		}
	}
}

// acceptSources 验收语料：与 7.md §九 场景一一对应（副本库内造数，不动日常数据）。
type acceptSource struct {
	quote string
}

// seedAcceptCorpus 注入三条验收知识：
//   - k-acc-1 RAG 检索质量（有个人理解）→ 场景 1 历史理解被正确消费
//   - k-acc-2 CPU 缓存（有个人理解）→ 场景 2 跨领域不误召回（问浏览器 HTTP 缓存）
//   - k-acc-3 流式输出（仅 AI 提炼，无个人理解）→ 场景 3 不得冒充用户观点
func seedAcceptCorpus(ctx context.Context, st storage.Storage) {
	base := time.Now().Add(-72 * time.Hour)
	items := []struct {
		id, title, summary, understanding, quote string
	}{
		{"k-acc-1", "检索质量决定 RAG 回答质量",
			"RAG 回答不佳时多数根因在检索环节：召回不全、排序噪声或分块不当，应先诊断检索结果再考虑换模型。",
			"当 RAG 的回答质量不佳时，应该先检查检索结果（召回与排序），而不是立即更换大模型。",
			"检索质量不足是 RAG 回答劣化的首要根因，先看召回与排序，再看生成端。"},
		{"k-acc-2", "CPU 缓存局部性与命中率",
			"程序性能往往取决于缓存命中率而非指令数，时间/空间局部性好的数据布局能显著减少主存访问。",
			"优化数据布局比微调指令更有效，因为缓存命中差距是数量级的。",
			"缓存行与预取决定了热循环的真实吞吐。"},
		{"k-acc-3", "流式输出与首 token 延迟",
			"流式输出不降低总耗时，但显著改善首 token 延迟感知；预取与增量渲染决定体验上限。",
			"",
			"首 token 延迟是主观速度感的主要来源。"},
	}
	for i, it := range items {
		item := &storage.KnowledgeItem{
			ID: it.id, AppName: chat.AppName, UserID: chat.UserID,
			Title: it.title, AISummary: it.summary, UserUnderstanding: it.understanding,
			Status:   storage.KnowledgeStatusActive,
			DedupKey: "dk-accept-" + it.id,
		}
		src := &storage.KnowledgeSource{
			ID: "src-" + it.id, ItemID: item.ID, AppName: chat.AppName, UserID: chat.UserID,
			SourceType: storage.KnowledgeSourceQuote, QuoteText: it.quote,
			SourceTitle: "验收语料来源 " + it.title,
		}
		if _, _, err := st.CreateKnowledge(ctx, chat.AppName, chat.UserID, item, []*storage.KnowledgeSource{src}); err != nil {
			log.Fatalf("注入 %s 失败: %v", it.id, err)
		}
		_ = base
		_ = i
	}
	fmt.Println("验收语料已注入副本库（3 条：RAG 检索质量 / CPU 缓存 / 流式输出 quote-only）")
}

// runAsk 走完整生产链路（PrepareInvocation 含生成前召回 + 真实模型），打印召回明细与回答。
func runAsk(ctx context.Context, sessSvc *store.SessionService, ks *knowledge.Service, cfg conf.Config, question string) error {
	ps, err := chat.NewPromptStrategy(cfg.Model.Variant,
		chat.WithProfilePath(filepath.Join("data", "profile.md")),
		chat.WithProfileGate(chat.NewMemoryGate(false)))
	if err != nil {
		return err
	}
	dm := chat.NewDynamicModel(sessSvc, func() string { return cfg.Proxy.URL })
	r, err := chat.NewRunner(cfg, func() string { return cfg.Proxy.URL }, dm, ps, sessSvc, chat.NewMemoryGate(false))
	if err != nil {
		return err
	}
	defer r.Close()

	prep, err := chat.PrepareInvocation(ctx, chat.AppName, chat.UserID, chat.InvocationInput{
		Question: question,
	}, chat.InvocationDeps{
		SessionSvc: sessSvc,
		PS:         ps,
		Knowledge:  ks,
	})
	if err != nil {
		return err
	}

	// 召回明细：Prompt 实际收到什么，UI 将展示什么（同源）
	res := prep.KnowledgeResult
	fmt.Printf("=== 召回明细 kind=%s keywords=%v candidates=%d\n", res.Kind, res.Keywords, len(res.Candidates))
	for i, c := range res.Candidates {
		fmt.Printf("  [%d] %s score=%d coverage=%.2f matched=%v\n", i+1, c.Title, c.Score, c.Coverage, c.MatchedKeywords)
	}
	if injected := strings.Count(prep.Message.Content, "[知识 "); injected > 0 {
		fmt.Printf("  Prompt 注入 <prior_knowledge> 块，%d 条\n", injected)
	} else {
		fmt.Println("  Prompt 未注入知识块（零召回/未过门槛）")
	}

	fmt.Println("=== 回答 ===")
	ch, err := r.Run(prep.RunCtx, chat.UserID, prep.SessionID, prep.Message, prep.RunOpts...)
	if err != nil {
		return err
	}
	var sb strings.Builder
	var finalFull string
	for evt := range ch {
		if evt.Response == nil || len(evt.Response.Choices) == 0 {
			continue
		}
		if c := evt.Response.Choices[0]; c.Delta.Content != "" {
			sb.WriteString(c.Delta.Content)
		}
		if evt.IsFinalResponse() {
			if s := evt.Response.Choices[0].Message.Content; s != "" {
				finalFull = s
			}
		}
	}
	answer := finalFull
	if answer == "" {
		answer = sb.String()
	}
	fmt.Println(strings.TrimSpace(answer))
	// 关键措辞自检：个人理解缺失时不得出现「你之前认为」类表述
	fmt.Println("=== 措辞检查 ===")
	for _, bad := range []string{"你之前认为", "你曾认为", "你之前的理解是"} {
		if strings.Contains(answer, bad) {
			fmt.Printf("  命中禁用表述: %s\n", bad)
		}
	}
	fmt.Println("（无输出 = 未命中禁用表述）")
	return nil
}

// truncate 按 rune 截断展示文本。
func truncate(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}
