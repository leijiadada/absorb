package document

import (
	"context"
	"time"

	"absorb-agent/pkg/document/extract"
)

// HeadingMark 章节标题元数据（提取层产物的根级别名）：正文一个字节不动，
// 结构只进元数据层——切块后按中点规则赋 SectionPath（AssignSectionPaths）。
type HeadingMark = extract.HeadingMark

// 稳定面①②③数据契约（design/document-lib-design.md §2.1）。
// 冻结承诺：只加字段、不删字段、不改字段语义；新字段必须零值安全
// （nil/0 不改变旧行为），新能力走新增 Option 或新方法。

// Input 一份待处理文档（稳定面①）。Bytes 为主路径；URL 非空且 Bytes 为空
// 时由管线经 Fetcher 代抓，未注入 Fetcher 返回 ErrNoFetcher。
type Input struct {
	Title string            // 展示标题（可空，缺失时由管线从内容推断）
	MIME  string            // 空=按字节嗅探
	Bytes []byte            // 文档字节流（自带或来自 FetchResult）
	URL   string            // 来源地址；Bytes 为空且非空时触发 Fetcher
	Meta  map[string]string // 透传元数据，原样进入 Bundle.Doc.Meta
}

// DocMeta 文档级元信息：接入端据此建文档锚点行。
type DocMeta struct {
	DocID      string            // 文档稳定标识（接入端赋值）
	Title      string            // 展示标题
	FinalURL   string            // 重定向后的最终地址
	MIME       string            // 内容类型
	Pages      int               // 页数（提取器可判时填充，0=未知）
	CharCount  int               // 正文 rune 数
	ByteSize   int64             // 正文字节数
	Truncated  bool              // 获取侧截断标记
	ContentSHA string            // 正文 SHA-256（幂等键：重摄入变更判定）
	PrevSHA    string            // 上次入库内容哈希（接入端回填，库不持有存储）
	EmbedModel string            // 产生 Vectors 的模型标识（换模型后旧向量可识别、可重建）
	FetchedAt  time.Time         // 获取时间
	Meta       map[string]string // Input.Meta 透传
}

// Section 章节结构：标题路径 + 定位信息。
type Section struct {
	Path     string // 标题面包屑（"H1 > H2 > H3" 形态）
	Level    int    // 标题层级 1..6
	Page     int    // 所在页码（0=无分页信息）
	Anchor   string // 接入端可回填的锚点
	CharFrom int    // 正文 rune 偏移起点
	CharTo   int    // 正文 rune 偏移终点（不含）
}

// Chunk 检索切片：一套结构走三段——摄入输出 = 落库行 = 检索候选
// （稳定面②与 Scored 复用同一结构）。[CharFrom,CharTo) 满足
// 正文[o.CharFrom:o.CharTo] == o.Text（rune 偏移口径）。
type Chunk struct {
	DocID       string // 文档归属：摄入产物入库时由接入端赋值；检索候选必填
	ID          string // 块稳定标识（宿主形态 "docID#index"）；融合定位与并列锚定用
	Index       int    // 文档内序号
	Text        string // 原文片段
	SectionPath string // 章节面包屑（无标题文本为空）
	Page        int    // 页号（0=无分页信息）
	CharFrom    int    // 正文 rune 偏移起点
	CharTo      int    // 正文 rune 偏移终点（不含）
	Overlap     int    // 与前块的重叠 rune 数（摄入产物；检索候选零值）
	Title       string // 接入端在候选/命中上回填的所属文档标题（摄入产物为空）
}

// Bundle 摄入输出（稳定面②）：接入端据此入库的唯一事实源。
type Bundle struct {
	Doc      DocMeta
	Text     string // 完整正文（Chunks 的父文本；接入端落 content_text 列）
	Sections []Section
	Chunks   []Chunk
	Vectors  [][]float32 // 与 Chunks 一一对应；未注入 Embedder 时为 nil
	// Marks PDF 章节标题元数据（提取层产物，rune 偏移+层级+面包屑链）：接入端
	// 落 heading_marks 列、重prepare 时按偏移刷新 section_path 用。
	Marks []HeadingMark
	// Diagnostics 提取决策摘要（择优切换/TOC 删除量/marks 数/引擎失败原因），
	// 供接入端日志。
	Diagnostics string
}

// Sink 流式输出口（稳定面①）：入库动作发生在回调里；回调出错即中止管线
// 且不再回调。事务边界（已落库部分的回滚/补偿）由 Sink 实现负责，
// 库不重放、不续传。
type Sink interface {
	OnMeta(ctx context.Context, m DocMeta) error
	OnSection(ctx context.Context, s Section) error
	OnChunk(ctx context.Context, c Chunk, vec []float32) error
}

// Matched 命中路标记取值（Hit.Matched）。
const (
	MatchedBoth    = "both"    // 词法+向量双路命中
	MatchedLexical = "lexical" // 仅词法路
	MatchedVector  = "vector"  // 仅向量路
)

// Query 检索请求（稳定面③）。
type Query struct {
	Text   string
	TopK   int      // 返回条数上限，默认 8
	Recall int      // 双路召回上限，默认 max(4*TopK, 24)
	Scope  string   // 命名范围（scope / 知识库 / 集合 ID）；""=不限；大集合首选
	DocIDs []string // 显式文档白名单，适合小集合；与 Scope 同填时取交集
}

// Hit 检索命中：按最终分排序输出（稳定面③）。
type Hit struct {
	DocID       string
	ChunkID     string
	ChunkIndex  int    // 文档内序号（邻块补全按行号寻址用）
	Text        string
	SectionPath string
	Page        int // 页号（0=无分页信息）
	Title       string
	Score       float64
	Matched     string // MatchedBoth / MatchedLexical / MatchedVector
	Reranked    bool   // 精排生效（整池生效时全部命中置位）
	Expanded    bool   // Text 已含邻块补全（按字符范围去重叠拼接）
	CharFrom    int    // Text 在原文中的 rune 偏移起点
	CharTo      int    // Text 在原文中的 rune 偏移终点（不含）
}

// Filter 检索范围过滤：Query.Scope/DocIDs 在端口侧的形态。
type Filter struct {
	Scope  string
	DocIDs []string
}

// Scored 检索候选：路内粗排分，跨路不可比，仅路内排序用。
type Scored struct {
	Chunk
	Score float64
}

// FetchRequest 抓取输入契约（稳定面④的实现侧入口）。
type FetchRequest struct {
	URL      string
	MaxBytes int64 // 0=用库默认（20MB）
	Meta     map[string]string
}

// FetchResult 抓取输出契约：可直接喂给摄入 Input{Bytes, MIME, URL: FinalURL}。
type FetchResult struct {
	MIME     string
	Bytes    []byte
	FinalURL string // 重定向后的最终地址
	Status   int    // HTTP 状态码；非 HTTP 来源为 0
}
