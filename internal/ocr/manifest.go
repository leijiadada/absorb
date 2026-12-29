// Package ocr 管理本地离线 OCR 组件（RapidOCR）的按需下载、完整性校验、安全解压与生命周期。
package ocr

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// DefaultManifestURL 默认 OCR 组件清单地址（GitHub 仓库 releases/ocr.json）。
const DefaultManifestURL = "https://raw.githubusercontent.com/leijiadada/absorb/master/releases/ocr.json"

// ComponentName 当前唯一受管 OCR 组件标识。
const ComponentName = "rapidocr"

var (
	ErrBadManifest = errors.New("ocr: 组件清单格式非法")
	ErrNoArtifact  = errors.New("ocr: 当前平台无可用 OCR 组件包")
	ErrInsecureURL = errors.New("ocr: 拒绝非 HTTPS 下载地址")
	ErrChecksum    = errors.New("ocr: 组件包 SHA256 校验失败")
	ErrZipUnsafe   = errors.New("ocr: 压缩包包含不安全路径或超出大小限制")
	ErrEntryAbsent = errors.New("ocr: 压缩包缺少可执行入口文件")
	ErrBusy        = errors.New("ocr: 组件正在安装中")
)

var (
	safeVersionRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	safeFilenameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

// Artifact 单个平台对应的可下载 OCR 组件压缩包。
type Artifact struct {
	OS     string   `json:"os"`             // windows / linux / darwin
	Arch   string   `json:"arch"`           // amd64 / arm64
	Name   string   `json:"name"`           // 压缩包文件名（如 rapidocr-v0.2.0-win-x64.zip）
	URLs   []string `json:"urls"`           // 按优先级排列的 HTTPS 下载源（支持镜像回退）
	SHA256 string   `json:"sha256"`         // 小写/大写 64 位十六进制 SHA-256
	Size   int64    `json:"size,omitempty"` // 预期字节数（仅用于展示/预估）
	Entry  string   `json:"entry"`          // 解压后的相对入口路径（如 RapidOCR-json.exe）
}

// Manifest 组件清单（releases/ocr.json 的解析目标）。
type Manifest struct {
	Component string     `json:"component"`
	Version   string     `json:"version"`
	NotesURL  string     `json:"notes_url,omitempty"`
	Artifacts []Artifact `json:"artifacts"`
}

// Validate 校验清单必填项与安全约束。
func (m *Manifest) Validate() error {
	if strings.TrimSpace(m.Component) != ComponentName {
		return fmt.Errorf("%w: unsupported component %q", ErrBadManifest, m.Component)
	}
	if !safeVersionRe.MatchString(strings.TrimSpace(m.Version)) {
		return fmt.Errorf("%w: unsafe version %q", ErrBadManifest, m.Version)
	}
	if len(m.Artifacts) == 0 {
		return fmt.Errorf("%w: empty artifacts", ErrBadManifest)
	}
	for _, a := range m.Artifacts {
		if strings.TrimSpace(a.OS) == "" || strings.TrimSpace(a.Arch) == "" {
			return fmt.Errorf("%w: artifact missing os/arch", ErrBadManifest)
		}
		if !safeFilenameRe.MatchString(a.Name) {
			return fmt.Errorf("%w: unsafe artifact name %q", ErrBadManifest, a.Name)
		}
		if !isSafeRelEntry(a.Entry) {
			return fmt.Errorf("%w: unsafe entry path %q", ErrBadManifest, a.Entry)
		}
		if !isSHA256Hex(a.SHA256) {
			return fmt.Errorf("%w: invalid sha256 for %q", ErrBadManifest, a.Name)
		}
		if len(a.URLs) == 0 {
			return fmt.Errorf("%w: artifact %q has no urls", ErrBadManifest, a.Name)
		}
		for _, u := range a.URLs {
			if !isHTTPS(u) {
				return fmt.Errorf("%w: %s", ErrInsecureURL, u)
			}
		}
	}
	return nil
}

// PickArtifact 按 GOOS/GOARCH 选择匹配的组件产物。
func (m *Manifest) PickArtifact(goos, goarch string) (*Artifact, error) {
	goos = strings.ToLower(strings.TrimSpace(goos))
	goarch = normalizeArch(goarch)
	for i := range m.Artifacts {
		a := m.Artifacts[i]
		if strings.ToLower(strings.TrimSpace(a.OS)) == goos && normalizeArch(a.Arch) == goarch {
			return &a, nil
		}
	}
	return nil, fmt.Errorf("%w: %s/%s", ErrNoArtifact, goos, goarch)
}

func normalizeArch(arch string) string {
	a := strings.ToLower(strings.TrimSpace(arch))
	if a == "x64" || a == "x86_64" {
		return "amd64"
	}
	return a
}

func isHTTPS(u string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(u)), "https://")
}

func isSHA256Hex(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func isSafeRelEntry(entry string) bool {
	e := strings.TrimSpace(entry)
	if e == "" || strings.HasPrefix(e, "/") || strings.HasPrefix(e, `\`) || strings.Contains(e, ":") {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(e))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return false
	}
	return true
}
