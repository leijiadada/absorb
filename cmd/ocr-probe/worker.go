package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OCRBlock RapidOCR-json 单条识别结果。
type OCRBlock struct {
	Box   [][2]float64 `json:"box"`
	Text  string       `json:"text"`
	Score float64      `json:"score"`
}

// rapidOCRResp RapidOCR-json 的 stdout JSON 响应：
// code=100 识别成功（data 为 []OCRBlock）；
// code=101 图片无文字（data 为字符串说明）；
// code>=200 错误（data 为错误信息字符串）。
type rapidOCRResp struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
}

// WorkerConfig RapidOCR 常驻子进程配置。
type WorkerConfig struct {
	BinPath        string
	ModelsDir      string
	NumThreads     int
	DisableAngle   bool // 关闭方向分类（--doAngle=0 --mostAngle=0），正向扫描书可提速
	StartupTimeout time.Duration
	PageTimeout    time.Duration
	customArgs     []string // 仅单测注入子进程参数
}

// RapidOCRWorker 管理单个常驻 RapidOCR-json 子进程（stdin/stdout JSON 管道）。
type RapidOCRWorker struct {
	cfg      WorkerConfig
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   *bufio.Reader
	stderr   bytes.Buffer
	initDur  time.Duration
	mu       sync.Mutex
	closed   bool
	waitDone chan error
}

// findRapidOCRBin 按「入参 → ABSORB_RAPIDOCR_BIN → runtime/rapidocr → 缓存目录」查找。
func findRapidOCRBin(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv("ABSORB_RAPIDOCR_BIN")); p != "" {
		return p
	}
	names := []string{"RapidOCR-json.exe", "RapidOCR_json.exe"}
	if runtime.GOOS != "windows" {
		names = []string{"RapidOCR-json", "RapidOCR_json"}
	}
	for _, base := range candidateBases() {
		for _, n := range names {
			p := filepath.Join(base, "runtime", "rapidocr", n)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if cacheDir, err := os.UserCacheDir(); err == nil {
		for _, n := range names {
			p := filepath.Join(cacheDir, "absorb-agent", "components", "rapidocr", n)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

// StartRapidOCRWorker 启动常驻子进程并等待 "OCR init completed"。
func StartRapidOCRWorker(ctx context.Context, cfg WorkerConfig) (*RapidOCRWorker, error) {
	if cfg.BinPath == "" {
		return nil, errors.New("未指定 RapidOCR-json 可执行文件路径（请用 -ocr-bin 或 ABSORB_RAPIDOCR_BIN）")
	}
	if _, err := os.Stat(cfg.BinPath); err != nil {
		return nil, fmt.Errorf("RapidOCR 二进制不存在: %w", err)
	}
	if cfg.NumThreads <= 0 {
		cfg.NumThreads = defaultOCRThreads()
	}
	if cfg.StartupTimeout <= 0 {
		cfg.StartupTimeout = 30 * time.Second
	}
	if cfg.PageTimeout <= 0 {
		cfg.PageTimeout = 60 * time.Second
	}

	args := cfg.customArgs
	if len(args) == 0 {
		args = []string{
			"--ensureAscii=1",
			"--numThread=" + strconv.Itoa(cfg.NumThreads),
		}
		if cfg.DisableAngle {
			args = append(args, "--doAngle=0", "--mostAngle=0")
		}
		modelsDir := strings.TrimSpace(cfg.ModelsDir)
		if modelsDir == "" {
			cand := filepath.Join(filepath.Dir(cfg.BinPath), "models")
			if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
				modelsDir = cand
			}
		}
		if modelsDir != "" {
			args = append(args, "--models="+modelsDir)
		}
	}

	cmd := exec.Command(cfg.BinPath, args...)
	cmd.Dir = filepath.Dir(cfg.BinPath)
	hideConsole(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 stdin 管道失败: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("创建 stdout 管道失败: %w", err)
	}

	w := &RapidOCRWorker{
		cfg:      cfg,
		cmd:      cmd,
		stdin:    stdin,
		stdout:   bufio.NewReaderSize(stdoutPipe, 1<<20),
		waitDone: make(chan error, 1),
	}
	cmd.Stderr = &w.stderr

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 RapidOCR 子进程失败: %w", err)
	}
	go func() {
		w.waitDone <- cmd.Wait()
	}()

	initCtx, cancel := context.WithTimeout(ctx, cfg.StartupTimeout)
	defer cancel()
	if err := w.waitReady(initCtx); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("等待 RapidOCR 初始化失败: %w (stderr=%q)", err, strings.TrimSpace(w.stderr.String()))
	}
	w.initDur = time.Since(start)
	return w, nil
}

// InitDuration 返回子进程模型加载（冷启动）耗时。
func (w *RapidOCRWorker) InitDuration() time.Duration { return w.initDur }

// PID 返回子进程 PID（便于在任务管理器/监控中观察内存）。
func (w *RapidOCRWorker) PID() int {
	if w.cmd != nil && w.cmd.Process != nil {
		return w.cmd.Process.Pid
	}
	return 0
}

func (w *RapidOCRWorker) waitReady(ctx context.Context) error {
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		for {
			line, err := w.stdout.ReadString('\n')
			if err != nil {
				errCh <- err
				return
			}
			trimmed := strings.TrimSpace(line)
			if strings.Contains(trimmed, "OCR init completed") {
				lineCh <- trimmed
				return
			}
		}
	}()

	select {
	case <-lineCh:
		return nil
	case err := <-errCh:
		return err
	case err := <-w.waitDone:
		return fmt.Errorf("子进程提前退出: %w", err)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Recognize 识别单张图片，返回文本框列表。空白页（code=101）返回 nil, nil。
func (w *RapidOCRWorker) Recognize(ctx context.Context, imagePath string) ([]OCRBlock, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, errors.New("RapidOCR worker 已关闭")
	}

	reqLine := encodeImagePathRequest(imagePath)
	if _, err := io.WriteString(w.stdin, reqLine+"\n"); err != nil {
		return nil, fmt.Errorf("写入 RapidOCR 请求失败: %w", err)
	}

	pageCtx, cancel := context.WithTimeout(ctx, w.cfg.PageTimeout)
	defer cancel()

	type readResult struct {
		line string
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		line, err := w.stdout.ReadString('\n')
		ch <- readResult{line: line, err: err}
	}()

	select {
	case <-pageCtx.Done():
		// 读阻塞超时或用户取消：直接杀死子进程避免管道错位
		_ = w.killLocked()
		return nil, pageCtx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("读取 RapidOCR 响应失败: %w (stderr=%q)", r.err, strings.TrimSpace(w.stderr.String()))
		}
		return parseRapidOCRLine(r.line)
	}
}

