package chat

import (
	"strings"
	"testing"

	"trpc.group/trpc-go/trpc-agent-go/model"
)

// partText 读取 text part 的字符串值；非 text part 返回空。
func partText(p model.ContentPart) string {
	if p.Type == model.ContentTypeText && p.Text != nil {
		return *p.Text
	}
	return ""
}

// partImage 判断 image part 是否携带指定 URL。
func partImage(p model.ContentPart, url string) bool {
	return p.Type == model.ContentTypeImage && p.Image != nil && p.Image.URL == url
}

// 无标记：保持旧形态——Content 为全文，图片全部追加尾部。
func TestBuildMultimodalMessageNoMarker(t *testing.T) {
	prompt := "请解读这张截图"
	msg := buildMultimodalMessage(prompt, []ImageInput{
		{DataURL: "data:image/png;base64,AAA", Mime: "image/png"},
	})
	if msg.Content != prompt {
		t.Fatalf("Content 应为全文，got %q", msg.Content)
	}
	if len(msg.ContentParts) != 1 || !partImage(msg.ContentParts[0], "data:image/png;base64,AAA") {
		t.Fatalf("应只有一个尾部 image part，got %+v", msg.ContentParts)
	}
}

// 有标记：text/image 交错，顺序与 marker 位置一致。
func TestBuildMultimodalMessageInterleaved(t *testing.T) {
	prompt := "分析前图 [[absorb-image:img-1]]，再看后图 [[absorb-image:img-2]]，总结"
	images := []ImageInput{
		{ID: "img-1", DataURL: "data:image/png;base64,ONE"},
		{ID: "img-2", DataURL: "data:image/png;base64,TWO"},
	}
	msg := buildMultimodalMessage(prompt, images)
	if msg.Content != "" {
		t.Fatalf("交错形态 Content 应为空，got %q", msg.Content)
	}
	parts := msg.ContentParts
	if len(parts) != 5 {
		t.Fatalf("应 5 个 part（text/image 交错），got %d: %+v", len(parts), parts)
	}
	want := []struct {
		kind  string
		value string
	}{
		{"text", "分析前图 "},
		{"image", "data:image/png;base64,ONE"},
		{"text", "，再看后图 "},
		{"image", "data:image/png;base64,TWO"},
		{"text", "，总结"},
	}
	for i, w := range want {
		switch w.kind {
		case "text":
			if got := partText(parts[i]); got != w.value {
				t.Fatalf("part[%d] 应为 text %q，got %q", i, w.value, got)
			}
		case "image":
			if !partImage(parts[i], w.value) {
				t.Fatalf("part[%d] 应为 image %q，got %+v", i, w.value, parts[i])
			}
		}
	}
}

// 未知 ID：原位替换为缺失提示，构建不失败。
func TestBuildMultimodalMessageUnknownID(t *testing.T) {
	prompt := "图 [[absorb-image:gone]] 说明"
	msg := buildMultimodalMessage(prompt, nil)
	found := false
	for _, p := range msg.ContentParts {
		if strings.Contains(partText(p), "[图片缺失：gone]") {
			found = true
		}
	}
	if !found {
		t.Fatalf("未知 ID 应降级为缺失提示，parts: %+v", msg.ContentParts)
	}
}

// 总预算：数量上限与 32MiB 总量边界。
func TestValidateImageBudget(t *testing.T) {
	if err := validateImageBudget(nil); err != nil {
		t.Fatalf("无图应通过，got %v", err)
	}
	nine := make([]ImageInput, 9)
	if err := validateImageBudget(nine); err != nil {
		t.Fatalf("9 张应通过，got %v", err)
	}
	if err := validateImageBudget(make([]ImageInput, 10)); err == nil {
		t.Fatalf("10 张应被拒")
	}
	// 单张 20MB×2 = 40MB > 32MiB：单图各自合规但总量超限
	big := []ImageInput{
		{DataURL: strings.Repeat("a", 20*1024*1024), Mime: "image/png"},
		{DataURL: strings.Repeat("b", 20*1024*1024), Mime: "image/png"},
	}
	if err := validateImageBudget(big); err == nil || !strings.Contains(err.Error(), "总大小") {
		t.Fatalf("总量超限应报总大小语义错误，got %v", err)
	}
	// 边界内：URL 按地址长度计入
	ok := []ImageInput{
		{DataURL: strings.Repeat("a", 1024*1024), Mime: "image/png"},
		{URL: "https://example.com/img.png"},
	}
	if err := validateImageBudget(ok); err != nil {
		t.Fatalf("预算内应通过，got %v", err)
	}
}

// 历史通道还原：重申/L1 文本中的 marker 变普通文字提及。
func TestRestoreImageMarkers(t *testing.T) {
	got := restoreImageMarkers("分析这张架构图 [[absorb-image:clip-1]] 与 [[absorb-image:clip-2]] 的关系")
	want := "分析这张架构图 [图片] 与 [图片] 的关系"
	if got != want {
		t.Fatalf("还原结果不符:\nwant %q\ngot  %q", want, got)
	}
	plain := "普通文本不含标记"
	if restoreImageMarkers(plain) != plain {
		t.Fatalf("无标记文本应原样返回，got %q", restoreImageMarkers(plain))
	}
}

// 未被引用与无 ID 的图片追加尾部；已展开的不重复追加。
func TestBuildMultimodalMessageTailAppend(t *testing.T) {
	prompt := "前图 [[absorb-image:img-1]] 后文"
	images := []ImageInput{
		{ID: "img-1", DataURL: "data:image/png;base64,ONE"},
		{DataURL: "data:image/png;base64,NOID"},
		{ID: "img-2", DataURL: "data:image/png;base64,UNREF"},
	}
	msg := buildMultimodalMessage(prompt, images)
	imgCount := 0
	oneCount := 0
	noidCount := 0
	unrefCount := 0
	for _, p := range msg.ContentParts {
		if p.Type != model.ContentTypeImage {
			continue
		}
		imgCount++
		switch {
		case partImage(p, "data:image/png;base64,ONE"):
			oneCount++ // 仅标记位一次
		case partImage(p, "data:image/png;base64,NOID"):
			noidCount++
		case partImage(p, "data:image/png;base64,UNREF"):
			unrefCount++
		}
	}
	if imgCount != 3 || oneCount != 1 || noidCount != 1 || unrefCount != 1 {
		t.Fatalf("应 3 张图且各出现一次（ONE 标记位、NOID/UNREF 尾部），got %d 张: one=%d noid=%d unref=%d\n%+v",
			imgCount, oneCount, noidCount, unrefCount, msg.ContentParts)
	}
}
