// localfile.go 本地 file:// URL → 本地路径转换（本地 PDF 提取接缝）。
// 浏览器侧的 file URL 形态：file:///D:/lj/电子书/k8s1.pdf（盘符前带 /，路径
// percent-encoding），url.Path 解析后已是解码形态 "/D:/lj/电子书/k8s1.pdf"。
package extract

import (
	"errors"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

// LocalFilePath file:// URL 转本地文件路径。
// Windows：仅允许标准单盘符形态 file:///D:/x/y.pdf（url.Path = "/D:/x/y.pdf"），
// 严格拒绝空 Host 下的多前导斜杠（file://///host/share）与百分号编码反斜杠
// （file:///%5C%5Chost/share）等 UNC/SMB 绕过形态；
// 非 Windows：Path 即绝对路径（前导 / 是路径的一部分，不能剥）。
func LocalFilePath(rawURL string) (string, error) {
	return localFilePathForOS(rawURL, runtime.GOOS)
}

func localFilePathForOS(rawURL, goos string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "file" {
		return "", errors.New("非合法的 file:// URL")
	}
	if u.Host != "" {
		return "", errors.New("不支持 UNC/网络共享路径（file://server/share）")
	}
	if u.Path == "" {
		return "", errors.New("file URL 缺少路径")
	}
	p := u.Path
	if goos == "windows" {
		// 拒绝多前导斜杠（如 file://///host/share -> u.Path="///host/share"）与
		// 路径内反斜杠（如 file:///%5C%5Chost/share -> u.Path="/\\\\host/share"），
		// 防止绕过 u.Host=="" 校验触发 Windows SMB/UNC 访问或 NTLM 凭据泄露。
		if strings.HasPrefix(p, "//") || strings.Contains(p, `\`) {
			return "", errors.New("不支持 UNC/网络共享路径（file://server/share）")
		}
		p = strings.TrimPrefix(p, "/")
		if !isWindowsDrivePath(p) {
			return "", errors.New("file URL 必须是本地盘符绝对路径（如 file:///C:/...）")
		}
		// 统一用 Windows 反斜杠还原，跨平台单测（Linux 下传 goos="windows"）结果一致
		return strings.ReplaceAll(p, "/", `\`), nil
	}
	p = filepath.FromSlash(p)
	// 浏览器标签页构造的 file URL 恒为绝对路径；file:/// 与相对形态在此一并拒绝。
	if !filepath.IsAbs(p) || p == string(filepath.Separator) {
		return "", errors.New("file URL 缺少本地绝对路径")
	}
	return p, nil
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 3 {
		return false
	}
	c := p[0]
	isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
	return isAlpha && p[1] == ':' && p[2] == '/'
}
