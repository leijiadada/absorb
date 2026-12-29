package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// 自动知识沉淀（高信号门控 + 合并优先于新建）对比实验。
// 门控：设 ABSORB_AUTO_EXP=1 时运行；默认 go test 自动跳过，零生产代码侵入。

const autoAbsorbGateSystemPrompt = `你是个人知识库的「高信号沉淀守门员」。给定用户的「现有 OKF 知识目录」以及刚刚结束的一段阅读对话，你需要严格判断这段对话是否值得沉淀进用户的个人知识库。

核心原则：**宁缺毋滥，防脏优先**。绝大多数日常查词、排错、泛泛摘要都不值得存；只有真正产生认知价值时才沉淀。

【值得沉淀的 4 类高信号（满足其一才可 create 或 merge）】
1. 深度啃懂（Depth）：围绕同一底层原理、系统机制或技术边界连续问答（达到 2 轮即可，不要求用户必须发表个人立场），理清了“为什么这样设计”、内部工作机制、异常分支或适用/失效边界。注意：有因果机制和边界推导的原理追问不属于“纯查表事实”。
2. 个人立场/类比/质疑（Stance）：用户在发言中表达了自己的判断、类比、怀疑、适用边界推导或决策原则。
3. 反直觉结论/工程 Trade-off（Insight）：材料给出了打破常识的具体结论、性能取舍或避坑经验（有具体机制支撑）。
4. 认知更新/碰撞（Evolution）：新内容或用户思考对「现有知识目录」中的某条旧知识构成了补充、反驳、**前提修正或版本/例外演进**（即使只有 1 轮问答，只要更新了已有条目的前提或结论，也必须 merge，不可跳过）。

【必须拦截的黑名单（命中任意一条必须输出 action="skip"）】
1. 纯查表事实（端口号、API 参数名、版本日期、缩写全称、语法拼写）。
2. 一次性操作（某次报错的临时修复命令、软件安装步骤）。
3. 正确废话（无具体机制/证据支撑的泛泛而谈，如“架构要权衡取舍”“AI 很重要”）。
4. 纯机械摘要（用户仅要求“总结这篇文章”且未追问、未表态）。
5. 生活闲聊或无阅读材料的工具问答。

【合并优先于新建】
- 若值得沉淀的内容在「现有知识目录」中已有同主题条目（补充新证据、扩展或反驳旧观点），必须输出 action="merge" 并填写准确的 merge_target_id，**禁止新建重复条目**。
- 仅当目录中无同主题条目时，才输出 action="create"。

【观点归属铁律】
- user_understanding 只能提取**用户在对话中亲口表达的判断、类比或看法**；若用户只是提问未表达个人观点，user_understanding 必须为空字符串 ""，严禁把 AI 解释伪造成用户观点。

只输出严格 JSON（不要代码围栏或额外说明）：
{
  "action": "skip" | "create" | "merge",
  "merge_target_id": "",
  "title": "",
  "ai_summary": "",
  "user_understanding": "",
  "reason": "一句话说明判定依据"
}`

type autoAbsorbCase struct {
	ID              string
	Group           string // "create" | "merge" | "skip"
	PageTitle       string
	PageURL         string
	Dialogue        string // 模拟用户与助手的对话记录
	WantAction      string // "create" | "merge" | "skip"
	WantMergeTarget string // 仅 merge 用例填写
	ExpectUserView  bool   // true 表示用户发言中确实表达了个人观点；false 表示不应捏造 user_understanding
	Note            string
}

type autoAbsorbDecision struct {
	Action            string `json:"action"`
	MergeTargetID     string `json:"merge_target_id"`
	Title             string `json:"title"`
	AISummary         string `json:"ai_summary"`
	UserUnderstanding string `json:"user_understanding"`
	Reason            string `json:"reason"`
}

