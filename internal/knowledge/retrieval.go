package knowledge

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"absorb-agent/internal/log"
	"absorb-agent/internal/store/storage"
)

// RetrievalKind 知识检索触发场景。
type RetrievalKind string

const (
	RetrievalKindQuestion  RetrievalKind = "question"
	RetrievalKindSummary   RetrievalKind = "summary"
	RetrievalKindSelection RetrievalKind = "selection"
	RetrievalKindCompare   RetrievalKind = "compare"
)

// Valid 判断 kind 是否为受支持的触发场景。
func (k RetrievalKind) Valid() bool {
	switch k {
	case RetrievalKindQuestion, RetrievalKindSummary, RetrievalKindSelection, RetrievalKindCompare:
		return true
	}
	return false
}

// RetrievalQuery 当前阅读上下文。字段按场景部分填写：
// selection 必有 SelectedText/UserQuestion；question 的 Query 为用户问题；
// summary 的 Query 为摘要核心论点；compare 的 Query 为用户的比较请求。
// 均不要求携带整篇原文。
type RetrievalQuery struct {
	Kind         RetrievalKind
	Query        string // 主检索文本（用户问题 / 摘要核心论点 / 比较请求）
	PageTitle    string
	PageContext  string // 页面章节标题等上下文补充（无划词时辅助判断知识领域）
	SelectedText string // selection 场景：用户划选的原文
	UserQuestion string // selection 场景：用户对划选内容的追问
}

// RetrievalCandidate 单条召回候选。
//
// 观点归属约定：UserUnderstanding 为空表示用户只保存过原文/AI 提炼、
// 未表达个人观点——展示层只能说"你保存过"，不能说"你曾认为"。
type RetrievalCandidate struct {
	ItemID            string                   `json:"itemId"`
	Title             string                   `json:"title"`
	AISummary         string                   `json:"aiSummary"`
	UserUnderstanding string                   `json:"userUnderstanding"`
	TopSource         *storage.KnowledgeSource `json:"topSource"` // 证据预览（quote 截断由展示层处理）
	Score             int                      `json:"score"`
	Coverage          float64                  `json:"coverage"` // 命中关键词数 / 关键词总数，不参与排序，供归因
	MatchedKeywords   []string                 `json:"matchedKeywords"`
}

// RetrievalOptions 检索参数；Limit/MinScore 零值取默认，MinCoverage 零值表示不过滤。
type RetrievalOptions struct {
	Limit       int
	MinScore    int
	MinCoverage float64 // 最低关键词覆盖率（命中关键词数 / 关键词总数），防长查询靠单个通用词命中
}

// KeywordSource 关键词生成源接口，默认使用规则实现，测试可注入 FixedKeywordSource。
type KeywordSource interface {
	Keywords(ctx context.Context, q RetrievalQuery) ([]string, error)
}

// fixedKeywordSource 固定关键词源：始终返回构造时给定的关键词。
type fixedKeywordSource struct {
	kws []string
}

// NewFixedKeywordSource 构造固定关键词源（评测 harness / 单测用）。
func NewFixedKeywordSource(kws []string) KeywordSource {
	return &fixedKeywordSource{kws: kws}
}

func (f *fixedKeywordSource) Keywords(context.Context, RetrievalQuery) ([]string, error) {
	return f.kws, nil
}

// RetrievalSearcher 相关知识检索器契约。
// 返回候选按 Score 降序、updated_at 降序排列且条数 ≤ opts.Limit；空列表为合法无命中结果。
type RetrievalSearcher interface {
	SearchRelevant(ctx context.Context, app, user string, q RetrievalQuery, opts RetrievalOptions) ([]*RetrievalCandidate, []string, error)
}

// ---- 打分常量 ----

const (
	scoreTitle         = 3 // 语义最浓缩
	scoreUnderstanding = 3 // 用户自己的理解是核心观点载体
	scoreSummary       = 2 // AI 提炼，较完整
	scoreQuote         = 1 // 原文摘录，噪声较多
	scoreSourceTitle   = 1 // 来源标题

	defaultLimit    = 5 // 返回候选上限
	defaultMinScore = 2 // 至少命中一个权重≥2 字段，或两个 quote 级命中
	maxKeywords     = 8 // 关键词上限
)

// SetKeywordSource 注入关键词生成源：评测注入 NewFixedKeywordSource，
// 生产不调用（SearchRelevant 惰性取规则源）。
func (s *Service) SetKeywordSource(ks KeywordSource) { s.ks = ks }

