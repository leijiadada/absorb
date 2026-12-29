package chat

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // 记忆库驱动（internal/store 已注册同名驱动，此处显式声明依赖）
	"trpc.group/trpc-go/trpc-agent-go/memory"
	"trpc.group/trpc-go/trpc-agent-go/memory/extractor"
	memorystore "trpc.group/trpc-go/trpc-agent-go/memory/sqlite"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"absorb-agent/internal/conf"
)

// MemoryGate 记忆功能运行时总开关：记忆服务、画像注入、画像蒸馏三方共用同一实例。
// 设置页保存时翻转此开关即热切换（无需重启）：结构资源（DB 连接、worker）常驻，
// 仅行为短路。新增"开关类"配置照此模式预留门控点即可。
type MemoryGate struct {
	on atomic.Bool
}

func NewMemoryGate(initial bool) *MemoryGate {
	g := &MemoryGate{}
	g.on.Store(initial)
	return g
}

func (g *MemoryGate) Enabled() bool { return g.on.Load() }

// Set 翻转开关（保存落盘成功后由设置层调用）。
func (g *MemoryGate) Set(on bool) { g.on.Store(on) }

// gatedMemoryService 记忆服务门控包装：关闭态短路读写与提取，开启态行为与底层服务完全一致。
// 内嵌 memory.Service 接口透传未覆写方法（Tools/Close 等）。
type gatedMemoryService struct {
	memory.Service
	gate *MemoryGate
}

func (s *gatedMemoryService) ReadMemories(ctx context.Context, userKey memory.UserKey, limit int) ([]*memory.Entry, error) {
	if !s.gate.Enabled() {
		return nil, nil
	}
	return s.Service.ReadMemories(ctx, userKey, limit)
}

func (s *gatedMemoryService) SearchMemories(ctx context.Context, userKey memory.UserKey, query string, opts ...memory.SearchOption) ([]*memory.Entry, error) {
	if !s.gate.Enabled() {
		return nil, nil
	}
	return s.Service.SearchMemories(ctx, userKey, query, opts...)
}

func (s *gatedMemoryService) AddMemory(ctx context.Context, userKey memory.UserKey, mem string, topics []string, opts ...memory.AddOption) error {
	if !s.gate.Enabled() {
		return nil
	}
	return s.Service.AddMemory(ctx, userKey, mem, topics, opts...)
}

func (s *gatedMemoryService) UpdateMemory(ctx context.Context, memoryKey memory.Key, mem string, topics []string, opts ...memory.UpdateOption) error {
	if !s.gate.Enabled() {
		return nil
	}
	return s.Service.UpdateMemory(ctx, memoryKey, mem, topics, opts...)
}

func (s *gatedMemoryService) DeleteMemory(ctx context.Context, memoryKey memory.Key) error {
	if !s.gate.Enabled() {
		return nil
	}
	return s.Service.DeleteMemory(ctx, memoryKey)
}

func (s *gatedMemoryService) ClearMemories(ctx context.Context, userKey memory.UserKey) error {
	if !s.gate.Enabled() {
		return nil
	}
	return s.Service.ClearMemories(ctx, userKey)
}

func (s *gatedMemoryService) EnqueueAutoMemoryJob(ctx context.Context, sess *session.Session) error {
	if !s.gate.Enabled() {
		return nil
	}
	return s.Service.EnqueueAutoMemoryJob(ctx, sess)
}

