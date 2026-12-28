package document

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"absorb-agent/internal/log"
)

// API 文档准备 HTTP 端点，经 Register 挂载到宿主 mux。
type API struct {
	svc *Service
	ocr *OCRRunner
}

// NewAPI 构建端点集。
func NewAPI(svc *Service) *API { return &API{svc: svc} }

// WithOCRRunner 挂载扫描件异步 OCR 编排器（启用 /api/page/prepare/ocr 与任务进度端点）。
func (a *API) WithOCRRunner(r *OCRRunner) *API {
	a.ocr = r
	return a
}

// Register 注册文档准备端点（Go 1.22 method-aware 模式，方法不符由 ServeMux
// 自动 405 带 Allow 头）。
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/page/prepare", a.prepare)
	mux.HandleFunc("OPTIONS /api/page/prepare", corsPreflight)
	if a.ocr != nil {
		mux.HandleFunc("POST /api/page/prepare/ocr", a.submitOCR)
		mux.HandleFunc("GET /api/page/prepare/jobs", a.getActiveOCRJob)
		mux.HandleFunc("GET /api/page/prepare/jobs/{id}", a.getOCRJob)
		mux.HandleFunc("GET /api/page/prepare/jobs/{id}/events", a.streamOCRJob)
		mux.HandleFunc("POST /api/page/prepare/jobs/{id}/cancel", a.cancelOCRJob)
	}
}

// corsPreflight 处理 POST 端点的跨域预检。
func corsPreflight(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.WriteHeader(http.StatusNoContent)
}

// prepareTimeout 单次准备超时：产品定值 10 分钟——大 PDF 下载 + 文本层提取
// 实测 90s+，极端网络（代理慢速下载、超大文件）需充分余量。独立于 fetch_page
// 的模型侧超时——产品级文档准备允许更久，失败有明确状态可重试。
const prepareTimeout = 10 * time.Minute

// prepare POST /api/page/prepare：获取并提取文档正文，落库后返回状态与元信息
// （不含正文）。分类状态（invalid_url/needs_auth/too_large 等）均以 200 返回
// status 字段——它们是产品语义而非协议错误；仅请求体解析失败 400、内部错误 500。
func (a *API) prepare(w http.ResponseWriter, req *http.Request) {
	setCORS(w)
	var body struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体解析失败: " + err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(req.Context(), prepareTimeout)
	defer cancel()
	res, err := a.svc.Prepare(ctx, body.URL, body.Title)
	if err != nil {
		log.Warnf("[Absorb] document prepare internal error | url=%q err=%v", body.URL, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) submitOCR(w http.ResponseWriter, req *http.Request) {
	setCORS(w)
	var body OCRJobRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体解析失败: " + err.Error()})
		return
	}
	snap, err := a.ocr.Submit(body)
	if err != nil {
		if errors.Is(err, ErrOCRNotInstalled) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "ocr_not_installed", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, snap)
}

func (a *API) getActiveOCRJob(w http.ResponseWriter, req *http.Request) {
	setCORS(w)
	u := req.URL.Query().Get("url")
	snap, ok := a.ocr.ActiveByURL(u)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"active": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": true, "job": snap})
}

func (a *API) getOCRJob(w http.ResponseWriter, req *http.Request) {
	setCORS(w)
	id := req.PathValue("id")
	snap, ok := a.ocr.Get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": ErrJobNotFound.Error()})
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (a *API) cancelOCRJob(w http.ResponseWriter, req *http.Request) {
	setCORS(w)
	id := req.PathValue("id")
	snap, ok := a.ocr.Cancel(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": ErrJobNotFound.Error()})
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

// streamOCRJob GET /api/page/prepare/jobs/{id}/events：SSE 实时推送 OCR 进度直至终态。
func (a *API) streamOCRJob(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	initial, ch, unsub, ok := a.ocr.Subscribe(id)
	if !ok {
		setCORS(w)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": ErrJobNotFound.Error()})
		return
	}
	defer unsub()

	flusher, canFlush := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeEvent := func(s OCRJobSnapshot) bool {
		b, err := json.Marshal(s)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		if canFlush {
			flusher.Flush()
		}
		return true
	}

	if !writeEvent(initial) || initial.IsTerminal() {
		return
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case snap := <-ch:
			if !writeEvent(snap) || snap.IsTerminal() {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
	}
}

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