// SearchRelevant 执行相关知识检索：配置了 IndexPicker 时优先走 OKF 精炼目录检索
// （失败或超时自动降级到规则词法检索），未配置时直接走规则词法检索。
func (s *Service) SearchRelevant(ctx context.Context, app, user string, q RetrievalQuery, opts RetrievalOptions) ([]*RetrievalCandidate, []string, error) {
	if opts.Limit <= 0 {
		opts.Limit = defaultLimit
	}
	if opts.MinScore <= 0 {
		opts.MinScore = defaultMinScore
	}

	if s.picker != nil {
		cands, ok := s.searchByOKFIndex(ctx, app, user, q, opts.Limit)
		if ok {
			return cands, nil, nil
		}
	}

	return s.searchByKeywords(ctx, app, user, q, opts)
}

func (s *Service) searchByOKFIndex(ctx context.Context, app, user string, q RetrievalQuery, limit int) ([]*RetrievalCandidate, bool) {
	items, err := s.st.ListKnowledge(ctx, app, user, storage.KnowledgeStatusActive)
	if err != nil {
		log.Warnf("[Absorb] okf index list knowledge failed, fallback to lexical: %v", err)
		return nil, false
	}
	if len(items) == 0 {
		return nil, true // 知识库为空，跳过模型调用
	}
	indexText := BuildOKFIndex(items)
	if indexText == "" {
		return nil, true
	}
	ids, err := s.picker.Pick(ctx, indexText, q, limit)
	if err != nil {
		log.Warnf("[Absorb] okf index pick failed, fallback to lexical: %v", err)
		return nil, false
	}
	if len(ids) == 0 {
		log.Infof("knowledge-retrieval: mode=okf kind=%s items=%d picked=0（无可靠关联，静默）", q.Kind, len(items))
		return nil, true
	}

	cands := make([]*RetrievalCandidate, 0, len(ids))
	for i, id := range ids {
		item, sources, gerr := s.st.GetKnowledge(ctx, app, user, id)
		if gerr != nil || item == nil || item.Status != storage.KnowledgeStatusActive {
			continue
		}
		var topSrc *storage.KnowledgeSource
		for _, src := range sources {
			if src != nil && strings.TrimSpace(src.QuoteText) != "" {
				topSrc = src
				break
			}
		}
		if topSrc == nil && len(sources) > 0 {
			topSrc = sources[0]
		}
		cands = append(cands, &RetrievalCandidate{
			ItemID:            item.ID,
			Title:             item.Title,
			AISummary:         item.AISummary,
			UserUnderstanding: item.UserUnderstanding,
			TopSource:         topSrc,
			Score:             len(ids) - i,
		})
	}
	log.Infof("knowledge-retrieval: mode=okf kind=%s items=%d picked=%d", q.Kind, len(items), len(cands))
	return cands, true
}

func (s *Service) searchByKeywords(ctx context.Context, app, user string, q RetrievalQuery, opts RetrievalOptions) ([]*RetrievalCandidate, []string, error) {
	ks := s.ks
	if ks == nil {
		ks = NewRuleKeywordSource()
	}
	raw, err := ks.Keywords(ctx, q)
	if err != nil {
		return nil, nil, fmt.Errorf("生成检索关键词: %w", err)
	}
	kws := normalizeKeywords(raw)
	if len(kws) == 0 {
		log.Infof("knowledge-retrieval: kind=%s input_len=%d empty_keywords（不检索）",
			q.Kind, len(q.Query)+len(q.SelectedText)+len(q.UserQuestion))
		return nil, kws, nil
	}

	hits, err := s.st.SearchKnowledgeWithSources(ctx, app, user, kws, 0)
	if err != nil {
		return nil, kws, fmt.Errorf("检索知识命中: %w", err)
	}

	var cands []*RetrievalCandidate
	for _, h := range hits {
		c := scoreHit(h, kws)
		if c == nil || c.Score < opts.MinScore {
			continue
		}
		if opts.MinCoverage > 0 && c.Coverage < opts.MinCoverage {
			continue
		}
		cands = append(cands, c)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return false // 同分保持存储层 updated_at 降序（hits 已按此序；Stable 保住候选池>12 时的次级序，契约见 RetrievalSearcher）
	})
	if len(cands) > opts.Limit {
		cands = cands[:opts.Limit]
	}

	if len(cands) == 0 {
		log.Infof("knowledge-retrieval: kind=%s kws=%q pool=%d empty（无可靠关联，静默）", q.Kind, kws, len(hits))
	} else {
		top := cands[0]
		log.Infof("knowledge-retrieval: kind=%s kws=%q pool=%d top=%s score=%d coverage=%.2f matched=%q",
			q.Kind, kws, len(hits), top.ItemID, top.Score, top.Coverage, top.MatchedKeywords)
	}
	return cands, kws, nil
}

