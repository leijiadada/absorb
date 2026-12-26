package chat

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"regexp"
	"strings"

	"absorb-agent/internal/kind"
)

// PriorKnowledge 生成前召回的用户历史理解（Prompt 层专用视图）。
// 三字段语义区分：UserUnderstanding=用户个人理解，AISummary=AI 提炼，QuoteText=原始证据。
type PriorKnowledge struct {
	ItemID            string
	Title             string
	UserUnderstanding string
	AISummary         string
	SourceTitle       string
	QuoteText         string
}

// AskContext 单轮问答的纯数据上下文（不含会话状态与 I/O 依赖）。
type AskContext struct {
	UserProfile       string           // L3 用户画像文本（由 PrepareInvocation 预加载；空则不注入）
	RelatedMemories   []string         // L1 相关记忆条目（由 PrepareInvocation 预检索；空则不注入）
	PriorKnowledge    []PriorKnowledge // 生成前召回的个人知识（由 PrepareInvocation 填充；空则不注入）
	SelectedText      string           // 用户划选的句子（首轮非空，追问为空）
	QuoteTexts        []string         // 多引用全部文本（含第一条，序号=chip 输入顺序；空表示单引用）
	Paragraph         string           // 所在段落上下文（可空）
	PageContext       string           // 页面级上下文：标题/标题路径/meta 描述（可空），锚定术语所属领域
	URL               string           // 来源 URL
	PageTitle         string           // 当前浏览页标题（无划词提问时随 URL 注入，可空）
	PageMd            string           // 当前页整页结构化文本（无划词提问时扩展端采集，非空则注入 <page_content> 并免 fetch_page）
	DocumentID        string           // /api/page/prepare 产物（documents.id UUID），非空表示 PageMd 为文档正文（划词提问也注入 <page_content>）
	DocType           kind.DocType     // 材料形态（DocTypeWeb/PDF，空=未判定）：PDF 时来源行标注"（PDF 文档）"且工具引导指向 search_document
	ContentStatus     string           // 页面正文完整度（full/partial/selected_only/unavailable，空=不上报不渲染）
	PageImages        []PageImageInput // 当前页自动预选图片元数据（仅当轮，不进页面缓存）
	Question          string           // 用户提问
	ReferenceMaterial string           // 会话参考材料：首轮=SelectedText，追问=从历史查得（追问重申机制）
}

// PromptBuilder 全模型共用的纯提示词渲染器（零 I/O、无隐式依赖）。
type PromptBuilder struct {
	variant      string // 仅用于日志标识，不区分提示词内容
	systemPrompt string
}

//go:embed prompts
var promptFS embed.FS

func mustPrompt(name string) string {
	b, err := promptFS.ReadFile("prompts/" + name)
	if err != nil {
		panic(fmt.Sprintf("chat: 内嵌提示词 %s 缺失: %v", name, err))
	}
	return string(b)
}

var defaultSystemPrompt = mustPrompt("system.md")

// NewPromptBuilder 构建全模型公共提示词渲染器；variant 仅保留在 ID() 与日志中。
func NewPromptBuilder(variant string) *PromptBuilder {
	return &PromptBuilder{
		variant:      strings.ToLower(strings.TrimSpace(variant)),
		systemPrompt: defaultSystemPrompt,
	}
}

// PromptDigest 返回内嵌系统提示词的指纹（sha256 前 8 字节十六进制 + 字节数），供启动日志核对版本。
func PromptDigest() string {
	sum := sha256.Sum256([]byte(defaultSystemPrompt))
	return fmt.Sprintf("%x/%dB", sum[:8], len(defaultSystemPrompt))
}

const (
	// maxProfileRunes 画像单次注入的字符上限。
	maxProfileRunes = 4000

	// relatedMemoryMaxRunes 相关记忆块总字符预算。
	relatedMemoryMaxRunes = 1500

	// priorKnowledge 预算常量：条数上限 / 各字段截断 / 块内总字符上限。
	priorKnowledgeMaxItems           = 3
	priorKnowledgeTitleRunes         = 100
	priorKnowledgeUnderstandingRunes = 350
	priorKnowledgeSummaryRunes       = 300
	priorKnowledgeQuoteRunes         = 200
	priorKnowledgeMaxRunes           = 1800

	// pageContentHeadRunes <page_content> 注入的头部预算，超出部分由模型按需调工具读取。
	pageContentHeadRunes = 6000
)

func (b *PromptBuilder) ID() string {
	if b.variant == "" {
		return "default"
	}
	return b.variant
}

func (b *PromptBuilder) SystemInstruction() string {
	return b.systemPrompt
}

// BuildUserMessage 将 AskContext 纯函数渲染为 user message。
// 动态上下文（画像、相关记忆、个人知识）统一拼在当前轮 user message 顶部（前缀缓存安全区）。
func (b *PromptBuilder) BuildUserMessage(c AskContext) string {
	return userProfileBlock(c.UserProfile) +
		relatedMemoriesBlock(c.RelatedMemories) +
		priorKnowledgeBlock(c.PriorKnowledge) +
		buildUserMessageBase(c)
}

