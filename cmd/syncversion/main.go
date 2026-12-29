// Command syncversion 将构建版本同步到各产物的版本元数据，仅定点替换版本值以保持其余内容不变。
//
// 注意：Windows PE 版本资源由 build/windows/info.json 与 build/windows/wails.exe.manifest 经
// wails3 generate syso 嵌入；其中 fixed.*、manifest version 与 extension/manifest.json 均要求
// 四段纯数字版本（winres / Chrome 约束），展示字段保留原始 semver。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"absorb-agent/internal/upgrade"
)

var (
	reConfigYAMLVersion = regexp.MustCompile(`(?m)^(\s*version\s*:\s*")([^"]*)(")`)
	reVersion           = regexp.MustCompile(`(?m)^(\s*"version"\s*:\s*")([^"]*)(")`)
	reManifestVersion   = regexp.MustCompile(`(?m)(<assemblyIdentity\s+type="win32"\s+name="com\.absorb\.agent"\s+version=")([^"]*)(")`)
	// build/windows/info.json：fixed 段必须四段纯数字，info 段的展示串保留 semver。
	// 注意该文件用 PascalCase 的 "ProductVersion"/"FileVersion"，需分别匹配。
	reFixedFileVersion    = regexp.MustCompile(`(?m)^(\s*"file_version"\s*:\s*")([^"]*)(")`)
	reFixedProductVersion = regexp.MustCompile(`(?m)^(\s*"product_version"\s*:\s*")([^"]*)(")`)
	reFileVersion         = regexp.MustCompile(`(?m)^(\s*"FileVersion"\s*:\s*")([^"]*)(")`)
	reDisplayProductVer   = regexp.MustCompile(`(?m)^(\s*"ProductVersion"\s*:\s*")([^"]*)(")`)
)

// Sync 把 version 同步到 root 下的产物元数据，返回「文件 → 旧值→新值」的改动摘要。
// 已是目标版本时不写文件（无副作用），可安全重复执行。
func Sync(root, version string) (map[string]string, error) {
	if strings.TrimSpace(version) == "" {
		return nil, fmt.Errorf("version 不能为空")
	}
	if _, err := upgrade.ParseVersion(version); err != nil {
		return nil, fmt.Errorf("version %q 无法解析为 semver: %w", version, err)
	}

	changed := map[string]string{}
	four := upgrade.ExtensionVersion(version) // 四段数字版本（goversioninfo / Chrome 要求）
	edits := []struct {
		file string
		re   *regexp.Regexp
		want string
	}{
		{filepath.Join("build", "config.yml"), reConfigYAMLVersion, version},
		{filepath.Join("frontend", "package.json"), reVersion, version},
		// Chrome 扩展 manifest 的 version 只能是 1-4 段点分整数，预发布用递增的第四段表达
		{filepath.Join("extension", "manifest.json"), reVersion, four},
		// Windows PE 版本资源与 Win32 清单（经 wails3 generate syso 嵌入可执行文件）
		{filepath.Join("build", "windows", "info.json"), reFixedFileVersion, four},
		{filepath.Join("build", "windows", "info.json"), reFixedProductVersion, four},
		{filepath.Join("build", "windows", "info.json"), reFileVersion, four},
		{filepath.Join("build", "windows", "info.json"), reDisplayProductVer, version},
		{filepath.Join("build", "windows", "wails.exe.manifest"), reManifestVersion, four},
	}
	// 同一文件多处替换需顺序执行，按文件聚合结果
	perFile := map[string][]string{}
	for _, e := range edits {
		path := filepath.Join(root, e.file)
		old, err := patchField(path, e.re, e.want)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.file, err)
		}
		if old != e.want {
			perFile[e.file] = append(perFile[e.file], fmt.Sprintf("%s → %s", old, e.want))
		}
	}
	for file, chs := range perFile {
		changed[file] = strings.Join(chs, "; ")
	}
	return changed, nil
}

// patchField 用正则替换文件中第一个匹配字段的值，返回旧值；未变化则不写文件。
// 捕获组：1=字段前缀（含开引号）、2=版本值、3=收引号；只替换组 2，其余逐字节保留。
func patchField(path string, re *regexp.Regexp, want string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	loc := re.FindSubmatchIndex(raw)
	if len(loc) < 6 {
		return "", fmt.Errorf("未找到待同步的版本字段")
	}
	old := string(raw[loc[4]:loc[5]])
	if old == want {
		return old, nil
	}
	out := make([]byte, 0, len(raw)+16)
	out = append(out, raw[:loc[4]]...)
	out = append(out, want...)
	out = append(out, raw[loc[5]:]...)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return "", err
	}
	return old, nil
}

func main() {
	version := flag.String("version", "", "构建版本（Makefile 的 VERSION，如 0.1.1）")
	root := flag.String("root", ".", "仓库根目录")
	flag.Parse()

	if *version == "" {
		fmt.Fprintln(os.Stderr, "用法: syncversion -version <版本> [-root <仓库根>]")
		os.Exit(2)
	}
	changed, err := Sync(*root, *version)
	if err != nil {
		fmt.Fprintf(os.Stderr, "syncversion: %v\n", err)
		os.Exit(1)
	}
	if len(changed) == 0 {
		fmt.Printf("[sync-version] 各产物版本均已为 %s，无需改动\n", *version)
		return
	}
	for file, ch := range changed {
		fmt.Printf("[sync-version] %s: %s\n", file, ch)
	}
}
