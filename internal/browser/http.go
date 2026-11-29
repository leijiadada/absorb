package browser

// 浏览器命令通道的 HTTP 端点：侧栏长轮询取命令、回写结果、上报能力。

import (
	"encoding/json"
	"net/http"
)

// CommandHandler GET /api/browser/command：长轮询取一条命令；无命令 204。
func CommandHandler(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/json")
		sessionID := r.URL.Query().Get("sessionId")
		if sessionID == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "message": "sessionId 不能为空"})
			return
		}
		cmd := m.Next(sessionID)
		if cmd == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(cmd)
	}
}

// ResultHandler POST /api/browser/result：扩展回写命令结果。
func ResultHandler(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		var res Result
		if err := json.NewDecoder(r.Body).Decode(&res); err != nil || res.ID == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !m.Complete(res.ID, res) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// CapabilitiesHandler POST /api/ext/browser/capabilities：侧栏上报浏览器能力。
func CapabilitiesHandler(m *Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		var body struct {
			Available bool     `json:"available"`
			Tools     []string `json:"tools"`
			Recipes   []string `json:"recipes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.Available {
			m.RegisterCapabilities()
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
