// ocr_worker.go 封装 RapidOCR-json 常驻子进程池：
//   - 按需懒启动（--ensureAscii=1 --doAngle=0 --mostAngle=0）；
//   - 空闲 60 秒自动回收子进程，归还 ~360MB ONNX 内存；
//   - 每识别 100 页主动重启防 ONNX 内存碎片累积；
//   - 取消/超时立即杀子进程，异常崩溃自动重建，绝不影响宿主进程。
package extract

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

const (
	defaultWorkerIdleTimeout    = 60 * time.Second
	defaultWorkerStartupTimeout = 30 * time.Second
	defaultWorkerPageTimeout    = 60 * time.Second
	defaultMaxPagesPerProcess   = 100
)

// PageOCR 单页图片 OCR 识别端口（便于测试注入或未来替换引擎）。
type PageOCR interface {
	Recognize(ctx context.Context, imagePath string) ([]OCRBlock, error)
	Close() error
}

// RapidOCRPoolConfig 常驻 RapidOCR 子进程池配置。
type RapidOCRPoolConfig struct {
	BinResolver        func() string // 实时解析 RapidOCR-json 可执行文件路径
	NumThreads         int           // <=0 自动取 clamp(NumCPU/2, 1, 4)
	IdleTimeout        time.Duration // <=0 默认 60s
	StartupTimeout     time.Duration // <=0 默认 30s
	PageTimeout        time.Duration // <=0 默认 60s
	MaxPagesPerProcess int           // <=0 默认 100
	customArgs         []string      // 仅单测使用
}

// RapidOCRPool 管理单个按需启动、自动空闲回收的 RapidOCR-json 常驻子进程。
type RapidOCRPool struct {
	cfg RapidOCRPoolConfig

	mu            sync.Mutex
	worker        *rapidOCRProcess
	workerBin     string
	workerThreads int
	pagesUsed     int
	idleTimer     *time.Timer
	closed        bool
}

// NewRapidOCRPool 构建常驻 RapidOCR 子进程池（不立即拉起进程，首次 Recognize 时懒启动）。
func NewRapidOCRPool(cfg RapidOCRPoolConfig) *RapidOCRPool {
	if cfg.NumThreads <= 0 {
		cfg.NumThreads = defaultOCRThreads()
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultWorkerIdleTimeout
	}
	if cfg.StartupTimeout <= 0 {
		cfg.StartupTimeout = defaultWorkerStartupTimeout
	}
	if cfg.PageTimeout <= 0 {
		cfg.PageTimeout = defaultWorkerPageTimeout
	}
	if cfg.MaxPagesPerProcess <= 0 {
		cfg.MaxPagesPerProcess = defaultMaxPagesPerProcess
	}
	return &RapidOCRPool{cfg: cfg}
}

// SetThreads 动态调整识别线程数（<=0 恢复默认值）；仅当线程数实际变化时，
// 下一次 Recognize 才会重启常驻子进程以应用新 --numThread，避免频繁重建。
func (p *RapidOCRPool) SetThreads(n int) {
	if n <= 0 {
		n = defaultOCRThreads()
	}
	p.mu.Lock()
	p.cfg.NumThreads = n
	p.mu.Unlock()
}

// Threads 返回当前配置的目标线程数。
func (p *RapidOCRPool) Threads() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg.NumThreads
}

// Recognize 识别单张图片。空白页（code=101）返回 nil, nil。
func (p *RapidOCRPool) Recognize(ctx context.Context, imagePath string) ([]OCRBlock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("ocr: worker pool 已关闭")
	}
	p.stopIdleTimerLocked()

	bin := ""
	if p.cfg.BinResolver != nil {
		bin = strings.TrimSpace(p.cfg.BinResolver())
	}
	if bin == "" {
		return nil, errors.New("ocr: RapidOCR 组件未安装")
	}

	// 二进制路径变更（升级/重装）、线程数切换（前台/后台节流）或达单进程页数上限时主动回收重启
	if p.worker != nil && (p.workerBin != bin || p.workerThreads != p.cfg.NumThreads || p.pagesUsed >= p.cfg.MaxPagesPerProcess) {
		_ = p.worker.close()
		p.worker = nil
		p.workerThreads = 0
		p.pagesUsed = 0
	}
	if p.worker == nil {
		proc, err := startRapidOCRProcess(ctx, bin, p.cfg)
		if err != nil {
			return nil, err
		}
		p.worker = proc
		p.workerBin = bin
		p.workerThreads = p.cfg.NumThreads
		p.pagesUsed = 0
	}

	blocks, err := p.worker.recognize(ctx, imagePath, p.cfg.PageTimeout)
	if err != nil {
		// 出错/取消/超时后立即销毁当前进程，避免管道状态错位影响下一次调用
		_ = p.worker.close()
		p.worker = nil
		p.pagesUsed = 0
		return nil, err
	}
	p.pagesUsed++
	p.resetIdleTimerLocked()
	return blocks, nil
}

// Close 立即停止常驻子进程并关闭池。
func (p *RapidOCRPool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.stopIdleTimerLocked()
	if p.worker != nil {
		err := p.worker.close()
		p.worker = nil
		p.pagesUsed = 0
		return err
	}
	return nil
}