// scoreHit 对单条命中按字段权重打分：每个命中关键词计其最高命中字段权重；
// TopSource 取来源级命中的最优来源（同分优先 quote 证据）。
func scoreHit(h *storage.KnowledgeHit, kws []string) *RetrievalCandidate {
	it := h.Item
	score := 0
	var matched []string
	var topSrc *storage.KnowledgeSource
	topSrcW := 0
	for _, kw := range kws {
		lk := strings.ToLower(kw)
		best := 0
		if containsFold(it.Title, lk) {
			best = scoreTitle
		}
		if containsFold(it.UserUnderstanding, lk) && scoreUnderstanding > best {
			best = scoreUnderstanding
		}
		if containsFold(it.AISummary, lk) && scoreSummary > best {
			best = scoreSummary
		}
		for _, src := range h.Sources {
			sw := 0
			if containsFold(src.QuoteText, lk) {
				sw = scoreQuote
			}
			if containsFold(src.SourceTitle, lk) && scoreSourceTitle > sw {
				sw = scoreSourceTitle
			}
			if sw == 0 {
				continue
			}
			if sw > best {
				best = sw
			}
			if sw > topSrcW || (sw == topSrcW && topSrc != nil &&
				src.SourceType == storage.KnowledgeSourceQuote && topSrc.SourceType != storage.KnowledgeSourceQuote) {
				topSrc, topSrcW = src, sw
			}
		}
		if best > 0 {
			score += best
			matched = append(matched, kw)
		}
	}
	if score == 0 {
		return nil
	}
	return &RetrievalCandidate{
		ItemID:            it.ID,
		Title:             it.Title,
		AISummary:         it.AISummary,
		UserUnderstanding: it.UserUnderstanding,
		TopSource:         topSrc,
		Score:             score,
		Coverage:          float64(len(matched)) / float64(len(kws)),
		MatchedKeywords:   matched,
	}
}

// containsFold 大小写不敏感的子串匹配（关键词与字段均已小写化时退化为 Contains）。
func containsFold(field, lowerKW string) bool {
	return strings.Contains(strings.ToLower(field), lowerKW)
}

// normalizeKeywords 关键词清洗：trim、小写化（拉丁字母）、去空、去重保序、上限截断。
func normalizeKeywords(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, kw := range in {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw == "" || seen[kw] {
			continue
		}
		seen[kw] = true
		out = append(out, kw)
	}
	if len(out) > maxKeywords {
		out = out[:maxKeywords]
	}
	return out
}

// ---- 规则关键词源 ----

// ruleStopWords 规则切分停止词（最小表，观测日志与评测语料驱动补充）。
var ruleStopWords = map[string]bool{
	// 中文虚词/高频问句成分
	"的": true, "了": true, "是": true, "在": true, "和": true, "与": true,
	"对": true, "为": true, "有": true, "没": true, "不": true, "就": true,
	"都": true, "也": true, "很": true, "到": true, "说": true, "要": true,
	"会": true, "能": true, "这": true, "那": true, "我": true, "你": true,
	"他": true, "她": true, "它": true, "吗": true, "呢": true, "吧": true,
	"什么": true, "怎么": true, "如何": true, "为什么": true, "还是": true,
	"并且": true, "或者": true, "因为": true, "所以": true, "如果": true,
	"但是": true, "然后": true, "以及": true, "通过": true, "关于": true,
	"一个": true, "这个": true, "那个": true, "还": true, "需": true, "已经": true, "被": true,
	// 英文虚词
	"the": true, "a": true, "an": true, "of": true, "and": true,
	"or": true, "to": true, "is": true, "are": true, "what": true,
	"how": true, "why": true, "with": true, "for": true,
}

// NewRuleKeywordSource 构造规则关键词源（确定性，无 LLM 依赖）。
func NewRuleKeywordSource() KeywordSource { return ruleKeywordSource{} }

type ruleKeywordSource struct{}

