package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"absorb-agent/internal/upgrade"
)

// fixtures 复刻真实文件的关键形态：build/config.yml 用 version，
// package.json 的 version 在顶层，manifest.json 的 version 与 manifest_version /
// minimum_chrome_version 相邻（回归"误匹配 *_version 字段"的风险）。
const (
	fixConfigYAML = `info:
  companyName: "absorb-agent"
  productName: "Absorb 阅读助手"
  productIdentifier: "com.absorb.agent"
  comments: "Agent 服务宿主 + 管理后台"
  version: "0.1.0"
`
	fixWinManifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly manifestVersion="1.0" xmlns="urn:schemas-microsoft-com:asm.v1">
    <assemblyIdentity type="win32" name="com.absorb.agent" version="0.1.0.0" processorArchitecture="*"/>
</assembly>
`
	fixPkg = `{
  "name": "absorb-desktop",
  "private": true,
  "version": "0.1.0",
  "scripts": { "build": "vite build" }
}
`
	fixManifest = `{
  "manifest_version": 3,
  "name": "__MSG_extName__",
  "version": "0.1.0",
  "minimum_chrome_version": "120",
  "permissions": ["contextMenus", "nativeMessaging"]
}
`
	fixInfoJSON = `{
  "fixed": {
    "file_version": "0.1.0.0",
    "product_version": "0.1.0.0"
  },
  "info": {
    "0409": {
      "CompanyName": "absorb-agent",
      "FileDescription": "Absorb 阅读助手",
      "FileVersion": "0.1.0.0",
      "InternalName": "absorb-agent-desktop",
      "LegalCopyright": "Copyright (C) 2026 leijia",
      "OriginalFilename": "absorb-agent-desktop.exe",
      "ProductName": "Absorb 阅读助手",
      "ProductVersion": "0.1.0"
    }
  }
}
`
)

func writeFixtures(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for path, content := range map[string]string{
		filepath.Join(root, "build", "config.yml"):                    fixConfigYAML,
		filepath.Join(root, "frontend", "package.json"):               fixPkg,
		filepath.Join(root, "extension", "manifest.json"):             fixManifest,
		filepath.Join(root, "build", "windows", "info.json"):          fixInfoJSON,
		filepath.Join(root, "build", "windows", "wails.exe.manifest"): fixWinManifest,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return root
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestSync(t *testing.T) {
	root := writeFixtures(t)
	changed, err := Sync(root, "0.2.1")
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(changed) != 5 {
		t.Fatalf("changed = %v, want 5 files", changed)
	}

	if got := read(t, filepath.Join(root, "build", "config.yml")); !strings.Contains(got, `version: "0.2.1"`) {
		t.Errorf("build/config.yml not synced:\n%s", got)
	}
	if got := read(t, filepath.Join(root, "build", "windows", "wails.exe.manifest")); !strings.Contains(got, `version="0.2.1.0"`) {
		t.Errorf("wails.exe.manifest not synced:\n%s", got)
	}
	if got := read(t, filepath.Join(root, "frontend", "package.json")); !strings.Contains(got, `"version": "0.2.1"`) {
		t.Errorf("package.json not synced:\n%s", got)
	}
	manifest := read(t, filepath.Join(root, "extension", "manifest.json"))
	if !strings.Contains(manifest, `"version": "0.2.1.0"`) {
		t.Errorf("manifest version not synced to 4-segment:\n%s", manifest)
	}
	// 不得误伤名字里带 version 的其它字段
	for _, keep := range []string{`"manifest_version": 3`, `"minimum_chrome_version": "120"`} {
		if !strings.Contains(manifest, keep) {
			t.Errorf("manifest lost %s:\n%s", keep, manifest)
		}
	}
	// 其余内容必须逐字节保留（不重排 key、不改格式）
	if got := read(t, filepath.Join(root, "build", "config.yml")); !strings.Contains(got, `comments: "Agent 服务宿主 + 管理后台"`) {
		t.Errorf("build/config.yml lost unrelated fields:\n%s", got)
	}
}

// build/windows/info.json：fixed 段四段数字、展示串保留 semver，其余字段不动。
func TestSyncWindowsVersionInfo(t *testing.T) {
	root := writeFixtures(t)
	if _, err := Sync(root, "0.3.2"); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got := read(t, filepath.Join(root, "build", "windows", "info.json"))
	for _, want := range []string{
		`"file_version": "0.3.2.0"`,
		`"product_version": "0.3.2.0"`,
		`"FileVersion": "0.3.2.0"`,
		`"ProductVersion": "0.3.2"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("info.json missing %s:\n%s", want, got)
		}
	}
	for _, keep := range []string{
		`"CompanyName": "absorb-agent"`,
		`"LegalCopyright": "Copyright (C) 2026 leijia"`,
		`"InternalName": "absorb-agent-desktop"`,
		`"OriginalFilename": "absorb-agent-desktop.exe"`,
		`"0409"`,
	} {
		if !strings.Contains(got, keep) {
			t.Errorf("info.json lost %s:\n%s", keep, got)
		}
	}
}

