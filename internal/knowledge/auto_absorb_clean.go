package knowledge

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/store/storage"
)

const (
	autoAbsorbMaxQuestionRunes = 500
	autoAbsorbMaxAnswerRunes   = 800
	autoAbsorbMaxQuoteRunes    = 300
	autoAbsorbMaxQuotesInGate  = 3
	autoAbsorbMaxDialogueRunes = 6000
	autoAbsorbMaxRounds        = 6
	autoAbsorbMaxClusterGap    = time.Hour
)

// cleanRound 单轮清洗后的问答快照。
type cleanRound struct {
	UserSeq       int64
	FinalSeq      int64
	Time          time.Time
	InvocationID  string
	Question      string
	Quotes        []string // 完整划词原文（用于 knowledge_sources 真实证据）
	Answer        string
	FallbackTitle string // 从 <page_context> 兜底提取的标题
}

// 预编译清洗正则：剥离 BuildUserMessage 注入的动态上下文与可视化包装标记。
var (
	reStripInjectedBlocks = []*regexp.Regexp{
		regexp.MustCompile(`(?s)<user_profile>.*?</user_profile>`),
		regexp.MustCompile(`(?s)<related_memories>.*?</related_memories>`),
		regexp.MustCompile(`(?s)<prior_knowledge>.*?</prior_knowledge>`),
		regexp.MustCompile(`(?s)<page_content>.*?</page_content>`),
		regexp.MustCompile(`(?s)<page_content_status>.*?</page_content_status>`),
		regexp.MustCompile(`(?s)<page_images>.*?</page_images>`),
		regexp.MustCompile(`(?s)<page_context>.*?</page_context>`),
		regexp.MustCompile(`(?s)<page_url>.*?</page_url>`),
		regexp.MustCompile(`(?s)<paragraph_context>.*?</paragraph_context>`),
		regexp.MustCompile(`(?s)<reference_material>.*?</reference_material>`),
	}
	reRefMaterial     = regexp.MustCompile(`(?s)<reference_material>\s*(.*?)\s*</reference_material>`)
	rePageContext     = regexp.MustCompile(`(?s)<page_context>\s*(.*?)\s*</page_context>`)
	rePageCtxTitle    = regexp.MustCompile(`(?m)标题[:：]\s*(.+)`)
	reMultiQuoteSplit = regexp.MustCompile(`(?m)^【引用\d+】\s*\n?`)
	reVisualHeader    = regexp.MustCompile(`(?s):::absorb-visual\s*\r?\n---\r?\n.*?\r?\n---\s*`)
	reVisualTail      = regexp.MustCompile(`\r?\n?:::\s*$`)
	reFencedDiagram   = regexp.MustCompile("(?s)```(?:mermaid|visual)[^`]*```")
	reMultiBlank      = regexp.MustCompile(`\n{3,}`)
)

