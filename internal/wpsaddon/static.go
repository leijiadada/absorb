// Package wpsaddon 桌面内嵌 WPS 加载项静态托管（方案 B）：替代独立的 serve-publish.js。
package wpsaddon

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"absorb-agent/internal/log"
)

const (
	// PortFileName 与 bridge.port 同目录；WPS 在线加载项 URL 仍可固定偏好 3901。
	PortFileName = "wps-addon.port"
	// PreferPort 对齐 PoC serve-publish，已安装的 publish.xml 可免重配。
	PreferPort = 3901
	// EnvAddonDir 显式指定静态根（含 ribbon.xml）；优先于自动发现。
	EnvAddonDir = "ABSORB_WPS_ADDON_DIR"
)

// Server 本机 loopback 静态服务：/ → 构建产物，/installer → publish 页。
type Server struct {
	srv    *http.Server
	port   atomic.Int32
	root   string
	dataRoot string
}

// Start 若能解析到含 ribbon.xml 的目录则监听并写端口文件；找不到资源返回 (nil, nil)。
func Start(dataRoot string) (*Server, error) {
	root, ok := ResolveRoot()
	if !ok {
		log.Infof("wps addon static: skip (no ribbon.xml; set %s or ship wps-addon/ next to exe)", EnvAddonDir)
		return nil, nil
	}
	installer := resolveInstaller(root)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	fileServer := http.FileServer(http.Dir(root))
	mux.Handle("/", withCORS(fileServer))
	if installer != "" {
		mux.Handle("/installer/", withCORS(http.StripPrefix("/installer", http.FileServer(http.Dir(installer)))))
	}

	l, err := listenPrefer(PreferPort)
	if err != nil {
		return nil, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	s := &Server{root: root, dataRoot: dataRoot}
	s.port.Store(int32(port))
	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if dataRoot != "" {
		if werr := os.WriteFile(PortPath(dataRoot), []byte(strconv.Itoa(port)), 0o644); werr != nil {
			log.Warnf("wps addon static: write port file failed: %v", werr)
		}
	}

	go func() {
		if err := s.srv.Serve(l); err != nil && err != http.ErrServerClosed {
			log.Errorf("wps addon static exited abnormally: %v", err)
		}
	}()
	log.Infof("wps addon static: http://127.0.0.1:%d/ (root=%s)", port, root)
	if installer != "" {
		log.Infof("wps addon installer: http://127.0.0.1:%d/installer/", port)
	}
	return s, nil
}

// Port 实际监听端口；未启动为 0。
func (s *Server) Port() int {
	if s == nil {
		return 0
	}
	return int(s.port.Load())
}

// BaseURL 加载项根 URL（末尾带 /）。
func (s *Server) BaseURL() string {
	if s == nil || s.Port() == 0 {
		return ""
	}
	return "http://127.0.0.1:" + strconv.Itoa(s.Port()) + "/"
}

// Stop 优雅停机并清理本实例写入的端口文件。
func (s *Server) Stop() {
	if s == nil || s.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	removePortFile(s.dataRoot, s.Port())
}

// PortPath dataRoot 下的端口文件。
func PortPath(dataRoot string) string {
	return filepath.Join(dataRoot, PortFileName)
}

// ResolveRoot 查找含 ribbon.xml 的静态根。
func ResolveRoot() (string, bool) {
	if v := strings.TrimSpace(os.Getenv(EnvAddonDir)); v != "" {
		if hasRibbon(v) {
			return filepath.Clean(v), true
		}
		log.Warnf("wps addon static: %s=%q missing ribbon.xml", EnvAddonDir, v)
	}
	exePath, err := os.Executable()
	if err != nil {
		exePath = "."
	}
	exeDir := filepath.Dir(exePath)
	candidates := []string{
		filepath.Join(exeDir, "wps-addon"),
		filepath.Join(exeDir, "wps-addon-build"),
	}
	// 从 exe 目录向上找仓库内产品包 / PoC 构建产物（开发机常见）。
	dir := exeDir
	for i := 0; i < 8; i++ {
		candidates = append(candidates,
			filepath.Join(dir, "integrations", "wps", "wps-addon-build"),
			filepath.Join(dir, "integrations", "wps", "dist"),
			filepath.Join(dir, "integrations", "wps-poc", "wps-addon-build"),
			filepath.Join(dir, "integrations", "wps-poc", "dist"),
			filepath.Join(dir, "wps", "wps-addon-build"),
			filepath.Join(dir, "wps-poc", "wps-addon-build"),
		)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	seen := map[string]struct{}{}
	for _, c := range candidates {
		c = filepath.Clean(c)
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		if hasRibbon(c) {
			return c, true
		}
	}
	return "", false
}

func resolveInstaller(root string) string {
	cands := []string{
		filepath.Join(filepath.Dir(root), "wps-addon-publish"),
		filepath.Join(root, "installer"),
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return ""
}

func hasRibbon(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "ribbon.xml"))
	return err == nil && !st.IsDir()
}

func listenPrefer(prefer int) (net.Listener, error) {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(prefer))
	if err == nil {
		return l, nil
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
}

func removePortFile(dataRoot string, port int) {
	if dataRoot == "" || port <= 0 {
		return
	}
	path := PortPath(dataRoot)
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n != port {
		return
	}
	_ = os.Remove(path)
}