func userProfileBlock(profile string) string {
	if strings.TrimSpace(profile) == "" {
		return ""
	}
	if runes := []rune(profile); len(runes) > maxProfileRunes {
		profile = string(runes[:maxProfileRunes])
	}
	return "<user_profile>\n" + profile + "\n</user_profile>\n\n"
}

func relatedMemoriesBlock(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	lines := make([]string, 0, len(entries))
	budget := relatedMemoryMaxRunes
	for _, entry := range entries {
		s := strings.TrimSpace(entry)
		if s == "" {
			continue
		}
		line := "- " + s + "\n"
		r := []rune(line)
		if len(r) > budget {
			break
		}
		lines = append(lines, line)
		budget -= len(r)
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<related_memories>\n")
	b.WriteString("以下是按当前问题检索出的用户历史学习记忆（既往主题/结论/偏好），仅用于对比、关联与延续既往学习，不是本轮事实依据：\n")
	for _, line := range lines {
		b.WriteString(line)
	}
	b.WriteString("</related_memories>\n\n")
	return b.String()
}

// priorKnowledgeTagRe 防伪造标签闭合：破坏知识内容中出现的 </prior_knowledge> 序列。
var priorKnowledgeTagRe = regexp.MustCompile(`(?i)</prior_knowledge`)

func sanitizePriorKnowledge(text string) string {
	return priorKnowledgeTagRe.ReplaceAllString(text, "< /prior_knowledge")
}

func priorKnowledgeBlock(items []PriorKnowledge) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<prior_knowledge>\n")
	b.WriteString("以下是用户过往阅读中沉淀的个人知识。它们是历史认识，不是本轮提问的参考材料或页面内容，也不一定代表当前事实；仅在与当前问题真正相关时参考使用，与当前问题无关时不要提及。\n\n")
	budget := priorKnowledgeMaxRunes
	rendered := 0
	for i, pk := range items {
		if rendered >= priorKnowledgeMaxItems {
			break
		}
		var sec strings.Builder
		fmt.Fprintf(&sec, "[知识 %d]\n主题：%s\n\n", i+1, sanitizePriorKnowledge(truncateRunes(pk.Title, priorKnowledgeTitleRunes)))
		if s := strings.TrimSpace(pk.UserUnderstanding); s != "" {
			sec.WriteString("用户自己的理解：\n" + sanitizePriorKnowledge(truncateRunes(s, priorKnowledgeUnderstandingRunes)) + "\n\n")
		} else {
			sec.WriteString("用户自己的理解：\n（未填写）\n\n")
		}
		if s := strings.TrimSpace(pk.AISummary); s != "" {
			sec.WriteString("AI 提炼：\n" + sanitizePriorKnowledge(truncateRunes(s, priorKnowledgeSummaryRunes)) + "\n\n")
		}
		if q := strings.TrimSpace(pk.QuoteText); q != "" {
			sec.WriteString("历史证据：\n")
			if t := strings.TrimSpace(pk.SourceTitle); t != "" {
				sec.WriteString("来源：" + sanitizePriorKnowledge(truncateRunes(t, priorKnowledgeTitleRunes)) + "\n")
			}
			sec.WriteString("摘录：" + sanitizePriorKnowledge(truncateRunes(q, priorKnowledgeQuoteRunes)) + "\n\n")
		}
		text := sec.String()
		r := []rune(text)
		if len(r) > budget {
			break
		}
		b.WriteString(text)
		budget -= len(r)
		rendered++
	}
	if rendered == 0 {
		return ""
	}
	b.WriteString("</prior_knowledge>\n\n")
	return b.String()
}

func referenceMaterialBlock(primary string, quotes []string) string {
	texts := make([]string, 0, len(quotes))
	for _, q := range quotes {
		if s := strings.TrimSpace(q); s != "" {
			texts = append(texts, s)
		}
	}
	if len(texts) <= 1 {
		if len(texts) == 1 {
			return texts[0]
		}
		return strings.TrimSpace(primary)
	}
	var b strings.Builder
	for i, s := range texts {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "【引用%d】\n%s", i+1, s)
	}
	return b.String()
}

// pageContentBlock 注入页面/文档正文头部。网页划词时跳过（划词已来自正文），
// 文档划词（DocumentID 非空）仍注入，便于结合全文回答。
func pageContentBlock(c AskContext) string {
	if strings.TrimSpace(c.PageMd) == "" {
		return ""
	}
	if strings.TrimSpace(c.SelectedText) != "" && strings.TrimSpace(c.DocumentID) == "" {
		return ""
	}
	md := []rune(strings.TrimSpace(c.PageMd))
	tail := ""
	if len(md) > pageContentHeadRunes {
		md = md[:pageContentHeadRunes]
		if c.DocType == kind.DocTypePDF {
			tail = "\n（以上为文档开头部分；如未覆盖所需细节，可用 search_document 工具按关键词检索全文证据，例如以划词标题、章节名、概念名作为查询词，不受上述篇幅上限约束；如仍未命中请如实说明）"
		} else {
			tail = "\n（以上为页面开头部分；后续内容可调 read_page 工具查看章节目录并按节阅读；如仍未覆盖所需细节请如实说明）"
		}
	}
	var b strings.Builder
	src := c.URL
	if c.DocType == kind.DocTypePDF {
		src += "（PDF 文档）"
	}
	b.WriteString("<page_content>\n")
	b.WriteString("来源：" + src + "\n\n")
	b.WriteString(string(md))
	b.WriteString(tail)
	b.WriteString("\n</page_content>\n\n")
	return b.String()
}