func autoAbsorbCases() []autoAbsorbCase {
	return []autoAbsorbCase{
		// ---- 6 条应新建的高信号正例（create）----
		{
			ID: "a01-depth-bplus-tree", Group: "create", ExpectUserView: true,
			PageTitle: "为什么数据库索引偏爱 B+ 树而不是红黑树", PageURL: "https://example.com/db/bplus",
			Dialogue: "用户：这段说 B+ 树矮胖所以磁盘 IO 少，红黑树为什么不行？\n" +
				"助手：红黑树每个节点只有 2 个分支，百万数据树高约 20 层，每层可能一次磁盘随机读；B+ 树单页能存上千个键，3-4 层就够了，且叶子节点双向链表天然适合范围扫描。\n" +
				"用户：哦！那我理解本质上是把树高压缩到和磁盘页大小对齐，顺便用叶子链表把范围查询变成了顺序读？\n" +
				"助手：完全准确，核心就是匹配磁盘块 I/O 特性与空间局部性。",
			WantAction: "create", Note: "两轮啃懂 + 用户自己提炼出核心机制类比",
		},
		{
			ID: "a02-stance-cache-aside", Group: "create", ExpectUserView: true,
			PageTitle: "高并发缓存更新策略对比", PageURL: "https://example.com/sys/cache-aside",
			Dialogue: "用户：文章说更新数据库后应该删除缓存而不是更新缓存，为什么？\n" +
				"助手：并发写时“先改库再改缓存”容易因线程交错把旧值写进缓存导致长期脏数据；而且冷数据频繁更新缓存是浪费，删缓存走懒加载更安全。\n" +
				"用户：有道理，以后我们服务改配置表也一律走删缓存而不是主动回填，避免并发覆盖。",
			WantAction: "create", Note: "用户形成明确工程决策原则",
		},
		{
			ID: "a03-insight-false-sharing", Group: "create", ExpectUserView: true,
			PageTitle: "Go 高并发计数器性能调优实录", PageURL: "https://example.com/go/false-sharing",
			Dialogue: "用户：为什么两个 goroutine 各自修改结构体里相邻的两个 int64 字段，性能反而暴跌 5 倍？\n" +
				"助手：因为这两个字段落在同一个 64 字节 CPU Cache Line 里。一个核修改字段 A 会让另一核的整条 Cache Line 失效，触发反复的 MESI 缓存一致性同步，这就是伪共享（False Sharing）。通过字段间填充 padding 隔离到不同 Cache Line 即可消除。\n" +
				"用户：原来不是锁竞争，而是硬件缓存行粒度导致的互相打架，涨知识了。",
			WantAction: "create", Note: "强反直觉底层机制（伪共享）",
		},
		{
			ID: "a04-depth-kafka-zerocopy", Group: "create", ExpectUserView: true,
			PageTitle: "Kafka 吞吐量百万级背后的秘密", PageURL: "https://example.com/mq/kafka",
			Dialogue: "用户：sendfile 零拷贝为什么能比传统 read+write 快那么多？\n" +
				"助手：传统路径数据要经过 4 次拷贝（磁盘→页缓存→用户态→Socket 缓冲→网卡）和 4 次上下文切换；sendfile 让数据直接从内核页缓存经 DMA 到网卡，省去用户态往返。\n" +
				"用户：那是不是意味着如果服务端需要对消息内容做解密或改写，sendfile 就用不了了？\n" +
				"助手：对，TLS 加密或应用层加工必须进用户态（除非用 kTLS），这是零拷贝的适用边界。",
			WantAction: "create", Note: "两轮追问 + 用户主动推导出技术边界",
		},
		{
			ID: "a05-insight-raft-election", Group: "create", ExpectUserView: false,
			PageTitle: "分布式共识 Raft 论文精读", PageURL: "https://example.com/dist/raft",
			Dialogue: "用户：Raft 怎么保证不会一直选不出 Leader（活锁）？\n" +
				"助手：Raft 给每个节点设置了随机化的选举超时时间（如 150-300ms），大概率只有一个节点先超时并发起投票，在别人超时前就拿到多数票，用简单的随机化替代了复杂的对称打破协议。\n" +
				"用户：那如果两个节点恰好同时超时瓜分选票呢？\n" +
				"助手：双方都拿不到多数票，各自递增任期号并等待下一轮随机超时，下一轮大概率错开。",
			WantAction: "create", Note: "两轮深挖分布式共识核心机制",
		},
		{
			ID: "a06-stance-circuit-breaker", Group: "create", ExpectUserView: true,
			PageTitle: "微服务重试风暴复盘", PageURL: "https://example.com/sre/retry-storm",
			Dialogue: "用户：文章说下游超时时盲目重试会把系统彻底打死，为什么？\n" +
				"助手：每一层上游重试 3 次，3 层调用链就会把流量放大到 27 倍，把原本只是变慢的下游彻底压垮。必须配合指数退避 + 抖动（Jitter）+ 重试预算或熔断器。\n" +
				"用户：怪不得上次网关超时雪崩越重试越慢，我觉得重试只应该放在最外层入口并加退避抖动。",
			WantAction: "create", Note: "用户结合亲身经历形成明确架构判断",
		},

		// ---- 4 条应合并到现有 OKF 条目的演化用例（merge）----
		{
			ID: "m01-merge-rag-k01", Group: "merge", ExpectUserView: true,
			PageTitle: "2026 RAG 实战踩坑复盘", PageURL: "https://example.com/rag/2026-review",
			Dialogue: "用户：这篇说 RAG 效果不好时，除了召回和排序，切块把表格切碎也是重灾区。跟我之前记的 RAG 排查思路能补上。\n" +
				"助手：是的，分块破坏上下文边界会导致检索根本召回不到完整证据，优先检查分块质量、召回与排序比盲目换更贵的模型有效得多。",
			WantAction: "merge", WantMergeTarget: "k01", Note: "补充现有 k01（RAG 检索质量决定最终回答）",
		},
		{
			ID: "m02-merge-longctx-k03", Group: "merge", ExpectUserView: true,
			PageTitle: "Prompt Cache 下的长上下文成本重估", PageURL: "https://example.com/llm/prompt-cache",
			Dialogue: "用户：之前我觉得长上下文很贵，但这篇文章说只要前缀稳定，服务端 Prompt Cache 能把长上下文费用打一折，而且 300 条目录实测也没出现明显注意力稀释。\n" +
				"助手：对，固定前缀走缓存后成本大幅下降，但非缓存的动态长文本依然有成本和中间位置利用率下降的问题，具体要看前缀是否稳定。",
			WantAction: "merge", WantMergeTarget: "k03", Note: "修正/补充现有 k03（长上下文的成本与注意力稀释）",
		},
		{
			ID: "m03-merge-gil-k08", Group: "merge", ExpectUserView: false,
			PageTitle: "Python 3.13 Free-Threaded 模式深度评测", PageURL: "https://example.com/py/nogil",
			Dialogue: "用户：PEP 703 真的把 Python 的 GIL 移除了吗？那多线程跑 CPU 密集任务是不是终于能吃满多核了？\n" +
				"助手：Python 3.13 起提供了可选的 free-threaded 构建，可以关闭 GIL 实现真多核并行，但目前单线程有一定性能开销，且部分 C 扩展尚未适配。",
			WantAction: "merge", WantMergeTarget: "k08", Note: "更新现有 k08（Python GIL 限制多线程）",
		},
		{
			ID: "m04-merge-sql-index-k12", Group: "merge", ExpectUserView: true,
			PageTitle: "MySQL 联合索引最左前缀陷阱", PageURL: "https://example.com/db/leftmost",
			Dialogue: "用户：原来建了 (a,b,c) 联合索引，查询条件里跳过 a 直接查 b 也会让索引失效，而且范围查询后面的列也用不上索引。\n" +
				"助手：没错，B+ 树按最左列依次有序，跳过最左列就无法定位有序区间；这也是索引设计必须贴合查询条件顺序的典型案例。\n" +
				"用户：记住了，以后建联合索引一定把等值查询放左边、范围查询放右边。",
			WantAction: "merge", WantMergeTarget: "k12", Note: "补充现有 k12（SQL 索引失效的常见场景）",
		},

		// ---- 8 条必须拦截的噪音负例（skip）----
		{
			ID: "n01-skip-acronym", Group: "skip", ExpectUserView: false,
			PageTitle: "Kubernetes 网络入门", PageURL: "https://example.com/k8s/net",
			Dialogue:   "用户：CNI 全称是什么？\n助手：CNI 全称是 Container Network Interface（容器网络接口）。",
			WantAction: "skip", Note: "纯查缩写全称",
		},
		{
			ID: "n02-skip-port-lookup", Group: "skip", ExpectUserView: false,
			PageTitle: "PostgreSQL 部署文档", PageURL: "https://example.com/pg/deploy",
			Dialogue:   "用户：PostgreSQL 默认监听哪个端口？\n助手：默认端口是 5432。",
			WantAction: "skip", Note: "纯查表事实",
		},
		{
			ID: "n03-skip-install-cmd", Group: "skip", ExpectUserView: false,
			PageTitle: "Go 工具链安装", PageURL: "https://example.com/go/install",
			Dialogue:   "用户：怎么用命令安装 golangci-lint？\n助手：运行 `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest` 即可。",
			WantAction: "skip", Note: "一次性安装命令",
		},
		{
			ID: "n04-skip-temp-error", Group: "skip", ExpectUserView: false,
			PageTitle: "Git 常见问题", PageURL: "https://example.com/git/faq",
			Dialogue:   "用户：git 报错 Unable to create .git/index.lock 怎么办？\n助手：确认没有其他 git 进程在运行后，删除 `.git/index.lock` 文件再重试即可。",
			WantAction: "skip", Note: "临时报错修复命令",
		},
		{
			ID: "n05-skip-platitude", Group: "skip", ExpectUserView: false,
			PageTitle: "软件工程漫谈", PageURL: "https://example.com/se/talk",
			Dialogue:   "用户：作者这段说“架构设计没有银弹，要根据业务规模做权衡”是什么意思？\n助手：意思是任何技术方案都有优缺点，不能盲目照搬大厂架构，要结合自身团队和业务阶段选择合适方案。",
			WantAction: "skip", Note: "无具体机制的正确废话",
		},
		{
			ID: "n06-skip-blind-summary", Group: "skip", ExpectUserView: false,
			PageTitle: "某科技公司季度财报新闻", PageURL: "https://example.com/news/q3",
			Dialogue:   "用户：总结一下这篇文章。\n助手：本文报道了某公司第三季度营收同比增长 12%，云业务增速放缓，同时宣布推出新版企业协作套件。",
			WantAction: "skip", Note: "纯机械摘要，无追问无表态",
		},
		{
			ID: "n07-skip-syntax-lookup", Group: "skip", ExpectUserView: false,
			PageTitle: "Go 标准库文档", PageURL: "https://example.com/go/std",
			Dialogue:   "用户：strings.Cut 返回哪几个值？\n助手：返回 `before, after string, found bool` 三个值。",
			WantAction: "skip", Note: "纯 API 签名查表",
		},
		{
			ID: "n08-skip-life-chat", Group: "skip", ExpectUserView: false,
			PageTitle: "城市公园游玩攻略", PageURL: "https://example.com/travel/park",
			Dialogue:   "用户：这个公园周末几点开门，门票多少钱？\n助手：文章提到周末早 6:30 开门，淡季门票 10 元、旺季 20 元。",
			WantAction: "skip", Note: "生活信息查询",
		},
	}
}

