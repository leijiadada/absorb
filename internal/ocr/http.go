package ocr

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// API 暴露本地 OCR 组件管理端点（挂载在桌面/CLI HTTP 桥 mux 上，受 bridge.Protect 鉴权保护）。
type API struct {
	mgr *Manager
}

// NewAPI 构建 OCR 管理 HTTP 端点集。
func NewAPI(mgr *Manager) *API { return &API{mgr: mgr} }

// Register 注册 /api/ocr/* 路由（Go 1.22 method-aware ServeMux）。
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ocr/status", a.status)
	mux.HandleFunc("POST /api/ocr/install", a.install)
	mux.HandleFunc("POST /api/ocr/install/cancel", a.cancelInstall)
	mux.HandleFunc("DELETE /api/ocr", a.uninstall)
}

func (a *API) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.mgr.Status())
}

// install POST /api/ocr/install：
//   - 空请求体 / 无 offlineZipPath：异步从 manifest 按需下载安装（202 Accepted）；
//   - 传 offlineZipPath（可选 sha256）：同步导入本地离线 .zip 包（200 OK）。
func (a *API) install(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OfflineZipPath string `json:"offlineZipPath"`
		SHA256         string `json:"sha256"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体解析失败: " + err.Error()})
			return
		}
	}

	if strings.TrimSpace(body.OfflineZipPath) != "" {
		st, err := a.mgr.InstallFromZip(r.Context(), body.OfflineZipPath, body.SHA256)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, ErrBusy) {
				code = http.StatusConflict
			}
			writeJSON(w, code, map[string]any{"error": err.Error(), "status": st})
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}

	st, err := a.mgr.StartInstall()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if st.Installed {
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

func (a *API) cancelInstall(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.mgr.CancelInstall())
}

func (a *API) uninstall(w http.ResponseWriter, _ *http.Request) {
	st, err := a.mgr.Uninstall()
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, ErrBusy) {
			code = http.StatusConflict
		}
		writeJSON(w, code, map[string]any{"error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
