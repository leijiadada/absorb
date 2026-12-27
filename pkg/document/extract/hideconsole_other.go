//go:build !windows

package extract

import "os/exec"

// hideConsole 非 Windows 平台无控制台弹窗概念，no-op。
func hideConsole(_ *exec.Cmd) {}
