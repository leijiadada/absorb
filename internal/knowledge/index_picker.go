package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/log"
	"absorb-agent/internal/store"
	"absorb-agent/internal/store/storage"
	"absorb-agent/internal/telemetry/tokentracker"
)

// ModelResolver 运行时模型解析契约：供后台目录路由与自动沉淀读取当前默认模型标识。
type ModelResolver interface {
	Current(ctx context.Context) (model.Model, *store.ModelConfig, error)
}

// IndexPicker OKF 风格个人知识目录选择器：基于精炼目录与当前阅读上下文挑选实质相关的条目 ID。
type IndexPicker interface {
	Pick(ctx context.Context, indexText string, q RetrievalQuery, limit int) ([]string, error)
}

const (
	// maxOKFIndexItems 单级精炼目录的条目上限；超出时取最近更新的条目并保持稳定排序。
	maxOKFIndexItems = 300
	// okfGistMaxRunes 目录每行一句话观点的字符上限，控制 token 体积。
	okfGistMaxRunes = 70
)

// BuildOKFIndex 将 active 个人知识编排为 OKF 风格精炼目录（每条 1 行：id | 标题 | 核心观点）。
// 按 CreatedAt 升序（ID 兜底）稳定排序，使新增知识始终追加在目录尾部，最大化服务端前缀缓存命中率。
func BuildOKFIndex(items []*storage.KnowledgeItem) string {
	active := make([]*storage.KnowledgeItem, 0, len(items))
	for _, it := range items {
		if it != nil && it.Status == storage.KnowledgeStatusActive {
			active = append(active, it)
		}
	}
	if len(active) == 0 {
		return ""
	}
	// 超出上限时优先保留最近更新的条目，再按 CreatedAt 升序稳定输出。
	if len(active) > maxOKFIndexItems {
		sort.Slice(active, func(i, j int) bool {
			if !active[i].UpdatedAt.Equal(active[j].UpdatedAt) {
				return active[i].UpdatedAt.After(active[j].UpdatedAt)
			}
			return active[i].ID < active[j].ID
		})
		active = active[:maxOKFIndexItems]
	}
	sort.Slice(active, func(i, j int) bool {
		if !active[i].CreatedAt.Equal(active[j].CreatedAt) {
			return active[i].CreatedAt.Before(active[j].CreatedAt)
		}
		return active[i].ID < active[j].ID
	})

	var b strings.Builder
	b.WriteString("# Personal Knowledge Index\n\n")
	for _, it := range active {
		gist := strings.TrimSpace(it.UserUnderstanding)
		if gist == "" {
			gist = strings.TrimSpace(it.AISummary)
		}
		gist = strings.Join(strings.Fields(gist), " ")
		if rs := []rune(gist); len(rs) > okfGistMaxRunes {
			gist = string(rs[:okfGistMaxRunes]) + "…"
		}
		fmt.Fprintf(&b, "- [%s] %s — %s\n", it.ID, strings.TrimSpace(it.Title), gist)
	}
	return b.String()
}

const okfIndexPickerSystemPrompt = `你是个人知识库的目录路由助手。给定用户的「个人知识目录」和用户当前正在阅读/提问的上下文，判断目录中哪些历史知识与当前主题存在实质语义关联（支持、补充、反驳或直接相关）。

严格规则：
1. 只返回真正与当前主题实质相关的条目 ID（最多 3 个，按相关度从高到低排序）。
2. 严禁因表面词汇相同但属于不同技术/生活领域而误选（例如：Go context 与 LLM Long Context 无关；浏览器 HTTP 缓存与后端 HTTP 无关；React Context 与 LLM 上下文无关）。
3. 识别中英文同义概念与隐性观点关联（例如：Long Context ↔ 长上下文，tokenizer ↔ 分词器，Self-Attention ↔ 注意力机制）。
4. 若目录中没有实质相关条目，必须返回空数组。
5. 只输出严格 JSON：{"ids": ["id1", ...]}，不要输出任何额外解释或代码围栏。`