// extractRawUserText 提取用户消息原始文本：兼容纯文本 Content 与多模态 ContentParts（含图片提问）。
func extractRawUserText(msg model.Message) string {
	if len(msg.ContentParts) > 0 {
		var parts []string
		for _, p := range msg.ContentParts {
			if p.Type == model.ContentTypeText && p.Text != nil && *p.Text != "" {
				parts = append(parts, *p.Text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return msg.Content
}

// cleanUserMessage 清洗用户消息：
//   - 剥离 <user_profile>/<related_memories>/<prior_knowledge>/<page_content> 等注入块（防 token 爆炸与回声环）；
//   - 提取 <reference_material> 中的真实划词证据；
//   - 兼容 /api/ask/answer 落库的 ask_user JSON 回答；
//   - 仅保留“问题：”后的用户真实原话（限 500 字）。
func cleanUserMessage(raw string) (question string, quotes []string, fallbackTitle string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil, ""
	}
	// 兼容 ask_user HITL 回答 JSON：转为可读回答，避免原始 JSON 污染门控
	if strings.HasPrefix(trimmed, "{") {
		if readable, ok := parseAskUserAnswer(trimmed); ok {
			return clipRunes(readable, autoAbsorbMaxQuestionRunes), nil, ""
		}
	}

	if m := reRefMaterial.FindStringSubmatch(raw); len(m) > 1 {
		quotes = splitReferenceQuotes(m[1])
	}
	if m := rePageContext.FindStringSubmatch(raw); len(m) > 1 {
		if tm := rePageCtxTitle.FindStringSubmatch(m[1]); len(tm) > 1 {
			fallbackTitle = strings.TrimSpace(tm[1])
		}
	}

	s := raw
	for _, re := range reStripInjectedBlocks {
		s = re.ReplaceAllString(s, "")
	}
	if idx := strings.LastIndex(s, "问题："); idx >= 0 {
		question = strings.TrimSpace(s[idx+len("问题："):])
	} else {
		question = strings.TrimSpace(s)
	}
	question = clipRunes(question, autoAbsorbMaxQuestionRunes)
	return question, quotes, fallbackTitle
}

// parseAskUserAnswer 解析 ask_user 回答载荷 {"status":"answered","answers":[...]}。
func parseAskUserAnswer(raw string) (string, bool) {
	var payload struct {
		Status  string `json:"status"`
		Answers []struct {
			QuestionID string   `json:"question_id"`
			Answer     string   `json:"answer"`
			Selected   []string `json:"selected"`
			Other      string   `json:"other"`
			Value      string   `json:"value"`
			Text       string   `json:"text"`
		} `json:"answers"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload.Status == "" {
		return "", false
	}
	var segs []string
	for _, a := range payload.Answers {
		var vals []string
		for _, sel := range a.Selected {
			if s := strings.TrimSpace(sel); s != "" {
				vals = append(vals, s)
			}
		}
		for _, extra := range []string{a.Answer, a.Other, a.Value, a.Text} {
			if s := strings.TrimSpace(extra); s != "" {
				vals = append(vals, s)
			}
		}
		if len(vals) > 0 {
			segs = append(segs, strings.Join(vals, "、"))
		}
	}
	if len(segs) == 0 {
		return "", true
	}
	return "用户回答：" + strings.Join(segs, "；"), true
}

// splitReferenceQuotes 拆分 <reference_material> 中的单条或多条（【引用1】...）划词原文。
func splitReferenceQuotes(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if !reMultiQuoteSplit.MatchString(raw) {
		return []string{raw}
	}
	parts := reMultiQuoteSplit.Split(raw, -1)
	var out []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// cleanAssistantMessage 清洗助手最终回复：剥离 :::absorb-visual 头尾与图表代码块，保留正文并截断。
func cleanAssistantMessage(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = reVisualHeader.ReplaceAllString(s, "")
	s = reVisualTail.ReplaceAllString(s, "")
	s = reFencedDiagram.ReplaceAllString(s, "[图表已省略]")
	s = reMultiBlank.ReplaceAllString(s, "\n\n")
	s = strings.TrimSpace(s)
	return clipRunes(s, maxRunes)
}

// hasAskUserToolCall 检查本轮中间事件是否发起了 ask_user 主动提问。
func hasAskUserToolCall(between []event.Event) bool {
	for i := range between {
		resp := between[i].Response
		if resp == nil || len(resp.Choices) == 0 {
			continue
		}
		for _, tc := range resp.Choices[0].Message.ToolCalls {
			if tc.Function.Name == "ask_user" {
				return true
			}
		}
	}
	return false
}

// extractCleanRounds 从同 scope 的原始事件序列配对并清洗完整的「用户 → 最终助手」问答轮次。
// 自动丢弃：evt.Error != nil 的失败轮、工具调用中间帧、ask_user 挂起提示帧、空消息轮。
func extractCleanRounds(rows []storage.RawEventRow) []cleanRound {
	var rounds []cleanRound
	var curUser *storage.RawEventRow
	var between []event.Event

	for i := range rows {
		row := rows[i]
		ev := row.Event
		if ev.Error != nil {
			curUser = nil
			between = nil
			continue
		}
		if ev.Response == nil || len(ev.Response.Choices) == 0 {
			continue
		}
		msg := ev.Response.Choices[0].Message
		switch {
		case msg.Role == model.RoleUser:
			rCopy := row
			curUser = &rCopy
			between = nil
		case msg.Role == model.RoleAssistant && !ev.IsPartial && len(msg.ToolCalls) == 0 && strings.TrimSpace(msg.Content) != "":
			if curUser != nil {
				if !hasAskUserToolCall(between) {
					var q string
					var quotes []string
					var fbTitle string
					// 优先读取显式结构化契约 evt.Extensions["absorb.turn_meta"]（免正则、免疫 Prompt 改版）；
					// 仅历史旧事件无 TurnMeta 时降级回退到 Prompt 文本清洗。
					if meta, ok := storage.ReadEventTurnMeta(&curUser.Event); ok {
						q = clipRunes(meta.Question, autoAbsorbMaxQuestionRunes)
						quotes = meta.Quotes
						fbTitle = meta.PageTitle
					} else {
						rawU := extractRawUserText(curUser.Event.Response.Choices[0].Message)
						q, quotes, fbTitle = cleanUserMessage(rawU)
					}
					ans := cleanAssistantMessage(msg.Content, autoAbsorbMaxAnswerRunes)
					if q != "" && ans != "" {
						rounds = append(rounds, cleanRound{
							UserSeq:       curUser.Seq,
							FinalSeq:      row.Seq,
							Time:          curUser.Event.Timestamp,
							InvocationID:  ev.InvocationID,
							Question:      q,
							Quotes:        quotes,
							Answer:        ans,
							FallbackTitle: fbTitle,
						})
					}
				}
				curUser = nil
				between = nil
			}
		default:
			if curUser != nil {
				between = append(between, ev)
			}
		}
	}
	return rounds
}

// selectActiveCluster 从时间升序轮次中取最近连续阅读簇（相邻间隔 ≤ maxGap 且最多 maxRounds 轮）。
func selectActiveCluster(rounds []cleanRound, maxGap time.Duration, maxRounds int) []cleanRound {
	if len(rounds) == 0 {
		return nil
	}
	start := len(rounds) - 1
	for start > 0 {
		prevT := rounds[start-1].Time
		currT := rounds[start].Time
		if !prevT.IsZero() && !currT.IsZero() && maxGap > 0 && currT.Sub(prevT) > maxGap {
			break
		}
		start--
	}
	cluster := rounds[start:]
	if maxRounds > 0 && len(cluster) > maxRounds {
		cluster = cluster[len(cluster)-maxRounds:]
	}
	return cluster
}

// buildAutoAbsorbPrompt 拼装送进门控模型的用户消息，并返回去重后的完整划词列表（供落库 sources）。
// 目录置顶以最大化服务端 Prompt Cache 命中；对话正文超预算时从最旧轮次裁剪。
func buildAutoAbsorbPrompt(indexText, pageTitle, pageURL string, rounds []cleanRound) (string, []string) {
	if strings.TrimSpace(indexText) == "" {
		indexText = "# Personal Knowledge Index\n\n（当前知识库为空）\n"
	}
	if strings.TrimSpace(pageTitle) == "" {
		for _, r := range rounds {
			if r.FallbackTitle != "" {
				pageTitle = r.FallbackTitle
				break
			}
		}
	}

	// 去重收集完整划词证据（按首次出现顺序）
	seen := make(map[string]struct{})
	var allQuotes []string
	for _, r := range rounds {
		for _, q := range r.Quotes {
			q = strings.TrimSpace(q)
			if q == "" {
				continue
			}
			if _, ok := seen[q]; ok {
				continue
			}
			seen[q] = struct{}{}
			allQuotes = append(allQuotes, q)
		}
	}

	// 裁剪对话轮次至总字符预算内（优先保留最新轮次）
	kept := make([]cleanRound, 0, len(rounds))
	budget := autoAbsorbMaxDialogueRunes
	for i := len(rounds) - 1; i >= 0; i-- {
		cost := utf8.RuneCountInString(rounds[i].Question) + utf8.RuneCountInString(rounds[i].Answer) + 12
		if len(kept) > 0 && cost > budget {
			break
		}
		kept = append(kept, rounds[i])
		budget -= cost
	}
	// 反转回时间升序
	for l, r := 0, len(kept)-1; l < r; l, r = l+1, r-1 {
		kept[l], kept[r] = kept[r], kept[l]
	}

	var b strings.Builder
	b.WriteString("<existing_knowledge_index>\n")
	b.WriteString(strings.TrimRight(indexText, "\n"))
	b.WriteString("\n</existing_knowledge_index>\n\n<reading_session>\n")
	if strings.TrimSpace(pageTitle) != "" {
		b.WriteString("文章标题：" + strings.TrimSpace(pageTitle) + "\n")
	} else {
		b.WriteString("文章标题：（未知）\n")
	}
	if strings.TrimSpace(pageURL) != "" {
		b.WriteString("文章链接：" + strings.TrimSpace(pageURL) + "\n")
	} else {
		b.WriteString("文章链接：（未知）\n")
	}

	if len(allQuotes) > 0 {
		b.WriteString("\n【用户划选原文】\n")
		limit := len(allQuotes)
		if limit > autoAbsorbMaxQuotesInGate {
			limit = autoAbsorbMaxQuotesInGate
		}
		for i := 0; i < limit; i++ {
			b.WriteString("- " + clipRunes(allQuotes[i], autoAbsorbMaxQuoteRunes) + "\n")
		}
	}

	b.WriteString("\n【阅读对话】\n")
	for _, r := range kept {
		fmt.Fprintf(&b, "用户：%s\n助手：%s\n", r.Question, r.Answer)
	}
	b.WriteString("</reading_session>")
	return b.String(), allQuotes
}

func clipRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	rs := []rune(s)
	return string(rs[:max]) + "…"
}