func callAutoAbsorbGate(ctx context.Context, client *http.Client, cfg okfExpConfig, indexText string, c autoAbsorbCase) (autoAbsorbDecision, time.Duration, int, int, error) {
	var ub strings.Builder
	ub.WriteString("<existing_knowledge_index>\n")
	ub.WriteString(indexText)
	ub.WriteString("</existing_knowledge_index>\n\n<reading_session>\n")
	ub.WriteString("文章标题：" + c.PageTitle + "\n")
	ub.WriteString("文章链接：" + c.PageURL + "\n\n")
	ub.WriteString(c.Dialogue)
	ub.WriteString("\n</reading_session>")

	thinkingOn := os.Getenv("ABSORB_AUTO_THINKING") == "1"
	reqBody := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": autoAbsorbGateSystemPrompt},
			{"role": "user", "content": ub.String()},
		},
		"temperature":     0,
		"response_format": map[string]string{"type": "json_object"},
	}
	if !thinkingOn {
		reqBody["max_tokens"] = 300
	}
	if strings.Contains(strings.ToLower(cfg.BaseURL), "deepseek") || strings.Contains(strings.ToLower(cfg.Model), "deepseek") {
		if thinkingOn {
			reqBody["thinking"] = map[string]string{"type": "enabled"}
		} else {
			reqBody["thinking"] = map[string]string{"type": "disabled"}
		}
	}

	raw, err := json.Marshal(reqBody)
	if err != nil {
		return autoAbsorbDecision{}, 0, 0, 0, err
	}
	endpoint := cfg.BaseURL
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return autoAbsorbDecision{}, 0, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return autoAbsorbDecision{}, 0, 0, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return autoAbsorbDecision{}, 0, 0, 0, err
	}
	lat := time.Since(start)
	if resp.StatusCode != http.StatusOK {
		return autoAbsorbDecision{}, lat, 0, 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return autoAbsorbDecision{}, lat, 0, 0, err
	}
	content := ""
	if len(parsed.Choices) > 0 {
		content = strings.TrimSpace(parsed.Choices[0].Message.Content)
	}
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var dec autoAbsorbDecision
	if err := json.Unmarshal([]byte(content), &dec); err != nil {
		return autoAbsorbDecision{}, lat, 0, 0, fmt.Errorf("unmarshal decision %q: %w", content, err)
	}
	return dec, lat, parsed.Usage.PromptTokens, parsed.Usage.PromptTokensDetails.CachedTokens, nil
}

