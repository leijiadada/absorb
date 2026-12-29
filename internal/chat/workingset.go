package chat

// 工作集上下文：把全局最近的完整问答轮次注入每轮请求（不落库、逐 run 经
// agent.WithLateContextMessages 插到最新 user 轮之前），用于跨文章连续性。
// 去重依赖 SDK 分支过滤语义：evt.Filter(filterKey) 为真表示该轮已在当前 scope 历史中，需丢弃。

import (
	"fmt"
	"unicode/utf8"

	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/store/storage"
)

// l1Stats L1 组装统计（用于日志）。日志不输出消息原文，仅计数与估算值。
type l1Stats struct {
	Selected   int // 存储返回的完整轮次数
	Kept       int // 去重后保留并注入的轮次数
	DroppedDup int // 去重丢弃的轮次数（与当前 scope 请求历史重复）
	TrimmedOld int // 超预算降级剔除的最旧轮数（保留最近轮次直到入限）
	Messages   int // 注入消息条数（每轮 2 条：user + assistant）
	EstTokens  int // 注入内容估算 token（启发式，降级后为实际注入量）
}

// estimateTokens 估算 token 数（启发式：CJK 偏保守按 2/3 rune 折算）。
// 仅用于预算闸门与日志，非精确计量。
func estimateTokens(s string) int {
	r := utf8.RuneCountInString(s)
	return (r*2 + 2) / 3
}

// estimateMessageTokens 估算完整消息 token（兼顾 Content 与多模态 ContentParts）。
const l1ImageTokenEstimate = 256

func estimateMessageTokens(m model.Message) int {
	tk := estimateTokens(m.Content)
	for _, p := range m.ContentParts {
		switch p.Type {
		case model.ContentType("image"):
			tk += l1ImageTokenEstimate
		case model.ContentTypeText:
			if p.Text != nil {
				tk += estimateTokens(*p.Text)
			}
		}
	}
	return tk
}

// buildWorkingSetL1 由升序原始轮次组装 L1 注入消息：
//   - 去重：UserEvent.Filter(filterKey) 为真的轮次已被 SDK 按 scope 重放或摘要覆盖，整轮丢弃。
//   - 预算裁剪：超预算时从最旧轮开始剔除直至入限，避免单次大轮占满窗口导致后续提问死锁。
//   - keepImages：为 true 时保留落库缩略图 image part，为 false 时过滤。
//
// rounds 为空或全部丢弃时返回 (nil, stats)。
func buildWorkingSetL1(rounds []storage.RecentRound, filterKey string, maxTokens int, keepImages bool) ([]model.Message, l1Stats) {
	stats := l1Stats{Selected: len(rounds)}
	kept := make([]storage.RecentRound, 0, len(rounds))
	for _, rd := range rounds {
		if rd.UserEvent.Filter(filterKey) {
			stats.DroppedDup++
			continue
		}
		kept = append(kept, rd)
	}
	stats.Kept = len(kept)
	if len(kept) == 0 {
		return nil, stats
	}

	// 逐轮组装并估算成本（升序），超预算时按轮剔除
	perRound := make([]struct {
		msgs   []model.Message
		tokens int
	}, 0, len(kept))
	total := 0
	for i := range kept {
		um := l1UserMessage(&kept[i].UserEvent, keepImages)
		am := l1AssistantMessage(&kept[i].FinalEvent, kept[i].ToolCount)
		tk := estimateMessageTokens(um) + estimateMessageTokens(am)
		perRound = append(perRound, struct {
			msgs   []model.Message
			tokens int
		}{[]model.Message{um, am}, tk})
		total += tk
	}

	// 超预算降级：从最旧轮开始剔除直到入限（升序输入，最旧在前）
	if maxTokens > 0 && total > maxTokens {
		for stats.TrimmedOld < len(perRound) && total > maxTokens {
			total -= perRound[stats.TrimmedOld].tokens
			stats.TrimmedOld++
		}
		perRound = perRound[stats.TrimmedOld:]
	}

	msgs := make([]model.Message, 0, len(perRound)*2)
	for _, rd := range perRound {
		msgs = append(msgs, rd.msgs...)
	}
	stats.Messages = len(msgs)
	stats.EstTokens = total
	return msgs, stats
}

// l1UserMessage 由用户事件还原原生 user 消息；keepImages 为 true 时保留缩略图
// 并在文本前缀注入图片存在性标记。
func l1UserMessage(evt *event.Event, keepImages bool) model.Message {
	m := evt.Response.Choices[0].Message
	// 图片标记还原为文字提及（restoreImageMarkers，multimodal.go）：标记只在产出
	// 当轮有配套 image part，L1 重建是纯文本+缩略图通道，原样保留会残留无效标记。
	out := model.Message{Role: model.RoleUser, Content: restoreImageMarkers(m.Content)}
	imgCount := 0
	for _, p := range m.ContentParts {
		if p.Type == model.ContentType("image") {
			if keepImages {
				out.ContentParts = append(out.ContentParts, p)
				imgCount++
			}
			continue
		}
		if p.Type == model.ContentTypeText && p.Text != nil {
			txt := restoreImageMarkers(*p.Text)
			cp := p
			cp.Text = &txt
			out.ContentParts = append(out.ContentParts, cp)
			continue
		}
		out.ContentParts = append(out.ContentParts, p)
	}
	if imgCount > 0 {
		out.Content = fmt.Sprintf("[本轮含 %d 张图片（缩略图，已降采样）]\n\n%s", imgCount, out.Content)
	}
	return out
}

// l1AssistantMessage 由最终 assistant 事件还原原生 assistant 消息：
// 不回放 ReasoningContent（历史思考，回放违反厂商协议惯例）与 ToolCalls
// （工具轮已折叠）。轮内含工具调用时，最终文本前缀一行折叠标记（合并进
// 同一消息而非独立消息，规避部分 OpenAI 兼容端点对连续 assistant 消息的兼容风险）。
func l1AssistantMessage(evt *event.Event, toolCount int) model.Message {
	content := evt.Response.Choices[0].Message.Content
	if toolCount > 0 {
		content = fmt.Sprintf("（该轮含 %d 次工具调用，详情可回溯）\n\n%s", toolCount, content)
	}
	return model.Message{Role: model.RoleAssistant, Content: content}
}
