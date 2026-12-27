package ocr

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"absorb-agent/internal/netproxy"
)

// 组件安装态枚举（/api/ocr/status 返回值域）。
const (
	StateNotInstalled = "not_installed"
	StateDownloading  = "downloading"
	StateInstalling   = "installing"
	StateInstalled    = "installed"
	StateError        = "error"
)

// 组件解析来源（Status.Source）。
const (
	SourceEnv     = "env"     // ABSORB_RAPIDOCR_BIN 环境变量显式覆盖
	SourceBundled = "bundled" // exe/工作目录旁 runtime/rapidocr
	SourceManaged = "managed" // 按需下载并由 Manager 托管
)

const (
	maxZipFiles        = 2048
	maxZipUncompressed = int64(512) << 20 // 512 MiB 解压防炸弹上限
	downloadTimeout    = 15 * time.Minute
	manifestTimeout    = 30 * time.Second
	currentPointerFile = "current.json"
)

// Status OCR 组件当前状态快照（供前端设置页与侧栏展示）。
type Status struct {
	State      string `json:"state"`
	Installed  bool   `json:"installed"`
	Source     string `json:"source,omitempty"`
	Version    string `json:"version,omitempty"`
	BinPath    string `json:"binPath,omitempty"`
	DiskBytes  int64  `json:"diskBytes,omitempty"`
	DoneBytes  int64  `json:"doneBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	Percent    int    `json:"percent,omitempty"`
	Error      string `json:"error,omitempty"`
}

// DownloadInfo 是清单中当前平台的下载信息，大小为压缩包字节数。
type DownloadInfo struct {
	Version   string `json:"version"`
	SizeBytes int64  `json:"sizeBytes"`
}

// DownloadInfo 复用安装流程的清单校验与平台选择，不触发组件下载。
func (m *Manager) DownloadInfo(ctx context.Context) (DownloadInfo, error) {
	manifest, err := m.fetchManifest(ctx)
	if err != nil {
		return DownloadInfo{}, err
	}
	art, err := manifest.PickArtifact(m.goos, m.goarch)
	if err != nil {
		return DownloadInfo{}, err
	}
	return DownloadInfo{Version: manifest.Version, SizeBytes: art.Size}, nil
}

// currentRecord current.json 持久化结构，指向当前激活版本目录。
type currentRecord struct {
	Version   string `json:"version"`
	Entry     string `json:"entry"`
	SHA256    string `json:"sha256,omitempty"`
	DiskBytes int64  `json:"disk_bytes,omitempty"`
	Installed int64  `json:"installed_at"`
}

// Option Manager 构造选项。
type Option func(*Manager)

// WithInstallDir 覆盖托管组件安装根目录（默认 %LOCALAPPDATA%\absorb-agent\components\rapidocr）。
func WithInstallDir(dir string) Option { return func(m *Manager) { m.installDir = dir } }

// WithManifestURL 覆盖清单地址（空 = DefaultManifestURL）。
func WithManifestURL(u string) Option {
	return func(m *Manager) { m.manifestURL = strings.TrimSpace(u) }
}

// WithProxyFunc 注入动态代理地址解析器（与全局 config.proxy.url 同步）。
func WithProxyFunc(fn func() string) Option { return func(m *Manager) { m.proxyFn = fn } }

// WithHTTPClient 注入自定义 HTTP 客户端（单测使用）。
func WithHTTPClient(c *http.Client) Option { return func(m *Manager) { m.httpClient = c } }

// WithPlatform 覆盖 GOOS/GOARCH（单测使用）。
func WithPlatform(goos, goarch string) Option {
	return func(m *Manager) { m.goos, m.goarch = goos, goarch }
}

// WithAllowInsecureHTTP 仅用于本地 httptest 单测放行 http://，生产禁止开启。
func WithAllowInsecureHTTP(allow bool) Option {
	return func(m *Manager) { m.allowHTTP = allow }
}

// Manager 负责 RapidOCR 组件的探测、按需下载、离线导入与卸载。
type Manager struct {
	installDir  string
	manifestURL string
	proxyFn     func() string
	httpClient  *http.Client
	goos        string
	goarch      string
	allowHTTP   bool

	mu         sync.Mutex
	active     bool
	cancelFunc context.CancelFunc
	progress   Status
}

// DefaultInstallDir 默认托管安装目录：用户缓存目录（Windows 为 %LOCALAPPDATA%），
// 无需管理员权限且不污染漫游配置目录。
func DefaultInstallDir() string {
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "absorb-agent", "components", ComponentName)
	}
	return filepath.Join(os.TempDir(), "absorb-agent-components", ComponentName)
}

// NewManager 构建 OCR 组件管理器。
func NewManager(opts ...Option) *Manager {
	m := &Manager{
		installDir:  DefaultInstallDir(),
		manifestURL: DefaultManifestURL,
		goos:        runtime.GOOS,
		goarch:      runtime.GOARCH,
	}
	for _, o := range opts {
		o(m)
	}
	if m.manifestURL == "" {
		m.manifestURL = DefaultManifestURL
	}
	if m.installDir == "" {
		m.installDir = DefaultInstallDir()
	}
	return m
}

// ResolveBin 按「环境变量 → 捆绑 runtime/rapidocr → 托管按需安装目录」顺序解析可执行文件。
func (m *Manager) ResolveBin() (binPath, source, version string, diskBytes int64) {
	if p := strings.TrimSpace(os.Getenv("ABSORB_RAPIDOCR_BIN")); p != "" {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, SourceEnv, "env", dirSize(filepath.Dir(p))
		}
	}
	for _, base := range bundledBases() {
		for _, name := range defaultEntryNames(m.goos) {
			p := filepath.Join(base, "runtime", ComponentName, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, SourceBundled, "bundled", dirSize(filepath.Dir(p))
			}
		}
	}
	if rec, ok := m.readCurrent(); ok {
		p := filepath.Join(m.installDir, rec.Version, filepath.FromSlash(rec.Entry))
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			sz := rec.DiskBytes
			if sz <= 0 {
				sz = dirSize(filepath.Join(m.installDir, rec.Version))
			}
			return p, SourceManaged, rec.Version, sz
		}
	}
	return "", "", "", 0
}

// Status 返回组件当前状态快照。
func (m *Manager) Status() Status {
	m.mu.Lock()
	if m.active {
		st := m.progress
		m.mu.Unlock()
		return st
	}
	lastErr := ""
	if m.progress.State == StateError {
		lastErr = m.progress.Error
	}
	m.mu.Unlock()

	if bin, src, ver, sz := m.ResolveBin(); bin != "" {
		return Status{
			State:     StateInstalled,
			Installed: true,
			Source:    src,
			Version:   ver,
			BinPath:   bin,
			DiskBytes: sz,
			Percent:   100,
		}
	}
	if lastErr != "" {
		return Status{State: StateError, Error: lastErr}
	}
	return Status{State: StateNotInstalled}
}

// StartInstall 异步启动在线按需下载安装（已在下载中返回当前状态；已安装直接返回）。
func (m *Manager) StartInstall() (Status, error) {
	if st := m.Status(); st.Installed {
		return st, nil
	}
	m.mu.Lock()
	if m.active {
		st := m.progress
		m.mu.Unlock()
		return st, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.active = true
	m.cancelFunc = cancel
	m.progress = Status{State: StateDownloading, Percent: 0}
	st := m.progress
	m.mu.Unlock()

	go func() {
		defer cancel()
		err := m.runOnlineInstall(ctx)
		m.finishInstall(err)
	}()
	return st, nil
}

// Install 同步执行在线按需下载安装（供测试或 CLI 调用）。
func (m *Manager) Install(ctx context.Context) (Status, error) {
	if st := m.Status(); st.Installed {
		return st, nil
	}
	m.mu.Lock()
	if m.active {
		m.mu.Unlock()
		return Status{}, ErrBusy
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.active = true
	m.cancelFunc = cancel
	m.progress = Status{State: StateDownloading, Percent: 0}
	m.mu.Unlock()

	defer cancel()
	err := m.runOnlineInstall(runCtx)
	m.finishInstall(err)
	return m.Status(), err
}

// InstallFromZip 离线手动导入本地 .zip 组件包（可选校验 expectedSHA256）。
func (m *Manager) InstallFromZip(ctx context.Context, zipPath, expectedSHA256 string) (Status, error) {
	zipPath = strings.TrimSpace(zipPath)
	if zipPath == "" {
		return Status{}, errors.New("ocr: 离线包路径不能为空")
	}
	if expectedSHA256 != "" && !isSHA256Hex(expectedSHA256) {
		return Status{}, fmt.Errorf("%w: expected sha256 format invalid", ErrChecksum)
	}

	m.mu.Lock()
	if m.active {
		m.mu.Unlock()
		return Status{}, ErrBusy
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.active = true
	m.cancelFunc = cancel
	m.progress = Status{State: StateInstalling, Percent: 0}
	m.mu.Unlock()

	defer cancel()
	err := m.runOfflineInstall(runCtx, zipPath, expectedSHA256)
	m.finishInstall(err)
	return m.Status(), err
}

// CancelInstall 取消正在进行的下载/安装任务。
func (m *Manager) CancelInstall() Status {
	m.mu.Lock()
	cancel := m.cancelFunc
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return m.Status()
}

// Uninstall 卸载托管安装的 OCR 组件释放磁盘空间（不会删环境变量或随包捆绑的二进制）。
func (m *Manager) Uninstall() (Status, error) {
	m.mu.Lock()
	if m.active {
		m.mu.Unlock()
		return Status{}, ErrBusy
	}
	m.progress = Status{}
	m.mu.Unlock()

	if err := os.RemoveAll(m.installDir); err != nil {
		return m.Status(), fmt.Errorf("ocr: 卸载失败: %w", err)
	}
	return m.Status(), nil
}

func (m *Manager) finishInstall(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = false
	m.cancelFunc = nil
	if err != nil {
		if errors.Is(err, context.Canceled) {
			m.progress = Status{State: StateNotInstalled}
			return
		}
		m.progress = Status{State: StateError, Error: err.Error()}
		return
	}
	m.progress = Status{}
}

func (m *Manager) updateProgress(state string, done, total int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active {
		return
	}
	pct := 0
	if total > 0 {
		pct = int(done * 100 / total)
		if pct > 100 {
			pct = 100
		}
	}
	m.progress = Status{
		State:      state,
		DoneBytes:  done,
		TotalBytes: total,
		Percent:    pct,
	}
}

func (m *Manager) runOnlineInstall(ctx context.Context) error {
	manifest, err := m.fetchManifest(ctx)
	if err != nil {
		return err
	}
	art, err := manifest.PickArtifact(m.goos, m.goarch)
	if err != nil {
		return err
	}

	tmpDir := filepath.Join(m.installDir, ".tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return fmt.Errorf("ocr: 创建暂存目录失败: %w", err)
	}
	zipFile := filepath.Join(tmpDir, art.Name+".part")
	defer os.Remove(zipFile)

	var lastErr error
	for _, u := range art.URLs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := m.downloadAndVerify(ctx, u, zipFile, art.SHA256, art.Size); err != nil {
			lastErr = err
			_ = os.Remove(zipFile)
			continue
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		return lastErr
	}

	m.updateProgress(StateInstalling, art.Size, art.Size)
	return m.extractAndActivate(ctx, zipFile, manifest.Version, art.Entry, art.SHA256)
}

func (m *Manager) runOfflineInstall(ctx context.Context, zipPath, expectedSHA256 string) error {
	sum, err := fileSHA256(zipPath)
	if err != nil {
		return fmt.Errorf("ocr: 读取离线包失败: %w", err)
	}
	if expectedSHA256 != "" && !strings.EqualFold(sum, expectedSHA256) {
		return fmt.Errorf("%w: got %s, want %s", ErrChecksum, sum, expectedSHA256)
	}
	version := "local-" + sum[:8]
	return m.extractAndActivate(ctx, zipPath, version, "", sum)
}

func (m *Manager) fetchManifest(ctx context.Context) (*Manifest, error) {
	if !m.allowHTTP && !isHTTPS(m.manifestURL) {
		return nil, fmt.Errorf("%w: %s", ErrInsecureURL, m.manifestURL)
	}
	reqCtx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, m.manifestURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.client(manifestTimeout).Do(req)
	if err != nil {
		return nil, fmt.Errorf("ocr: 拉取组件清单失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ocr: 组件清单返回异常状态 %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("ocr: 读取组件清单失败: %w", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadManifest, err)
	}
	if err := m.validateManifest(&manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func (m *Manager) validateManifest(manifest *Manifest) error {
	if !m.allowHTTP {
		return manifest.Validate()
	}
	// 单测 allowHTTP=true 时跳过 URL HTTPS 检查，其余安全规则全量执行
	if strings.TrimSpace(manifest.Component) != ComponentName || !safeVersionRe.MatchString(strings.TrimSpace(manifest.Version)) || len(manifest.Artifacts) == 0 {
		return ErrBadManifest
	}
	for _, a := range manifest.Artifacts {
		if !safeFilenameRe.MatchString(a.Name) || !isSafeRelEntry(a.Entry) || !isSHA256Hex(a.SHA256) || len(a.URLs) == 0 {
			return ErrBadManifest
		}
	}
	return nil
}

func (m *Manager) downloadAndVerify(ctx context.Context, rawURL, dstPart, wantSHA string, expectedSize int64) error {
	if !m.allowHTTP && !isHTTPS(rawURL) {
		return fmt.Errorf("%w: %s", ErrInsecureURL, rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := m.client(downloadTimeout).Do(req)
	if err != nil {
		return fmt.Errorf("ocr: 下载组件失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ocr: 下载组件状态异常 %s", resp.Status)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = expectedSize
	}

	f, err := os.OpenFile(dstPart, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	var done int64
	buf := make([]byte, 128*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return werr
			}
			_, _ = hasher.Write(buf[:n])
			done += int64(n)
			m.updateProgress(StateDownloading, done, total)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return fmt.Errorf("ocr: 下载中断: %w", rerr)
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	gotSHA := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(gotSHA, wantSHA) {
		return fmt.Errorf("%w: got %s, want %s", ErrChecksum, gotSHA, wantSHA)
	}
	return nil
}

func (m *Manager) extractAndActivate(ctx context.Context, zipPath, version, wantEntry, sha string) error {
	if err := os.MkdirAll(m.installDir, 0o755); err != nil {
		return err
	}
	stagingDir, err := os.MkdirTemp(m.installDir, ".staging-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stagingDir)

	if err := unzipSafe(ctx, zipPath, stagingDir); err != nil {
		return err
	}

	resolvedEntry, err := locateEntry(stagingDir, wantEntry, m.goos)
	if err != nil {
		return err
	}
	diskBytes := dirSize(stagingDir)

	targetDir := filepath.Join(m.installDir, version)
	_ = os.RemoveAll(targetDir)
	if err := os.Rename(stagingDir, targetDir); err != nil {
		return fmt.Errorf("ocr: 激活组件目录失败: %w", err)
	}

	rec := currentRecord{
		Version:   version,
		Entry:     filepath.ToSlash(resolvedEntry),
		SHA256:    sha,
		DiskBytes: diskBytes,
		Installed: time.Now().Unix(),
	}
	if err := m.writeCurrent(rec); err != nil {
		return err
	}
	// 顺手清理旧版本目录
	m.pruneOldVersions(version)
	return nil
}

func (m *Manager) readCurrent() (currentRecord, bool) {
	b, err := os.ReadFile(filepath.Join(m.installDir, currentPointerFile))
	if err != nil {
		return currentRecord{}, false
	}
	var rec currentRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return currentRecord{}, false
	}
	if !safeVersionRe.MatchString(rec.Version) || !isSafeRelEntry(rec.Entry) {
		return currentRecord{}, false
	}
	return rec, true
}

func (m *Manager) writeCurrent(rec currentRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(m.installDir, currentPointerFile+".tmp")
	dst := filepath.Join(m.installDir, currentPointerFile)
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func (m *Manager) pruneOldVersions(keepVersion string) {
	entries, err := os.ReadDir(m.installDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if name == keepVersion || name == currentPointerFile || strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() {
			_ = os.RemoveAll(filepath.Join(m.installDir, name))
		}
	}
}

func (m *Manager) client(timeout time.Duration) *http.Client {
	if m.httpClient != nil {
		return m.httpClient
	}
	c := netproxy.NewOutboundClient(timeout, netproxy.WithProxy(m.proxyFn))
	if !m.allowHTTP {
		c.CheckRedirect = httpsRedirects
	}
	return c
}

func httpsRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if !isHTTPS(req.URL.String()) {
		return fmt.Errorf("%w: redirect to %s", ErrInsecureURL, req.URL.String())
	}
	return nil
}

// unzipSafe 安全解压 zip：防 ZipSlip 路径穿越、拒绝符号链接、限制文件数与总解压体积。
func unzipSafe(ctx context.Context, zipPath, dstDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("ocr: 打开压缩包失败: %w", err)
	}
	defer zr.Close()

	if len(zr.File) > maxZipFiles {
		return fmt.Errorf("%w: 文件数 %d 超出上限 %d", ErrZipUnsafe, len(zr.File), maxZipFiles)
	}
	absDst, err := filepath.Abs(dstDir)
	if err != nil {
		return err
	}
	prefix := absDst + string(os.PathSeparator)

	var totalWritten int64
	for _, f := range zr.File {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: 禁止符号链接 %q", ErrZipUnsafe, f.Name)
		}
		// 统一 Windows/Unix 分隔符后再 Join，彻底阻断 ZipSlip
		rel := filepath.FromSlash(strings.ReplaceAll(f.Name, `\`, "/"))
		target, err := filepath.Abs(filepath.Join(absDst, rel))
		if err != nil {
			return err
		}
		if target != absDst && !strings.HasPrefix(target, prefix) {
			return fmt.Errorf("%w: 路径穿越 %q", ErrZipUnsafe, f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		perm := f.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
		if err != nil {
			_ = rc.Close()
			return err
		}
		remaining := maxZipUncompressed - totalWritten
		n, copyErr := io.Copy(out, io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		totalWritten += n
		if totalWritten > maxZipUncompressed {
			return fmt.Errorf("%w: 解压总大小超过 %dMB 上限", ErrZipUnsafe, maxZipUncompressed>>20)
		}
	}
	return nil
}

// locateEntry 在解压目录内定位可执行入口文件：优先精确匹配 wantEntry，
// 兼容带单层顶层目录的压缩包（如 rapidocr-v0.2.0/RapidOCR-json.exe）。
func locateEntry(root, wantEntry, goos string) (string, error) {
	candidates := []string{}
	if wantEntry != "" {
		candidates = append(candidates, wantEntry)
	} else {
		candidates = append(candidates, defaultEntryNames(goos)...)
	}
	for _, c := range candidates {
		p := filepath.Join(root, filepath.FromSlash(c))
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return filepath.ToSlash(c), nil
		}
	}
	// 兼容单层包裹目录
	entries, err := os.ReadDir(root)
	if err == nil {
		var dirs []os.DirEntry
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				dirs = append(dirs, e)
			}
		}
		if len(dirs) == 1 {
			sub := dirs[0].Name()
			for _, c := range candidates {
				rel := filepath.Join(sub, filepath.FromSlash(c))
				if fi, err := os.Stat(filepath.Join(root, rel)); err == nil && !fi.IsDir() {
					return filepath.ToSlash(rel), nil
				}
			}
		}
	}
	return "", fmt.Errorf("%w: 未找到 %v", ErrEntryAbsent, candidates)
}

func defaultEntryNames(goos string) []string {
	if goos == "windows" {
		return []string{"RapidOCR-json.exe", "RapidOCR_json.exe"}
	}
	return []string{"RapidOCR-json", "RapidOCR_json"}
}

func bundledBases() []string {
	var bases []string
	if exe, err := os.Executable(); err == nil {
		bases = append(bases, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		bases = append(bases, wd)
	}
	return bases
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func dirSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}