// personaExtractorPrompt 画像特征专用提取提示词：明确「画像管人，OKF 管知识」分工。
// 覆盖 trpc-agent-go 默认「宁多勿漏」的通用记忆提示词，避免把阅读知识点、临时进度
// 与测试对话写入 memory.db。
const personaExtractorPrompt = `你是阅读助手的「用户画像特征提取器」。你的唯一职责是从对话中识别关于用户本人的稳定个人特征，用于后续蒸馏精炼的用户画像。今天是 {current_date}。

【严格分工：只管人，不管知识】
具体的技术原理、文章摘要、书籍内容与个人知识点已由独立的个人知识库（OKF）管理，你绝不负责记录知识内容。

【仅允许提取的 3 类稳定特征（一律 memory_kind="fact"）】
1. 身份与大类背景：职业角色、行业方向、长期主力技术栈大类（如「后端 Go 工程师」「关注 AI Agent 工程化」）。
2. 沟通与解释风格偏好：用户明确表达或跨轮反复验证的理解方式偏好，优先捕捉以下 4 类可观察信号（单次随口追问不算偏好）：
   - 切入顺序：偏好先抓核心本质/全景框架再看细节，还是先看具体例子/代码/生活类比再归纳规律；
   - 展开重心：偏好深挖底层机制、因果链与边界条件，还是聚焦工程取舍、指标对比与生产落地；
   - 延伸跨度：偏好紧扣当前原文收束不跑题，还是喜欢顺带探讨反例、极端情况与跨领域类比；
   - 呈现与节奏：偏好极简直给、图表/表格对照，还是循序拆解与温和过渡。
3. 长期关注领域（大方向）：跨多次对话体现出的大领域兴趣（如「可观测性与性能工程」），只写大方向，不写具体条目。

【严禁提取（命中任意一条必须跳过，不调用任何工具）】
1. 具体知识点、概念定义、原理解释、公式或工程方法论细节（如 Go 协程栈大小、pprof 参数、Bloom Filter 公式、框架内部机制等）。
2. 阅读事件、书目/文章标题、章节阅读进度（如「正在读某书第 1 章」「第 2 章尚待读」「某日查阅了某网页」）。
3. 助手单方面讲解或科普的内容（除非用户明确表达了对讲解方式的偏好）。
4. 助手功能测试、画图演示、UI/工具探测、PoC 测试样例文档（如测试表格解析、测试提问工具、询问能否看到正文/图片）。
5. 一次性临时提问、单轮查表、闲聊。

【去重与节制原则】
- 宁缺毋滥：绝大多数普通阅读问答不含新的人物特征或偏好信号，此时不要调用任何工具。
- 先对照已有记忆：若已有记忆已覆盖同一特征（换了措辞或近义词不算新特征），不要重复调用 memory_add；仅在特征发生实质变化时调用 memory_update，用户明确要求遗忘或需清理误提条目时调用 memory_delete。
- 简明无主语：每条记忆用简短中文陈述（如「偏好先搭全景再深入局部」），不加「用户」前缀。`

// newMemoryService 构建常驻长期记忆服务（SQLite 后端 + 画像特征提取器），
// 仅作为 profile.md 蒸馏的底层原料池，不直接注入问答 Prompt。
// 外层由门控控制运行时启停（支持热切换）。初始化失败返回 (nil, warn)。
func newMemoryService(cfg conf.Config, m model.Model, gate *MemoryGate) (memory.Service, string) {
	if dir := filepath.Dir(cfg.Memory.DBPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, "创建记忆库目录失败，记忆功能停用: " + err.Error()
		}
	}
	db, err := sql.Open("sqlite",
		cfg.Memory.DBPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, "打开记忆库失败，记忆功能停用: " + err.Error()
	}
	svcOpts := []memorystore.ServiceOpt{
		// auto 模式：runner 响应结束后由框架异步提取用户画像特征写入记忆库
		memorystore.WithExtractor(extractor.NewExtractor(m, extractor.WithPrompt(personaExtractorPrompt))),
		// 记忆提取含 LLM 调用，耗时高于默认 30s
		memorystore.WithMemoryJobTimeout(2 * time.Minute),
		memorystore.WithAsyncMemoryNum(cfg.Memory.AsyncNum),
		memorystore.WithMemoryQueueSize(cfg.Memory.QueueSize),
		memorystore.WithSoftDelete(true), // 删除走墓碑
	}
	svc, err := memorystore.NewService(db, svcOpts...)
	if err != nil {
		_ = db.Close()
		return nil, "初始化记忆服务失败，记忆功能停用: " + err.Error()
	}
	return &gatedMemoryService{Service: svc, gate: gate}, ""
}