type llmIndexPicker struct {
	m model.Model
}

// NewLLMIndexPicker 构造基于 LLM 的 OKF 目录选择器（建议传入 DynamicModel.Background()）。
func NewLLMIndexPicker(m model.Model) IndexPicker {
	if m == nil {
		return nil
	}
	return &llmIndexPicker{m: m}
}

func (p *llmIndexPicker) Pick(ctx context.Context, indexText string, q RetrievalQuery, limit int) ([]string, error) {
	if strings.TrimSpace(indexText) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	temp := 0.0
	maxTok := 128
	req := &model.Request{
		Messages: []model.Message{
			{Role: model.RoleSystem, Content: okfIndexPickerSystemPrompt},
			{Role: model.RoleUser, Content: buildOKFPickerUserPrompt(indexText, q)},
		},
		GenerationConfig: model.GenerationConfig{
			Stream:      false,
			Temperature: &temp,
			MaxTokens:   &maxTok,
		},
	}

	respCh, err := p.m.GenerateContent(ctx, req)
	if err != nil {
		return nil, err
	}
	var sb strings.Builder
	var usage *model.Usage
	for resp := range respCh {
		if resp == nil {
			continue
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("okf picker model error: %s", resp.Error.Message)
		}
		if resp.Usage != nil {
			usage = resp.Usage
		}
		for _, ch := range resp.Choices {
			sb.WriteString(ch.Message.Content)
		}
	}

	if usage != nil && usage.TotalTokens > 0 {
		modelName := ""
		if r, ok := p.m.(ModelResolver); ok {
			if _, mc, err := r.Current(ctx); err == nil && mc != nil {
				modelName = mc.ModelID
			}
		}
		tokentracker.Track(tokentracker.KindDraft, modelName, tokentracker.Usage{
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			ReasoningTokens:  usage.CompletionTokensDetails.ReasoningTokens,
			TotalTokens:      usage.TotalTokens,
			CachedTokens:     usage.PromptTokensDetails.CachedTokens,
		})
	}

	ids, err := parsePickerIDs(sb.String(), limit)
	if err != nil {
		log.Warnf("[Absorb] okf picker parse failed: %v (raw: %.200s)", err, sb.String())
		return nil, err
	}
	return ids, nil
}

func buildOKFPickerUserPrompt(indexText string, q RetrievalQuery) string {
	var b strings.Builder
	b.WriteString("<knowledge_index>\n")
	b.WriteString(indexText)
	b.WriteString("</knowledge_index>\n\n<current_reading>\n")
	if s := strings.TrimSpace(q.PageTitle); s != "" {
		b.WriteString("页面标题：" + s + "\n")
	}
	if s := strings.TrimSpace(q.PageContext); s != "" {
		b.WriteString("页面语境：" + s + "\n")
	}
	if s := strings.TrimSpace(q.SelectedText); s != "" {
		b.WriteString("划选内容：" + s + "\n")
	}
	if s := strings.TrimSpace(q.UserQuestion); s != "" {
		b.WriteString("用户提问：" + s + "\n")
	}
	if s := strings.TrimSpace(q.Query); s != "" && s != strings.TrimSpace(q.UserQuestion) {
		b.WriteString("当前主题/查询：" + s + "\n")
	}
	b.WriteString("</current_reading>")
	return b.String()
}

func parsePickerIDs(raw string, limit int) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty picker output")
	}
	if i := strings.IndexByte(s, '{'); i >= 0 {
		if j := strings.LastIndexByte(s, '}'); j > i {
			s = s[i : j+1]
		}
	}
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "```json"), "```"))
	var out struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("picker output not json: %w", err)
	}
	seen := make(map[string]struct{}, len(out.IDs))
	ids := make([]string, 0, len(out.IDs))
	for _, id := range out.IDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if limit > 0 && len(ids) >= limit {
			break
		}
	}
	return ids, nil
}