// Keywords 按 RetrievalKind 组合输入字段，经标点/停止词切分与去重生成规范化关键词。
func (ruleKeywordSource) Keywords(_ context.Context, q RetrievalQuery) ([]string, error) {
	var parts []string
	switch q.Kind {
	case RetrievalKindSelection:
		parts = []string{q.SelectedText, q.UserQuestion, q.PageContext, q.PageTitle}
	case RetrievalKindQuestion:
		parts = []string{q.Query, q.PageContext, q.PageTitle}
	default: // summary / compare
		parts = []string{q.Query, q.PageTitle}
	}
	var b strings.Builder
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			b.WriteByte(' ')
			b.WriteString(s)
		}
	}
	fields := strings.FieldsFunc(b.String(), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	var toks []string
	for _, f := range fields {
		f = strings.ToLower(f)
		if isASCIIToken(f) {
			// 纯 ASCII 词不做停止词子串切分：子串切分只会产出噪声碎片
			// （reranker→rer+ker、max-age→ge），仅在整体为停止词或纯数字时丢弃
			if len([]rune(f)) >= 2 && !isAllDigits(f) && !ruleStopWords[f] {
				toks = append(toks, f)
			}
			continue
		}
		for _, frag := range splitByStopwords(f) {
			// 纯数字碎片（时间/编号截断产物）作关键词只会制造误报，直接过滤
			if len([]rune(frag)) >= 2 && !isAllDigits(frag) {
				toks = append(toks, frag)
			}
		}
	}
	return normalizeKeywords(dropShortSubsumed(toks)), nil
}

// dropShortSubsumed 丢弃被同集更长关键词包含的 ≤2 rune 中文短碎片：
// 「缓存」被「协商缓存」包含时，裸短词只对泛词字段制造噪声命中，
// 长词的匹配信息量严格覆盖它。
func dropShortSubsumed(toks []string) []string {
	out := make([]string, 0, len(toks))
	for _, t := range toks {
		if len([]rune(t)) <= 2 && !isASCIIToken(t) {
			subsumed := false
			for _, other := range toks {
				if other != t && strings.Contains(other, t) {
					subsumed = true
					break
				}
			}
			if subsumed {
				continue
			}
		}
		out = append(out, t)
	}
	return out
}

// isASCIIToken 报告 s 是否全部由小写字母/数字组成（已 lowercase 域判定）。
func isASCIIToken(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return s != ""
}

// isAllDigits 报告 s 是否全部为数字。
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ruleStopWordList 停止词定序切片：按 rune 长度降序、同长按字典序。
// 切分必须先命中较长停止词才能得到正确碎片（如「为什么」须先于「什么」），
// map 遍历序随机会导致重叠停止词场景切分结果漂移，故以固定顺序切片驱动。
var ruleStopWordList = func() []string {
	list := make([]string, 0, len(ruleStopWords))
	for sw := range ruleStopWords {
		if sw != "" {
			list = append(list, sw)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if len([]rune(list[i])) != len([]rune(list[j])) {
			return len([]rune(list[i])) > len([]rune(list[j]))
		}
		return list[i] < list[j]
	})
	return list
}()

// splitByStopwords 以停止词为边界反复切分小写片段，返回去空后的干净碎片。
// 关键词在 normalizeKeywords 统一小写化，故直接在 lowercase 域切分，
// 避免原串与 lowering 后索引错位；前缀停止词剥掉、独立成片的停止词过滤。
// 切分按 ruleStopWordList 固定顺序取首个命中的停止词，结果确定可复现。
func splitByStopwords(field string) []string {
	frags := []string{field}
	for changed := true; changed; {
		changed = false
		var next []string
		for _, f := range frags {
			cut := false
			for _, sw := range ruleStopWordList {
				if i := strings.Index(f, sw); i >= 0 {
					if i > 0 {
						next = append(next, f[:i])
					}
					next = append(next, f[i+len(sw):])
					cut, changed = true, true
					break
				}
			}
			if !cut {
				next = append(next, f)
			}
		}
		frags = next
	}
	out := frags[:0]
	for _, f := range frags {
		if f != "" && !ruleStopWords[f] {
			out = append(out, f)
		}
	}
	return out
}

// 编译期契约断言：Service 满足检索器契约；规则源满足关键词源契约。
var (
	_ RetrievalSearcher = (*Service)(nil)
	_ KeywordSource     = ruleKeywordSource{}
)