// Close 优雅退出子进程，超时则强杀。
func (w *RapidOCRWorker) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	_, _ = io.WriteString(w.stdin, "exit\n")
	_ = w.stdin.Close()

	select {
	case err := <-w.waitDone:
		_ = err
		return nil
	case <-time.After(2 * time.Second):
		return w.killLocked()
	}
}

func (w *RapidOCRWorker) killLocked() error {
	w.closed = true
	if w.cmd != nil && w.cmd.Process != nil {
		return w.cmd.Process.Kill()
	}
	return nil
}

// encodeImagePathRequest 构造纯 ASCII JSON 请求，确保 Windows 中文路径在任意代码页下不乱码。
func encodeImagePathRequest(imagePath string) string {
	// 统一使用正斜杠，避免部分 C++ JSON 解析器对反斜杠的兼容差异
	norm := filepath.ToSlash(imagePath)
	var b strings.Builder
	b.WriteString(`{"image_path":"`)
	for _, r := range norm {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20:
			fmt.Fprintf(&b, `\u%04x`, r)
		case r > 0x7E:
			// 非 ASCII 字符按 JSON \uXXXX 转义（含代理对处理）
			if r <= 0xFFFF {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				r1, r2 := encodeSurrogatePair(r)
				fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(`"}`)
	return b.String()
}

func encodeSurrogatePair(r rune) (rune, rune) {
	r -= 0x10000
	return 0xD800 + (r>>10)&0x3FF, 0xDC00 + r&0x3FF
}

// parseRapidOCRLine 解析单行 JSON 输出。
func parseRapidOCRLine(line string) ([]OCRBlock, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, errors.New("RapidOCR 返回空行")
	}
	var resp rapidOCRResp
	if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
		return nil, fmt.Errorf("解析 RapidOCR JSON 失败: %w (raw=%q)", err, truncateStr(trimmed, 200))
	}
	switch resp.Code {
	case 100:
		var blocks []OCRBlock
		if err := json.Unmarshal(resp.Data, &blocks); err != nil {
			return nil, fmt.Errorf("解析 OCR blocks 失败: %w", err)
		}
		return blocks, nil
	case 101:
		// 正常无文字页
		return nil, nil
	default:
		var msg string
		_ = json.Unmarshal(resp.Data, &msg)
		if msg == "" {
			msg = string(resp.Data)
		}
		return nil, fmt.Errorf("RapidOCR 错误 code=%d: %s", resp.Code, msg)
	}
}

func defaultOCRThreads() int {
	n := runtime.NumCPU() / 2
	if n < 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
