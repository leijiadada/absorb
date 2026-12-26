// 多模态消息构建：将正文中的 [[absorb-image:id]] 标记与图片 part 交错组装为有序 ContentParts。
// SDK 的 OpenAI 兼容层在 Content 与 ContentParts 共存时会把 Content 作为首个 part，
// 故交错形态下 Content 置空、纯用 ContentParts 承载。
package chat

import (
	"regexp"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/model"

	"absorb-agent/internal/log"
)

// imageRefRe 匹配前端 serializeComposer 产出的图片引用标记；ID 由前端生成的
// 系统唯一 ID，字符集排除方括号防嵌套歧义。
var imageRefRe = regexp.MustCompile(`\[\[absorb-image:([^\[\]]+)\]\]`)

// restoreImageMarkers 把历史文本中的图片标记还原为普通文字提及。marker 只在
// 产出当轮有配套 image part，经参考材料重申 / 工作集 L1 等纯文本通道回流时
// 图片不随行，标记原样滚进上下文会变成模型无法解析的噪声（且可能被模仿输出）。
// 落库事件不含 alt 元数据，统一用通用占位；当轮存在图片时 L1 会另行注入
// image part 与存在性标记，此处文字提及不冲突。
func restoreImageMarkers(text string) string {
	if !strings.Contains(text, "[[absorb-image:") {
		return text
	}
	return imageRefRe.ReplaceAllString(text, "[图片]")
}

// buildMultimodalMessage 组装 user message：有 [[absorb-image:id]] 标记时按位置交错插入图片，
// 未知 ID 原位替换为缺失提示；无标记时直接用 Content 字符串并在末尾追加图片。
func buildMultimodalMessage(prompt string, images []ImageInput) model.Message {
	refs := imageRefRe.FindAllStringSubmatchIndex(prompt, -1)
	if len(refs) == 0 {
		msg := model.NewUserMessage(prompt)
		for _, im := range images {
			msg.AddImageURL(imageSource(im), "auto") // src 为 base64 或 http(s) 链接均兼容
		}
		return msg
	}

	// 标记按 ID 查图：无 ID 的图片无法被引用；同 ID 多资源只展开首个（重复资源
	// 在标记处展开会产生双份视觉输入，罕见且语义不明，统一落到尾部追加）。
	byID := make(map[string]int, len(images))
	for i, im := range images {
		if im.ID == "" {
			continue
		}
		if _, dup := byID[im.ID]; !dup {
			byID[im.ID] = i
		}
	}
	consumed := make(map[int]bool, len(byID))

	msg := model.Message{Role: model.RoleUser}
	appendText := func(seg string) {
		if seg == "" {
			return
		}
		t := seg
		msg.ContentParts = append(msg.ContentParts, model.ContentPart{
			Type: model.ContentTypeText,
			Text: &t,
		})
	}
	last := 0
	for _, loc := range refs {
		appendText(prompt[last:loc[0]])
		id := prompt[loc[2]:loc[3]]
		if i, ok := byID[id]; ok {
			msg.AddImageURL(imageSource(images[i]), "auto")
			consumed[i] = true
		} else {
			log.Warnf("[Absorb] image marker has no asset, replaced with missing hint: %q", id)
			appendText("[图片缺失：" + id + "]")
		}
		last = loc[1]
	}
	appendText(prompt[last:])

	// 未被任何标记引用的图片（无 ID、ID 未命中、重复 ID 的多余份）保持既有行为
	// 追加在消息末尾。
	for i, im := range images {
		if consumed[i] {
			continue
		}
		msg.AddImageURL(imageSource(im), "auto")
	}
	return msg
}