// pageURLBlock 无划词且无 PageMd 时注入当前浏览页 URL，提示模型按需 fetch_page。
func pageURLBlock(c AskContext) string {
	if strings.TrimSpace(c.SelectedText) != "" || strings.TrimSpace(c.URL) == "" || strings.TrimSpace(c.PageMd) != "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("<page_url>\n")
	b.WriteString(c.URL)
	if strings.TrimSpace(c.PageTitle) != "" {
		b.WriteString("\n（用户当前正在浏览此页面，标题：" + c.PageTitle + "）")
	}
	b.WriteString("\n</page_url>\n\n")
	b.WriteString("若回答该问题需要页面正文，请先调用 fetch_page 工具获取此 URL 的内容后再回答；若凭标题或问题即可回答，无需调用。\n\n")
	return b.String()
}

func contentStatusBlock(c AskContext) string {
	status := strings.TrimSpace(c.ContentStatus)
	if status == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("<page_content_status>" + status + "</page_content_status>\n")
	b.WriteString("（页面正文完整度说明：full=已获得完整正文；partial=仅有部分正文；selected_only=只有划选文本；unavailable=没有可用正文。材料不完整时不得假装已读过全文，涉及未读内容须明确说明材料缺失。）\n\n")
	return b.String()
}

// pageImagesTagRe 防伪造标签闭合：破坏 alt 中出现的 </page_images> 序列。
var pageImagesTagRe = regexp.MustCompile(`(?i)</page_images`)

func pageImagesBlock(c AskContext) string {
	if len(c.PageImages) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<page_images>\n当前网页的 %d 张配图已随本条消息以图片形式一并发送，按出现顺序编号：\n", len(c.PageImages))
	for _, pi := range c.PageImages {
		alt := strings.TrimSpace(pi.Alt)
		if alt == "" {
			alt = "（未命名图）"
		}
		fmt.Fprintf(&b, "%d. %s\n", pi.Order, pageImagesTagRe.ReplaceAllString(alt, "< /page_images"))
	}
	b.WriteString("编号与图片发送顺序一致。回答涉及这些图片的问题时，请以实际图像内容为准，不要仅凭图片名称或上述描述文字推断图片内容。\n</page_images>\n\n")
	return b.String()
}

func buildUserMessageBase(c AskContext) string {
	var b strings.Builder
	if strings.TrimSpace(c.SelectedText) != "" {
		b.WriteString("请基于以下材料解释问题，可补充背景知识、类比或举例帮助理解。\n\n")
		b.WriteString(contentStatusBlock(c))
		b.WriteString(pageImagesBlock(c))
		if strings.TrimSpace(c.PageContext) != "" {
			b.WriteString("<page_context>\n")
			b.WriteString(c.PageContext)
			b.WriteString("\n</page_context>\n\n")
		}
		if strings.TrimSpace(c.URL) != "" {
			b.WriteString("<page_url>\n")
			b.WriteString(c.URL)
			b.WriteString("\n</page_url>\n\n")
		}
		b.WriteString(pageContentBlock(c))
		b.WriteString("<reference_material>\n")
		b.WriteString(referenceMaterialBlock(c.SelectedText, c.QuoteTexts))
		b.WriteString("\n</reference_material>\n\n")
		if strings.TrimSpace(c.Paragraph) != "" {
			b.WriteString("<paragraph_context>\n")
			b.WriteString(c.Paragraph)
			b.WriteString("\n</paragraph_context>\n\n")
		}
		b.WriteString("问题：")
		b.WriteString(c.Question)
		return b.String()
	}
	if strings.TrimSpace(c.ReferenceMaterial) != "" {
		b.WriteString(contentStatusBlock(c))
		b.WriteString(pageImagesBlock(c))
		b.WriteString(pageContentBlock(c))
		b.WriteString(pageURLBlock(c))
		b.WriteString("<reference_material>\n")
		b.WriteString(c.ReferenceMaterial)
		b.WriteString("\n</reference_material>\n\n")
		b.WriteString("问题：")
		b.WriteString(c.Question)
		return b.String()
	}
	b.WriteString(contentStatusBlock(c))
	b.WriteString(pageImagesBlock(c))
	b.WriteString(pageContentBlock(c))
	b.WriteString(pageURLBlock(c))
	b.WriteString("问题：")
	b.WriteString(c.Question)
	return b.String()
}
