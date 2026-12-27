//go:build windows

package extract

import (
	"os/exec"
	"syscall"
)

// hideConsole 从无控制台的 GUI 进程拉起 poppler 时不弹出黑窗口。
// pdftotext / pdftohtml 都是 WINDOWS_CUI。桌面端没有可继承的控制台，
// Windows 会为子进程新建一个控制台窗口。
// HideWindow 只在创建之后把窗口设成 SW_HIDE，宿主仍会闪一下。
// 仅 CREATE_NO_WINDOW 时，本机默认终端（「由 Windows 决定」）仍会接管这次
// 控制台分配并弹出黑窗口。DETACHED_PROCESS 不建立控制台连接；
// stdout/stderr 已由 exec 接到管道，文本输出不变。
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000 | 0x00000008, // CREATE_NO_WINDOW | DETACHED_PROCESS
	}
}
