package chat

import (
	"testing"
)

// TestImageSource 校验「URL 优先、否则回退 DataURL」的来源解析。
func TestImageSource(t *testing.T) {
	if got := imageSource(ImageInput{URL: "https://cdn.bigmodel.cn/a.png"}); got != "https://cdn.bigmodel.cn/a.png" {
		t.Fatalf("URL 应优先: got %q", got)
	}
	if got := imageSource(ImageInput{DataURL: "data:image/png;base64,AAA"}); got != "data:image/png;base64,AAA" {
		t.Fatalf("无 URL 时应回退 DataURL: got %q", got)
	}
}

// TestValidateImage 覆盖 base64 与图片 URL 两种形态的校验分支。
func TestValidateImage(t *testing.T) {
	big := make([]byte, 21*1024*1024) // 超过 20MB
	cases := []struct {
		name    string
		in      ImageInput
		wantErr bool
	}{
		{"公网 https 链接放行", ImageInput{URL: "https://cdn.bigmodel.cn/a.png"}, false},
		{"公网 http 链接放行", ImageInput{URL: "http://example.com/a.jpg"}, false},
		{"data scheme 被拒", ImageInput{URL: "data:image/png;base64,AAA"}, true},
		{"javascript scheme 被拒", ImageInput{URL: "javascript:alert(1)"}, true},
		{"base64 合法 mime", ImageInput{DataURL: "data:image/png;base64,AAA", Mime: "image/png"}, false},
		{"base64 非法 mime", ImageInput{DataURL: "x", Mime: "image/gif"}, true},
		{"base64 超大", ImageInput{DataURL: string(big), Mime: "image/png"}, true},
		{"空图片报错", ImageInput{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateImage(c.in)
			if (err != nil) != c.wantErr {
				t.Fatalf("validateImage(%+v) = %v, wantErr=%v", c.in, err, c.wantErr)
			}
		})
	}
}

// TestRunRegistryConcurrencyGuard 覆盖会话级并发互斥语义：
// trySet 同会话互斥、CAS 删除只清自己的注册、跨会话互不影响。
func TestRunRegistryConcurrencyGuard(t *testing.T) {
	rr := NewRunRegistry()

	// 同会话第二个 run 被拒：不覆盖首个注册
	if !rr.trySet("s1", "r1") {
		t.Fatal("首次 trySet 应成功")
	}
	if rr.trySet("s1", "r2") {
		t.Fatal("同会话在途时 trySet 应拒绝")
	}
	if got := rr.get("s1"); got != "r1" {
		t.Fatalf("拒绝后应保留首个注册: got %q", got)
	}

	// 先结束的 run 用错误 ID 删除：不得误删后启动 run 的注册
	rr.del("s1", "r-wrong")
	if got := rr.get("s1"); got != "r1" {
		t.Fatalf("CAS 不匹配时映射应保留: got %q", got)
	}

	// 正确 ID 删除后，新 run 可注册
	rr.del("s1", "r1")
	if got := rr.get("s1"); got != "" {
		t.Fatalf("CAS 匹配后应清空映射: got %q", got)
	}
	if !rr.trySet("s1", "r2") {
		t.Fatal("删除后同会话 trySet 应成功")
	}

	// 跨会话互不影响
	if !rr.trySet("s2", "r3") {
		t.Fatal("另一会话 trySet 应成功")
	}

	// 空参数防御：放行但不登记（取消路径按 get 空值短路）
	if !rr.trySet("", "rx") || !rr.trySet("sx", "") {
		t.Fatal("空参数应放行")
	}
	if rr.get("") != "" || rr.get("sx") != "" {
		t.Fatal("空参数不应产生注册")
	}
}