func (p *RapidOCRPool) stopIdleTimerLocked() {
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
}

func (p *RapidOCRPool) resetIdleTimerLocked() {
	p.stopIdleTimerLocked()
	p.idleTimer = time.AfterFunc(p.cfg.IdleTimeout, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.worker != nil {
			_ = p.worker.close()
			p.worker = nil
			p.pagesUsed = 0
		}
	})
}

type rapidOCRResp struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
}

type rapidOCRProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   *bufio.Reader
	stderr   bytes.Buffer
	waitDone chan error
	closed   bool
}

func startRapidOCRProcess(ctx context.Context, bin string, cfg RapidOCRPoolConfig) (*rapidOCRProcess, error) {
	if _, err := os.Stat(bin); err != nil {
		return nil, fmt.Errorf("ocr: 二进制不可访问: %w", err)
	}
	args := cfg.customArgs
	if len(args) == 0 {
		args = []string{
			"--ensureAscii=1",
			"--numThread=" + strconv.Itoa(cfg.NumThreads),
			"--doAngle=0",
			"--mostAngle=0",
		}
		modelsDir := filepath.Join(filepath.Dir(bin), "models")
		if fi, err := os.Stat(modelsDir); err == nil && fi.IsDir() {
			args = append(args, "--models="+modelsDir)
		}
	}

	cmd := exec.Command(bin, args...)
	cmd.Dir = filepath.Dir(bin)
	hideConsole(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	proc := &rapidOCRProcess{
		cmd:      cmd,
		stdin:    stdin,
		stdout:   bufio.NewReaderSize(stdoutPipe, 1<<20),
		waitDone: make(chan error, 1),
	}
	cmd.Stderr = &proc.stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ocr: 启动 RapidOCR 失败: %w", err)
	}
	go func() { proc.waitDone <- cmd.Wait() }()

	initCtx, cancel := context.WithTimeout(ctx, cfg.StartupTimeout)
	defer cancel()
	if err := proc.waitReady(initCtx); err != nil {
		_ = proc.close()
		return nil, fmt.Errorf("ocr: RapidOCR 初始化失败: %w (stderr=%q)", err, strings.TrimSpace(proc.stderr.String()))
	}
	return proc, nil
}

func (w *rapidOCRProcess) waitReady(ctx context.Context) error {
	readyCh := make(chan struct{}, 1)
	errCh := make(chan error, 1)
	go func() {
		for {
			line, err := w.stdout.ReadString('\n')
			if err != nil {
				errCh <- err
				return
			}
			if strings.Contains(line, "OCR init completed") {
				readyCh <- struct{}{}
				return
			}
		}
	}()
	select {
	case <-readyCh:
		return nil
	case err := <-errCh:
		return err
	case err := <-w.waitDone:
		return fmt.Errorf("子进程提前退出: %w", err)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *rapidOCRProcess) recognize(ctx context.Context, imagePath string, timeout time.Duration) ([]OCRBlock, error) {
	if w.closed {
		return nil, errors.New("ocr: 子进程已关闭")
	}
	if _, err := io.WriteString(w.stdin, encodeASCIIImagePathReq(imagePath)+"\n"); err != nil {
		return nil, fmt.Errorf("ocr: 写入请求失败: %w", err)
	}
	pageCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		line, err := w.stdout.ReadString('\n')
		ch <- res{line: line, err: err}
	}()
	select {
	case <-pageCtx.Done():
		_ = w.kill()
		return nil, pageCtx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("ocr: 读取响应失败: %w", r.err)
		}
		return parseRapidOCRResp(r.line)
	}
}

func (w *rapidOCRProcess) close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	_, _ = io.WriteString(w.stdin, "exit\n")
	_ = w.stdin.Close()
	select {
	case <-w.waitDone:
		return nil
	case <-time.After(2 * time.Second):
		return w.kill()
	}
}

func (w *rapidOCRProcess) kill() error {
	w.closed = true
	if w.cmd != nil && w.cmd.Process != nil {
		return w.cmd.Process.Kill()
	}
	return nil
}

func encodeASCIIImagePathReq(imagePath string) string {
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
			if r <= 0xFFFF {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				r -= 0x10000
				fmt.Fprintf(&b, `\u%04x\u%04x`, 0xD800+(r>>10)&0x3FF, 0xDC00+r&0x3FF)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(`"}`)
	return b.String()
}

func parseRapidOCRResp(line string) ([]OCRBlock, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, errors.New("ocr: RapidOCR 返回空行")
	}
	var resp rapidOCRResp
	if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
		return nil, fmt.Errorf("ocr: 解析 JSON 失败: %w", err)
	}
	switch resp.Code {
	case 100:
		var blocks []OCRBlock
		if err := json.Unmarshal(resp.Data, &blocks); err != nil {
			return nil, fmt.Errorf("ocr: 解析 blocks 失败: %w", err)
		}
		return blocks, nil
	case 101:
		return nil, nil
	default:
		var msg string
		_ = json.Unmarshal(resp.Data, &msg)
		if msg == "" {
			msg = string(resp.Data)
		}
		return nil, fmt.Errorf("ocr: RapidOCR 错误 code=%d: %s", resp.Code, msg)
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
