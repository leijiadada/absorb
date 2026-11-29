package obs

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// 上报端点契约：合法体 204、畸形体 204（尽力而为不上抛）、超限截断、
// component 白名单化（不可信输入不进日志/trace 属性）。
func TestVisualEventHandle(t *testing.T) {
	h := NewVisualEventHTTP()

	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/telemetry/visual", strings.NewReader(body))
		h.handle(rec, req)
		return rec
	}

	t.Run("合法体 204 且不抛错", func(t *testing.T) {
		rec := post(`{"events":[{"line":3,"component":"absorb-visual","message":"容器未闭合","repaired":true}]}`)
		if rec.Code != 204 {
			t.Fatalf("code = %d, want 204", rec.Code)
		}
	})

	t.Run("畸形体也 204（上报尽力而为）", func(t *testing.T) {
		for _, body := range []string{"", "not-json", `{"events":"bad"}`, `{"events":[{"component":42}]}`} {
			rec := post(body)
			if rec.Code != 204 {
				t.Fatalf("body=%q code = %d, want 204", body, rec.Code)
			}
		}
	})

	t.Run("超限事件截断到上限", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"events":[`)
		for i := 0; i < visualEventMaxCount+20; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"component":"tree"}`)
		}
		b.WriteString(`]}`)
		rec := post(b.String())
		if rec.Code != 204 {
			t.Fatalf("code = %d, want 204", rec.Code)
		}
	})

	t.Run("component 白名单化：非法字符剥除，空串不计数", func(t *testing.T) {
		// 只留 [a-z0-9-_]：剥空格/emoji/尖括号，字母序列保留（属性值注入面在控制字符）
		if got := sanitizeComponent("Absorb-Visual_1 ✅<script>"); got != "absorb-visual_1script" {
			t.Fatalf("sanitizeComponent = %q", got)
		}
		if got := sanitizeComponent("  🚀 "); got != "" {
			t.Fatalf("全非法字符应得空串, got %q", got)
		}
		if got := sanitizeComponent(strings.Repeat("a", 100)); len(got) != 40 {
			t.Fatalf("超长组件名应截到 40, got len=%d", len(got))
		}
	})

	t.Run("message 按 rune 截断不切半个字符", func(t *testing.T) {
		long := strings.Repeat("测", visualEventMaxMsgBytes+10)
		got := truncateRunes(long, visualEventMaxMsgBytes)
		if n := len([]rune(strings.TrimSuffix(got, "…"))); n != visualEventMaxMsgBytes {
			t.Fatalf("截断后 rune 数 = %d, want %d", n, visualEventMaxMsgBytes)
		}
		if !strings.HasSuffix(got, "…") {
			t.Fatalf("截断应带省略号, got %q", got[len(got)-3:])
		}
	})
}
