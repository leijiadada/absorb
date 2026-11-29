package obs

import (
	"encoding/json"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"absorb-agent/internal/log"
)

// 面板可视化解析告警上报的上限：单批事件数与单条 message 截断。事件来自面板
// parser/渲染层的 errors 数组（行号/组件/原因），正文边界纪律同 trace rules——
// 只收结构化定位字段，message 截 200 字符防异常信息夹带大段正文。
const (
	visualEventMaxCount    = 50
	visualEventMaxMsgBytes = 200
)

// visualEvent 面板单条可视化解析告警（与 visual 包 errors 数组元素同形）。
type visualEvent struct {
	Line      int    `json:"line"`
	Component string `json:"component"`
	Message   string `json:"message"`
	Repaired  bool   `json:"repaired"`
}

// visualEventPayload /api/telemetry/visual 请求体。
type visualEventPayload struct {
	Events []visualEvent `json:"events"`
}

// VisualEventHTTP 面板可视化告警上报端点：POST /api/telemetry/visual。
// 宿主把 Register 挂进 bridge Extra；telemetry 关闭时 span 走 noop（零开销），
// 结构化日志始终生效——生产降级率/错误类型分布的观测入口。
type VisualEventHTTP struct{}

// NewVisualEventHTTP 构造面板可视化告警端点。
func NewVisualEventHTTP() *VisualEventHTTP { return &VisualEventHTTP{} }

// Register 把端点挂进桥的 mux（宿主 Extra 整组注册约定）。
func (h *VisualEventHTTP) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/telemetry/visual", h.handle)
	mux.HandleFunc("OPTIONS /api/telemetry/visual", h.preflight)
}

// preflight 扩展跨域预检（与 bridge.CorsPreflight 同形；obs 不反向依赖 bridge 包，本地持有）。
func (h *VisualEventHTTP) preflight(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.WriteHeader(http.StatusNoContent)
}

func (h *VisualEventHTTP) handle(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	var payload visualEventPayload
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		w.WriteHeader(http.StatusNoContent) // 上报是尽力而为，畸形体不回错误（面板侧静默）
		return
	}
	if len(payload.Events) > visualEventMaxCount {
		payload.Events = payload.Events[:visualEventMaxCount]
	}
	// 组件计数去重（trace 属性只留分布，不堆原文）
	counts := map[string]int{}
	for _, ev := range payload.Events {
		name := sanitizeComponent(ev.Component)
		if name == "" {
			continue
		}
		counts[name]++
		log.Debugf("[Absorb visual] panel event detail | line=%d repaired=%v message=%s",
			ev.Line, ev.Repaired, truncateRunes(ev.Message, visualEventMaxMsgBytes))
	}
	names := make([]string, 0, len(counts))
	total := 0
	for name, n := range counts {
		names = append(names, name)
		total += n
		log.Infof("[Absorb visual] panel event | component=%s count=%d", name, n)
	}
	if total > 0 {
		tracer := otel.Tracer("absorb.panel")
		_, span := tracer.Start(req.Context(), "absorb.visual.panel_events",
			trace.WithAttributes(attribute.StringSlice("visual.error.components", names)),
			trace.WithAttributes(attribute.Int("visual.error.count", total)))
		span.End()
	}
	w.WriteHeader(http.StatusNoContent)
}

// truncateRunes 按 rune 截断（中文告警按字节截会切出半个字符）。
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// sanitizeComponent 组件名白名单化：只留小写字母数字与连字符（component 会进
// trace 属性与日志，面板上报属不可信输入）。
func sanitizeComponent(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 40 {
			break
		}
	}
	return b.String()
}