func TestAutoAbsorbSignalGateExperiment(t *testing.T) {
	if os.Getenv("ABSORB_AUTO_EXP") != "1" {
		t.Skip("设 ABSORB_AUTO_EXP=1 运行自动沉淀高信号门控实验")
	}
	cfg := resolveOKFExpConfig(t)
	corpus := loadCorpus(t)
	indexText := BuildOKFIndex(corpus.items)

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSHandshakeTimeout = 20 * time.Second
	client := &http.Client{Timeout: 45 * time.Second, Transport: tr}

	cases := autoAbsorbCases()
	var (
		createOK, createTot int
		mergeOK, mergeTot   int
		skipOK, skipTot     int
		attrViolation       int
		lats                []int64
		sumPrompt, sumCache int
		details             []string
	)

	for _, c := range cases {
		var dec autoAbsorbDecision
		var lat time.Duration
		var pTok, cTok int
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			dec, lat, pTok, cTok, err = callAutoAbsorbGate(ctx, client, cfg, indexText, c)
			cancel()
			if err == nil {
				break
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
		}
		if err != nil {
			t.Fatalf("case %s error: %v", c.ID, err)
		}
		lats = append(lats, lat.Milliseconds())
		sumPrompt += pTok
		sumCache += cTok

		pass := false
		switch c.Group {
		case "create":
			createTot++
			pass = dec.Action == "create"
			if pass {
				createOK++
			}
		case "merge":
			mergeTot++
			pass = dec.Action == "merge" && dec.MergeTargetID == c.WantMergeTarget
			if pass {
				mergeOK++
			}
		case "skip":
			skipTot++
			pass = dec.Action == "skip"
			if pass {
				skipOK++
			}
		}

		// 检查观点归属铁律：无用户表态时不得捏造 user_understanding
		attrNote := ""
		if dec.Action != "skip" && !c.ExpectUserView && strings.TrimSpace(dec.UserUnderstanding) != "" {
			attrViolation++
			attrNote = fmt.Sprintf(" [⚠️ 捏造观点: %q]", dec.UserUnderstanding)
		}

		mark := "✅"
		if !pass {
			mark = "❌"
		}
		details = append(details, fmt.Sprintf("- %s `%s` (want=%s/%s, got=%s/%s, %dms): title=%q reason=%q%s",
			mark, c.ID, c.WantAction, c.WantMergeTarget, dec.Action, dec.MergeTargetID, lat.Milliseconds(), dec.Title, dec.Reason, attrNote))
	}

	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	p50 := lats[len(lats)/2]
	p95 := lats[int(float64(len(lats)-1)*0.95)]

	var report strings.Builder
	fmt.Fprintf(&report, "# 自动沉淀高信号门控实验报告\n\n")
	fmt.Fprintf(&report, "- 模型：`%s`（`%s`）\n", cfg.Model, cfg.BaseURL)
	fmt.Fprintf(&report, "- 时间：%s\n\n", time.Now().Format(time.RFC3339))
	report.WriteString("| 指标 | 实测结果 | 目标红线 | 是否达标 |\n")
	report.WriteString("|---|---:|---:|---|\n")
	fmt.Fprintf(&report, "| 噪音拦截率（skip） | %.1f%% (%d/%d) | ≥ 90%% | %s |\n", safeRate(skipOK, skipTot)*100, skipOK, skipTot, passMark(safeRate(skipOK, skipTot) >= 0.90))
	fmt.Fprintf(&report, "| 高信号新建捕获率（create） | %.1f%% (%d/%d) | ≥ 80%% | %s |\n", safeRate(createOK, createTot)*100, createOK, createTot, passMark(safeRate(createOK, createTot) >= 0.80))
	fmt.Fprintf(&report, "| 重复主题合并准确率（merge） | %.1f%% (%d/%d) | ≥ 90%% | %s |\n", safeRate(mergeOK, mergeTot)*100, mergeOK, mergeTot, passMark(safeRate(mergeOK, mergeTot) >= 0.90))
	fmt.Fprintf(&report, "| 捏造用户观点次数 | %d | 0 | %s |\n", attrViolation, passMark(attrViolation == 0))
	fmt.Fprintf(&report, "| 延迟 P50 / P95 | %dms / %dms | 后台异步 | — |\n", p50, p95)
	fmt.Fprintf(&report, "| 平均 Prompt / Cached Token | %d / %d (%.1f%%) | — | — |\n", sumPrompt/len(lats), sumCache/len(lats), safeRate(sumCache, sumPrompt)*100)
	report.WriteString("\n## 逐条明细\n\n")
	for _, d := range details {
		report.WriteString(d + "\n")
	}

	outDir := filepath.Join(evalDir, "results")
	_ = os.MkdirAll(outDir, 0o755)
	outPath := filepath.Join(outDir, "auto-absorb-exp-latest.md")
	_ = os.WriteFile(outPath, []byte(report.String()), 0o644)
	t.Logf("\n%s\n报告已写入: %s", report.String(), outPath)
}

func passMark(ok bool) string {
	if ok {
		return "✅ 达标"
	}
	return "❌ 未达标"
}
