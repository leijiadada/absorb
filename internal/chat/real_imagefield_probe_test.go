//go:build realmodel

package chat

// 图片字段规范探针（Bug 2 复测）：直连真实中转（api.tokenplus.cn），变量隔离
// "image_url 字段形态是否导致连接被掐断（EOF）"。五组变量全部按生产 wire 形态
// （OpenAI content parts + stream:true）发送：
//   tiny_dataurl   1×1 PNG（~百字节）——最小合规体，若也 EOF 则与体量无关
//   real_dataurl   200×120 PNG（makeTestImage 同款）——生产管线实际形态
//   big_dataurl    1600×1000 噪点 PNG（数 MB）——体量假说
//   http_url       公网图片 URL（用户 specimen 去反引号）——URL 形态支持度
//   backtick_url   用户提供的原始 specimen（反引号包裹的 URL）——畸形字段假说
// 凭据从桌面端 model_configs 读取（provider=siliconflow 行；ABSORB_PROBE_DB 可覆盖
// DB 路径），任何日志不得打印 key。
// 运行：ABSORB_REAL_MODEL=1 go test -tags=realmodel ./internal/chat/ -run TestGLM_ImageFieldProbe -v

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// probeImageCase 单个变量的请求构造器：返回 chat/completions 的 messages 字段
type probeImageCase struct {
	name   string
	imgURL string // image_url.url 字段值（dataURL 或 http URL）
	approx string // 体量描述（日志用）
	stream bool
}

func TestGLM_ImageFieldProbe(t *testing.T) {
	if os.Getenv("ABSORB_REAL_MODEL") == "" {
		t.Skip("set ABSORB_REAL_MODEL=1 to run real relay image-field probe")
	}
	baseURL, modelID, apiKey := probeRelayConfig(t)
	endpoint := strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/chat/completions") + "/chat/completions"
	t.Logf("探针端点=%s 模型=%s（key 不打印）", endpoint, modelID)

	// 生产同款大图：1600×1000 逐像素变色 PNG（base64 后数 MB，贴近真实粘贴场景）
	big := probeNoisyPNG(1600, 1000)
	t.Logf("big_dataurl 体量：PNG %dKB / base64 %dKB", len(big)/1024, (len(big)*4/3)/1024)

	cases := []probeImageCase{
		{"tiny_dataurl", probeTinyPNG(), "~0.1KB", true},
		{"real_dataurl", makeTestImage(), "~2KB", true},
		{"big_dataurl", big, "数MB", true},
		{"http_url", "https://img.alicdn.com/imgextra/i1/O1CN01gDEY8M1W114Hi3XcN_!!6000000002727-0-tps-1024-406.jpg", "URL 形态", true},
		{"backtick_url", "`https://img.alicdn.com/imgextra/i1/O1CN01gDEY8M1W114Hi3XcN_!!6000000002727-0-tps-1024-406.jpg`", "反引号畸形", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := map[string]any{
				"model":  modelID,
				"stream": c.stream,
				"messages": []map[string]any{{
					"role": "user",
					"content": []map[string]any{
						{"type": "image_url", "image_url": map[string]any{"url": c.imgURL, "detail": "auto"}},
						{"type": "text", "text": "用一句话描述这张图。"},
					},
				}},
			}
			raw, _ := json.Marshal(body)
			t.Logf("[%s] 请求体 %dKB（dataURL 已截断形态：%s…）", c.name, len(raw)/1024, probeTruncURL(c.imgURL, 64))
			probePostRelay(t, c.name, endpoint, apiKey, raw, c.stream)
		})
	}
}

// probePostRelay 发送请求并报告结果：传输层错误（含 EOF）与 HTTP 状态/body 分别呈现。
func probePostRelay(t *testing.T, name, endpoint, apiKey string, body []byte, stream bool) {
	client := &http.Client{Timeout: 90 * time.Second}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("[%s] 构造请求失败: %v", name, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		// EOF/连接重置会落在 *url.Error 里——这正是 Bug 2 的原始形态
		t.Logf("[%s] 传输层错误（%.1fs）：%v", name, time.Since(start).Seconds(), err)
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	t.Logf("[%s] HTTP %d（%.1fs）body=%s", name, resp.StatusCode, time.Since(start).Seconds(), probeOneLine(string(b)))
	if resp.StatusCode >= 400 {
		return
	}
	// 2xx：流式响应统计事件数，确认真的回了内容
	events := strings.Count(string(b), "data:")
	t.Logf("[%s] 流式事件样本数（前 4KB 内）=%d", name, events)
}

func probeRelayConfig(t *testing.T) (baseURL, modelID, apiKey string) {
	dbPath := os.Getenv("ABSORB_PROBE_DB")
	if dbPath == "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			t.Fatalf("无法定位用户配置目录: %v", err)
		}
		dbPath = filepath.Join(cfgDir, "absorb-agent", "data", "sessions.db")
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)&_pragma=query_only(true)")
	if err != nil {
		t.Fatalf("打开桌面端 DB 失败 %s: %v", dbPath, err)
	}
	defer db.Close()
	err = db.QueryRow(`SELECT base_url, model_id, api_key FROM model_configs WHERE provider='siliconflow' LIMIT 1`).
		Scan(&baseURL, &modelID, &apiKey)
	if err != nil {
		t.Fatalf("读取中转模型配置失败（provider=siliconflow）: %v", err)
	}
	if apiKey == "" {
		t.Fatal("中转配置 api_key 为空")
	}
	return
}

// probeTinyPNG 1×1 透明 PNG
func probeTinyPNG() string {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

// probeNoisyPNG w×h 逐像素伪随机变色 PNG（PNG 压不动噪声，体量贴近真实截图）
func probeNoisyPNG(w, h int) string {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(42))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func probeTruncURL(u string, n int) string {
	if len(u) <= n {
		return u
	}
	return u[:n] + "…"
}

func probeOneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", "\\n")
	if len(s) > 600 {
		return s[:600] + "…[trunc]"
	}
	return s
}