// 预发布版本：fixed 段仍须纯数字（goversioninfo 要求），展示串保留 semver。
func TestSyncWindowsVersionInfoPreRelease(t *testing.T) {
	root := writeFixtures(t)
	if _, err := Sync(root, "0.3.0-beta.2"); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	got := read(t, filepath.Join(root, "build", "windows", "info.json"))
	for _, want := range []string{
		`"file_version": "0.3.0.2"`,
		`"product_version": "0.3.0.2"`,
		`"FileVersion": "0.3.0.2"`,
		`"ProductVersion": "0.3.0-beta.2"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("info.json missing %s:\n%s", want, got)
		}
	}
}

// 预发布版本映射到递增的第四段（Chrome 版本必须单调递增）。
func TestSyncPreRelease(t *testing.T) {
	root := writeFixtures(t)
	if _, err := Sync(root, "0.2.0-beta.3"); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if got := read(t, filepath.Join(root, "extension", "manifest.json")); !strings.Contains(got, `"version": "0.2.0.3"`) {
		t.Errorf("pre-release mapping wrong:\n%s", got)
	}
	// 非扩展产物保留原始 semver
	if got := read(t, filepath.Join(root, "build", "config.yml")); !strings.Contains(got, `version: "0.2.0-beta.3"`) {
		t.Errorf("build/config.yml should keep the raw semver:\n%s", got)
	}
}

// 幂等：已是目标版本时不写文件、无改动。
func TestSyncIdempotent(t *testing.T) {
	root := writeFixtures(t)
	if _, err := Sync(root, "0.2.1"); err != nil {
		t.Fatalf("first Sync: %v", err)
	}
	before := read(t, filepath.Join(root, "build", "config.yml"))
	changed, err := Sync(root, "0.2.1")
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("second Sync changed = %v, want none", changed)
	}
	if after := read(t, filepath.Join(root, "build", "config.yml")); after != before {
		t.Fatal("idempotent Sync rewrote the file")
	}
}

func TestSyncRejectsBadVersion(t *testing.T) {
	root := writeFixtures(t)
	for _, v := range []string{"", "abc", "0.2"} {
		if _, err := Sync(root, v); err == nil {
			t.Errorf("Sync(%q) should fail", v)
		}
	}
}

// reMakefileVersion 匹配 Makefile 的默认版本定义行（VERSION ?= x.y.z）。
var reMakefileVersion = regexp.MustCompile(`(?m)^VERSION\s*\?=\s*(\S+)`)

// makefileDefaultVersion 从仓库根 Makefile 解析默认 VERSION。
// 期望值若在测试里硬编码，会形成第二处手工同步点，发版漏改就误报，
// 故直接以 Makefile 为唯一权威。
func makefileDefaultVersion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	m := reMakefileVersion.FindSubmatch(b)
	if m == nil {
		t.Fatal("Makefile 缺少 VERSION ?= 默认值定义")
	}
	return string(m[1])
}

// 仓库自身的版本元数据必须与 Makefile 的默认 VERSION 一致（防再次漂移）。
// 四段值复用 upgrade.ExtensionVersion，与 sync-version 的落盘规则同一实现。
func TestRepoVersionMetadataInSync(t *testing.T) {
	want := makefileDefaultVersion(t)
	four := upgrade.ExtensionVersion(want)
	for _, tc := range []struct{ file, field string }{
		{"build/config.yml", `version: "` + want + `"`},
		{"frontend/package.json", `"version": "` + want + `"`},
		{"extension/manifest.json", `"version": "` + four + `"`},
		{"build/windows/info.json", `"file_version": "` + four + `"`},
		{"build/windows/info.json", `"product_version": "` + four + `"`},
		{"build/windows/info.json", `"FileVersion": "` + four + `"`},
		{"build/windows/info.json", `"ProductVersion": "` + want + `"`},
		{"build/windows/wails.exe.manifest", `version="` + four + `"`},
	} {
		path := filepath.Join("..", "..", tc.file)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(b), tc.field) {
			t.Errorf("%s 与 Makefile VERSION 不一致：缺少 %s", tc.file, tc.field)
		}
	}
}
