package chat

import (
	"net/http"

	"absorb-agent/internal/log"
	"absorb-agent/internal/store"
)

// CapabilitiesHandler 处理 GET /api/capabilities，向扩展端下发当前默认模型的能力标志。
// 无默认模型配置或读取失败时降级返回 imageSupport=true（硬拦截由 /api/ask 兜底）。
func CapabilitiesHandler(sessionSvc *store.SessionService, app string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// CORS 响应头（GET 简单请求无预检，同 /health）

		imageSupport := true
		mc, err := sessionSvc.GetDefaultModelConfig(req.Context(), app)
		if err != nil {
			log.Warnf("[Absorb] capabilities: read model config failed, degrade to imageSupport=true: %v", err)
		} else if mc != nil {
			imageSupport = mc.ImageSupport
		}
		writeJSON(w, http.StatusOK, map[string]any{"imageSupport": imageSupport})
	}
}
